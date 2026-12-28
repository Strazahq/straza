// What a person confirms when a draft is published, for the draft page and
// the publish dialog, which count the same acts. Every line of one server
// about one host is one row and one act, the files a server may send are
// another, and every other line keeps the act confirmBlocks gives it. A
// line about a host is found by its typed text or, for the few codes that
// name a host only in their sentence, by the address in the server's
// document. No React here, and no sentence but the words of a row.
import type { Draft, DraftDetail, DraftFileRow, DraftFinding, DraftItem, DraftVerdict, ManifestDoc } from "./api";
import { objectsMove, roleHolders } from "./drafts-access";
import { type Acks, type ConfirmBlock, acknowledged, confirmBlocks, gainMark, gainsHidden, manifestOf, objectOf, roleOf } from "./drafts-model";
import { setReading } from "./drafts-rules";
import { doesOf } from "./drafts-words";
import type { FileLimit } from "./file-words";
import { plural } from "./policy-words";
import { CALLS, FILES_OPEN, GETS_TOKEN, addressCount } from "./publish-words";
import { signsItself } from "./rest-wizard-words";

// Act is one thing a person confirms. host is the host its lines are about,
// and files marks the files a server may send.
export type Act = ConfirmBlock & { host: string; files: boolean };

// SIGNED and IDENTITY are the lines whose words after spell the values of
// a token Straza signs, which a person may type in the dialog itself.
const SIGNED = "server.token-signed";
const IDENTITY = "server.token-identity";
const NEW_HOST = "server.new-host";
const TOKEN_NEW_HOST = "server.token-new-host";
const SENDS_FILES = "server.sends-files";
const CREDENTIAL_HOST = "server.credential-host";
const TOKEN_CREDENTIAL_HOST = "server.token-credential-host";
// TYPED_HOST are the lines whose typed text is always a host.
const TYPED_HOST = new Set([CREDENTIAL_HOST, "server.unusual-host", "server.plain-http", TOKEN_CREDENTIAL_HOST, "server.token-unusual-host", "server.token-plain-http"]);

// hostIn is the host of an address the way strazad writes one: in lower
// case, in its ASCII form, with no port, brackets or trailing dot.
function hostIn(url: string | undefined): string {
  try {
    return new URL(url || "").hostname.replace(/^\[|\]$/g, "").replace(/\.$/, "");
  } catch {
    return "";
  }
}

const itemOf = (d: Pick<Draft, "items">, object?: string) => d.items.find((it) => objectOf(it) === object);
const docOf = (d: Pick<Draft, "items">, object?: string): ManifestDoc | null => (object?.startsWith("App/") ? manifestOf(itemOf(d, object)?.doc) : null);
const baseHost = (m: ManifestDoc | null) => hostIn(m?.straza?.runtime?.remote?.url || m?.straza?.runtime?.rest?.baseUrl);
const tokenHost = (m: ManifestDoc | null) => (m?.straza?.credential?.kind === "service_token" ? hostIn(m.straza.credential.serviceToken?.tokenUrl) : "");

// lineHost is the host a line is about, "" for a line about none. A line
// that names its host only in words must name the one of the document, so
// a line this code reads wrong stays a row of its own.
function lineHost(f: DraftFinding, m: ManifestDoc | null): string {
  if (!f.object?.startsWith("App/")) return "";
  if (f.ack === "typed") {
    const text = (f.typed || "").trim().toLowerCase();
    return text && (TYPED_HOST.has(f.code) || text === baseHost(m) || text === tokenHost(m)) ? text : "";
  }
  const host = f.code === NEW_HOST || f.code === SIGNED ? baseHost(m) : f.code === TOKEN_NEW_HOST ? tokenHost(m) : "";
  const named = !!host && (f.sentence.includes(host) || (f.after || "").split(/[/:]/)[0] === host);
  return named ? host : "";
}

const RANK = { name: 0, count: 1, tick: 2 };

// actsOf are the acts of a publish: what is typed first, then what is
// ticked, each in the order of its first line.
export function actsOf(d: Pick<Draft, "items">, risks: DraftFinding[] | null | undefined): Act[] {
  const hosts = new Map<string, Act>();
  const rest: DraftFinding[] = [];
  const out: Act[] = [];
  for (const f of risks || []) {
    const host = lineHost(f, docOf(d, f.object));
    if (host) {
      const id = "host:" + f.object + "\n" + host;
      let a = hosts.get(id);
      if (!a) {
        a = { id, kind: "tick", group: "", lines: [], expect: "", blocked: false, host, files: false };
        hosts.set(id, a);
        out.push(a);
      }
      a.lines.push(f);
      if (f.ack === "typed") Object.assign(a, { kind: "name", expect: host });
    } else if (f.code === SENDS_FILES && f.files?.length && f.ack !== "typed") {
      out.push({ id: "files:" + f.object, kind: "tick", group: "", lines: [f], expect: "", blocked: false, host: "", files: true });
    } else rest.push(f);
  }
  out.push(...confirmBlocks(rest).map((b) => ({ ...b, host: "", files: false })));
  return out.map((a, i) => ({ a, i })).sort((x, y) => RANK[x.a.kind] - RANK[y.a.kind] || x.i - y.i).map((x) => x.a);
}

// callsWords says what a server's calls carry, by the credential of its
// document, and "" for a credential this console does not know.
function callsWords(m: ManifestDoc): string {
  const cred = m.straza?.credential;
  if (m.straza?.runtime?.remote?.auth === "passthrough") return CALLS.signIn;
  switch (cred?.kind || "none") {
    case "service_token": return signsItself(cred?.serviceToken?.grant) ? CALLS.signed : CALLS.token;
    case "static": return CALLS.secret;
    case "oauth": return CALLS.signIn;
    case "token": return CALLS.person;
    case "none": return CALLS.none;
  }
  return "";
}

const onHost = (words: string | undefined, host: string) => !!words && words.split(/[/:]/)[0] === host;

// plain says the words of a row say all that a line does. A fixed header or
// parameter sent there, an address that only moves on its host, and every
// code not named here say more, so their sentence stays in view.
function plain(f: DraftFinding, host: string): boolean {
  if (f.code === CREDENTIAL_HOST) return !/(^|; )(headers|parameters) /.test(f.after || "");
  if (f.code === NEW_HOST || f.code === TOKEN_NEW_HOST) return !onHost(f.before, host);
  return f.code === TOKEN_CREDENTIAL_HOST || f.code === SIGNED;
}

// hostUses says what goes to the host of an act in a few words, one for its
// use as the server's address and one for its use as the token address, and
// answers the lines whose sentence stays beside them.
export function hostUses(d: Pick<Draft, "items">, a: Act): { words: string[]; said: DraftFinding[] } {
  const m = docOf(d, a.lines[0].object);
  const words: string[] = [];
  if (m && a.host === baseHost(m)) words.push(callsWords(m));
  if (m && a.host === tokenHost(m)) words.push(GETS_TOKEN[m.straza?.credential?.serviceToken?.grant || ""] || "");
  const known = words.length > 0 && words.every(Boolean);
  return { words: words.filter(Boolean), said: a.lines.filter((f) => !known || !plain(f, a.host)) };
}

// FileUse is one tool that may send files, with each of its limits.
export type FileUse = { tool: string; limits: FileLimit[] };
export function filesOf(a: Act): FileUse[] {
  const out: FileUse[] = [];
  const add = (r: DraftFileRow) => {
    let u = out.find((x) => x.tool === r.tool);
    if (!u) out.push((u = { tool: r.tool, limits: [] }));
    u.limits.push({ types: r.types, maxBytes: r.max_bytes });
  };
  a.lines.forEach((f) => (f.files || []).forEach(add));
  return out;
}

// uploadHosts are the hosts the files of an act go to besides the server's
// own, as the document of each tool names them, sorted.
export function uploadHosts(d: Pick<Draft, "items">, a: Act): string[] {
  const m = docOf(d, a.lines[0].object);
  const tools = new Set(filesOf(a).map((u) => u.tool));
  const hosts = (m?.straza?.runtime?.rest?.tools || []).filter((t) => tools.has(t.name)).flatMap((t) => t.request?.address?.hosts || []);
  return [...new Set(hosts)].filter((h) => h !== baseHost(m)).sort();
}

// openActs names what is still to confirm: the addresses, the files, and
// the objects of every other act, by the noun of each, once each.
export function openActs(acts: Act[], acks: Acks): string[] {
  const open = acts.filter((a) => !acknowledged(a, acks));
  const hosts = open.filter((a) => a.host).length;
  const nouns = new Map<string, { many: string; objects: Set<string> }>();
  for (const f of open.filter((a) => !a.host && !a.files).flatMap((a) => a.lines)) {
    const [, one, many] = doesOf(f.code, f.object);
    const n = nouns.get(one) || { many, objects: new Set<string>() };
    n.objects.add(f.object || f.key);
    nouns.set(one, n);
  }
  return [
    ...(hosts ? [addressCount(hosts)] : []),
    ...(open.some((a) => a.files) ? [FILES_OPEN] : []),
    ...[...nouns].map(([one, n]) => plural(n.objects.size, one, n.many)),
  ];
}

// asksNothingNew says a verdict asks nothing but what the person confirmed
// in the acts of the verdict before it. A line is the same by its key. A
// key id, an issuer or a subject the person typed in the dialog stands in
// the words after of the line about the token Straza signs and so changes
// that line's key. That line is the same when all it says is.
export function asksNothingNew(now: DraftVerdict, acts: Act[], acks: Acks): boolean {
  const done = acts.filter((a) => acknowledged(a, acks)).flatMap((a) => a.lines);
  return (now.risks || []).every((f) =>
    done.some((g) => g.key === f.key || ((f.code === SIGNED || f.code === IDENTITY) && g.code === f.code && g.object === f.object && g.sentence === f.sentence && (g.before || "") === (f.before || ""))));
}

// oneServer is the server a draft is about: the one it adds or changes,
// when every other object belongs to it, else null. A role belongs to the
// server that owns it, and a policy that names that server alone or that
// matches its roles in the draft alone.
export function oneServer(d: DraftDetail): string | null {
  const apps = d.draft.items.filter((it) => it.kind === "App");
  if (apps.length !== 1 || apps[0].op !== "put") return null;
  const name = apps[0].name;
  const owner = (it: DraftItem) => roleOf(it.doc || d.live[objectOf(it)]?.doc)?.server;
  const owned = d.draft.items.filter((it) => it.kind === "Role" && !it.withheld && owner(it) === name).map((it) => it.name);
  const belongs = (it: DraftItem) => {
    if (it.kind === "App") return true;
    if (it.kind === "Role") return owned.includes(it.name);
    const set = setReading(d, it)?.set;
    if (!set) return false;
    return (set.rules.length > 0 && set.rules.every((r) => r.app === name)) || (set.roles.length > 0 && !set.matchOther && set.roles.every((r) => owned.includes(r)));
  };
  return d.draft.items.every(belongs) ? name : null;
}

// Affected is who holds the roles a draft touches: how many people, null
// where one person may hold several of them and the names are not sent,
// with each held role's count for that case.
export type Affected = { people: number | null; roles: number; each: { role: string; n: number }[] };

// affectedOf counts them over the roles of the draft and the ones it
// changes something for, or answers null where it touches no role, where
// the verdict does not say who holds one, and where rows are hidden from
// this reader.
export function affectedOf(d: DraftDetail): Affected | null {
  const v = d.verdict;
  const roles = [...new Set([
    ...d.draft.items.filter((it) => it.kind === "Role").map((it) => it.name),
    ...(v.gains || []).filter((g) => gainMark(g) !== "same").map((g) => g.role),
    ...(v.objects || []).filter((c) => objectsMove(c).changed).map((c) => c.role),
  ])];
  const counts = roles.map((role) => ({ role, n: roleHolders(v, role) }));
  if (!roles.length || gainsHidden(v) || counts.some((c) => c.n === null)) return null;
  const held = counts.filter((c): c is { role: string; n: number } => !!c.n);
  if (held.length < 2) return { people: held.length ? held[0].n : 0, roles: roles.length, each: [] };
  const names = held.map((c) => [...(v.gains || []), ...(v.objects || [])].find((x) => x.role === c.role && x.holders?.length === c.n)?.holders);
  if (names.every((n) => !!n)) return { people: new Set(names.flat()).size, roles: roles.length, each: [] };
  return { people: null, roles: roles.length, each: held };
}
