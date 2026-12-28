// The words of the Add MCP server wizard's REST API way: the way's row,
// the base address, the credential row of a server's own token and its
// fields, and what Review and Check say of a REST API server. Only the
// wizard and the credential rows it shares with the server page import
// this file, so it stays out of the console's entry chunk.
import type { Credential, ServiceToken } from "./api";
import { baseProblem } from "./rest-model";
import { BASE_EMPTY, BASE_HTTPS } from "./rest-words";
import { NONE, SECRET_HINT } from "./words";

// REST_WAY is the fourth way of the Server step, after the three of
// RUNTIMES.
export const REST_WAY = {
  key: "rest",
  name: "A REST API Straza calls, from its OpenAPI file",
  line: "Straza makes the HTTPS requests itself. You tick the operations that become tools and review each one.",
};

// The base address field. FROM_FILE marks an address the OpenAPI file gave,
// and the credential choice it led to.
export const BASE_LABEL = "Base address";
export const BASE_HINT = "An https address. Every tool's path is added to it.";
export const BASE_PLACEHOLDER = "https://";
export const FROM_FILE = "from the file";

// SERVICE_TOKEN is the credential row of a server's own token, which only
// a REST API server offers.
export const SERVICE_TOKEN = { kind: "service_token", label: "Server's own token", fact: "one identity" };

// The fields of a server's own token, each with its hint, the pill beside
// its label where it has one, and the sentences of strazad's checks
// (internal/manager validateServiceToken) that the console says before
// strazad is asked.
export const TOKEN_URL = {
  label: "Token address",
  placeholder: "https://",
  hint: "The https address that issues the token.",
  empty: "Type the token address, starting with https://.",
  https: "A token address is an https address.",
  parts: "A token address is https, a host and a path. Leave out the user, the query and the fragment.",
};
// Grant is one way a server's own token is got: the option of the picker,
// its hint, the pill a fact says, whether Straza asks a token address for
// the token, and the secret it takes, as the label, the hint and the
// sentence of the field that asks for it.
export type Grant = { option: string; hint: string; pill: string; tokenAddress?: boolean; takes: { label: string; hint: string; empty: string } };
// GRANTS are the ways, keyed by the grant the document writes. Every
// reader of a grant asks this table through proofOf, so no reader takes a
// grant for another one.
export const GRANT_LABEL = "Proves itself with";
export const GRANTS: Record<string, Grant> = {
  secret: {
    option: "A client secret", hint: "Sent to the token address with the client id.", pill: "a client secret", tokenAddress: true,
    takes: { label: "Client secret", hint: SECRET_HINT, empty: "Type the client secret the token address expects." },
  },
  assertion: {
    option: "A private key", hint: "Signs each token request. The key is never sent. Google service accounts work this way.", pill: "a private key", tokenAddress: true,
    takes: { label: "Private key", hint: "An RSA private key in PEM form or Google's key file as downloaded.", empty: "Paste the private key this server signs its token request with." },
  },
  self_signed: {
    option: "A token Straza signs", pill: "a token Straza signs", tokenAddress: false,
    hint: "Straza signs a short-lived token with the private key and sends it with every call. There is no token address. App Store Connect works this way.",
    takes: { label: "Private key", hint: "An RSA private key of 2048 bits or more, or a P-256 key such as Apple's .p8 file.", empty: "Paste the private key this server signs its tokens with." },
  },
};
// ONE_SECRET is the field of a secret that no grant names: one shared
// secret, and the secret of a grant this console does not know.
export const ONE_SECRET = { label: "Secret", hint: SECRET_HINT, empty: "Type the secret the server expects." };

// proofOf answers the row of a grant. A grant this console does not know
// reads as written, and no grant as none.
export const proofOf = (grant: string | undefined): Grant =>
  grant && Object.hasOwn(GRANTS, grant) ? GRANTS[grant] : { option: grant || "", hint: "", pill: grant || NONE, takes: ONE_SECRET };

// secretWords are the words of the stored secret a credential reads: the
// secret its grant takes for a server's own token, else one shared secret.
export const secretWords = (cred: Credential | null | undefined) => (cred?.kind === "service_token" ? proofOf(cred.serviceToken?.grant).takes : ONE_SECRET);

// signsItself says whether Straza signs the token itself. Such a document
// names one key, so the server takes one key and none for a role.
export const signsItself = (grant: string | undefined) => proofOf(grant).tokenAddress === false;

export const CLIENT_ID = { label: "Client id", hint: "The id the provider issued for this server.", empty: "Type the client id.", long: "A client id is at most 256 characters." };
export const TOKEN_SCOPES = {
  label: "Scopes",
  pill: "optional",
  hint: "Separated by spaces. Leave empty when the provider needs none.",
  many: "At most 32 scopes fit.",
  bad: "A scope is 1 to 256 printable characters without a space, \" or \\.",
};
export const scopeTwice = (scope: string) => scope + " is listed twice. Keep one.";
export const KEY_ID = { label: "Key id", pill: "optional", hint: "The id the API shows beside the key. App Store Connect needs it." };
export const ISSUER = {
  label: "Issuer",
  pill: "this or a subject",
  hint: "Who signs. App Store Connect: the issuer id for a team key, and empty for an individual key.",
  empty: "Type an issuer, a subject or both.",
};
export const SUBJECT = { label: "Subject", pill: "this or an issuer", hint: "Whom the token acts for. App Store Connect: user for an individual key, and empty for a team key." };
export const AUDIENCE = { label: "Audience", pill: "optional", hint: "Which API the token is for. App Store Connect: appstoreconnect-v1." };
const OVER_256 = "At most 256 characters.";
// FIXED_CLAIMS is the fact of the claims a document adds to the token,
// which no field of the form asks for.
export const FIXED_CLAIMS = "Fixed claims";
// HIDDEN marks a field whose stored value the server answered masked.
export const HIDDEN = "hidden";

// tokenUrlProblem checks a token address as baseProblem checks a base
// address, which strazad reads by the same rule, in the token address's
// words.
export function tokenUrlProblem(raw: string): string {
  const p = baseProblem(raw.trim());
  return p === BASE_EMPTY ? TOKEN_URL.empty : p === BASE_HTTPS ? TOKEN_URL.https : p ? TOKEN_URL.parts : "";
}

// clientIdProblem counts characters, as strazad does, not UTF-16 units.
export function clientIdProblem(raw: string): string {
  const n = [...raw.trim()].length;
  return n === 0 ? CLIENT_ID.empty : n > 256 ? CLIENT_ID.long : "";
}

// scopeList reads the scopes of a server's own token, split on spaces
// only, because a comma may stand inside a scope.
export const scopeList = (s: string) => s.split(/\s+/).filter(Boolean);

// SCOPE_RE is strazad's scopeRe: printable ASCII without the space, the
// double quote and the backslash.
const SCOPE_RE = /^[\x21\x23-\x5B\x5D-\x7E]{1,256}$/;

// scopesProblem says the first thing strazad would refuse in the scopes,
// in the order it checks them: the count, then each scope in turn.
export function scopesProblem(raw: string): string {
  const list = scopeList(raw);
  if (list.length > 32) return TOKEN_SCOPES.many;
  const seen = new Set<string>();
  for (const s of list) {
    if (!SCOPE_RE.test(s)) return TOKEN_SCOPES.bad;
    if (seen.has(s)) return scopeTwice(s);
    seen.add(s);
  }
  return "";
}

// TokenKey names a text field of a server's own token, as the wizard's
// form and the sheet's edit model both call it, and TokenValues are the
// picked grant with what each field holds.
export type TokenKey = "tokenUrl" | "clientId" | "tokenScopes" | "keyId" | "issuer" | "subject" | "audience";
export type TokenValues = Record<TokenKey, string> & { grant: string };

// tokenFields lists the fields a grant takes, in the order the form draws
// them. A grant this console does not know has none.
export function tokenFields(grant: string | undefined): TokenKey[] {
  const { tokenAddress } = proofOf(grant);
  if (tokenAddress === undefined) return [];
  return tokenAddress ? ["tokenUrl", "clientId", "tokenScopes"] : ["keyId", "issuer", "subject", "audience"];
}

// tokenProblem says what is wrong with one field, or "". hidden names the
// fields whose stored value the server answered masked, and one that is
// still empty keeps that value. That neither an issuer nor a subject is
// given is said at the issuer.
export function tokenProblem(key: TokenKey, v: TokenValues, hidden: string[] = []): string {
  const kept = (k: TokenKey) => v[k] === "" && hidden.includes(k);
  if (kept(key)) return "";
  if (key === "tokenUrl") return tokenUrlProblem(v.tokenUrl);
  if (key === "clientId") return clientIdProblem(v.clientId);
  if (key === "tokenScopes") return scopesProblem(v.tokenScopes);
  if (key === "issuer" && !v.issuer.trim() && !v.subject.trim() && !kept("subject")) return ISSUER.empty;
  return [...v[key].trim()].length > 256 ? OVER_256 : "";
}

// putToken writes one field as typed into the document's block. A token
// address and a client id always stand there, and a field that may be
// empty stands there only when it is not.
export function putToken(block: ServiceToken, key: TokenKey, typed: string) {
  const text = typed.trim();
  if (key === "tokenScopes") {
    const scopes = scopeList(typed);
    if (scopes.length) block.scopes = scopes; else delete block.scopes;
  } else if (text || key === "tokenUrl" || key === "clientId") block[key] = text;
  else delete block[key];
}

// tokenBlock is the block a document writes for the picked grant: its own
// fields and no other, whatever was typed under another grant.
export function tokenBlock(v: TokenValues): ServiceToken {
  const block: ServiceToken = { grant: v.grant };
  for (const key of tokenFields(v.grant)) putToken(block, key, v[key]);
  return block;
}

// TokenFact is one fact of a server's own token: its label and its values,
// drawn in mono, or as a pill for a word of the console's own.
export type TokenFact = { label: string; values: string[]; pill?: true };

// tokenFacts are the facts of a server's own token as the document writes
// them, the members no form shows included. A token address, a client id
// and scopes always show under a grant that asks an address, and every
// other member shows when it is set. The claims stand in the order of
// their names, as strazad keeps them.
export function tokenFacts(t: ServiceToken | undefined): TokenFact[] {
  const proof = proofOf(t?.grant);
  const scopes = (t?.scopes || []).join(" ");
  const fact = (label: string, value: string | undefined, always?: boolean): TokenFact[] => (value || always ? [{ label, values: [value || ""] }] : []);
  const claims = Object.entries(t?.claims || {}).sort(([a], [b]) => (a < b ? -1 : 1)).map(([name, value]) => name + "=" + value);
  return [
    { label: GRANT_LABEL, values: [proof.pill], pill: true },
    ...fact(TOKEN_URL.label, t?.tokenUrl, proof.tokenAddress),
    ...fact(CLIENT_ID.label, t?.clientId, proof.tokenAddress),
    ...(!scopes && proof.tokenAddress ? [{ label: TOKEN_SCOPES.label, values: [NONE], pill: true as const }] : fact(TOKEN_SCOPES.label, scopes)),
    ...fact(KEY_ID.label, t?.keyId),
    ...fact(ISSUER.label, t?.issuer),
    ...fact(SUBJECT.label, t?.subject),
    ...fact(AUDIENCE.label, t?.audience),
    ...(claims.length ? [{ label: FIXED_CLAIMS, values: claims }] : []),
  ];
}
// TOKEN_LABELS are the labels tokenFacts can answer, in its order.
export const TOKEN_LABELS = [GRANT_LABEL, TOKEN_URL.label, CLIENT_ID.label, TOKEN_SCOPES.label, KEY_ID.label, ISSUER.label, SUBJECT.label, AUDIENCE.label, FIXED_CLAIMS];

// RUNS_REST leads the Runs fact of Review. The base address follows in mono.
export const RUNS_REST = "Straza calls the REST API at";

// The pills of the Tools fact of Review: the count of ticked tools, then
// the count of each access.
export const toolCount = (n: number) => n + (n === 1 ? " tool" : " tools");
export const accessCount = (n: number, access: string) => n + " " + access;

// The Check step of a REST API server.
export const restLive = (name: string, tools: number) =>
  name + " is live with " + toolCount(tools) + ". Straza sent no test request, because a request to an API could change data.";
export const firstCall = (tool: string) => "Call a tool that only reads first, such as " + tool + ".";
export const restNotLoaded = (name: string) => "Straza could not load " + name + ". Its state says why. Change the server, then Recheck.";
