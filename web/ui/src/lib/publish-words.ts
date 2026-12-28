// The words of the publish dialog: its title and pills, the rows of what a
// person confirms, the values it asks and the line at its foot. The words
// a draft's page shares with it live in drafts-words.ts.
import type { DraftKind } from "./api";
import { cap } from "./object-words";
import { list, plural } from "./policy-words";

// publishTitle names the server a draft is about, else the draft.
export const publishServer = (name: string) => "Publish " + name;
export const publishTitle = (id: string) => "Publish draft " + id;

const KIND_COUNTED: Record<DraftKind, [string, string]> = { App: ["MCP server", "MCP servers"], Role: ["role", "roles"], PolicySet: ["policy", "policies"] };
export const kindCount = (kind: DraftKind, n: number) => plural(n, ...KIND_COUNTED[kind]);

// haveRoles says how many hold the roles a draft touches.
export const haveRoles = (people: number, roles: number) =>
  (people === 0 ? "nobody has" : people === 1 ? "1 person has" : people.toLocaleString("en-US") + " people have") + (roles === 1 ? " the role" : " the roles") + (people === 0 ? " yet" : "");

// The sections of the dialog.
export const newAddresses = (n: number) => (n === 1 ? "New address" : "New addresses");
export const FILES = "Files it may send";
export const GOES_TO = "Goes to";
export const SIGN_IN = "Sign-in";
export const OK = "OK";

// CALLS says what goes to a server's address with each call, and GETS_TOKEN
// how the server's token is asked at its token address, by the grant.
export const CALLS = {
  token: "Calls, with the server's token",
  signed: "Calls, with a token Straza signs",
  secret: "Calls, with the shared secret",
  signIn: "Calls, with each person's sign-in",
  person: "Calls, with each person's token",
  none: "Calls, no sign-in",
};
export const GETS_TOKEN: Record<string, string> = { assertion: "Gets the token, signed with the key", secret: "Gets the token, with the client secret" };

// The field of an address. Its accessible name says which address.
export const TYPE_ADDRESS = "Type the address";
export const typeAddress = (host: string) => TYPE_ADDRESS + " " + host;

const SHORT_TYPE: Record<string, string> = { "image/png": "PNG", "image/jpeg": "JPEG", "application/pdf": "PDF", "application/zip": "ZIP" };
// shortType is a file type as a pill says it, and as the document writes it
// where it has no short word.
export const shortType = (type: string) => (Object.hasOwn(SHORT_TYPE, type) ? SHORT_TYPE[type] : type);
export const more = (n: number) => "+" + n;

// The values of a server's own token.
export const FILL_IN = "Fill this in";
export const SAVE = "Save";
export const ASKED_LATER = "asked when you publish";
export const LISTING = "Listing credential";
export const ofServer = (label: string, server: string) => label + " of " + server;
// The examples in the empty fields.
export const GOOGLE_ACCOUNT = "name@project.iam.gserviceaccount.com";
export const TEN_CHARACTERS = "10 characters, beside the key in App Store Connect";
export const PASTE_FILE = "Paste the key file";
export const PASTE_P8 = "Paste the .p8 file";

// The block of a key that belongs to another account.
export const FOREIGN_KEY = "The key is for another account";
export const KEY = "Key";
export const USE_ACCOUNT = "Use the account of the key";
export const noMatch = (label: string) => "The key and the " + label + " do not match";

// The foot of the dialog: what is still open, in one line.
export const addressCount = (n: number) => plural(n, "address", "addresses");
export const FILES_OPEN = "files";
export function openLine(parts: string[]): string {
  if (!parts.length) return "";
  const several = parts.length > 1 || parts[0] === FILES_OPEN || /^(?!1 )[\d,]+ /.test(parts[0]);
  return cap(list(parts)) + (several ? " are open" : " is open");
}

// What a publish says when the draft moved on or waits for another person.
export const DRAFT_CHANGED = "The draft changed. Check it again.";
export const ANOTHER_ADMIN = "You filled in a value, so another admin has to publish this draft.";

// NOT_CHECKED is the row of a check that did not run, because the server
// refused the secret.
export const NOT_CHECKED = "Not checked";
