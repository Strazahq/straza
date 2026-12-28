// The words of the Transcripts lists.
import type { Had, ConversationGroup } from "./conversations";
import { nfmt } from "./config-words";
import { HARNESS_WORD } from "./harness-words";
import { needsArea } from "./say";
import type { Days, FieldKey, GroupBy, Rights } from "./transcript-lists";
import { MONTHS, absTime, dayOf } from "./words";

export const AGENTS_AND_PEOPLE = "Agents and people";
export const CONVERSATIONS = "Conversations";
export const ALL_CONVERSATIONS = "All conversations";
export const recordingWord = (word: string) => "Recording " + word;

export const DAYS_WORD: Record<Days, string> = { 0: "All days", 1: "Today", 7: "Last 7 days", 30: "Last 30 days" };
export const FILTER = "Filter";
export const GROUP_BY = "Group by";
export const GROUP_CHOICES: { value: "" | GroupBy; label: string }[] = [
  { value: "", label: "No groups" }, { value: "sponsor", label: "Sponsor" }, { value: "swarm", label: "Swarm" },
];
export const groupedBy = (by: GroupBy) => "Grouped by " + by;
export const HAD_WORD: Record<Had, string> = { "": "All", live: "Live now", denied: "Denied", approval: "Needed approval" };
export const CLEAR_ALL = "Clear all";
export const CLEAR = "Clear";
export const clearTag = (label: string) => "Clear " + label;

export const FIELD_WORD: Record<FieldKey, string> = { kind: "Type", sponsor: "Sponsor", swarm: "Swarm", harness: "Harness", host: "Machine", folder: "Folder" };
export const KINDS: { value: string; label: string }[] = [{ value: "agent", label: "Agents" }, { value: "person", label: "People" }, { value: "service", label: "Services" }];
export const harnessWord = (h: string) => HARNESS_WORD[h] || h;
export const valueWord = (key: FieldKey, value: string) =>
  key === "kind" ? KINDS.find((k) => k.value === value)?.label || value : key === "harness" ? harnessWord(value) : value;
export const noneWord = (by: GroupBy) => "No " + by;
export const findIn = (key: FieldKey) => "Find in " + FIELD_WORD[key].toLowerCase();
export const moreValues = (n: number) => nfmt(n) + " more. Type to find one.";
export const NO_VALUE = "Nothing has this name.";
export const SUBJECT_VALUES = "The values of this filter";

export const FIND_NAME = "Find an agent or a person";
export const FIND_TEXT = "Search prompts and replies";
export const S3_LINE = "The text is stored in S3. Use Find an exact value under More.";

export const HEAD_WORD: Record<string, string> = {
  name: "Name", sponsor: "Sponsor", swarm: "Swarm", machine: "Machine", latest: "Latest conversation", conversations: "Conversations", denied: "Denied",
  approvals: "Needed approval", question: "First question", who: "Who", folder: "Folder", harness: "Harness", calls: "Actions", result: "Result", users: "Count", live: "Live now",
};
export const LAST_ACTIVE = "Last active";
export const LAST_ACTIVITY = "Last activity";
export const LIVE = "live";
export const liveNow = (n: number) => nfmt(n) + " live now";
export const denied = (n: number) => nfmt(n) + " denied";
export const neededApproval = (n: number) => nfmt(n) + " needed approval";
export const moreMachines = (n: number) => nfmt(n) + (n === 1 ? " more machine" : " more machines") + " in these days";

// resultOf is how the calls of a conversation went: what was denied, else
// what needed approval, else nothing.
export function resultOf(c: { denied?: number; approvals?: number }): ["denied" | "approval", string] | null {
  if (c.denied) return ["denied", denied(c.denied)];
  if (c.approvals) return ["approval", nfmt(c.approvals) + (c.approvals === 1 ? " approval" : " approvals")];
  return null;
}

// groupName names a group. The users without a sponsor or a swarm come as
// one group for each kind.
export const groupName = (g: Pick<ConversationGroup, "name" | "kind">, by: GroupBy) =>
  g.name || (g.kind === "person" ? "People" : g.kind === "service" ? "Services without a " + by : noneWord(by));

const KIND: Record<string, string> = { agent: "Agent", person: "Person", service: "Service" };
// whoLine says who a user is under the name on their page, in parts.
export function whoLine(u: { kind?: string; sponsor?: string; swarm?: string }): string[] {
  const kind = KIND[u.kind || ""] || "";
  return [[kind, u.sponsor && "sponsor " + u.sponsor].filter(Boolean).join(", "), u.swarm ? "swarm " + u.swarm : ""].filter(Boolean);
}
export const OPEN_USER = "Open user";

export const LOAD_MORE = "Load 50 more";
const COUNTED: Record<"people" | "conversations" | GroupBy, [string, string]> = {
  people: ["agents and people", "agents and people"], conversations: ["conversation", "conversations"], sponsor: ["sponsor", "sponsors"], swarm: ["swarm", "swarms"],
};
// footWords says how many rows are loaded of how many. A search does not
// know its total, which is then null. kind names the one user of a list.
export function footWords(what: keyof typeof COUNTED, n: number, total: number | null, kind: string | undefined): string {
  const all = total === null ? n : Math.max(total, n);
  if (what === "people" && all === 1 && kind && KIND[kind]) return "1 " + kind;
  return (n < all ? nfmt(n) + " of " : "") + nfmt(all) + " " + COUNTED[what][all === 1 ? 0 : 1];
}

export const INDEXING = "Straza is still reading older tool calls. The numbers of denied calls and approvals can still grow.";
// missingLine names the columns that the reader's role leaves out.
export const missingLine = (r: Rights) => [
  !r.audit && needsArea("Denied calls and approvals are", "audit"),
  !r.sessions && needsArea("Machines and folders are", "sessions"),
  !r.identity && needsArea("Sponsors and swarms are", "identity"),
].filter(Boolean).join(" ");

export const NOTHING = "Nothing is recorded yet. A policy with recording turned on starts it.";
export const OPEN_POLICIES = "Open policies";
export const NO_MATCH = "No conversation matches these filters.";
export const NOBODY = "Nobody matches these filters.";
export const NO_TEXT = "No conversation in these days and filters holds this text.";
export const NO_NAME = "Nobody in these days and filters has this name.";
export const searchInstead = (name: string) => "Search the conversations for “" + name + "”";
export const SUBJECT_TALKS = "The recorded conversations";
export const SUBJECT_PEOPLE = "The agents and people";
export const SUBJECT_GROUPS = "The groups of this list";

export const RELOAD = "Reload";
export const MORE = "More";
export const FIND_EXACT = "Find an exact value";
export const EXACT_TAG = "Exact value";
export const EXACT_FIELD = "Value";
export const SEARCH = "Search";
export const OPEN_BY_ID = "Open a session by its id";
export const SESSION_ID = "Session id";
export const OPEN = "Open";
export const TYPE_ID = "Type the id of a session.";

// agoShort reads a past stamp in a cell: "21 min ago", "3 h ago", "4 days ago".
export function agoShort(iso: string): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return iso;
  const min = Math.floor((Date.now() - t) / 60000);
  if (min < 1) return "just now";
  if (min < 60) return min + " min ago";
  if (min < 1440) return Math.floor(min / 60) + " h ago";
  const days = Math.floor(min / 1440);
  return days === 1 ? "1 day ago" : days + " days ago";
}

// lastWord is agoShort for a conversation: from a day on it names the day and
// the time, since two conversations of one day are told apart by their time.
export function lastWord(iso: string): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t) || Date.now() - t < 86400000) return agoShort(iso);
  const clock = " " + absTime(iso).slice(11, 16);
  if (dayOf(iso) === dayOf(new Date(Date.now() - 86400000).toISOString())) return "Yesterday" + clock;
  const [, month, day] = dayOf(iso).split("-").map(Number);
  return day + " " + MONTHS[month - 1] + clock;
}
