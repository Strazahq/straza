// The sentences of the Approvals area: the queue, the request sheet, the
// decide dialog, the approver devices, the enroll sheet and the channels.
// Every surface sentence is short; the sentence that explains a thing
// sits behind its help icon.
import type { ApprovalRow, ApproverDeviceRow, ChannelRow } from "./api";
import { type Deciders, type DeviceFilter, type Kind, type Phase, type Seat, STALE_DAYS, callOf, closedEarly, decidersOf, kindOf, shortID, visible, windowWords, withinWords } from "./approval-model";
import { absTime, clockOf, relTimeText } from "./words";

// ---- the page ----

export type ApprovalsTab = "requests" | "devices" | "channels";
export const TABS: { key: ApprovalsTab; label: string }[] = [
  { key: "requests", label: "Requests" },
  { key: "devices", label: "Approver devices" },
  { key: "channels", label: "Channels" },
];
export const ADD_PHONE = "Add a phone";

// ---- the queue ----

export const SUBJECT_REQUESTS = "The request list";
export const SUBJECT_REQUEST = "The request";
export const READING_REQUESTS = "Reading the requests.";
export type Filter = "waiting" | "decided" | "all";
export const FILTERS: { key: Filter; label: string }[] = [
  { key: "waiting", label: "Waiting" },
  { key: "decided", label: "Decided" },
  { key: "all", label: "All" },
];
export const SEARCH_REQUESTS = "Search who asked, calls, policy rules";
export const REQUEST_COLUMN = { asked: "Asked", who: "Who asked", call: "Call", decides: "Who decides", state: "State" };

// outcomeOf is a decided request's outcome in the four outcome words.
export const outcomeOf = (p: Phase): "allowed" | "denied" => (p === "denied" || p === "expired" ? "denied" : "allowed");

// endedWords says why a request ended with no decision, in lower case.
const endedWords = (r: ApprovalRow) => (closedEarly(r) ? "the rule or its deciders changed before anybody decided" : "nobody decided within " + windowWords(r));

export const DECIDES_HELP = "The policy rule names who decides: the agent's sponsor, an approver role, or the requester. With nobody named, the sponsor decides. People without one decide themselves.";
export const YOURS = "yours";
// The seat's own request on a lane that carries no device signature: the
// row says so and links the page that signs, the dialog adds where to go.
export const OWN_REQUEST = "This is your own request.";
export const OWN_REQUEST_WHERE = "Confirm it on your phone, or on the self-service page in a browser you set up.";
export const OPEN_SELF_SERVICE = "Open the self-service page";
export const SELF_SERVICE_PAGE = "/self-service/approvals";
export const NOBODY_HOLDS = "nobody holds it";
export const NOBODY_CAN = "nobody can decide";
export const decidesWord = (name: string) => name + " decides";
export const requestsCount = (shown: number) => (shown === 1 ? "1 request" : shown + " requests");
export function waitingCount(waiting: number, mine: number): string {
  const head = waiting === 1 ? "1 request waits" : waiting + " requests wait";
  return waiting ? head + ", " + mine + " yours to decide" : head;
}
export const decidedCount = (n: number) => n + " decided";
export const LOAD_MORE = "Load more";
export const loadedLine = (n: number) => "Showing the newest " + n + " requests.";

// PHASE_WORD is a request's state as a value, in lower case, since it is
// not a call's outcome.
export const PHASE_WORD: Record<Phase, string> = { waiting: "waiting", approved: "approved", granted: "approved", used: "used", lapsed: "expired", denied: "denied", expired: "expired" };
export const phaseTone = (p: Phase): "warn" | "ok" | "danger" | "plain" => (p === "waiting" ? "warn" : p === "approved" || p === "granted" || p === "used" ? "ok" : p === "denied" ? "danger" : "plain");
// KIND_WORD says what the agent does while a request of the kind waits. It
// marks a waiting request on the list and in its dialog.
export const KIND_WORD: Record<Kind, string> = { hold: "Agent blocked", ticket: "Agent carries on" };
// WAITING_LINE is the small line under a waiting row's kind: what the agent
// does while the request waits. WAITING_LINE_HOOK replaces the hold's line
// for a hold the hook raised, whose call was refused and runs on a retry.
// The gateway holds a call only up to a limit, which a policy rule's time
// can pass, and then the agent sends the call again. The page is not told
// which of the two it is, so the words for a gateway hold are true in both.
export const WAITING_LINE: Record<Kind, string> = { hold: "runs once, after a yes", ticket: "runs later, after a yes" };
export const WAITING_LINE_HOOK = "runs on the agent's retry, after a yes";
export const waitingLine = (r: ApprovalRow) => (kindOf(r) === "hold" && r.lane === "hook" ? WAITING_LINE_HOOK : WAITING_LINE[kindOf(r)]);
export const CHANNEL_WORD: Record<string, string> = { console: "the console", slack: "Slack", phone: "the phone", browser: "the browser", api: "the API" };
export const channelWord = (c: string | undefined) => CHANNEL_WORD[c || ""] || (c ? c : "the console");

// deciderWords names who may decide, for the cell: "alice", "sec-approvers",
// "alice or sec-approvers", the requester, or any straza-admin.
export function deciderWords(d: Deciders): string {
  if (d.kind === "admins") return "any straza-admin";
  return [...d.users, ...d.roles].join(" or ");
}
// deciderWhy is the small line under the name.
export function deciderWhy(d: Deciders, requester: string): string {
  switch (d.kind) {
    case "sponsor": return requester + "'s sponsor";
    case "role": return d.roles.length === 1 ? "an approver role" : "approver roles";
    case "both": return "the sponsor, or the role";
    case "requester": return "only the requester confirms";
    default: return "no decider named";
  }
}
// stateLine is the small line under the head of the State cell: what the
// agent does under a waiting row's kind, and who decided under a decided
// row's phase word.
export function stateLine(r: ApprovalRow, phase: Phase, now = Date.now()): string {
  const by = (r.decidedByName || r.decidedBy) ? "by " + (r.decidedByName || r.decidedBy) + " from " + channelWord(r.channel) + ", " + relTimeText(r.decidedAt ?? undefined) : "";
  const reason = r.decidedReason ? " · “" + r.decidedReason + "”" : "";
  switch (phase) {
    case "waiting": return waitingLine(r);
    case "granted": return withinWords(r.grantExpiresAt, now) + (by ? " · " + by : "");
    case "used": return "by session " + shortID(r.consumedBy) + (r.consumedAt ? " · " + relTimeText(r.consumedAt) : "");
    case "lapsed": return "approved by " + (r.decidedByName || r.decidedBy) + ", never used";
    case "expired": return endedWords(r);
    default: return by + reason;
  }
}
// srStateLine is the request dialog's description for a screen reader:
// the state word and who decided as one sentence, "Approved by alice from
// the console, 2 m ago.", where stateLine's small line would read after the
// word as a second sentence that opens in lower case.
export function srStateLine(r: ApprovalRow, phase: Phase, now = Date.now()): string {
  const who = r.decidedByName || r.decidedBy;
  const by = who ? " by " + who + " from " + channelWord(r.channel) + (r.decidedAt ? ", " + relTimeText(r.decidedAt) : "") : "";
  if (phase === "used") return "Used by session " + shortID(r.consumedBy) + (r.consumedAt ? ", " + relTimeText(r.consumedAt) : "") + ".";
  if (phase === "lapsed") return "Expired: approved" + (who ? " by " + who : "") + ", never used.";
  if (phase === "granted") {
    const within = withinWords(r.grantExpiresAt, now);
    return "Approved" + by + ". " + within.charAt(0).toUpperCase() + within.slice(1) + ".";
  }
  const reason = r.decidedReason ? " Their reason: “" + r.decidedReason + "”" + (/[.!?]$/.test(r.decidedReason) ? "" : ".") : "";
  // The state word opens the sentence, so it takes a capital here.
  const word = PHASE_WORD[phase];
  return word.charAt(0).toUpperCase() + word.slice(1) + by + "." + reason;
}
export const EMPTY_WAITING_TITLE = "No request waits.";
export const EMPTY_DECIDED_TITLE = "No request has been decided yet.";
export const EMPTY_SEARCH = "No request matches.";
// NOT_LISTED stands over the list when the address names a request that
// cannot be opened, because Straza does not have it or this page lists it
// no more.
export const NOT_LISTED = "This request is not in the list any more.";

// ---- the request dialog ----

// requestTitle names what is asked: the server and the tool, or that a
// command runs, since the command has its own box. Any other call is named
// as its summary stores it, which tells a read from a write.
export const RUN_COMMAND = "Run a command";
export function requestTitle(r: Pick<ApprovalRow, "summary">): string {
  const c = callOf(r.summary);
  if (c.whereKind === "shell") return RUN_COMMAND;
  if (c.whereKind === "server") return c.where + " · " + c.call;
  return c.where ? visible(r.summary) : c.call;
}
// requestName is a request's name for a screen reader and on its row.
export const requestName = (r: Pick<ApprovalRow, "summary" | "username" | "user">) => callOf(r.summary).call + " for " + (r.username || r.user);
export const TIME_RAN_OUT = "Time ran out";
export const YOU_SPONSOR = "you sponsor it";
export const LANE_WORD: Record<string, string> = { gateway: "through the MCP gateway", hook: "from the hook on the agent's machine" };
export const laneWord = (lane: string) => LANE_WORD[lane] || "another way in";
// KIND_SAYS is the kind's word as a sentence, on the hover of its chip, and
// atZero what happens when the time runs out. KIND_SAYS_HOOK replaces the
// hold's words for a hold the hook raised, since the hook refused the call
// and the agent retries it.
export const KIND_SAYS: Record<Kind, string> = {
  hold: "The agent waits for your answer or was told to send the call again.",
  ticket: "The agent moved on. It runs this only after a yes.",
};
export const KIND_SAYS_HOOK = "The agent was told to retry the call after your answer.";
export const kindSays = (r: ApprovalRow) => (kindOf(r) === "hold" && r.lane === "hook" ? KIND_SAYS_HOOK : KIND_SAYS[kindOf(r)]);
export const atZero = (r: ApprovalRow) => "then the " + (kindOf(r) === "hold" ? "call" : "request") + " is denied";
// askVerb ends the line over the call: a command runs and a tool is called,
// and a decided request reads in the past.
export function askVerb(r: ApprovalRow): string {
  return (r.state === "pending" ? "wants to " : "asked to ") + (callOf(r.summary).whereKind === "shell" ? "run" : "call");
}
export const ON_SERVER = "on";
export const RUNS_WHERE: Record<string, string> = { gateway: "through the MCP gateway", hook: "on its own machine" };
// RUNS_WHERE_ALONE says the same as a sentence that stands on its own, for
// the list chip's tooltip, where no agent name comes before it.
export const RUNS_WHERE_ALONE: Record<string, string> = { gateway: "Runs through the MCP gateway.", hook: "Runs on the agent's machine." };
// runsWhere says where the call runs. Only an MCP call runs where its lane
// says. Any other call runs through the hook on the agent's machine, even
// when an approval_request through the gateway asked for it.
const runsLane = (r: Pick<ApprovalRow, "summary" | "lane">) => (callOf(r.summary).whereKind === "server" ? r.lane : "hook");
export const runsWhere = (r: Pick<ApprovalRow, "summary" | "lane">) => RUNS_WHERE[runsLane(r)] || runsLane(r);
// runsWhereAlone is runsWhere for the list chip's tooltip, by the same rule.
export const runsWhereAlone = (r: Pick<ApprovalRow, "summary" | "lane">) => RUNS_WHERE_ALONE[runsLane(r)] || runsLane(r);
// runsElsewhere says that a call runs in another place than the lane it
// came in through.
export const runsElsewhere = (r: Pick<ApprovalRow, "summary" | "lane">) => runsLane(r) !== r.lane;
// CARD_PARAMS names the table of the parameters for a screen reader.
export const CARD_PARAMS = "Parameters";
// CUT_MARK stands over parameters that are not all shown, since the line
// with their size stands under them, past the end of a long table.
export const CUT_MARK = "cut";
export const PARAMS_HELP = "What the agent passed to the tool, as Straza stored it, with secrets redacted. The approval covers this exact call: this tool with these parameters.";
export const PARAMS_HELP_TOOL = "What the agent passed to the tool, as Straza stored it, with secrets redacted. This policy rule binds the tool alone. The approval covers the tool whatever the parameters.";
// PATHS_LINE is what an approval covers when its fingerprint binds the tool
// and its paths and not the call's input, as for a client that sends no
// input.
export const PATHS_LINE = "This approval covers the tool and these paths and not the content.";
export const PARAMS_HELP_PATHS = "What the agent passed to the tool, as Straza stored it, with secrets redacted. " + PATHS_LINE;
// EMPTY_VALUE is the value of an empty object or list, placeWords the place
// of an entry in its list, and entriesWords the count of a list drawn as one.
// The table draws them in a look of their own.
export const EMPTY_VALUE = "empty";
export const placeWords = (at: number, of: number) => at + " of " + of;
export const entriesWords = (n: number) => n + " entries";
// PARAMS_EMPTY is said of a call without arguments, and PARAMS_NONE of one
// whose preview Straza does not have.
export const PARAMS_EMPTY = "This call has no parameters.";
export const PARAMS_NONE = "Straza kept no parameters for this call.";
export const SHOW_JSON = "JSON and hash";
export const hashLine = (prefix: string | undefined) => (prefix ? "sha256 " + prefix + "…" : "no hash");
export const paramsCut = (bytes: number) => "Cut from " + bytes + " bytes.";
// bindsContent says the approval binds the hash of a file, web fetch or
// subagent call's whole input, so its preview is the content a person
// approves.
const BINDS_CONTENT = /^(file\.(read|write|edit)|net\.fetch|task\.spawn)(:|$)/;
const bindsContent = (r: Pick<ApprovalRow, "summary" | "bindingScope">) => r.bindingScope === "call" && BINDS_CONTENT.test(r.summary || "");
// CUT_LINE is said of a cut preview of such a call. It names no part shown,
// since a client cuts an input over 8 KiB before it is sent, and the end of
// a long content never reaches Straza. A key that binds the tool and its
// paths alone covers no content, so its cut preview gets no such line.
const CUT_LINE = "This approval covers the whole content. Only part of it is shown.";
export const cutLine = (r: Pick<ApprovalRow, "summary" | "argsTruncated" | "bindingScope">) => (r.argsTruncated && bindsContent(r) ? CUT_LINE : "");
export const UNVERIFIED = "unverified";
export const SAYS_OWN = "Their own words. Nobody checked them.";
export const SAYS_NONE = "The agent gave no reason.";
// What a yes covers, as chips over the two buttons. A record that carries no
// binding scope claims none.
export const COVERS = "Approving covers";
export const ONCE = "once";
export const ANY_PARAMETERS = "this tool, any parameters";
export function coversWords(r: Pick<ApprovalRow, "summary" | "bindingScope">): string {
  switch (r.bindingScope) {
    case "call": return callOf(r.summary).whereKind === "shell" ? "this exact command" : "this exact call";
    case "tool_identity": return ANY_PARAMETERS;
    case "paths": return "these paths";
    default: return "";
  }
}
export const IF_APPROVE = "If you approve";
export const IF_DENY = "If you deny";
// HOOK_HOLD_RUNS is what a yes does to a hold the hook raised. The hook
// refused the call at once, and only the agent's identical retry inside the
// rule's retry window runs. The record carries no retry window before the
// decision, so the sentence names no number.
const HOOK_HOLD_RUNS = "The call runs once, when the agent retries it soon after your yes.";
const GATEWAY_HOLD_RUNS = "The call runs once: now if the agent still waits, else when the agent sends it again.";
// approveDoes says what a yes does. A hold on the gateway
// releases the one call, on the line or on the agent's retry, and a hold the
// hook raised runs on the agent's retry. A ticket covers what the approval's fingerprint binds:
// the exact call, or the tool whatever its parameters. A record that carries
// no binding scope claims neither. An approval bound to the tool and its
// paths keeps the words that claim neither and adds what it covers. grant
// words the ticket's grant window, and a null grant leaves the window out.
export function approveDoes(r: ApprovalRow, grant: string | null): string {
  const covers = r.bindingScope === "paths" ? " " + PATHS_LINE : "";
  if (kindOf(r) === "hold") return (r.lane === "hook" ? HOOK_HOLD_RUNS : GATEWAY_HOLD_RUNS) + covers;
  const within = grant ? " within " + grant : "";
  if (r.bindingScope === "tool_identity") return "The agent's next call of this tool runs once" + within + ", whatever the parameters.";
  if (r.bindingScope === "call") return "The agent's next try of this exact " + (callOf(r.summary).whereKind === "shell" ? "command" : "call") + " runs once" + within + ".";
  return "The agent's next matching call runs once" + within + "." + covers;
}
export const denyDoes = (r: ApprovalRow) => (kindOf(r) === "hold" ? "The call does not run. The agent is told who said no." : "Nothing runs. The agent is told who said no.");
// doesLine says both outcomes as one line, for a screen reader.
export const doesLine = (r: ApprovalRow, grant: string | null) => IF_APPROVE + ": " + approveDoes(r, grant) + " " + IF_DENY + ": " + denyDoes(r);
// The fold over the record rows.
export const DETAILS = "Details";
// The facts table.
export const FACT_REQUESTED = "Requested by";
export const sponsoredWords = (name: string) => "sponsored by " + name;
export const FACT_SESSION = "Session";
export const OPEN_SESSION = "Open session";
export const OPEN_TRANSCRIPT = "Open transcript";
export const FACT_WHEN = "Asked";
export const FACT_LANE = "How it came in";
export const FACT_WHO = "Who can decide";
export const WHO_HELP = DECIDES_HELP;
export const FACT_DECIDE_BY = "Decide by";
export const DECIDE_BY_HELP_HOLD = "The agent's call waits on the line for at most this long. An agent that stopped waiting was told to send it again. When the time runs out the call is denied.";
export const DECIDE_BY_HELP_HOOK = "The hook refused the call at once and told the agent to retry it after a decision. When the time runs out the request is denied.";
export const DECIDE_BY_HELP_TICKET = "The agent was told to wait and will call again. When the time runs out the request is denied.";
// decideByRest is the plain part after the clock: the deadline and what
// happens at zero.
export const decideByRest = (r: ApprovalRow) => "until " + absTime(r.expiresAt) + " · " + atZero(r);
export const FACT_RULE = "Policy rule";
export const IN_POLICY = "in policy";
// whoLine speaks to the reader: You when the request is theirs, a name and
// Not you otherwise, Nobody when the named role has no holder. holders maps
// a role to its holder count; a missing count of any role leaves the number out.
export function whoLine(r: ApprovalRow, seat: Seat, holders: Record<string, number>, isMine: boolean, isStuck: boolean, needsDevice = false): string {
  const d = decidersOf(r);
  const requester = r.username || r.user;
  const roles = d.roles.join(" or ");
  const n = d.roles.reduce((sum, x) => sum + (holders[x] || 0), 0);
  const known = d.roles.every((x) => x in holders);
  const held = known ? "held by " + (n === 1 ? "1 person" : n + " people") : "an approver role";
  if (r.state !== "pending") {
    switch (d.kind) {
      case "requester": return "Only the requester, " + requester + ".";
      case "sponsor": return d.users.join(" or ") + ", as " + requester + "'s sponsor.";
      case "role": return roles + ", " + held + ".";
      case "both": return d.users.join(" or ") + ", as " + requester + "'s sponsor, or anyone holding " + roles + ".";
      default: return "Any straza-admin, since the policy rule named nobody.";
    }
  }
  if (isStuck) return "Nobody. The policy rule names the role " + roles + " and nobody holds it.";
  switch (d.kind) {
    case "requester": return isMine ? "You, as the requester. Only you can confirm it" + (needsDevice ? ", on a device that signs." : ".") : "Only the requester, " + requester + ". Not you.";
    case "sponsor": return isMine ? "You, as " + requester + "'s sponsor. Nobody else." : d.users.join(" or ") + ", as " + requester + "'s sponsor. Not you.";
    case "role": return isMine ? "You, as " + (known ? "one of " + (n === 1 ? "1 person" : n + " people") + " holding " : "a holder of ") + roles + ". The first to answer decides." : roles + ", " + held + ". Not you.";
    case "both":
      if (!isMine) return d.users.join(" or ") + ", as " + requester + "'s sponsor, or anyone holding " + roles + ". Not you.";
      // The record's users say whether the reader is the sponsor. The
      // seat's roles cannot: the self-service page passes a seat with none.
      if (d.users.includes(seat.user)) return "You, as the sponsor, or anyone holding " + roles + ". The first to answer decides.";
      return "You, as a holder of " + roles + ", or " + d.users.join(" or ") + ", the sponsor. The first to answer decides.";
    default: return isMine ? "You, as a straza-admin: the policy rule named nobody." : "Any straza-admin, since the policy rule named nobody. Not you.";
  }
}
export const openRole = (name: string) => "Open role " + name;
export const OPEN_RULE = "Open policy";
// The decision rows of a decided request.
export const FACT_DECIDED_BY = "Decided by";
export const decidedWhere = (r: ApprovalRow) => (r.decidedByName || r.decidedBy) + " from " + channelWord(r.channel);
export const THEIR_REASON = "Their reason";
export const NONE_GIVEN = "none given";
export const FACT_SIGNED = "Signed with";
export const signedWords = (r: ApprovalRow) => (r.decidedDeviceId ? "the device " + shortID(r.decidedDeviceId) : "the " + channelWord(r.channel).replace(/^the /, "") + " session");
export const FACT_GRANT = "Grant window";
export const grantWords = (r: ApprovalRow, phase: Phase, now = Date.now()) => (phase === "used" ? "used by session " + shortID(r.consumedBy) : phase === "granted" ? withinWords(r.grantExpiresAt, now) : "the window closed unused");
export function expiredLine(r: ApprovalRow, isStuck: boolean): string {
  const d = decidersOf(r);
  const ended = endedWords(r);
  return ended.charAt(0).toUpperCase() + ended.slice(1) + ". The call was denied." + (isStuck ? " The request was routed to " + deciderWords(d) + ", which nobody holds." : "");
}
// ENDED is what a request without an answer came to, whether its time ran
// out or it closed before.
export const ENDED = "The call was denied. The agent can ask again.";
export const DENY = "Deny";
export const APPROVE = "Approve";
export const CLOSE = "Close";
// A window that cannot answer here names the device that can.
export const answerOn = (device: string) => "Answer on " + device;
export const USE_BROWSER = "Use this browser";

// ---- the decide dialog ----

export type Verdict = "approve" | "deny";
export function decideHelp(v: Verdict, r: ApprovalRow): string {
  if (v === "deny") return kindOf(r) === "ticket"
    ? "A denied request keeps the same call from " + (r.username || r.user) + " refused in every session until " + absTime(r.expiresAt) + ", and no new request opens for it. The audit chain records who denied it and the reason."
    : "A denied request refuses this one call, and the same call later raises a new request. The audit chain records who denied it and the reason.";
  if (kindOf(r) === "ticket") return "An approval is used by the first matching call inside the grant window and then it is spent. The audit chain records the approval and the use as two records.";
  if (r.lane === "hook") return "The hook refused the call at once and told the agent to retry it after a decision. Your yes lets one retry of " + (r.bindingScope === "paths" ? "this tool on these paths" : "the same call") + " from the same session run, if it comes within the retry window the policy rule sets. A retry after that raises a new request.";
  return "Approving releases this one call. An agent that stopped waiting must send it again within the retry window the policy rule sets. After that the same call raises a new request.";
}
// REASON_LABEL is the reason field's placeholder and its name, and
// REASON_GOES, on its hover, who reads the reason.
export const REASON_LABEL = "Reason, optional";
export const REASON_GOES = "For the audit record, and the agent if you deny";
export const REASON_MAX = 500;
export const CANCEL = "Cancel";
export const APPROVE_REQUEST = "Approve request";
export const DENY_REQUEST = "Deny request";
export const verdictVerb = (v: Verdict) => (v === "approve" ? APPROVE_REQUEST : DENY_REQUEST);
// The final answers: the question is gone and Close is the only button.
export function alreadyDecided(r: ApprovalRow): string {
  const what = callOf(r.summary).call + " for " + (r.username || r.user);
  const verb = r.state === "approved" ? "approved" : r.state === "denied" ? "denied" : "closed";
  const by = (r.decidedByName || r.decidedBy) ? " by " + (r.decidedByName || r.decidedBy) + " from " + channelWord(r.channel) : "";
  return what + " was already " + verb + by + " " + relTimeText(r.decidedAt ?? undefined) + ".";
}
export const notYours = (server: string) => "This request is no longer yours to decide: " + server + ".";
export function approvedToast(r: ApprovalRow): string {
  const c = callOf(r.summary).call;
  const who = r.username || r.user;
  if (kindOf(r) === "ticket") return "Approved. " + c + " may run once for " + who + ".";
  return r.lane === "hook" ? "Approved. " + c + " runs for " + who + " if the agent retries it soon." : "Approved. " + c + " runs once for " + who + ": now if the agent still waits, else when the agent sends it again.";
}
export const deniedToast = (r: ApprovalRow) => "Denied. " + (r.username || r.user) + " is told " + callOf(r.summary).call + " was denied.";

// ---- approver devices ----

export const SUBJECT_DEVICES = "The device list";
export const READING_DEVICES = "Reading the devices.";
export const devicesCount = (n: number) => (n === 1 ? "1 device" : n + " devices");
export const DEVICE_COLUMN = { device: "Device", person: "Person", key: "Key", enrolled: "Enrolled", seen: "Last seen", notified: "Notified" };
export const KEY_HELP = "Hardware or software is where the device says its signing key lives. Not attested means the phone sent no attestation. Straza does not check an attestation, so where the key lives is the phone's own word. A software key is normal for a browser.";
export const NOTIFIED_HELP = "With a push route, Straza sends each request to the device as a push notification. Without one the device sees requests only while its page is open.";
// PLATFORM_NAME is a phone platform's own name. A platform it does not know
// shows as the server sent it.
const PLATFORM_NAME: Record<string, string> = { android: "Android", ios: "iOS" };
export const kindBadge = (d: Pick<ApproverDeviceRow, "platform">) => (d.platform === "browser" ? "browser" : "phone · " + (PLATFORM_NAME[d.platform] || d.platform));
export const isPhone = (d: Pick<ApproverDeviceRow, "platform">) => d.platform !== "browser";
export const APP_NOT_REPORTED = "app not reported";
// appWords is a phone's app version and build as its app reported them.
export const appWords = (d: Pick<ApproverDeviceRow, "app_version" | "app_build">) => (d.app_version && d.app_build ? "app " + d.app_version + " (" + d.app_build + ")" : APP_NOT_REPORTED);
export const HARDWARE_KEY = "hardware key";
export const SOFTWARE_KEY = "software key";
export const ATTESTATION_UNCHECKED = "attestation not checked";
export const NOT_ATTESTED = "not attested";
export const SOFTWARE_BROWSER = "normal for a browser";
// isHardware is where the device says its key lives, a level other than
// software. isAttested is whether the phone sent an attestation, which
// Straza stores and does not check.
export const isHardware = (d: Pick<ApproverDeviceRow, "key_security_level">) => !!d.key_security_level && d.key_security_level !== "software";
export const isAttested = (d: Pick<ApproverDeviceRow, "attestation">) => !!d.attestation && d.attestation !== "none";
export const BY_PUSH = "by push notification";
export const MUST_CHECK = "must check";
export const MUST_CHECK_LINE = "no push route: sees requests only while its page is open";
export const SEEN_NEVER = "never";
// The state of an approver device, as its chip says it, and the two times
// of a new device: how long it still waits, and when the person's one
// waiting place frees.
export const CAN_APPROVE = "Can approve";
export const WAITING_TO_BE_ALLOWED = "Waiting to be allowed";
export const NOT_ALLOWED = "Not allowed";
export const minutesLeft = (until: string, now = Date.now()) => Math.max(0, Math.ceil((Date.parse(until) - now) / 60000));
export const minLeft = (minutes: number) => minutes + " min left";
export const freeAgain = (until: string) => "Free again at " + clockOf(until);
// freesAt is the time the waiting place frees, and "" once it is past or when
// no time is known.
export const freesAt = (until: string | undefined, now = Date.now()) => (until && Date.parse(until) > now ? clockOf(until) : "");
export const REVOKE = "Revoke";
export const REVOKE_DEVICE = "Revoke device";
export const revokeName = (name: string) => "Revoke " + name;
export const revokeTitle = (name: string) => "Revoke " + name + "?";
export const revokeBody = (person: string) => person + " can no longer approve from it. The device deletes its key the next time it contacts Straza.";
export const REVOKE_HELP = "The person can enroll it again on the self-service page.";
export const revokedToast = (person: string, name: string) => "Revoked. " + person + " can no longer approve from " + name + ".";
// revokeWaitingBody and revokedWaitingToast are the two for a device that
// still waits to be allowed, which never approved.
export const revokeWaitingBody = (person: string) => "It can then no longer be allowed, and " + person + " can set up a new device.";
export const revokedWaitingToast = (name: string) => "Revoked. " + name + " can no longer be allowed.";
// revokeEndedBody and revokedEndedToast are the two for a device that was
// denied or cancelled, whose revoke frees its person's one waiting place.
export const revokeEndedBody = (person: string) => "This device cannot approve. Once it is revoked, " + person + " can set up a new device at once.";
export const revokedEndedToast = (person: string) => "Revoked. " + person + " can set up a new device.";
// lastPhoneLine stands under revokeBody when the phone is its person's last,
// and lastConfirmingLine when the others run an app that cannot confirm a
// device.
export const lastPhoneLine = (person: string) => person + " has no other phone, so the next device " + person + " pairs approves at once, without being allowed.";
export const lastConfirmingLine = (person: string) => "No other phone of " + person + " runs an app that can confirm a device, so the next device " + person + " pairs approves at once, without being allowed.";
export const DEVICES_EMPTY_TITLE = "No approver device is enrolled.";
export const DEVICES_EMPTY_BODY = "Add your own phone from the button above. Each person adds their own phone or browser on the self-service page.";
export const DEVICES_NO_MATCH = "No device matches.";
export const DEVICES_LEGEND = "A person approves from a phone with the Straza approver app or from their own browser. Only the person's own devices sign their decisions. A decision from the console is signed by the session.";
export const deviceName = (d: Pick<ApproverDeviceRow, "name" | "id">) => d.name || shortID(d.id);
// The strip above the table: one choice of which devices to show, each
// option a label with its count beside it. The options are labels, so they
// take a capital.
export const DEVICE_CHIP: Record<DeviceFilter, string> = { all: "All", phones: "Phones", browsers: "Browsers", mustcheck: "Must check", unattested: "Not attested, phone", stale: "Quiet for " + STALE_DAYS + " days" };
export const STRIP_LABEL = "Which devices to show";
export const devicesTotal = (n: number) => n.toLocaleString("en") + (n === 1 ? " device" : " devices");
export const SEARCH_DEVICES = "Find a person or a device";
export const GROUP_BY_PERSON = "Group by person";
export const matchWords = (n: number, total: number) => (n === total ? devicesTotal(n) : n.toLocaleString("en") + " of " + total.toLocaleString("en") + " devices match");
export const peopleWords = (people: number, devices: number) => people + (people === 1 ? " person, " : " people, ") + devicesTotal(devices);
export const shownWords = (shown: number, total: number) => "Showing " + shown + " of " + total.toLocaleString("en");
export const groupDevices = (n: number, look: number) => devicesCount(n) + (look ? " · " + look + " to look at" : "");
export const showDevices = (name: string) => "Show the devices of " + name;
export const hideDevices = (name: string) => "Hide the devices of " + name;
export const DEVICES_PAGE = 50;

// ---- the enroll sheet ----

export const ADD_PHONE_SUB = "A one-time QR code for the Straza approver app.";
export const FOR_OTHERS_TITLE = "For someone else";
export const FOR_OTHERS_LINE = "Assign them the role straza-enroll-mobile. They add the phone on the self-service page below.";
export const NO_ENROLL_ROLE = "Adding a phone needs the role straza-enroll-mobile. Ask your admin for it.";
export const SUBJECT_SELF = "Your enrollment roles";
export const CREATE_QR = "Create QR code";
export const CREATE_ANOTHER = "Create another";
export const SCAN_TITLE = "Scan with the Straza approver app";
export const SCAN_LINE = "Expires in ";
export const CODE_TITLE = "One-time code";
export const COPY = "Copy";
export const COPIED = "Copied";
export const CODE_EXPIRED = "expired";
export const CODE_SPENT = "The code expired. Create another.";
export const SERVERS_TITLE = "Addresses the phone tries, in order";
export const SERVERS_NONE = "none returned";
export const TRUST_TITLE = "How the phone trusts it";
export const PINNED = "pinned";
export const PINNED_LINE = "The QR code carries Straza's key. The phone accepts no other certificate.";
export const PUBLIC_CA = "public certificate";
export const PUBLIC_CA_LINE = "The approver address shows a publicly trusted certificate, and the phone checks it the way it checks any website.";
export const PLAINTEXT = "plain HTTP";
export const plaintextLine = (hosts: string[]) => hosts.join(", ") + (hosts.length === 1 ? " carries" : " carry") + " the code and every approval unencrypted. Give the approver address TLS before a real phone is added.";
export const TRANSPORT_UNKNOWN = "transport unknown";
export const TRANSPORT_UNKNOWN_LINE = "No usable Straza address came back. Check the approver address in the configuration.";
export const QR_TOO_BIG = "This code is too large to draw. In the approver app, choose Enter the code manually and paste the enrollment text below.";
export const ENROLL_TEXT_TITLE = "Enrollment text";
export const MINT_VERB = "Create QR code";
export const QR_LABEL = "Enrollment QR code";
// trustPosture classifies the transport the phone will use, from the
// servers list and the pin the mint answered.
export function trustPosture(servers: string[], pin: string | undefined): { word: string; tone: "ok" | "warn" | "plain" | "unknown"; line: string } {
  if (pin) return { word: PINNED, tone: "ok", line: PINNED_LINE };
  const real = (servers || []).map((s) => (s || "").trim()).filter((s) => s !== "");
  const plain = real.filter((s) => /^http:\/\//i.test(s));
  if (plain.length) return { word: PLAINTEXT, tone: "warn", line: plaintextLine(plain) };
  if (real.length === 0) return { word: TRANSPORT_UNKNOWN, tone: "unknown", line: TRANSPORT_UNKNOWN_LINE };
  return { word: PUBLIC_CA, tone: "plain", line: PUBLIC_CA_LINE };
}

// ---- channels ----

export const SUBJECT_CHANNELS = "The channel list";
export const READING_CHANNELS = "Reading the channels.";
export const CHANNEL_COLUMN = { channel: "Channel", status: "Status", detail: "Detail", reaches: "Reaches", last: "Last delivery" };
export const ALWAYS_ON = "always on";
export const ON = "on";
export const NOT_CONFIGURED = "not configured";
export const channelStatus = (c: ChannelRow) => (c.name === "console" ? ALWAYS_ON : c.configured ? ON : NOT_CONFIGURED);
export const REACHES_CONSOLE = "approvals admins";
export const REACHES_NOBODY = "nobody";
export const REACHES_SLACK = "the channel it posts to";
export function reachesPush(devices: number, routes: number): string {
  return (devices === 1 ? "1 device enrolled" : devices + " devices enrolled") + ", " + routes + " with a push route";
}
export const SEE_WHICH = "See which";
export const NOTHING_TO_DELIVER = "nothing to deliver";
export const NEVER = "never";
export const DELIVERY_OK = "ok";
export const DELIVERY_FAILED = "failed";
export const SEND_TEST = "Send a test";
export const SENDING = "Sending";
export const TEST_VERB = "Send a test";
export const testTitle = (name: string) => "Test on " + name;
export const targetsCount = (n: number) => (n === 1 ? "1 target." : n + " targets.");
export const DELIVERED = "delivered";
export const NO_TARGETS = "No target. Nothing on this channel can receive a request.";
export const NO_TARGETS_PUSH = "No target. No enrolled device has a push route.";
export const CHANNELS_FOOT = "Which channels announce a request is set on its policy rule. Deciding always works here, on the self-service page and on the phone, whatever announced it.";

// ---- the enroll sheet, continued ----

// codeLeft is the enroll code's countdown, the clock the sentence beside the
// QR ends with. It carries no word of its own, since SCAN_LINE already says
// what is running out, and a code whose life is spent reads as expired.
export function codeLeft(seconds: number): string {
  if (seconds <= 0) return CODE_EXPIRED;
  if (seconds < 60) return seconds + " s";
  return Math.floor(seconds / 60) + " m " + String(seconds % 60).padStart(2, "0") + " s";
}

// ---- the queue, continued ----

// REVIEW opens a request from its row, and reviewAction names the button,
// since a button in a table says nothing about which request it opens.
export const REVIEW = "Review";
export const reviewAction = (r: Pick<ApprovalRow, "summary" | "username" | "user">) => REVIEW + " " + requestName(r);
// ROW_OUTCOME is a decided request's outcome on the self-service page.
export const ROW_OUTCOME = { allowed: "Approved", denied: "Denied" };
export const SEARCH_LABEL = "Search requests";
export const FILTER_LABEL = "Which requests to show";

// ---- channels, continued ----

// testName names the row a Send a test button acts on, since a button in a
// table says nothing about which channel it sends through.
export const testName = (name: string) => SEND_TEST + " on " + name;

// ---- the self-service page ----

// selfPhoneLine is the person line of Add a phone, on the console and the
// self-service page alike, where the person is the one signed in.
export const selfPhoneLine = (username: string) => "For you, " + username + ".";

// ---- the devices that paired with the code ----

export const PAIRED_TITLE = "Paired";
export const NOTHING_PAIRED = "Nothing yet.";
// allowIt names the phone that allows a new device, when it is the only one.
export const allowIt = (phones: string[]) => "Allow it in the Straza app on " + (phones.length === 1 ? phones[0] : "one of your phones") + ". Not yours? Deny it there.";
export const NOT_YOURS_ASK_ADMIN = "Not yours? Ask your admin to remove it.";
// approvesAtOnce stands under a new phone that did not wait although its
// person has another phone.
export const approvesAtOnce = (username: string) => "This phone approves at once, because no other phone of " + username + " runs an app that can confirm a device yet.";
// placeHeld says which device keeps the person's one waiting place, by its
// name while it waits, and "" for one that was denied or cancelled.
export const placeHeld = (name: string) => (name
  ? name + " is waiting to be allowed. If it is not in your hand, deny it in the Straza app on your phone."
  : "The device that was denied or cancelled still holds the one place for a new device.");
