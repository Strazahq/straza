// The sentences of the self-service page that are not the Approvals
// area's own: the shell, Home, Devices, the tour and the setup of this
// browser. The queue and the request dialog speak lib/approval-words.ts.
import { REFUSED_BY, bare } from "@/lib/say";
import type { SelfTab } from "./router";

// ---- the shell ----

// TAB_LABEL is a page's one name: in the menu, as its head and in the
// document title.
export const TAB_LABEL: Record<SelfTab, string> = { home: "Home", approvals: "Approvals", servers: "MCP servers", devices: "Devices" };
export const docTitle = (tab: SelfTab) => BRAND + " · " + TAB_LABEL[tab];
export const MENU = "Self-service";
export const DISMISS = "Dismiss";
export const BRAND = "Straza";
export const CONSOLE = "Console";
export const SIGN_IN = "Sign in";
export const SIGN_OUT = "Sign out";
export const OPENING = "Opening the page.";
export const TRY_AGAIN = "Try again";
export const CONTINUE = "Continue";

// The page-level notices.
export const REVOKED = "This browser was removed from your devices, so its key was deleted here. Set it up again to approve from it.";
export const STORAGE_BROKEN = (why: string) => "This browser's storage could not be opened (" + why + "). Close other Straza tabs, then reload.";
export const SIGNED_OUT = "Signed out.";
// CAME_BACK_SIGNED_OUT is a sign-in at an MCP server's provider whose answer
// found this tab signed out.
export const CAME_BACK_SIGNED_OUT = "The sign-in at the provider finished, but this tab is no longer signed in to Straza, so nothing was stored. Sign in here, then press the server's Sign in button again.";

// ---- Home and Approvals ----

export const NOTHING_TO_DO = "Nothing to do";
export const WAITING_HEAD = "Waiting";
export const DECIDED_HEAD = "Decided";
export const NOTHING_WAITS = "No approvals waiting";
// cannotCall says under a server's name who cannot call it: the person, one
// of their agents by its name, or a count of agents.
export function cannotCall(you: boolean, agents: string[]): string {
  const theirs = agents.length > 1 ? agents.length + " agents" : agents.join("");
  return (you ? (theirs ? "You and " + theirs : "You") : theirs) + " cannot call it.";
}
export const OPEN = "Open";
export const SERVERS_UNREAD = "Your MCP servers could not be read.";

// What a failed read says to a person.
export const NO_ANSWER = "Straza did not answer. Try again in a moment. If this keeps happening, tell your administrator.";
export const readProblem = (why: string) => "Your requests could not be read: " + why + ". Try again in a moment. If this keeps happening, tell your administrator.";
// readSaid is what a failed read says. A message of the server that is a
// whole sentence of its own, one that opens with a capital letter and ends
// in a full stop, is shown as it is. Any other message goes inside the
// page's own sentence, which wrap makes.
export const readSaid = (message: string, wrap: (why: string) => string) =>
  /^[A-Z][\s\S]*\.$/.test(message.trim()) ? message.trim() : wrap(bare(message));
// keyRejected is the remedy when the server no longer knows this browser's
// key, the state a restored backup or a reborn eval volume leaves behind.
// Nothing local is destroyed by that answer, so the remedy is the person's
// own.
export const keyRejected = (why: string) => "Straza no longer accepts this browser's key (" + why + "). Remove this browser under Devices, then set it up again.";
export const lastRead = (at: string) => "Last read at " + at + ".";

// failedWhy is the sentence of a write that failed, under a heading that
// says what did not happen. A write Straza did not answer reads as
// NO_ANSWER. A refusal gives Straza's reason, and a bare HTTP status,
// which carries none, says only that Straza refused it. The refusal to
// remove a phone is a sentence that Straza wrote for the person.
export function failedWhy(err: { message: string; unreachable?: boolean; body?: unknown }): string {
  if (err.unreachable) return NO_ANSWER;
  if ((err.body as { code?: string } | undefined)?.code === "remove_on_phone") return err.message;
  const why = /^HTTP \d+$/.test(err.message) ? "" : bare(err.message);
  return "Straza refused it" + (why ? ": " + why : "") + ". If this keeps happening, tell your administrator.";
}

// The refusals of a decision, each already a sentence.
export const REASON_TOO_LONG = "The reason is too long. Shorten it.";
export const SIGNATURE_REFUSED = "Straza did not accept this browser's signature, even on a second try. Reload the page and try again.";
export const CREDENTIAL_REFUSED = "Straza no longer accepts this browser's key, so nothing was decided. Remove this browser under Devices, then set it up again.";
export const NOT_ENROLLED_NOW = "This browser is no longer set up to approve, so nothing was sent.";
export const REQUEST_GONE = "This request is gone.";
// decideRefused opens with REFUSED_BY, which the block folds into its
// heading, so the block says refused once.
export const decideRefused = (why: string) => REFUSED_BY + why + ". Try again, and tell your administrator if it keeps happening.";
export const DECIDE_UNCONFIRMED = "Straza did not answer, so it is not known whether your answer landed. Look at the request again before you try once more.";

// alreadySettled ends the question when the record resolved before this
// decision landed. The lane answers the final state and no sentence, so the
// state is what the sentence has to work from.
const SETTLED_LINE: Record<string, string> = {
  approved: "This request was already approved.",
  denied: "This request was already denied.",
  expired: "This request expired before the decision landed.",
};
export const alreadySettled = (state: string) => SETTLED_LINE[state] || "This request was already decided.";

// ---- a person with nothing to approve with ----

export const NO_DEVICE = "No device to approve with";
export const NO_ROLE = "No role to approve";
export const NO_ROLE_HELP = "Ask your administrator for a role that lets you approve.";
export const SETUP_BROWSER = "Set up this browser";
export const NO_STORAGE = "This browser does not let the page keep a key, so it cannot be set up to approve. Use a normal window, or approve from the Straza approver app on your phone.";
export const ELIGIBILITY_UNREAD = "Straza did not say what your account may set up.";

// ---- Devices ----

export const THIS_BROWSER_NAME = "This browser";
export const THIS_BROWSER_BADGE = "this browser";
export const NOT_SET_UP = "Not set up";
export const seenLine = (ago: string) => (ago ? "seen " + ago : "not seen yet");
export const NOTIFICATIONS_ON = "Notifications on";
export const NOTIFICATIONS_OFF = "Notifications off";
// The browser of another person, whose record stands here until somebody
// removes it. SET_UP_FOR_OTHER is the server's own sentence, which stands
// where a request would offer the setup.
export const OTHER_USER = "Set up for another user";
export const SET_UP_FOR_OTHER = "This browser is set up for another user. Remove it under Devices, then set it up again.";
export const TURN_ON = "Turn on notifications";
export const TURN_OFF = "Turn off notifications";
export const REMOVE = "Remove";
export const removeName = (name: string) => "Remove " + name;
// REMOVE_ON_PHONE stands behind the help icon of a phone's row, where a
// browser's row has Remove. The page removes no phone, because an agent that
// holds the person's sign-in could then remove the phone that confirms new
// devices.
export const REMOVE_ON_PHONE = "Remove it in the Straza app on this phone. Lost it? Ask your admin.";
export const removeOtherBody = (name: string) => "You can no longer approve from " + name + ".";
export const removedOtherToast = (name: string) => "Removed. You can no longer approve from " + name + ".";
export const DEVICE_NOT_REMOVED = "Device not removed.";
export const DEVICES_UNREAD = "Your other devices could not be read.";

// The window of a request before this browser is set up, for a person with
// no device that could answer it. A line that names a phone has a twin
// without it for an account that may not add one.
export const ANSWER_NEEDS_DEVICE = "Set up this browser or add a phone under Devices to answer.";
export const ANSWER_NEEDS_BROWSER = "Set up this browser to answer.";
export const ANSWER_NEEDS_PHONE = "Add a phone under Devices to answer.";
export const ABOUT_NOTIFICATIONS = "About notifications in this browser";

// Removing this browser.
export const removeTitle = (name: string) => "Remove " + name + "?";
export const REMOVE_BODY = "You can no longer approve from this browser. Its key is deleted now and Straza forgets the device.";
export const REMOVE_DEVICE = "Remove device";
export const REMOVED_TOAST = "Removed. This browser no longer approves.";
export const REMOVE_UNCONFIRMED = "This browser's key is gone, but Straza did not confirm it forgot the device. If it is still listed under Devices, remove it there.";

// Notifications. Each reason they cannot be offered is a sentence behind
// the help icon beside the device's notifications.
export const PUSH_OFF_DEPLOYMENT = "Straza is not set up to send browser notifications.";
export const PUSH_OFF_PLATFORM = "This browser cannot receive notifications, so it shows a request only while this page is open.";
export const PUSH_OFF_PRIVATE = "Notifications are not offered in a private window.";
export const PUSH_OFF_BLOCKED = "Notifications are blocked for this site. Allow them in the browser's site settings first.";
export const CONSENT_TITLE = "Turn on notifications in this browser?";
export const CONSENT_BODY = "Your browser asks next, and only once. A no can be undone only in its site settings.";
export const CONSENT_HELP = "A notification only says that something waits.";
export const NOTIFY_ON_TOAST = "Notifications on.";
export const NOTIFY_OFF_TOAST = "Notifications off. This browser shows a request only while this page is open.";
export const NOTIFY_DECLINED = "You did not allow notifications, so none are sent to this browser.";
export const WORKER_SLOW = "this browser did not start the worker that receives notifications";
export const notifyFailed = (why: string) => "Notifications could not be turned on: " + why + ". Reload the page and try again.";
export const notifyRemovedLocally = (why: string) => "Notifications are off in this browser. Straza could not be told (" + why + ") and stops sending soon.";
export const pushLost = (why: string) => "Notifications stopped in this browser and could not be renewed (" + why + "). Turn them on again.";

// ---- the setup dialog ----

export const SETUP_SUB = "Straza makes a key that stays in this browser and cannot be copied out. Your approvals are signed with it.";
export const DEVICE_NAME_LABEL = "Name for this browser";
export const DEVICE_NAME_HINT = "Shown under Devices.";
export const DEVICE_NAME_REQUIRED = "Give this browser a name.";
export const NOTIFY_ME = "Notify me in this browser when a request waits";
export const NOTIFY_HINT = "Your browser asks for permission once.";
export const SET_UP = "Set up";
export const PRIVATE_WINDOW = "This looks like a private window. The key is lost when it closes.";
export const OUTLOOK_UNKNOWN = "This browser may clear the key without warning.";
export const SETTING_UP = "Setting up this browser.";
export const cooldownLine = (seconds: number) => "Too many tries in a row. Try again in " + seconds + " seconds.";
export const ELIGIBILITY_FAILED = "Straza did not say what your account may set up. Try again.";
export const KEY_FAILED = "This browser could not make the key. Use a normal window of a current browser.";
export const SETUP_FAILED = "Setup did not finish.";
// storeRefused is the one outcome that leaves a device at Straza which this
// browser cannot use, so it names the device to remove under Devices.
// after is when a browser that waits frees the person's one waiting place,
// which its removal does not free, and "" for one that was allowed at once.
export const storeRefused = (why: string, name: string, after: string) =>
  "This browser could not keep the key (" + why + "). Remove " + name + " under Devices, then set up again " + (after ? "after " + after : "in a normal window") + ".";
export const setUpToast = (user: string) => "Set up. This browser approves as " + user + ".";

// ---- this browser while it waits to be allowed on a phone ----

// allowHere names the phone that allows this browser, when it is the only
// one. ALLOW_HERE_ON stands above the names of several.
export const allowHere = (phones: string[]) => "Allow this browser in the Straza app on " + (phones.length === 1 ? phones[0] : "one of your phones") + ".";
export const ALLOW_HERE_ON = "Allow this browser in the Straza app on one of your phones:";
export const REMOVE_THIS_BROWSER = "Remove this browser";
export const NOT_ALLOWED_IN_TIME = "Nobody allowed this browser within 15 minutes, so Straza removed it. Set it up again to try once more.";
// deniedHere is what a browser says that stopped waiting before its time: it
// was denied on the phone, or removed on another page or by an admin, and it
// cannot tell which. Unless an admin removed it, it holds the person's one
// waiting place until the time after, and a setup before then is refused.
export const deniedHere = (after: string) =>
  "This browser was not allowed, so it cannot approve. If that was a mistake, set it up again" + (after && " after " + after) + ".";

// ---- Add a phone ----

export const ADD_PHONE = "Add a phone";
// PHONE_PASTE stands in for the QR code when the page is open on the phone
// itself.
export const PHONE_PASTE = "This page is open on a phone, so there is no code to scan. In the Straza approver app, choose Enter the code manually and paste this text.";

// ---- the tour ----

export const TOUR = "Tour";
export const TOUR_ASK = "Take a tour?";
export const tourSteps = (n: number) => n + " steps";
export const tourPlace = (at: number, of: number) => at + " of " + of;
export const SKIP = "Skip";
export const START = "Start";
export const BACK = "Back";
export const NEXT = "Next";
export const DONE = "Done";
// TOUR_SAYS is the one sentence of each step, under the name of the menu
// entry it points at.
export const TOUR_SAYS = {
  approvals: "Calls that wait for your yes or no.",
  servers: "The servers you and your agents call, and the account used there.",
  devices: "The browsers and phones you approve from.",
  console: "Users, roles, servers and policy.",
};
