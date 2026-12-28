// The edit model of the Change sheets on a server's Overview. Each card
// reads its fields out of the installed manifest and writes them back into
// a copy of it, so every key outside the card's own block, the verbatim
// server record included, stays exactly as installed. A field left as it
// was keeps its installed value, so a read then a write with no change
// gives back the same document. No React here.
import { PINNED_TYPE, TOOL_MARKS, marksMoved, pinnedWords } from "./access-object-words";
import type { Credential, ManifestDoc, RestToolDoc, ServiceToken } from "./api";
import { requestWords } from "./file-words";
import { HTTP_SENT, SENT_AS } from "./manifest";
import { TOKEN_LABELS, type TokenKey, type TokenValues, putToken, tokenBlock, tokenFacts, tokenFields } from "./rest-wizard-words";
import { KIND_NAME, exposeWords, rpsWords, sentWords, timeoutWords, transportWords } from "./server-words";
import { NONE, agentsLine } from "./words";

type Straza = NonNullable<ManifestDoc["straza"]>;
type Runtime = NonNullable<Straza["runtime"]>;
type Inject = NonNullable<Credential["inject"]>;
type Limits = NonNullable<Straza["limits"]>;

const SECRET = "{{secret}}";

const clone = <T,>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const scopeWords = (s: string) => s.split(/[\s,]+/).filter(Boolean);
// callerKind says whether a credential kind gives each caller their own.
export const callerKind = (kind: string) => kind === "token" || kind === "oauth";

// joinArgs writes a command's arguments as one line of words. An argument
// that holds a space or a double quote, or is empty, is written in double
// quotes, so splitArgs reads the same arguments back.
export function joinArgs(args: string[]): string {
  return args.map((a) => (a === "" || /[\s"]/.test(a) ? JSON.stringify(a) : a)).join(" ");
}

// splitArgs reads a line of words back into arguments: a run of characters
// without a space, or a double-quoted string with its escapes.
export function splitArgs(text: string): string[] {
  const out: string[] = [];
  for (const m of text.matchAll(/"(?:[^"\\]|\\.)*"|\S+/g)) {
    const w = m[0];
    if (w.length > 1 && w.startsWith('"') && w.endsWith('"')) {
      try { out.push(String(JSON.parse(w))); continue; } catch { /* a bad escape is kept as typed */ }
    }
    out.push(w);
  }
  return out;
}

export type EnvPair = { name: string; value: string };

// envPairs reads a runtime's env entries as name and value pairs.
export function envPairs(env: unknown[] | undefined): EnvPair[] {
  return (env || []).map((e) => {
    const o = (e && typeof e === "object" ? e : {}) as Record<string, unknown>;
    return { name: String(o.name ?? ""), value: String(o.value ?? "") };
  });
}

// sentKey names the sent-as choice an inject block matches, one of the
// SENT_AS keys, or "keep" for a shape the picker cannot write, such as a
// template other than the three it offers. An absent block answers "".
export function sentKey(inj: Inject | undefined): string {
  if (!inj) return "";
  const t = inj.template || SECRET;
  if (inj.as === "env") return t === SECRET ? "env" : "keep";
  if (inj.as !== "header") return "keep";
  if (inj.name === "Authorization" && t === "Bearer " + SECRET) return "bearer";
  if (inj.name === "Authorization" && t === "Basic " + SECRET) return "basic";
  return t === SECRET ? "header" : "keep";
}

// injectOf is the inject block of a sent-as choice: a named header takes
// headerName, an environment variable takes envName.
export function injectOf(sent: string, headerName: string, envName: string): Inject {
  const s = SENT_AS[sent] || SENT_AS.header;
  return { as: s.as, name: s.name || (s.as === "env" ? envName : headerName).trim(), template: s.template };
}

const sameInject = (a: Inject, b: Inject) => a.as === b.as && a.name === b.name && (a.template || SECRET) === (b.template || SECRET);

// injectMoves says whether the installed credential's inject block no
// longer fits a runtime kind: a header is valid only on remote, an
// environment variable only on command and oci (the server's validator).
export function injectMoves(doc: ManifestDoc, kind: string): boolean {
  const inj = doc.straza?.credential?.inject;
  if (!inj) return false;
  return kind === "remote" ? inj.as !== "header" : inj.as !== "env";
}

// Connection is the Connection card: the runtime kind and its fields, and
// how a shared secret travels once the transport moves between HTTP and a
// process, which the sheet asks only then: sent and headerName for HTTP,
// envName for a command or container.
export type Connection = { kind: string; url: string; exec: string; args: string; workdir: string; env: EnvPair[]; image: string; sent: string; headerName: string; envName: string };

// readConnection reads the Connection card's fields out of doc.
export function readConnection(doc: ManifestDoc): Connection {
  const rt = doc.straza?.runtime || {};
  const inj = doc.straza?.credential?.inject;
  const key = sentKey(inj);
  return {
    kind: rt.kind || "remote",
    url: rt.remote?.url || "",
    exec: rt.command?.exec || "",
    args: joinArgs(rt.command?.args || []),
    workdir: rt.command?.workdir || "",
    env: envPairs(rt.command?.env),
    image: rt.oci?.image || "",
    sent: HTTP_SENT.includes(key) ? key : "bearer",
    headerName: inj?.as === "header" ? inj.name || "" : "",
    envName: inj?.as === "env" ? inj.name || "" : "",
  };
}

const BLANK: Connection = { kind: "", url: "", exec: "", args: "", workdir: "", env: [], image: "", sent: "", headerName: "", envName: "" };

// editConnection writes the Connection card into a copy of doc. The same
// kind keeps its installed block and changes only the fields that differ.
// A new kind drops the old block and writes its own. A credential whose
// inject no longer fits the new kind is rewritten to the shape c asks for.
export function editConnection(doc: ManifestDoc, c: Connection): ManifestDoc {
  const was = readConnection(doc);
  const out = clone(doc);
  const st = (out.straza = out.straza || {});
  const keep = c.kind === was.kind;
  const from = keep ? was : BLANK;
  const rt: Runtime = keep && st.runtime ? st.runtime : { kind: c.kind };
  if (c.kind === "remote") {
    const b = rt.remote || { url: "" };
    if (c.url !== from.url) b.url = c.url.trim();
    rt.remote = b;
  } else if (c.kind === "command") {
    const b = rt.command || { exec: "" };
    if (c.exec !== from.exec) b.exec = c.exec.trim();
    if (c.args !== from.args) {
      const args = splitArgs(c.args);
      if (args.length) b.args = args; else delete b.args;
    }
    if (c.workdir !== from.workdir) {
      if (c.workdir.trim()) b.workdir = c.workdir.trim(); else delete b.workdir;
    }
    if (!same(c.env, from.env)) {
      const env = c.env.filter((e) => e.name.trim() || e.value).map((e) => ({ name: e.name.trim(), value: e.value }));
      if (env.length) b.env = env; else delete b.env;
    }
    rt.command = b;
  } else if (c.kind === "oci") {
    const b = rt.oci || { image: "" };
    if (c.image !== from.image) b.image = c.image.trim();
    rt.oci = b;
  }
  st.runtime = rt;
  const cred = st.credential;
  if (cred && cred.inject && injectMoves(doc, c.kind)) {
    cred.inject = c.kind === "remote" ? injectOf(c.sent, c.headerName, "") : injectOf("env", "", c.envName);
  }
  return out;
}

// CredentialEdit is the Credential card: the kind, what agents with no
// credential of their own do, the sent-as choice with its header or
// variable name, the identity provider and scopes of a sign-in, and the
// block of a server's own token. hidden names the fields of that block
// whose stored value the server answered masked, which read as empty.
export type CredentialEdit = TokenValues & {
  kind: string; agents: string; sent: string; headerName: string; envName: string; provider: string; scopes: string; hidden: string[];
};

// MASK is the value a route answers in place of one it keeps secret
// (internal/redact Mark).
const MASK = "[REDACTED]";

// defaultSent is the sent-as choice a credential starts on when its block
// says none: a bearer header on a remote or a REST API server, an
// environment variable otherwise.
export const defaultSent = (runtime: string) => (runtime === "remote" || runtime === "rest" ? "bearer" : "env");

// readCredential reads the Credential card's fields out of doc. A field of
// a server's own token whose stored value is the mask reads as empty and
// is named in hidden.
export function readCredential(doc: ManifestDoc): CredentialEdit {
  const cred = doc.straza?.credential;
  const inj = cred?.inject;
  const tok = cred?.serviceToken;
  const stored: Record<TokenKey, string> = {
    tokenUrl: tok?.tokenUrl || "", clientId: tok?.clientId || "", tokenScopes: (tok?.scopes || []).join(" "),
    keyId: tok?.keyId || "", issuer: tok?.issuer || "", subject: tok?.subject || "", audience: tok?.audience || "",
  };
  const hidden = (Object.keys(stored) as TokenKey[]).filter((k) => stored[k] === MASK);
  const shown = (k: TokenKey) => (hidden.includes(k) ? "" : stored[k]);
  return {
    kind: cred?.kind || "none",
    agents: cred?.agents || "own",
    sent: sentKey(inj) || defaultSent(doc.straza?.runtime?.kind || "remote"),
    headerName: inj?.as === "header" ? inj.name || "" : "",
    envName: inj?.as === "env" ? inj.name || "" : "",
    provider: cred?.oauth?.provider || "",
    scopes: (cred?.oauth?.scopes || []).join(" "),
    grant: tok?.grant || "secret",
    tokenUrl: shown("tokenUrl"),
    clientId: shown("clientId"),
    tokenScopes: shown("tokenScopes"),
    keyId: shown("keyId"),
    issuer: shown("issuer"),
    subject: shown("subject"),
    audience: shown("audience"),
    hidden,
  };
}

// TOKEN_MEMBERS are the members of a server's own token that this console
// knows, and memberOf the one a field writes.
const TOKEN_MEMBERS = new Set(["grant", "tokenUrl", "clientId", "scopes", "keyId", "issuer", "subject", "audience", "claims"]);
const memberOf = (key: TokenKey) => (key === "tokenScopes" ? "scopes" : key);

// editToken writes the fields of a server's own token into its stored
// block. Under the stored grant only a field that differs changes, so the
// claims, a subject the form does not show and a masked value stay as they
// are. Another grant writes its own fields and drops every other member the
// console knows, which strazad would refuse beside it. A member this
// console does not know stays for strazad to judge.
function editToken(stored: ServiceToken, was: CredentialEdit, c: CredentialEdit): ServiceToken {
  const fields = tokenFields(c.grant);
  if (c.grant === was.grant) {
    for (const key of fields) if (c[key] !== was[key]) putToken(stored, key, c[key]);
    return stored;
  }
  const kept = Object.fromEntries(fields.filter((key) => c[key] === was[key]).map(memberOf).filter((m) => stored[m] !== undefined).map((m) => [m, stored[m]]));
  const unknown = Object.fromEntries(Object.entries(stored).filter(([m]) => !TOKEN_MEMBERS.has(m)));
  return { ...tokenBlock(c), ...kept, ...unknown };
}

// editCredential writes the Credential card into a copy of doc. None
// drops the block. The same kind keeps its installed block and changes
// what differs. A new kind writes a fresh block in the wizard's shape. The
// sent-as choice "keep" leaves the installed inject exactly as written,
// and a sign-in always sends a bearer header. A server's own token writes
// its block and no inject (editToken).
export function editCredential(doc: ManifestDoc, c: CredentialEdit): ManifestDoc {
  const was = readCredential(doc);
  const out = clone(doc);
  const st = (out.straza = out.straza || {});
  if (c.kind === "none") {
    if (was.kind !== "none") delete st.credential;
    return out;
  }
  const keep = c.kind === was.kind && !!st.credential;
  const cred: Credential = keep && st.credential ? st.credential : { kind: c.kind };
  if (callerKind(c.kind) && (!keep || c.agents !== was.agents)) cred.agents = c.agents || "own";
  if (c.kind === "oauth" && (!keep || c.provider !== was.provider || c.scopes !== was.scopes)) {
    const scopes = scopeWords(c.scopes);
    cred.oauth = scopes.length ? { provider: c.provider, scopes } : { provider: c.provider };
  }
  if (c.kind === "service_token") {
    cred.serviceToken = keep && cred.serviceToken ? editToken(cred.serviceToken, was, c) : tokenBlock(c);
    st.credential = cred;
    return out;
  }
  const old = doc.straza?.credential?.inject;
  const untouched = keep && c.sent === was.sent && c.headerName === was.headerName && c.envName === was.envName;
  if (c.kind === "oauth") {
    if (!keep || !cred.inject) cred.inject = injectOf("bearer", "", "");
  } else if (c.sent === "keep") {
    if (old) cred.inject = clone(old);
  } else if (!untouched) {
    const next = injectOf(c.sent, c.headerName, c.envName);
    if (!(keep && old && sameInject(old, next))) cred.inject = next;
  }
  st.credential = cred;
  return out;
}

// Settings is the Settings card: the description, the tools exposed as
// all or the picked exact names plus the patterns kept as written, and the
// two limits as typed.
export type Settings = { desc: string; expose: "all" | "only"; picked: string[]; kept: string[]; rps: string; timeout: string };

const allTools = (list: string[] | undefined) => !list || list.length === 0 || list.includes("*");

// narrowed says whether a document's exposure lets through only some of
// the server's tools. strazad filters the tools of every runtime kind by
// it, a REST API server's included.
export const narrowed = (doc: ManifestDoc) => !allTools(doc.straza?.exposure?.tools);

const escaped = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

// coveredBy names the first exposure pattern that already admits a tool,
// or "" when none does. Straza reads an exposure entry the way the manager
// does: "*" stands for any run of characters and everything else is
// literal (internal/manager/manager.go matchGlob). The binding matcher in
// words.ts is a different grammar and does not answer this question.
export function coveredBy(patterns: string[], tool: string): string {
  return patterns.find((p) => p.includes("*") && new RegExp("^" + p.split("*").map(escaped).join(".*") + "$").test(tool)) || "";
}

// readSettings sorts the exposure list against the server's current tools:
// an exact current name is a pick, anything else but "*" is kept as
// written, since the checkboxes cannot show it.
export function readSettings(doc: ManifestDoc, tools: string[]): Settings {
  const list = doc.straza?.exposure?.tools || [];
  const exact = (t: string) => !t.includes("*") && tools.includes(t);
  const lim = doc.straza?.limits || {};
  return {
    desc: doc.metadata?.description || "",
    expose: allTools(list) ? "all" : "only",
    picked: allTools(list) ? [] : list.filter(exact),
    kept: list.filter((t) => t !== "*" && !exact(t)),
    rps: lim.rps ? String(lim.rps) : "",
    timeout: lim.timeoutSeconds ? String(lim.timeoutSeconds) : "",
  };
}

// editSettings writes the Settings card into a copy of doc. An exposure
// list that keeps the same entries keeps its installed order. An emptied
// limits block goes only when no cpu or mem is left in it.
export function editSettings(doc: ManifestDoc, s: Settings, tools: string[]): ManifestDoc {
  const was = readSettings(doc, tools);
  const out = clone(doc);
  if (s.desc !== was.desc) {
    const md = (out.metadata = out.metadata || {});
    if (s.desc.trim()) md.description = s.desc.trim(); else delete md.description;
  }
  const st = (out.straza = out.straza || {});
  const now = doc.straza?.exposure?.tools || [];
  if (s.expose === "all" && !allTools(now)) st.exposure = { ...(st.exposure || {}), tools: ["*"] };
  if (s.expose === "only") {
    const want = [...s.kept, ...s.picked];
    const next = [...now.filter((t) => want.includes(t)), ...want.filter((t) => !now.includes(t))];
    if (allTools(now) || !same([...next].sort(), [...now].sort())) st.exposure = { ...(st.exposure || {}), tools: next };
  }
  if (s.rps !== was.rps || s.timeout !== was.timeout) {
    const lim: Limits = { ...(st.limits || {}) };
    if (s.rps !== was.rps) {
      if (s.rps.trim()) lim.rps = Number(s.rps.trim()); else delete lim.rps;
    }
    if (s.timeout !== was.timeout) {
      if (s.timeout.trim()) lim.timeoutSeconds = Number(s.timeout.trim()); else delete lim.timeoutSeconds;
    }
    if (Object.keys(lim).length) st.limits = lim; else delete st.limits;
  }
  return out;
}

// editBaseUrl writes the base address of a REST API server's address sheet
// into a copy of doc, by path, and nothing else.
export function editBaseUrl(doc: ManifestDoc, url: string): ManifestDoc {
  const out = clone(doc);
  const rest = out.straza?.runtime?.rest;
  if (rest) rest.baseUrl = url.trim();
  return out;
}

// RestToolChange is one tool of a REST API server that a change adds,
// removes or changes: its request, and its name before and after, null for
// a tool that is not there.
type RestToolChange = { request: string; was: string | null; now: string | null };

// canon writes v as JSON with the members of every object in name order,
// so a tool written in another order is the same tool.
const canon = (v: unknown): string =>
  Array.isArray(v) ? "[" + v.map(canon).join(",") + "]"
    : v && typeof v === "object" ? "{" + Object.keys(v).sort().map((k) => JSON.stringify(k) + ":" + canon((v as Record<string, unknown>)[k])).join(",") + "}"
      : JSON.stringify(v);

// restToolChanges pairs the tools of a REST API server before and after a
// change: an after tool with a before tool of its request and its name,
// else with one of its request. A pair that differs is changed, an after
// tool with no pair added, and a before tool with no pair removed.
function restToolChanges(before: ManifestDoc, after: ManifestDoc): RestToolChange[] {
  const was = before.straza?.runtime?.rest?.tools || [];
  const now = after.straza?.runtime?.rest?.tools || [];
  const used = new Set<number>();
  const pair = now.map(() => -1);
  const match = (same: (b: RestToolDoc, t: RestToolDoc) => boolean) => now.forEach((t, i) => {
    if (pair[i] >= 0) return;
    const j = was.findIndex((b, k) => !used.has(k) && same(b, t));
    if (j >= 0) { pair[i] = j; used.add(j); }
  });
  match((b, t) => requestWords(b.request) === requestWords(t.request) && b.name === t.name);
  match((b, t) => requestWords(b.request) === requestWords(t.request));
  const out: RestToolChange[] = [];
  now.forEach((t, i) => {
    const b = pair[i] >= 0 ? was[pair[i]] : null;
    if (!b || canon(b) !== canon(t)) out.push({ request: requestWords(t.request), was: b ? b.name : null, now: t.name });
  });
  was.forEach((b, j) => { if (!used.has(j)) out.push({ request: requestWords(b.request), was: b.name, now: null }); });
  return out;
}

// restRemoves says whether a change removes a tool of a REST API server,
// and restNamesNew whether it adds one or renames one.
export const restRemoves = (before: ManifestDoc, after: ManifestDoc) => restToolChanges(before, after).some((c) => c.now === null);
export const restNamesNew = (before: ManifestDoc, after: ManifestDoc) => restToolChanges(before, after).some((c) => c.now !== null && c.now !== c.was);

// restNewOut says whether a change adds or renames a tool of a REST API
// server that the narrowed exposure of the document after it does not let
// through: no entry names it and no pattern admits it.
export function restNewOut(before: ManifestDoc, after: ManifestDoc): boolean {
  const list = after.straza?.exposure?.tools || [];
  if (!narrowed(after)) return false;
  return restToolChanges(before, after).some((c) => c.now !== null && c.now !== c.was && !list.includes(c.now) && !coveredBy(list, c.now));
}

type Headers = NonNullable<Runtime["rest"]>["headers"];

// headerWords names a REST API server's fixed headers in the document's
// order, or none, and never a value. was holds the headers before a
// change: a header of the same name that differs from its stored self
// reads its name and (changed), so the word cannot pass for a header.
function headerWords(now: Headers, was?: Headers): string {
  const list = now || [];
  if (list.length === 0) return NONE;
  return list.map((h) => {
    const old = was?.find((b) => b.name === h.name);
    return h.name + (old && canon(old) !== canon(h) ? " (changed)" : "");
  }).join(", ");
}

// ChangeRow is one line of "What changes": the field, its words now, its
// words after saving, and changed for a tool that keeps its name and
// changes otherwise, which the sheet marks beside the name.
export type ChangeRow = [field: string, now: string, after: string, changed?: true];

const envWords = (env: EnvPair[]) => env.map((e) => e.name + "=" + e.value).join(", ") || NONE;

// changeRows lists the fields that differ between the installed manifest
// and the edited one, in the order the cards draw them. Runtime fields
// show for the kind after saving, serverWide names the default timeout, and
// remoteRps the rate limit a remote server without its own gets. Each tool
// of a REST API server that a change adds, removes or changes is a row by
// its request, with its name now and after, or none, and a tool that keeps
// its name and changes otherwise is marked changed. Its fixed headers
// are one row of their names. A server's own token is a row per field.
// The pinned type and the tools whose marks moved close the list, so a
// draft that pins a type or changes a mark is not an empty change.
export function changeRows(before: ManifestDoc, after: ManifestDoc, serverWide: number | null = null, remoteRps: number | null = null): ChangeRow[] {
  const rows: ChangeRow[] = [];
  const add = (label: string, was: string, now: string) => { if (was !== now) rows.push([label, was, now]); };
  const ra = before.straza?.runtime || {};
  const rb = after.straza?.runtime || {};
  const kb = rb.kind || "remote";
  add("Transport", transportWords(ra.kind || "remote"), transportWords(kb));
  if (kb === "remote") add("Address", ra.remote?.url || NONE, rb.remote?.url || NONE);
  if (kb === "rest") {
    add("Base address", ra.rest?.baseUrl || NONE, rb.rest?.baseUrl || NONE);
    add("Fixed headers", headerWords(ra.rest?.headers), headerWords(rb.rest?.headers, ra.rest?.headers));
  }
  if (kb === "command") {
    add("Executable", ra.command?.exec || NONE, rb.command?.exec || NONE);
    add("Arguments", joinArgs(ra.command?.args || []) || NONE, joinArgs(rb.command?.args || []) || NONE);
    add("Working directory", ra.command?.workdir || "not set", rb.command?.workdir || "not set");
  }
  if (kb !== "remote") add("Environment", envWords(envPairs(ra.command?.env || ra.oci?.env)), envWords(envPairs(rb.command?.env || rb.oci?.env)));
  if (kb === "oci") add("Image", ra.oci?.image || NONE, rb.oci?.image || NONE);
  const ca = before.straza?.credential;
  const cb = after.straza?.credential;
  const ka = ca?.kind || "none";
  const kc = cb?.kind || "none";
  add("Type", KIND_NAME[ka] || ka, KIND_NAME[kc] || kc);
  if (kc !== "none") add("Sent as", sentWords(ca), sentWords(cb));
  if (callerKind(kc)) add("Agents with nothing of their own", agentsLine(ca) || "not asked", agentsLine(cb));
  if (kc === "oauth") {
    add("Provider", ca?.oauth?.provider || NONE, cb?.oauth?.provider || NONE);
    add("Scopes", (ca?.oauth?.scopes || []).join(" ") || NONE, (cb?.oauth?.scopes || []).join(" ") || NONE);
  }
  if (kc === "service_token") {
    const was = tokenFacts(ca?.serviceToken);
    const now = tokenFacts(cb?.serviceToken);
    const said = (facts: typeof was, label: string) => facts.find((f) => f.label === label)?.values.join(", ") || NONE;
    for (const label of TOKEN_LABELS) add(label, said(was, label), said(now, label));
  }
  add("Description", before.metadata?.description || NONE, after.metadata?.description || NONE);
  add("Tools exposed", exposeWords(before.straza?.exposure?.tools), exposeWords(after.straza?.exposure?.tools));
  if (kb === "rest") for (const c of restToolChanges(before, after)) rows.push(c.now !== null && c.now === c.was ? [c.request, c.was, c.now, true] : [c.request, c.was ?? NONE, c.now ?? NONE]);
  add("Rate limit", rpsWords(before.straza?.limits?.rps, ra.kind || "remote", remoteRps), rpsWords(after.straza?.limits?.rps, kb, remoteRps));
  add("Per-call timeout", timeoutWords(before.straza?.limits?.timeoutSeconds, serverWide), timeoutWords(after.straza?.limits?.timeoutSeconds, serverWide));
  add(PINNED_TYPE, pinnedWords(before.straza?.objects, NONE), pinnedWords(after.straza?.objects, NONE));
  const oa = before.straza?.objects;
  const ob = after.straza?.objects;
  if (oa?.type && ob?.type) add(TOOL_MARKS, ...marksMoved(oa, ob));
  return rows;
}
