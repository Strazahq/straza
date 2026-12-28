// The values of a server's own token that a draft may leave open: the client
// id of a token got at a token address, and the key id, the issuer and the
// subject of a token Straza signs. The draft page and the publish dialog
// read here which of them are open, what a person's text writes into the
// draft's documents, and whose key a pasted key file is. A secret is only
// compared here and never written anywhere. No React here, and no sentence.
import type { Draft, DraftItem, ManifestDoc } from "./api";
import { type SaveItem, itemsOf } from "./draft-save";
import { manifestOf } from "./drafts-model";
import { docText, openDoc } from "./policy-model";
import { GOOGLE_ACCOUNT, PASTE_FILE, PASTE_P8, TEN_CHARACTERS } from "./publish-words";
import { holdsMask } from "./rest-model";
import { CLIENT_ID, ISSUER, KEY_ID, SUBJECT, type TokenValues, signsItself, tokenFields, tokenProblem } from "./rest-wizard-words";

export type ValueKey = "clientId" | "keyId" | "issuer" | "subject";
export const VALUE_LABEL: Record<ValueKey, string> = { clientId: CLIENT_ID.label, keyId: KEY_ID.label, issuer: ISSUER.label, subject: SUBJECT.label };

// Filled is what a person typed over the values of one server.
export type Filled = Partial<Record<ValueKey, string>>;

// SignIn is a server's own token as its document writes it: the grant, each
// value, and the values to show, which are the ones the document sets and
// the ones that are open.
export type SignIn = { server: string; grant: string; tokenUrl: string; audience: string; written: Record<ValueKey, string>; keys: ValueKey[] };

const isPlaceholder = (text: string) => /^\s*replace-with/i.test(text);

// signInFrom reads the token of a server's manifest, null for a server with
// another credential and for a grant this console does not know.
export function signInFrom(server: string, m: ManifestDoc | null | undefined): SignIn | null {
  const cred = m?.straza?.credential;
  const t = cred?.kind === "service_token" ? cred.serviceToken : undefined;
  const all = tokenFields(t?.grant).filter((k): k is ValueKey => Object.hasOwn(VALUE_LABEL, k));
  if (!t || !all.length) return null;
  const s: SignIn = {
    server, grant: t.grant || "", tokenUrl: t.tokenUrl || "", audience: t.audience || "",
    written: { clientId: t.clientId || "", keyId: t.keyId || "", issuer: t.issuer || "", subject: t.subject || "" }, keys: [],
  };
  // Either of an issuer and a subject answers for both, so the two show
  // together while neither is there.
  const neither = !s.written.issuer && !s.written.subject;
  s.keys = all.filter((k) => s.written[k] !== "" || isOpen(s, {}, k) || (k === "subject" && neither));
  return s;
}

// signInOf reads the token of a server a draft puts.
export const signInOf = (it: DraftItem): SignIn | null => (it.kind === "App" && it.op === "put" ? signInFrom(it.name, manifestOf(it.doc)) : null);

// textOf is the text of a value's field: what the person typed, else what
// the document holds, where a placeholder reads as empty.
export const textOf = (s: SignIn, typed: Filled, key: ValueKey): string => typed[key] ?? (isPlaceholder(s.written[key]) ? "" : s.written[key]);

// problemOf is what the form's own rule says of a value, "" for nothing.
export function problemOf(s: SignIn, typed: Filled, key: ValueKey): string {
  const v: TokenValues = { grant: s.grant, tokenUrl: s.tokenUrl, tokenScopes: "", audience: s.audience, clientId: "", keyId: "", issuer: "", subject: "" };
  for (const k of Object.keys(VALUE_LABEL) as ValueKey[]) v[k] = textOf(s, typed, k);
  return tokenProblem(key, v);
}

// isOpen says a value still has to be filled in: the form's rule refuses
// it, it is a placeholder, or the document holds a placeholder and nothing
// was typed in its place, which the rule of a key id alone would take.
export function isOpen(s: SignIn, typed: Filled, key: ValueKey): boolean {
  const text = textOf(s, typed, key);
  return isPlaceholder(text) || (text.trim() === "" && isPlaceholder(s.written[key])) || problemOf(s, typed, key) !== "";
}
export const openKeys = (s: SignIn, typed: Filled) => s.keys.filter((k) => isOpen(s, typed, k));

// changesOf are the typed values that differ from the document's.
export function changesOf(s: SignIn, typed: Filled): Filled {
  const out: Filled = {};
  for (const key of s.keys) {
    const text = textOf(s, typed, key).trim();
    if (typed[key] !== undefined && text !== s.written[key] && !(text === "" && isPlaceholder(s.written[key]))) out[key] = text;
  }
  return out;
}

// revisable says a revision of the draft can be written here: every
// document must be in hand as the draft holds it, because a revision sends
// them all. A withheld one is missing, and a mask sent back would drop the
// value it stands for.
export const revisable = (d: Pick<Draft, "state" | "items">) =>
  d.state === "open" && d.items.every((it) => !it.withheld && (it.op !== "put" || !!it.doc) && !holdsMask(it.doc || ""));

const writeValues = (text: string, filled: Filled): string => {
  const doc = openDoc(text);
  for (const [key, raw] of Object.entries(filled)) {
    const path = ["straza", "credential", "serviceToken", key];
    const value = (raw || "").trim();
    if (!value && key !== "clientId") {
      doc.deleteIn(path);
      continue;
    }
    // Quoted, so that a value of digits stays a text.
    const node = doc.createNode(value);
    node.type = "QUOTE_DOUBLE";
    doc.setIn(path, node);
  }
  return docText(doc);
};

// itemsWith is the draft's whole item list with the filled values of each
// server written into its document.
export const itemsWith = (d: Pick<Draft, "items">, filled: Record<string, Filled>): SaveItem[] =>
  itemsOf(d.items.map(({ kind, name, op, doc }) => ({ kind, name, op, doc: kind === "App" && filled[name] && doc ? writeValues(doc, filled[name]) : doc })));

// keyAccount is the account a pasted key file names, "" for a key in
// another form and for text that is no key.
export function keyAccount(value: string): string {
  try {
    const file = JSON.parse(value) as { client_email?: unknown } | null;
    return file && typeof file.client_email === "string" ? file.client_email : "";
  } catch {
    return "";
  }
}

// ForeignKey is a key of another account: the value the account belongs in,
// the key's account, and the one the server names.
export type ForeignKey = { key: ValueKey; account: string; named: string };

// foreignKey compares a pasted key file with the account the server names,
// the way strazad does before it stores the key: the client id, or the
// issuer of a token Straza signs, where a document that names only a subject
// takes any key. A masked value says nothing to compare with.
export function foreignKey(s: SignIn, typed: Filled, value: string): ForeignKey | null {
  const key: ValueKey | null = signsItself(s.grant) ? "issuer" : s.grant === "assertion" ? "clientId" : null;
  const account = key ? keyAccount(value) : "";
  if (!key || !account) return null;
  const text = textOf(s, typed, key).trim();
  if (account === text || holdsMask(text) || (key === "issuer" && !text && !isOpen(s, typed, key))) return null;
  return { key, account, named: text || s.written[key] };
}

const APPLE_AUDIENCE = "appstoreconnect-v1";
const byGoogle = (s: SignIn) => /^https:\/\/([a-z0-9-]+\.)*googleapis\.com(\/|$)/i.test(s.tokenUrl);

// exampleOf is the example in a value's empty field, where the document says
// whose value it is, and keyExample the one in the field of the key.
export function exampleOf(s: SignIn, key: ValueKey): string {
  if (key === "clientId" && s.grant === "assertion" && byGoogle(s)) return GOOGLE_ACCOUNT;
  return key === "keyId" && s.audience === APPLE_AUDIENCE ? TEN_CHARACTERS : "";
}
export function keyExample(s: SignIn): string {
  if (signsItself(s.grant) && s.audience === APPLE_AUDIENCE) return PASTE_P8;
  return s.grant === "secret" ? "" : PASTE_FILE;
}
