// The facts the Audit record sheet shows of a record. FACTS is one ordered
// table: each entry names a data member, its label, the group of records it
// belongs to and, where a member means different things, the actions or
// events it applies to. A member that is absent or empty draws nothing. A
// name, an id or a count reads as recorded. An enum value reads as the wire
// writes it, unless the console already has a word for exactly that value.
import { coversOf } from "./access-covers";
import { coversText } from "./access-object-words";
import type { CoversLine } from "./api";
import { ACTOR_BY_ORIGIN, LOSS_EVENTS, type parseCE, whyOf } from "./audit-words";
import { CHANGE_WORD } from "./chip-words";
import { ITEM_KIND } from "./drafts-words";
import { recordedFiles } from "./file-words";
import { kindWord } from "./user-words";
import { absTime } from "./words";

type CE = NonNullable<ReturnType<typeof parseCE>>;
type Data = Record<string, unknown>;

// FactGroup is the group a record's facts come from: a decision of a call,
// a call that decided nothing, such as a call's end, a record of lost audit
// records, a sign-in or a session's end, an approval, a sentinel
// verdict, and every admin, identity, revocation, server and policy record.
export type FactGroup = "decision" | "call" | "loss" | "authn" | "approval" | "sentinel" | "admin";

// FactDraw is how the sheet draws a fact's values: a pill for a name, an id
// or a count, a tag for an enum value, words for somebody's own words, and
// one line for each item of a list.
export type FactDraw = "pill" | "tag" | "words" | "lines";

export type Fact = { label: string; values: string[]; draw: FactDraw };

type Entry = { group: FactGroup; key: string; label: string; when?: (d: Data) => boolean; draw?: FactDraw; read?: (v: unknown, d: Data) => string[] };

const spaced = (s: string) => s.replace(/[-_]/g, " ");

// plain reads a value or a list of them as their texts, dropping what is
// empty or not a string or a number.
const plain = (v: unknown) => (Array.isArray(v) ? v : [v]).filter((x) => typeof x === "string" || typeof x === "number").map(String).filter(Boolean);
const time = (v: unknown) => plain(v).map(absTime);
const bytes = (v: unknown) => (typeof v === "number" ? [v.toLocaleString("en-US") + " bytes"] : []);
const count = (v: unknown) => (Array.isArray(v) ? [String(v.length)] : []);
const origins = (v: unknown) => plain(v).map((o) => ACTOR_BY_ORIGIN[o] || o);
// credential is the row a gateway call ran on, with the id of its owner
// when the record names one, as on a sponsor's row.
const credential = (v: unknown, d: Data) => {
  const source = plain(v).map((s) => s.replace(/_/g, " "));
  return source.length ? [...source, ...plain(d.credentialOwner)] : [];
};
// kinds reads a user's kind in the console's word for a person and an AI
// agent.
const kinds = (v: unknown) => plain(v).map((k) => (k === "human" || k === "nhi" ? kindWord({ kind: k }) : k));
// covers reads an access row's covers line: every object, or the values.
const covers = (v: unknown) => {
  const c = v && typeof v === "object" ? coversOf(v as CoversLine) : undefined;
  return !c ? [] : "objects" in c ? c.objects.map((o) => o.value) : [coversText(c)];
};
// items reads a draft's items, one line each: the kind, the name and what
// the item does to it.
const OP_WORD: Record<string, string> = { remove: CHANGE_WORD.removed, off: CHANGE_WORD.off };
const ITEM_WORD: Record<string, string> = ITEM_KIND;
const items = (v: unknown) => (Array.isArray(v) ? v : []).filter((it): it is Data => !!it && typeof it === "object").map((it) => {
  const kind = String(it.kind || ""), op = String(it.op || "");
  return [ITEM_WORD[kind] || kind, String(it.name || ""), OP_WORD[op] || op].filter(Boolean).join(" ");
}).filter(Boolean);
// TABLE_WORD is the console's word for the rows of a table. A table that is
// not here reads by its name. The console has no word for some, and
// conversations is one of those, because it holds a summary of each recorded
// conversation and not the text.
const TABLE_WORD: Record<string, string> = {
  apps: "MCP servers", roles: "Roles", role_assignments: "Role assignments", role_implications: "Included roles",
  tool_bindings: "Access rows", credentials: "Secrets and connections", objects: "Objects", object_lists: "Object lists",
  devices: "Machines", approver_devices: "Approver phones and browsers",
};
// removed reads the rows a database step removed, one line for each table.
const removed = (v: unknown) => (v && typeof v === "object" ? Object.entries(v).map(([table, n]) => (TABLE_WORD[table] || table) + ": " + String(n)) : []);
const yes = (v: unknown) => (v === true ? ["yes"] : []);
// persons names the people whose text a list handed out, and somebody who
// has no name any more by their id. The first PERSONS_SHOWN stand in the
// sheet, and all of them in the record's JSON.
const PERSONS_SHOWN = 10;
const persons = (v: unknown, d: Data) => {
  const names = Array.isArray(d.usernames) ? d.usernames : [];
  const all = (Array.isArray(v) ? v : []).map((id, i) => String(names[i] || id));
  return all.length > PERSONS_SHOWN ? [...all.slice(0, PERSONS_SHOWN), "and " + (all.length - PERSONS_SHOWN) + " more"] : all;
};

const onEvent = (...events: string[]) => (d: Data) => events.includes(String(d.event || ""));
// onAction matches an action by its name, or by its namespace when the
// name ends in a dot.
const onAction = (...actions: string[]) => (d: Data) => actions.some((a) => (a.endsWith(".") ? String(d.action || "").startsWith(a) : d.action === a));

// FACTS is every fact in the order the sheet shows it. Within a group the
// first entry that applies to a member is the one that draws it.
export const FACTS: Entry[] = [
  { group: "decision", key: "role", label: "Role" },
  { group: "decision", key: "rolesChecked", label: "Roles checked" },
  { group: "decision", key: "credentialSource", label: "Credential", read: credential },
  { group: "decision", key: "harness", label: "Harness" },
  { group: "decision", key: "agentType", label: "Subagent" },
  { group: "decision", key: "grant.op", label: "Grant", draw: "tag" },
  { group: "decision", key: "grant.exp", label: "Expires", read: time },
  { group: "decision", key: "app", label: "Server", when: onEvent("tools.list", "resources.list", "resources.read") },
  { group: "decision", key: "count", label: "Tools", when: onEvent("tools.list") },
  { group: "decision", key: "count", label: "Views", when: onEvent("resources.list") },
  { group: "decision", key: "uri", label: "View" },
  { group: "decision", key: "argumentsSize", label: "Arguments", read: bytes },
  { group: "decision", key: "files", label: "Files", draw: "lines", read: recordedFiles },

  { group: "call", key: "role", label: "Role" },

  { group: "loss", key: "droppedRecords", label: "Dropped" },
  { group: "loss", key: "oversizeRecords", label: "Oversize" },
  { group: "loss", key: "evictedRecords", label: "Evicted" },
  { group: "loss", key: "refusedCalls", label: "Refused calls" },
  { group: "loss", key: "unwrittenRecords", label: "Unwritten" },
  { group: "loss", key: "firstDrop", label: "First", read: time },
  { group: "loss", key: "lastDrop", label: "Last", read: time },
  { group: "loss", key: "refusedRecords", label: "Refused" },
  { group: "loss", key: "namedSession", label: "Named session" },
  { group: "loss", key: "firstRecord", label: "First record" },

  { group: "authn", key: "outcome", label: "Outcome", draw: "tag" },
  { group: "authn", key: "via", label: "Sign-in", draw: "tag" },
  { group: "authn", key: "sourceIp", label: "Address" },
  { group: "authn", key: "userAgent", label: "Client" },
  { group: "authn", key: "harness", label: "Harness" },
  { group: "authn", key: "device", label: "Device" },
  { group: "authn", key: "approvalId", label: "Request" },

  { group: "approval", key: "justification", label: "Justification", draw: "words" },
  { group: "approval", key: "set", label: "Policy" },
  { group: "approval", key: "channel", label: "Channel", draw: "tag" },
  { group: "approval", key: "decidedDeviceId", label: "Signed with" },
  { group: "approval", key: "triedBy", label: "Tried by" },
  { group: "approval", key: "verdict", label: "Tried", draw: "tag" },
  { group: "approval", key: "approvalId", label: "Request" },
  { group: "approval", key: "consumedAt", label: "Used", read: time },

  { group: "sentinel", key: "window", label: "Window" },
  { group: "sentinel", key: "evidence", label: "Evidence", read: count },

  { group: "admin", key: "changed", label: "Changed", read: (v) => plain(v).map(spaced) },
  { group: "admin", key: "role", label: "Role" },
  { group: "admin", key: "group", label: "Group" },
  { group: "admin", key: "name", label: "Policy", when: onAction("policy.") },
  { group: "admin", key: "name", label: "Name" },
  { group: "admin", key: "description", label: "Description" },
  { group: "admin", key: "origin", label: "Origin", read: origins },
  { group: "admin", key: "route", label: "Route" },
  { group: "admin", key: "actorVia", label: "Via", draw: "tag" },
  { group: "admin", key: "app", label: "Server" },
  { group: "admin", key: "status", label: "Status", draw: "tag" },
  { group: "admin", key: "runtime", label: "Runtime", draw: "tag" },
  { group: "admin", key: "adminRole", label: "Admin role" },
  { group: "admin", key: "connectionsRemoved", label: "Connections removed", when: onAction("apps.remove") },
  { group: "admin", key: "tools", label: "Tools" },
  { group: "admin", key: "covers", label: "Covers", read: covers },
  { group: "admin", key: "scope", label: "Scope", draw: "tag" },
  { group: "admin", key: "implies", label: "Includes" },
  { group: "admin", key: "priority", label: "Priority" },
  { group: "admin", key: "snapshot", label: "Version" },
  { group: "admin", key: "draft", label: "Draft" },
  { group: "admin", key: "items", label: "Items", draw: "lines", read: items },
  { group: "admin", key: "proposer", label: "Proposed by" },
  { group: "admin", key: "client", label: "Client" },
  { group: "admin", key: "closedBy", label: "Closed by" },
  { group: "admin", key: "refused", label: "Refused", draw: "tag", when: onAction("draft.check") },
  { group: "admin", key: "risks", label: "Risks", draw: "tag", when: onAction("draft.check") },
  { group: "admin", key: "purpose", label: "Purpose", draw: "tag" },
  { group: "admin", key: "kid", label: "Key" },
  { group: "admin", key: "previous_kid", label: "Replaced" },
  { group: "admin", key: "kind", label: "Kind", draw: "tag", read: kinds },
  { group: "admin", key: "sessionsRevoked", label: "Sessions ended" },
  { group: "admin", key: "count", label: "Sessions ended", when: onAction("sessions.bulk-revoke") },
  { group: "admin", key: "heldBy", label: "Held by", draw: "tag", read: origins },
  { group: "admin", key: "fingerprint", label: "Fingerprint" },
  { group: "admin", key: "channel", label: "Channel", draw: "tag" },
  { group: "admin", key: "platform", label: "Platform", draw: "tag" },
  { group: "admin", key: "appBuild", label: "App build" },
  { group: "admin", key: "previousAppBuild", label: "Previous build" },
  { group: "admin", key: "state", label: "State", draw: "tag", when: onAction("approver.enroll") },
  { group: "admin", key: "byName", label: "Answered on", when: onAction("approver.allow") },
  { group: "admin", key: "decision", label: "Answer", draw: "tag", when: onAction("approver.allow") },
  { group: "admin", key: "custody", label: "Custody", draw: "tag" },
  { group: "admin", key: "signIn", label: "Sign-in", draw: "tag" },
  { group: "admin", key: "httpStatus", label: "HTTP status" },
  { group: "admin", key: "code", label: "Code", draw: "tag" },
  { group: "admin", key: "scimType", label: "SCIM error", draw: "tag" },
  { group: "admin", key: "outcome", label: "Outcome", draw: "tag" },
  { group: "admin", key: "count", label: "Objects", when: onAction("apps.objects.list") },
  { group: "admin", key: "joined", label: "Joined", when: onAction("apps.objects.list") },
  { group: "admin", key: "left", label: "Left", when: onAction("apps.objects.list") },
  { group: "admin", key: "removals", label: "Removals" },
  { group: "admin", key: "holders", label: "Holders" },
  { group: "admin", key: "sponsor", label: "Sponsor" },
  { group: "admin", key: "sink", label: "Sink", when: onAction("sink.replay") },
  { group: "admin", key: "replayed", label: "Replayed", when: onAction("sink.replay") },
  { group: "admin", key: "remaining", label: "Remaining", when: onAction("sink.replay") },
  { group: "admin", key: "rows", label: "Rows", when: onAction("transcripts.list") },
  { group: "admin", key: "searched", label: "Search", when: onAction("transcripts.list"), read: yes },
  // A read limited to one person leads with that person already.
  { group: "admin", key: "users", label: "Persons", when: (d) => d.action === "transcripts.list" && !d.user, read: persons },
  { group: "admin", key: "from", label: "From migration", when: onAction("database.step-down") },
  { group: "admin", key: "to", label: "To migration", when: onAction("database.step-down") },
  { group: "admin", key: "removed", label: "Rows removed", draw: "lines", when: onAction("database.step-down"), read: removed },
  { group: "admin", key: "apps", label: "Servers", when: onAction("database.step-down") },
  { group: "admin", key: "roles", label: "Roles", when: onAction("database.step-down") },
  { group: "admin", key: "approvals", label: "Ended requests", when: onAction("database.step-down") },
  { group: "admin", key: "target", label: "Target" },
];

// factGroup answers the group of a record's facts, and null for a record
// that does not parse or a recorded prompt or reply, which names none.
export function factGroup(ce: CE | null): FactGroup | null {
  if (!ce) return null;
  const t = ce.type || "";
  if (t === "straza.audit.tool" || t === "straza.audit.mcp") return whyOf(ce) ? "decision" : LOSS_EVENTS.includes(ce.data?.event) ? "loss" : "call";
  if (t === "straza.audit.prompt" || t === "straza.audit.reply") return null;
  return t === "straza.audit.authn" ? "authn" : t === "straza.audit.approval" ? "approval" : t === "straza.audit.sentinel" ? "sentinel" : "admin";
}

// valueAt reads a member, or a member of a member by a dotted key.
const valueAt = (d: Data, key: string): unknown => key.split(".").reduce<unknown>((v, k) => (v && typeof v === "object" ? (v as Data)[k] : undefined), d);

// recordFacts reads a record's facts in FACTS order. who is what the server
// sent beside the record: about, its name for the user an admin record was
// about, and username, the Who. An admin record leads with that user,
// because its Who is the actor: the name the server resolved, else the
// record's username, else the Who when the actor acted on itself, else the
// user id. On a read of recorded text that user is the person who said it.
export function recordFacts(ce: CE | null, who: { about: string; username: string }): Fact[] {
  const group = factGroup(ce);
  if (!ce || !group) return [];
  const d = ce.data || {};
  const drawn = new Set<string>();
  const facts: Fact[] = [];
  for (const e of FACTS) {
    if (e.group !== group || drawn.has(e.key) || (e.when && !e.when(d))) continue;
    drawn.add(e.key);
    const values = (e.read || plain)(valueAt(d, e.key), d);
    if (values.length) facts.push({ label: e.label, values, draw: e.draw || "pill" });
  }
  if (ce.type !== "straza.audit.admin") return facts;
  const self = d.user && d.user === d.actorId ? who.username : "";
  const user = [who.about, d.username, self, d.user].find((v) => typeof v === "string" && v);
  const label = onAction("transcripts.")(d) ? "Person" : "User";
  return user ? [{ label, values: [String(user)], draw: "pill" }, ...facts] : facts;
}

// recordDetail is the detail an admin record carries beside its reason,
// such as why a recheck found a server degraded, and "" for any other.
export const recordDetail = (ce: CE | null) => (factGroup(ce) === "admin" && typeof ce?.data?.detail === "string" ? ce.data.detail : "");
