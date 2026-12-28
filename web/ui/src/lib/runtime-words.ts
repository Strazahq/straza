// The words of a server's runtime kind that only the lazy screens say: the
// short pill of each kind in the servers list, and what a REST API server
// does where the other kinds start, stop or reach a process. The long
// words stay in server-words, which every reader of a kind shares.
import type { AppRow } from "./api";
import { transportWords } from "./server-words";
import { CREDENTIAL_MORE } from "./words";

const SHORT: Record<string, string> = { remote: "HTTP", command: "stdio", oci: "container", rest: "REST API" };

// runtimeShort is a runtime kind as the servers list's pill says it. A kind
// this console does not know keeps its long words.
export const runtimeShort = (kind: string) => SHORT[kind] || transportWords(kind);

// runtimeOf reads a server's runtime kind from its stored manifest, else
// from its row.
export const runtimeOf = (app: AppRow) => app.manifest?.straza?.runtime?.kind || app.runtime;

// addressAndToolsHeld says the Change address and Change tools doors of a
// REST API server stay off for a person who is not a global admin:
// strazad refuses such a person a change under straza.runtime.rest, because
// the credential goes to that address and every tool is a request made
// with it. ONLY_GLOBAL_REST stands in their place.
export const addressAndToolsHeld = (kind: string, globalAdmin: boolean) => kind === "rest" && !globalAdmin;
export const ONLY_GLOBAL_REST = "Only a global admin changes the address, the fixed headers or the tools of a REST API server.";

// CHANGE_ADDRESS opens the sheet of a REST API server's base address from
// its Connection card.
export const CHANGE_ADDRESS = "Change address and headers";

// CHANGE_PATH_REST is the Manifest tab's way to change a REST API server's
// stored document.
export const CHANGE_PATH_REST = "To change the tools, open the Tools tab. To change the address, the fixed headers or the credential, use the Change buttons on Overview.";

// What Pause and Enable do to a REST API server, which has no process.
export const PAUSE_REST = "Its tools leave every session's list and new calls are denied until you enable it. Straza sends no new request to the API while it is paused.";
export const ENABLE_REST = "Straza loads its tools now and sends no request to the API.";

// The log of a REST API server holds Straza's own lines about its state.
export const LOG_HELP_REST = "A REST API server has no process. This log holds each change of its state, such as a fault in its document, and each failure to get or sign its token. Calls and refusals are in Audit.";
export const LOG_EMPTY_REST = "Nothing yet. A REST API server writes here when its state changes or its token cannot be fetched or signed.";

// NO_TOOLS_REST is the Tools tab's empty line of a REST API server, whose
// tools come from its document.
export const NO_TOOLS_REST = "No tools are loaded. The state on Overview says why.";

// A server's own admin sees the server's own token off in the Change
// credential sheet of a REST API server, because strazad refuses them a
// change of credential.kind to or from service_token and of anything under
// credential.serviceToken: Straza sends the server's secret to the token
// address or signs tokens with it. ONLY_GLOBAL_SETS_TOKEN stands beside the
// row when another kind is stored, ONLY_GLOBAL_CHANGES_TOKEN beside every
// other row when the server's own token is.
export const ONLY_GLOBAL_SETS_TOKEN = "Only a global admin sets a server's own token.";
export const ONLY_GLOBAL_CHANGES_TOKEN = "Only a global admin changes a server's own token.";

// TOKEN_DESC_REST is the long form of a person's own token on a REST API
// server, which Straza stores without a test.
const TOKEN_DESC_REST = "Each person pastes a token the API issued to them, once, under MCP servers on their self-service page. Straza encrypts it and adds it to that person's calls, so two people are two identities at the API. Straza does not test it.";

// SERVICE_TOKEN_MORE is the long form of a server's own token, as
// internal/manager gets it: HTTP Basic with the client id and the stored
// secret or an RS256 assertion signed with the stored key at a token
// address, or a token signed with the stored key, renewed before it
// expires and sent as Authorization: Bearer.
const SERVICE_TOKEN_MORE = "Straza gets a short-lived token at the token address, with the client id and the stored client secret or with a request signed by the stored private key. Or it signs the token itself with the stored private key, for an API without a token address. It adds the token to every call as Authorization: Bearer and renews it before it ends. The API sees one identity. Straza's audit keeps the person or agent.";

// credentialMore is the long form of a credential kind on a runtime: on a
// REST API server one shared secret goes with every call only, since Straza
// sends the API no health check, and a person's token is not tested.
export function credentialMore(kind: string, runtime: string): string {
  if (kind === "static" && runtime === "rest") return CREDENTIAL_MORE.static.replace(" and to its own health checks", "");
  if (kind === "token" && runtime === "rest") return TOKEN_DESC_REST;
  if (kind === "service_token") return SERVICE_TOKEN_MORE;
  return CREDENTIAL_MORE[kind] || "";
}
