// Every sentence of the MCP servers page. The page speaks from the person's
// side: who calls each server, the account used there, what is missing, and
// what one press does. The sentence under an error's heading comes from
// words.ts, so nothing here repeats it.

// ---- the page itself ----

// readProblem words a failed read for a person: why, and what to do next.
export const readProblem = (why: string) => "Your MCP servers could not be read: " + why + ". Try again in a moment. If this keeps happening, tell your administrator.";
export const lastRead = (at: string) => "Last read at " + at + ".";
export const READING = "Reading your MCP servers.";
export const NO_SERVER = "No MCP server yet";

// ---- the columns ----

export const COL_SERVER = "MCP server";
export const COL_CALLER = "Called by";
export const COL_ACCOUNT = "Account";
export const COL_ACTIONS = "Actions";
export const YOU = "you";

// ---- the account a server is called with ----

export const YOUR_TOKEN = "Your token";
export const YOUR_SIGN_IN = "Your sign-in";
export const ITS_TOKEN = "Its own token";
export const ITS_SIGN_IN = "Its own sign-in";
export const ITS_ACCOUNT = "Its own account";
export const NO_TOKEN = "No token";
export const NOT_SIGNED_IN = "Not signed in";
export const EXPIRED = "Expired";
export const CANNOT_SIGN_IN = "Cannot sign in";
export const SHARED_ACCOUNT = "Shared account";
export const NO_ACCOUNT = "No account needed";
export const OUT_OF_REACH = "Out of reach";

// ---- the sentence behind a row's help icon ----

export const whyName = (row: string) => "About " + row;
export const ownNotSet = (app: string) => "Your agents call " + app + " as you once you paste a token you created at " + app + ".";
export const ownNotSignedIn = (app: string, provider: string) => "Your agents call " + app + " as you once you sign in at " + provider + ". Straza keeps the sign-in and renews it.";
export const expiredSentence = (app: string, day: string, who: string) =>
  "The token stopped working on " + day + ". " + (who ? who + "'s" : "Your agents'") + " calls to " + app + " are refused until you paste a new one.";
export const signInExpired = (day: string) => "The sign-in stopped working on " + day + ". Calls are refused. Sign in again to fix this.";
// setSentence says who set a token, since when it stands and until when it
// works, the last two where Straza knows them.
export const setSentence = (who: string, day: string, setter: string, until = "") =>
  (who ? who + " calls the server as itself with this token." : "Your agents call the server as you with this token.") + " Set by " + setter + (day ? " on " + day : "") + (until ? ", until " + until : "") + ".";
export const lentSentence = (who: string, app: string) => who + " has nothing of its own for " + app + " and calls it as you while the switch on your own row is on. Every such call is recorded as yours, made by the agent.";
export const sharedAccountSentence = (who: string, app: string) => who + " has nothing of its own for " + app + " and calls it on the shared account of " + app + ".";
export const agentNotSet = (who: string, app: string, sponsor: boolean) =>
  who + " has no token of its own, so its calls to " + app + " are refused. Paste one for it here" + (sponsor ? ", or turn on the switch on your own row." : ".");
export const cannotSignIn = (who: string, app: string, sponsor: boolean) =>
  who + " cannot sign in at a provider by itself, so its calls to " + app + " are refused." + (sponsor ? " Sign in on your own row and turn on the switch there, and it calls " + app + " as you." : "");
export const ownAccountSentence = (who: string, app: string) => who + " calls " + app + " with an account of its own, which Straza signs in for it.";
// noReach opens what is said of a row out of its owner's reach. on is the
// agents that still call the server on it, and unused is the end of the
// sentence when there is none.
const noReach = (app: string, who: string, thing: string, on: string[], unused: string) =>
  (who ? who + "'s roles" : "Your roles") + " no longer reach " + app +
  (on.length ? ". " + (on.length > 1 ? on.length + " of your agents still call " : on[0] + " still calls ") + app + " as you with this " + thing : ", so nothing uses " + unused) + ".";
export const leftover = (app: string, who: string, thing: string, on: string[] = []) => noReach(app, who, thing, on, "this " + thing);

// ---- the switch on the person's own row ----

export const SWITCH_LABEL = "My agents may use it";
const names = (xs: string[]) => (xs.length <= 1 ? xs.join("") : xs.slice(0, -1).join(", ") + " and " + xs[xs.length - 1]);
export const switchOn = (agents: string[], app: string, thing: string) =>
  (agents.length ? names(agents) : "An agent you sponsor") + (agents.length > 1 ? " call " : " calls ") + app + " as you when " + (agents.length > 1 ? "they have" : "it has") +
  " no " + thing + " of " + (agents.length > 1 ? "their" : "its") + " own. Every such call is recorded as yours, made by the agent.";
export const switchOff = (agents: string[], app: string, thing: string) =>
  (agents.length ? names(agents) : "An agent you sponsor") + (agents.length > 1 ? " need" : " needs") + " a " + thing + " of " + (agents.length > 1 ? "their" : "its") + " own to call " + app + ".";

// ---- the row actions ----

export const PASTE = "Paste a token";
export const REPLACE = "Replace";
export const REMOVE = "Remove";
export const DISCONNECT = "Disconnect";
export const CANCEL = "Cancel";
export const SIGN_IN = "Sign in";
export const SIGN_IN_AGAIN = "Sign in again";

// actionName is a row action's accessible name. The button says the verb
// alone, because the row it sits in already says which server and whose it
// is; a screen reader has no row in view, so the name carries both.
export const actionName = (label: string, row: string) => label + ", " + row;

// ---- the paste sheet ----

export const pasteTitle = (app: string, set: boolean, who: string) =>
  (set ? "Replace the token from " : "Paste a token from ") + app + (who ? " for " + who : "");
// sealedLine is the line under the paste sheet's title. A REST API server
// takes the token without a test.
export const sealedLine = (app: string, runtime: string) =>
  runtime === "rest"
    ? "Not tested, because a test request could change data at " + app + ". Kept encrypted, never shown again."
    : "Straza tests it against " + app + " once, then keeps only an encrypted copy. Nothing shows it again.";
export const TOKEN_LABEL = "Token";
export const tokenHint = (app: string) => "The one " + app + " gave you.";
export const EXPIRY_LABEL = "Stops working on, optional";
export const expiryHint = (app: string) => "As " + app + " shows it.";
export const SAVE_TOKEN = "Save token";
export const tokenRequired = (app: string) => "A token is required. Paste the one " + app + " gave you.";

// ---- the confirm dialogs ----

export const REMOVE_TOKEN = "Remove token";
export const REMOVE_SIGN_IN = "Remove sign-in";
export const removeTokenTitle = (app: string, who: string) =>
  who ? "Remove " + who + "'s " + app + " token?" : "Remove your " + app + " token?";
// removeTokenBody says what removing a token does. An agent whose token goes
// falls back to the shared account or to the person's own credential where
// the server allows that, and is refused otherwise.
export function removeTokenBody(app: string, who: string, agents?: string): string {
  if (!who) return "Your agents' calls to " + app + " are refused until you paste another.";
  if (agents === "shared") return who + " then calls " + app + " on the shared account.";
  if (agents === "sponsor") return who + " then calls " + app + " as you while the switch on your own row is on. With the switch off its calls are refused.";
  return who + "'s calls to " + app + " are refused until you paste another.";
}
export const leftoverTitle = (app: string, thing: string) => "Remove the " + app + " " + thing + "?";
export const leftoverBody = (app: string, who: string, thing: string, on: string[] = []) =>
  noReach(app, who, thing, on, "it") + (on.length ? " Those calls are refused after this." : "");
export const disconnectTitle = (app: string) => "Disconnect from " + app + "?";
export const disconnectBody = (app: string) =>
  "Your agents' calls to " + app + " are refused until you sign in again. The switch for your agents goes off with it.";

// ---- what a press answers ----

// tokenSaved is the toast of a stored token. tested is false when strazad
// stored it without a test.
export const tokenSaved = (app: string, who: string, tested: boolean) =>
  (tested ? "Token saved. " : "Token saved, not tested. ") + (who ? who + " calls " + app + " as itself." : "Your agents call " + app + " as you.");
export const TOKEN_REMOVED = "Token removed.";
export const LEFTOVER_GONE = "Removed.";
export const DISCONNECTED = "Disconnected.";
export const switchedOn = (app: string) => "Switched on. Your agents call " + app + " as you when they have nothing of their own.";
export const switchedOff = (app: string, thing: string) => "Switched off. Your agents need a " + thing + " of their own for " + app + ".";
export const signedInToast = (app: string) => "Signed in. Your agents call " + app + " as you.";

// ---- a sign-in that came back from the provider ----

export const FINISHING = "Finishing the sign-in.";
export const providerSaidNo = (word: string) =>
  "The provider answered " + word + ". Press the server's Sign in button to try again.";

// ---- the headings of an error block, each what did not happen ----

export const NOT_SAVED = "Token not saved.";
export const TOKEN_NOT_REMOVED = "Token not removed.";
export const SIGN_IN_NOT_REMOVED = "Sign-in not removed.";
export const NOT_DISCONNECTED = "Not disconnected.";
export const SWITCH_NOT_CHANGED = "Switch not changed.";
export const SIGN_IN_NOT_STARTED = "Sign-in did not start.";
export const SIGN_IN_NOT_FINISHED = "Sign-in did not finish.";
