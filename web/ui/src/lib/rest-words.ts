// The words of a REST API server's parts: the drop zone of its OpenAPI
// file, its Tools step and the checks of rest-model. Only those parts
// import this file, so it stays out of the console's entry chunk.

// The drop zone of the OpenAPI file, and FILE_HINT the help beside its
// label. CHOOSE_ONE is the part of DROP_SAY that opens the file chooser.
export const FILE_LABEL = "OpenAPI file";
export const DROP_SAY = "Drop the API's OpenAPI file here, or choose one.";
export const CHOOSE_ONE = "choose one";
export const FILE_HINT = "JSON or YAML, OpenAPI 3 or Swagger 2, at most 1 MiB. Straza keeps nothing of it.";
export const FILE_MISSING = "Add the API's OpenAPI file. The tools come from it.";
export const unreadFile = (name: string) => "The browser could not read " + name + ". Choose it again.";

// What the file holds, as pills after a read.
export const operationsWords = (n: number) => n + (n === 1 ? " operation" : " operations");
export const canBeTools = (n: number) => (n === 1 ? "1 can be a tool" : n + " can be tools");
export const leftOutWords = (n: number) => n + " left out";

// strazad's own 413 sentence for an OpenAPI file over 1 MiB,
// openapiTooLargeMsg in internal/server/api_apps_openapi.go, which the
// console says before it sends such a file.
export const OPENAPI_TOO_LARGE =
  "this route reads an OpenAPI file of at most 1 MiB, and this one is larger. Pick the part you need on your machine: strazactl apps import --openapi FILE --tag TAG -o server.yaml writes the server with only those tools. Then hand it in with strazactl drafts create -f server.yaml";

// The Tools step.
export const TOOLS_LINE = "A tool you do not tick does not exist in Straza.";
export const tickedWords = (ticked: number, total: number) => ticked + " of " + total + " ticked";
export const AT_MOST = "at most 200";
export const FILTER_PH = "Filter by name or path";
export const ACCESS_GROUP = "access";
export const ACCESS_FILTER = { all: "All", read: "Read", write: "Write", destructive: "Destructive" };
export const TAG_ANY = "Tag";
export const HEAD = { access: "Access", request: "Request" };
export const NAME_INPUT = "tool name";
export const DESC_INPUT = "what it does";
export const accessOf = (tool: string) => "access of " + tool;
export const leftOutFold = (n: number) => n + (n === 1 ? " operation left out" : " operations left out");
// noteWord is a note code of the import answer as the table shows it, such
// as name-shortened as "name shortened". The notes on files have words of
// their own, and noteHelp is the help beside them, the sentences of
// internal/openapi/schema.go, "" for a note that needs none. Two notes name
// what they are about, and their help says what a person can do in the
// console.
const FILE_NOTES: Record<string, [string, string]> = {
  "file-size-set": ["100 MB limit set", "The OpenAPI file gives no size limit, so Straza set 100 MB."],
  "file-size-from-text": ["limit from the text", "The size limit was read from a description."],
  "file-guessed": ["file guessed", ""],
  "file-unsure": ["may take a file", "A field may take a file, but this tool sends it as text."],
  "file-left-out": ["file left out", "The API also takes a file with this call, but this tool sends none."],
  "form-simplified": ["form simplified", "A list or an object of the form became one value."],
};
export const noteWord = (code: string) => FILE_NOTES[code]?.[0] ?? code.replaceAll("-", " ");
// NoteAbout is what a note's help needs to know: the arguments or headers
// the note is about, how the tool's body is sent, and whether the server
// exists already, whose fixed headers stand on a card. A body that is one
// file or holds one beside an object is no body without its mark, so its
// help names no way to remove it.
export type NoteAbout = { names?: string[]; encoding?: string; exists?: boolean };
export function noteHelp(code: string, { names = [], encoding, exists }: NoteAbout = {}): string {
  const list = names.join(" and "), one = names.length < 2;
  if (code === "file-guessed" && names.length) {
    const said = "The API file does not say that " + list + (one ? " takes" : " take") + " a file. Straza guessed it, so the agent gives the path of a file there, and Straza sends its content.";
    return encoding === "raw" || encoding === "related" ? said : said + " If your agents write this text themselves, save the text of View as YAML as app.yaml, remove x-straza-file there, and hand it in with strazactl drafts create -f app.yaml.";
  }
  if (code === "header-not-sent" && names.length) {
    return "The description names the " + (one ? "header " : "headers ") + list + ", and the API file does not list " + (one ? "it. If the API needs it, add it" : "them. If the API needs them, add them") +
      " under Fixed headers " + (exists ? "on the Connection card." : "in the Server step.");
  }
  return FILE_NOTES[code]?.[1] ?? "";
}
// The parameters of a tool, under its row: where each travels, and the
// input of its description.
export const PARAMS_BUTTON = "parameters";
export const PARAM_DESC_INPUT = "parameter description";
export const REQUIRED = "required";
export const IN_BODY = "body";
// The argument address of a tool that sends a file to an address, as the
// first of its parameters: its name, what Straza does with it, and the
// labels of the hosts it may be at and of the tools whose answers it may
// come from. fromNotTicked stands in the tool's row when one of those is
// not ticked.
export const ADDRESS = { name: "address", says: "Straza sends the file there without the server's credential.", at: "Only at", from: "Only from" };
export const fromNotTicked = (name: string) => "Takes its address from " + name + ", which is not ticked.";
// INCOMPLETE says the import route stopped before the end of the file.
// INCOMPLETE_COMMAND is its end, drawn as code.
export const INCOMPLETE_COMMAND = "strazactl apps import --openapi FILE --tag TAG -o server.yaml";
export const INCOMPLETE = "Straza stopped reading before the end of this file. Later operations are not listed. Pick the part you need on your machine: " + INCOMPLETE_COMMAND;

// The checks of the Tools step.
export const PICK_ONE = "Tick at least one tool.";
export const OVER_LIMIT = "At most 200 tools fit in one server. Untick some, or split the API into two servers.";
export const NAME_RULE = "A tool name is 1 to 61 letters, digits or the characters _ . -";
export const servedTooLong = (served: string) => served + " is longer than 64 characters with the server's name in front. Shorten the tool name.";
export const twinNamed = (name: string) => "Another ticked tool is also named " + name + ". Give one of them another name.";
export const DESCRIBE = "Say in one sentence what the tool does. An agent reads it to choose the tool.";
export const READ_OFF = "A PATCH, PUT or DELETE changes data, so the tool is write or destructive.";

// The Change tools sheet of a published server: the link that shows the
// drop zone of a newer file, and the chip of a stored tool the file does
// not hold.
export const NEWER_FILE = "Read a newer OpenAPI file";
export const NOT_IN_FILE = "not in this file";
// A stored tool whose operation a newer file holds otherwise: its chip
// while the stored request is in use and once the request is taken from the
// file, and in the row under it the switch between the two and the table of
// the keys the file adds and removes. A removed key's fixed value is
// dropped with the file's request and kept with the stored one, and NO_FIXED
// stands in the column for a key without one.
export const CHANGED_IN_FILE = "changed in the file";
export const UPDATED = "updated";
export const USE = "Use";
export const USE_WORDS = { stored: "Stored", file: "From the file" };
export const KEY_HEAD = { key: "Parameter", where: "Travels in", file: "In the file", fixed: "Fixed value" };
export const KEY_CHANGE = { added: "added", removed: "removed" };
export const FIXED_DROPPED = "dropped";
export const FIXED_KEPT = "kept";
export const NO_FIXED = "–";
// NO_ANSWER is the server page's sentence for a call Straza did not
// answer, said under the drop zone when the read of a newer file got none.
export const NO_ANSWER = "Straza did not answer. Check the connection, then try again.";

// The base address field of the sheet that changes it.
export const BASE_LABEL = "Base address";
export const BASE_HINT = "An https address. Every tool's path is added to it.";

// The checks of the base address.
export const BASE_EMPTY = "Type the API's base address, starting with https://.";
export const BASE_HTTPS = "A REST API needs an https address.";
export const BASE_PARTS = "A base address is https, a host and a path. Leave out the user, the query and the fragment.";

// The checks of the header the credential travels in. The last two carry
// the name as typed. headerMissing is the sentence for an empty name, on
// every HTTP server: a person's token travels in it on a token server, the
// shared secret otherwise.
export const headerMissing = (cred: string) => "Name the header the " + (cred === "token" ? "token" : "secret") + " travels in.";
export const HEADER_BAD = "A header name holds letters, digits and the characters !#$%&'*+-.^_`|~, at most 64.";
export const HEADER_HOST = "Straza sets Host itself on every request. Name another header.";
export const headerFrames = (name: string) => "The secret cannot travel in " + name + ". That header shapes the request itself. Name another, such as Authorization.";
export const headerOverrides = (name: string) => name + " can change what a request does. Name another header.";

// The fixed headers of a REST API server, in the wizard's Server step and
// in the sheet that changes its base address. HIDDEN marks a stored value
// that Straza answered masked.
export const HEADERS_LABEL = "Fixed headers";
export const HEADERS_HINT = "Sent with every request, in the open. A secret belongs in the credential.";
export const ADD_HEADER = "Add a header";
export const REMOVE_HEADER = "Remove";
export const HEADER_NAME_PH = "Notion-Version";
export const HEADER_VALUE_PH = "2022-06-28";
// The names of a row's two fields, with the row counted from 1.
export const headerNameLabel = (n: number) => "header " + n + " name";
export const headerValueLabel = (n: number) => "header " + n + " value";
export const HIDDEN = "hidden";
export const HEADERS_LIMIT = "At most 16 fixed headers fit in one server.";

// The checks of one fixed header. HEADER_BAD and HEADER_HOST above say a
// name that is no header name and Host.
export const NAME_THE_HEADER = "Name the header.";
export const onlyStraza = (name: string) => "Only Straza sets " + name + ". Remove it.";
export const otherMethod = (name: string) => name + " makes an API run the request under another method. Remove it.";
export const credentialTravels = (name: string) => "The credential already travels in " + name + ". Name another header.";
export const listedTwice = (name: string) => name + " is listed twice. Keep one.";
export const VALUE_MISSING = "Type the header's value.";
export const VALUE_BAD = "A header value is 1 to 1,024 characters of plain ASCII.";
export const TYPE_AGAIN = "Type the value again. Straza hides the stored one and cannot move it to another name.";
