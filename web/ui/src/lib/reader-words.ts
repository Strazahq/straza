// The sentences of the reader, one recorded conversation of the Transcripts
// screen, and the small readers of its times.
import type { Conversation } from "./conversations";
import { HARNESS_WORD } from "./harness-words";
import { cutID, sessionTitle } from "./session-words";
import { absTime, dayOf } from "./words";

export const SUBJECT_CONVERSATION = "The conversation";
export const SUBJECT_CALLS = "The tool calls";
export const READING_CONVERSATION = "Reading the conversation.";
export const READING_CALLS = "Reading the tool calls.";
export const INDEXING = "Straza is still reading older tool calls. Some can be missing here.";
// CALLS_ARE opens the sentence that names the area a reader lacks.
export const CALLS_ARE = "The tool calls are";

// ---- the left column ----

export const LIST_NAME = "Transcripts";
export const conversations = (n: number) => n.toLocaleString("en-US") + (n === 1 ? " conversation" : " conversations");
export const LOAD_MORE = "Load 50 more";

// ---- the head ----

export const OPEN_SESSION = "Open session";
export const OPEN_IN_AUDIT = "Open in Audit";
// EXPORT_OR_COPY names the menu that holds the three below. The head of the
// page has a menu named More.
export const EXPORT_OR_COPY = "Export or copy";
export const EXPORT_TEXT = "Export as text";
export const EXPORT_LINES = "Export as JSON lines";
export const COPY_ID = "Copy the conversation id";
export const COPY = "Copy";
export const LIVE = "live";
export const PARTLY_MASKED = "partly masked";
export const sponsorIs = (name: string) => "sponsor " + name;
export const onMachine = (harness: string, host: string) => harness + " on " + host;
export const subagentOf = (harness: string) => "Subagent of " + harness;

// harnessName is a harness the way the guides name it. A session names its
// harness with the version after a slash, which this leaves out.
export function harnessName(harness: string | undefined): string {
  const name = (harness || "").split("/")[0];
  return HARNESS_WORD[name] || name;
}

// userOf names the person or the agent of a conversation, by the id when the
// server knows no name.
export const userOf = (c: Pick<Conversation, "username" | "user_id">) => c.username || cutID(c.user_id);

// titleOf is what a conversation is called: its first question, its latest
// turn when that is not known, or whose it is when no text is.
export const titleOf = (c: Conversation) => c.question || c.preview || sessionTitle(userOf(c), harnessName(c.harness));

// firstSentence is the first sentence of a task or an answer without its
// period and without the marks of a heading, bold and code, which is what
// the row of a subagent has room for.
export function firstSentence(text: string): string {
  const line = text.trim().split("\n", 1)[0].replace(/^#+\s+/, "").replace(/\*\*|`/g, "");
  const end = line.search(/[.?!](?:\s|$)/);
  return end < 0 ? line : line.slice(0, line[end] === "." ? end : end + 1);
}

// ---- the work of an exchange ----

export const actions = (n: number) => n + (n === 1 ? " action" : " actions");
export const denied = (n: number) => n + " denied";
export const neededApproval = (n: number) => n + " needed approval";
export const subagents = (n: number) => n + (n === 1 ? " subagent" : " subagents");
export const hits = (n: number) => n + (n === 1 ? " hit" : " hits");
// NOTES names the work line of a reply that carries text from before its
// answer and no tool call.
export const NOTES = "Notes";
export const DENIED = "Denied";
export const NEEDED_APPROVAL = "Needed approval";
export const RUNNING = "running";
export const WORKING = "working";

// waited says how long a held call waited for its answer: "Waited 1 min
// 10 s."
export function waited(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const parts = h ? [h + " h", m ? m + " min" : ""] : m ? [m + " min", s % 60 ? (s % 60) + " s" : ""] : [s + " s"];
  return "Waited " + parts.filter(Boolean).join(" ") + ".";
}

// ---- the search ----

export const PREVIOUS = "Previous";
export const NEXT = "Next";
export const ofHits = (at: number, n: number) => at + 1 + " of " + n;

// ---- times ----

const WEEKDAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];

// clock is the hour and the minute of a stamp in the active zone. The whole
// stamp with its zone rides on hover.
export const clock = (iso: string) => absTime(iso).slice(11, 16);

// dayName is a stamp's day in the active zone: "Today", "Yesterday", "Friday
// 18 December", and the year after it when it is not this one.
export function dayName(iso: string, now = Date.now()): string {
  const day = dayOf(iso);
  const m = /^(\d{4})-(\d\d)-(\d\d)$/.exec(day);
  if (!m) return day;
  const today = dayOf(new Date(now).toISOString());
  if (day === today) return "Today";
  const at = new Date(Date.UTC(+m[1], +m[2] - 1, +m[3]));
  if (new Date(at.getTime() + 86400000).toISOString().slice(0, 10) === today) return "Yesterday";
  return WEEKDAYS[at.getUTCDay()] + " " + at.getUTCDate() + " " + MONTHS[at.getUTCMonth()] + (m[1] === today.slice(0, 4) ? "" : " " + m[1]);
}

// midway is a day name inside a sentence, where today and yesterday are
// words like any other.
const midway = (day: string) => (day === "Today" || day === "Yesterday" ? day.toLowerCase() : day);

// clocks is a span inside one day: "13:12 to 13:24", or the one time when
// both ends share the minute.
export const clocks = (from: string, to: string) => (dayOf(from) !== dayOf(to) || clock(from) !== clock(to) ? clock(from) + " to " + clock(to) : clock(from));
export const untilNow = (from: string) => clock(from) + " to now";

// spanWords is the days and the times of a conversation: "Today 13:10 to
// 13:44", or both days when it ran past midnight.
export function spanWords(from: string, to: string, now = Date.now()): string {
  if (dayOf(from) === dayOf(to)) return dayName(from, now) + " " + clocks(from, to);
  return dayName(from, now) + " " + clock(from) + " to " + midway(dayName(to, now)) + " " + clock(to);
}

// newSession is the line where the next session of a conversation starts,
// with the day when it changed: "New session, yesterday 14:02".
export const newSession = (iso: string, dayChanged: boolean, now = Date.now()) =>
  "New session, " + (dayChanged ? midway(dayName(iso, now)) + " " : "") + clock(iso);
