// The words of the Add MCP server wizard's REST API way: the way's row,
// the base address, the credential row of a server's own token and its
// fields, and what Review and Check say of a REST API server. Only the
// wizard and the credential rows it shares with the server page import
// this file, so it stays out of the console's entry chunk.
import { scopeList } from "./manifest";
import { baseProblem } from "./rest-model";
import { BASE_EMPTY, BASE_HTTPS } from "./rest-words";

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
// GRANTS are the two proofs, keyed by the grant the document writes: the
// option of the picker, its hint, and the pill a fact says.
export const GRANT_LABEL = "Proves itself with";
export const GRANTS: Record<string, { option: string; hint: string; pill: string }> = {
  secret: { option: "A client secret", hint: "Sent to the token address with the client id.", pill: "a client secret" },
  assertion: { option: "A private key", hint: "Signs each token request. The key is never sent. Google service accounts work this way.", pill: "a private key" },
};
export const CLIENT_ID = { label: "Client id", hint: "The id the provider issued for this server.", empty: "Type the client id.", long: "A client id is at most 256 characters." };
export const TOKEN_SCOPES = {
  label: "Scopes",
  pill: "optional",
  hint: "Separated by spaces. Leave empty when the provider needs none.",
  many: "At most 32 scopes fit.",
  bad: "A scope is 1 to 256 printable characters without a space, \" or \\.",
};
export const scopeTwice = (scope: string) => scope + " is listed twice. Keep one.";
// PROOF_SECRET is the wizard's secret field of each proof. A client secret
// keeps the hint of one shared secret's field.
export const PROOF_SECRET = {
  secret: { label: "Client secret", empty: "Type the client secret the token address expects." },
  assertion: { label: "Private key", hint: "An RSA private key in PEM form or Google's key file as downloaded.", empty: "Paste the private key this server signs its token request with." },
};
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
