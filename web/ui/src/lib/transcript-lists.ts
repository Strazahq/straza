// The lists of the Transcripts screen without their drawing: what the person
// set, the question that asks of strazad, where a row leads, and which
// columns a role sees. Every function is pure.
import type { ConversationFilter, ConversationGroup, Had, UserSort, ValueField } from "./conversations";
import { EXACT_TAG, FIELD_WORD, noneWord, valueWord } from "./transcript-list-words";
import { shortHash } from "./session-words";
import type { Zone } from "./timezone";

// Rights are the admin areas that open parts of the lists.
export type Rights = { audit: boolean; sessions: boolean; identity: boolean; policies: boolean };
export const rightsOf = (areas: Record<string, boolean> | null): Rights => ({
  audit: !areas || !!areas.audit,
  sessions: !areas || !!areas.sessions,
  identity: !areas || !!areas.identity,
  policies: !areas || !!areas.policy,
});

// Days are how far back the lists go. 0 is as far as something is stored.
export type Days = 0 | 1 | 7 | 30;
export type GroupBy = "sponsor" | "swarm";
export type FieldKey = "kind" | ValueField;
type Order = "asc" | "desc";

// Fields are the values picked under Filter. none names what the agents and
// services must not have: sponsor, swarm, or both with a comma between.
export type Fields = Partial<Record<FieldKey, string>> & { none?: string };

// lacks says whether the filter asks for the users without a field, and
// withNone sets or clears that, with the two words always in one order.
export const lacks = (f: Fields, key: FieldKey) => (f.none || "").split(",").includes(key);
function withNone(f: Fields, key: FieldKey, on: boolean): Fields {
  const { none: _, ...rest } = f;
  const none = (["sponsor", "swarm"] as const).filter((g) => (g === key ? on : lacks(f, g))).join(",");
  return none ? { ...rest, none } : rest;
}

// View is what the person set on the lists, or on the page of one user,
// whose id is then in user. typed is the text in the search field and text
// the one that was asked: a name on Agents and people, and a text of the
// turns on Conversations. hash is an exact value, as its hash.
export type View = {
  user: string;
  tab: "people" | "conversations";
  days: Days;
  had: Had;
  fields: Fields;
  by: "" | GroupBy;
  sort: UserSort;
  sortOrder: Order;
  order: Order;
  typed: string;
  text: string;
  hash: string;
};

export const startView = (rights: Rights): View => ({
  user: "", tab: "people", days: 7, had: "", fields: {}, by: "", sort: rights.audit ? "denied" : "last", sortOrder: "desc", order: "desc", typed: "", text: "", hash: "",
});

// PAGE is how many rows one read of a list answers.
export const PAGE = 50;

// ASKED are the fields that a question to strazad names, in one order, so
// that two equal views ask with the same words.
const ASKED = ["kind", "sponsor", "swarm", "none", "harness", "host", "folder"] as const;

function filterOf(v: View, since: string): ConversationFilter {
  const f: Record<string, string> = { since };
  if (v.user) f.user = v.user;
  for (const k of ASKED) if (v.fields[k]) f[k] = v.fields[k] as string;
  if (v.had) f.had = v.had;
  return f;
}

export type Question =
  | { list: "users"; query: ConversationFilter & { name?: string; sort: UserSort; order: Order; limit: number } }
  | { list: "groups"; by: GroupBy; query: ConversationFilter & { name?: string } }
  | { list: "conversations"; query: ConversationFilter & { q?: string; hash?: string; order?: Order; limit: number } };

// questionOf is the read a view needs. A group counts all of its users, so
// the segment that the groups do not show is left out. A search has one
// order, the newest hit first, and strazad refuses it with another.
export function questionOf(v: View, since: string): Question {
  if (v.tab === "conversations") {
    const search = v.hash ? { hash: v.hash } : v.text ? { q: v.text } : { order: v.order };
    return { list: "conversations", query: { ...filterOf(v, since), ...search, limit: PAGE } };
  }
  const name = v.text ? { name: v.text } : {};
  if (v.by) return { list: "groups", by: v.by, query: { ...filterOf({ ...v, had: "" }, since), ...name } };
  return { list: "users", query: { ...filterOf(v, since), ...name, sort: v.sort, order: v.sortOrder, limit: PAGE } };
}

// keyOf names the question of a view. The time that the days start at moves
// with every read, so the key holds the days in its place, and the zone for
// Today, which starts at that zone's midnight.
const daysKey = (v: View, zone: Zone) => v.days + (v.days === 1 ? zone : "");
export const keyOf = (v: View, zone: Zone) => JSON.stringify(questionOf(v, daysKey(v, zone)));

// totalsFilter is the filter of the numbers on the two tabs, which hold for
// every segment and every search. totalsKey names it as keyOf does.
export const totalsFilter = (v: View, since: string) => filterOf({ ...v, user: "", had: "" }, since);
export const totalsKey = (v: View, zone: Zone) => JSON.stringify(totalsFilter(v, daysKey(v, zone)));

// valuesFilter is the filter under which the values of a field are listed:
// everything that is set but the field itself.
export function valuesFilter(v: View, field: ValueField, since: string): ConversationFilter {
  return filterOf({ ...v, fields: withNone({ ...v.fields, [field]: undefined }, field, false) }, since);
}

// ROUND_MS is the time in which strazad writes one audit record of a read for
// the same request.
const ROUND_MS = 600000;

// sinceOf is the first moment of the days: midnight for Today, in the zone
// that the console shows, and whole days back from the last full ten minutes
// for the others, so that a view loaded again sends the same request. The
// start is never later than the days asked for. All days have none, and the
// answer is "".
export function sinceOf(days: Days, now: number, zone: Zone): string {
  if (days === 0) return "";
  const d = new Date(now);
  if (days > 1) return new Date(now - (now % ROUND_MS) - days * 86400000).toISOString();
  return new Date(zone === "utc" ? Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate()) : new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()).toISOString();
}

export const setDays = (v: View, days: Days): View => ({ ...v, days });
export const setGroup = (v: View, by: View["by"]): View => ({ ...v, by });
export const clearSearch = (v: View): View => ({ ...v, typed: "", text: "", hash: "" });
export const clearFields = (v: View): View => ({ ...v, fields: {} });
// showTab keeps what narrows the lists. A name is no text of a turn, so a
// change of the tab drops the search.
export const showTab = (v: View, tab: View["tab"]): View => (v.tab === tab ? v : { ...clearSearch(v), tab });
export const turnOrder = (v: View): View => ({ ...v, order: v.order === "desc" ? "asc" : "desc" });

// sortBy sorts the people by a column: names from A, numbers and times from
// the top, and the other way round on the column that is sorted already.
export function sortBy(v: View, sort: UserSort): View {
  if (v.sort === sort) return { ...v, sortOrder: v.sortOrder === "desc" ? "asc" : "desc" };
  return { ...v, sort, sortOrder: sort === "name" || sort === "sponsor" ? "asc" : "desc" };
}

const isGroup = (k: FieldKey): k is GroupBy => k === "sponsor" || k === "swarm";

// pickField sets a filter, or takes it off when the value is set already.
// null asks for the agents and services that have no value.
export function pickField(v: View, key: FieldKey, value: string | null): View {
  const was = value === null ? lacks(v.fields, key) : v.fields[key] === value;
  const fields = withNone(v.fields, key, !was && value === null);
  delete fields[key];
  if (!was && value !== null) fields[key] = value;
  return { ...v, fields };
}

// personView is the page of one user, opened from a list. The days and the
// filters that narrow the conversations go along, so the page shows the
// conversations that the row counted. Who the user is needs no filter there.
export function personView(user: string, from: View | null, had: Had): View {
  const { harness, host, folder } = from?.fields || {};
  const fields: Fields = {};
  if (harness) fields.harness = harness;
  if (host) fields.host = host;
  if (folder) fields.folder = folder;
  return { user, tab: "conversations", days: from?.days ?? 7, had, fields, by: "", sort: "last", sortOrder: "desc", order: "desc", typed: "", text: "", hash: "" };
}

// groupView opens a group as the list of its users. The users without a
// sponsor or a swarm come as one group for each kind, so the kind goes along.
export function groupView(v: View, g: Pick<ConversationGroup, "name" | "kind">, had: Had): View {
  const by = v.by as GroupBy;
  if (g.name) return { ...v, by: "", had, fields: { ...v.fields, [by]: g.name } };
  return { ...v, by: "", had, fields: withNone({ ...v.fields, kind: g.kind }, by, g.kind !== "person") };
}

// fieldsFor are the filters a role may use. The page of one user keeps the
// two that tell that user's conversations apart.
export function fieldsFor(rights: Rights, person: boolean): FieldKey[] {
  const where: FieldKey[] = rights.sessions ? ["host", "folder"] : [];
  if (person) return where;
  return ["kind", ...(rights.identity ? ["sponsor", "swarm"] as FieldKey[] : []), "harness", ...where];
}

// Tag is one filter that holds, shown under the bar.
export type Tag = { key: FieldKey | "hash"; label: string; value: string };
export function tagsOf(v: View): Tag[] {
  const out: Tag[] = v.hash ? [{ key: "hash", label: EXACT_TAG, value: shortHash(v.hash) }] : [];
  for (const key of ["kind", "sponsor", "swarm", "harness", "host", "folder"] as FieldKey[]) {
    const value = v.fields[key];
    if (value) out.push({ key, label: FIELD_WORD[key], value: valueWord(key, value) });
    else if (isGroup(key) && lacks(v.fields, key)) out.push({ key, label: FIELD_WORD[key], value: noneWord(key) });
  }
  return out;
}

// Column is one column of a table. The one without a width takes the rest.
// end sets numbers to the right, and gap is the wider space before a time
// that follows them. A width holds the widest text of its column and the
// head with its sort arrow, such as "Yesterday 23:08" or "Needed approval".
export type Column = { id: string; width?: number; end?: boolean; gap?: boolean };
const cols = (...l: (Column | false)[]) => l.filter((c): c is Column => !!c);

export const peopleColumns = (r: Rights, narrow: boolean) => cols(
  { id: "name", width: 228 },
  r.identity && !narrow && { id: "sponsor", width: 94 },
  r.sessions && { id: "machine", width: narrow ? 126 : 134 },
  { id: "latest" },
  { id: "conversations", width: 130, end: true },
  r.audit && { id: "denied", width: 86, end: true },
  r.audit && { id: "approvals", width: 146, end: true },
  { id: "last", width: 124, gap: true },
);

export const talkColumns = (r: Rights, narrow: boolean, person: boolean) => cols(
  { id: "question" },
  !person && { id: "who", width: 206 },
  r.sessions && { id: "machine", width: person ? 134 : 122 },
  r.sessions && { id: "folder", width: person ? 134 : 126 },
  !person && !narrow && { id: "harness", width: 116 },
  person && r.audit && { id: "calls", width: 80, end: true },
  r.audit && { id: "result", width: 118 },
  { id: "last", width: 148, gap: true },
);

export const groupColumns = (r: Rights, narrow: boolean) => {
  const width = narrow ? 152 : 186;
  return cols(
    { id: "group" }, { id: "users", width, end: true }, { id: "live", width, end: true }, { id: "conversations", width, end: true },
    r.audit && { id: "denied", width, end: true }, r.audit && { id: "approvals", width, end: true },
  );
};

// hits splits a line at every place that holds q, whatever its case, and
// says which parts match. It compares letter by letter, because a lowered
// line can be longer than the line itself.
export function hits(line: string, q: string): [string, boolean][] {
  const chars = Array.from(line);
  const low = chars.map((c) => c.toLowerCase());
  // endAt is where the match that starts at i ends, or 0 for no match there.
  const endAt = (i: number) => {
    let rest = q.toLowerCase();
    let j = i;
    while (rest && j < low.length && rest.startsWith(low[j])) rest = rest.slice(low[j++].length);
    return q && !rest ? j : 0;
  };
  const out: [string, boolean][] = [];
  let from = 0;
  for (let i = 0; i < chars.length;) {
    const end = endAt(i);
    if (!end) { i++; continue; }
    if (i > from) out.push([chars.slice(from, i).join(""), false]);
    out.push([chars.slice(i, end).join(""), true]);
    i = from = end;
  }
  if (from < chars.length || !out.length) out.push([chars.slice(from).join(""), false]);
  return out;
}
