// A recorded conversation as the reader draws it: questions, the work after
// each, and the answers. Every function is pure over the turns and the audit
// records read so far, so the suite pins the reading as a table.
import type { AuditRow } from "./api";
import { parseCE } from "./audit-words";
import type { Turn } from "./conversations";
import { type ActivityCall, sessionActivity } from "./session-activity";
import { cutID } from "./session-words";
import { dayOf } from "./words";

// Act is one tool call. The outcome none of a session's page is a denied
// call here. line is the sentence under a denied or held call, note the
// policy rule or the role behind the decision, and waited what it is on a
// session's page.
export type Act = { seq: number; time: string; record: AuditRow; call: ActivityCall; outcome: "allowed" | "approval" | "denied"; line: string; note: string; waited: number | null };

// SessionStart is where the next session of the conversation starts.
export type SessionStart = { id: string; at: string; dayChanged: boolean };

// Reply is a recorded reply. notes is what the agent wrote before its
// answer, while it worked, and "" when the reply is not split.
export type Reply = { turn: Turn; notes: string; answer: string };

// Exchange is a question, the work after it and the replies. question is
// null for what stands before the first question. at is the time over the
// question. opens are the sessions that start with this exchange and within
// those that start after its question. working says that the answer is still
// to come. key holds while more of the conversation is read.
export type Exchange = {
  key: string;
  question: Turn | null;
  at: string;
  opens: SessionStart[];
  acts: Act[];
  subs: Subagent[];
  within: SessionStart[];
  replies: Reply[];
  working: boolean;
};

// Subagent is the work of one subagent. order is the task it was given, ""
// when none is recorded, and running says that its report is still to come.
export type Subagent = { key: string; name: string; order: string; from: string; to: string; running: boolean; denied: number; held: number; exchanges: Exchange[] };

export type ReaderModel = { exchanges: Exchange[]; subs: Map<string, Subagent> };

// ReaderInput is what is read so far. whole says that no later page is
// left, so only then does a missing end mean that something still runs.
export type ReaderInput = { turns: Turn[]; records: AuditRow[]; live: boolean; whole: boolean };

const str = (v: unknown) => (typeof v === "string" ? v : "");

// stampOf is a time in milliseconds with its microseconds kept as a
// fraction, since a reply and the next question can share a millisecond.
function stampOf(iso: string): number {
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return 0;
  const digits = /\.\d{3}(\d{1,3})/.exec(iso);
  return ms + (digits ? Number(digits[1].padEnd(3, "0")) / 1000 : 0);
}

// Facts are what the model reads of a record beside its call.
type Facts = { session: string; agentID: string; agentType: string; at: number };
const FACTS = new WeakMap<AuditRow, Facts>();

function factsOf(r: AuditRow): Facts {
  let f = FACTS.get(r);
  if (!f) {
    const ce = parseCE(r.ce);
    const data = (ce && ce.data) || {};
    f = { session: str(data.session), agentID: str(data.agentId), agentType: str(data.agentType), at: stampOf(r.at || str(ce && ce.time)) };
    FACTS.set(r, f);
  }
  return f;
}

// actsOf reads the records into calls, each session on its own, so that an
// approval pairs with its call as it does on the session's page.
function actsOf(records: AuditRow[], whole: boolean): Act[] {
  const sessions = new Map<string, AuditRow[]>();
  for (const r of records) {
    const id = factsOf(r).session;
    const mine = sessions.get(id);
    if (mine) mine.push(r); else sessions.set(id, [r]);
  }
  const out: Act[] = [];
  for (const [id, mine] of sessions) {
    for (const r of sessionActivity(mine, null, id)) {
      out.push({
        seq: r.seq, time: r.time, record: r.record, call: r.call,
        outcome: r.outcome === "none" ? "denied" : r.outcome,
        // Until the last page is read, the answer can stand on a later one.
        line: r.waiting && !whole ? "" : r.line,
        note: r.note, waited: r.waited,
      });
    }
  }
  return out;
}

// splitAnswer cuts a reply at place, which counts the bytes of its UTF-8
// form, into the notes and the answer. A place outside the text or inside a
// character is no place.
export function splitAnswer(text: string, place: number | undefined): [string, string] {
  if (!place || place < 0) return ["", text];
  let bytes = 0;
  let i = 0;
  while (i < text.length && bytes < place) {
    const c = text.codePointAt(i)!;
    bytes += c < 0x80 ? 1 : c < 0x800 ? 2 : c < 0x10000 ? 3 : 4;
    i += c < 0x10000 ? 1 : 2;
  }
  return bytes === place && i < text.length ? [text.slice(0, i), text.slice(i)] : ["", text];
}

// Item is a turn or a call on the one line of time.
type Item = { at: number; iso: string; agent: string; name: string; session: string; turn?: Turn; act?: Act };

const order = (a: Item, b: Item) => a.at - b.at ||
  (a.turn && b.turn ? (a.turn.id < b.turn.id ? -1 : a.turn.id > b.turn.id ? 1 : 0) : a.act && b.act ? a.act.seq - b.act.seq : 0);

// exchangesOf builds the exchanges of one agent from its own items, in the
// order of time. The task of a subagent is recorded when it stops, before
// its first report, so with task the first question stands over all that
// came before it, unless a reply did.
function exchangesOf(items: Item[], agent: string, task: boolean): { list: Exchange[]; at: (stamp: number) => Exchange } {
  const list: Exchange[] = [];
  const starts: number[] = [];
  const open = (key: string, question: Turn | null, iso: string, start: number, first = false) => {
    const e: Exchange = { key: agent + "/" + key, question, at: iso, opens: [], acts: [], subs: [], within: [], replies: [], working: false };
    if (first) { list.unshift(e); starts.unshift(start); } else { list.push(e); starts.push(start); }
    return e;
  };
  const prompt = items.find((i) => i.turn?.kind === "prompt");
  const early = task && !!prompt && !items.some((i) => i.turn && i.turn.kind !== "prompt" && order(i, prompt) < 0);
  if (early) open(prompt.turn!.id, prompt.turn!, items[0].iso, items[0].at);
  for (const i of items) {
    if (i.turn?.kind === "prompt" && !(early && i === prompt)) open(i.turn.id, i.turn, i.iso, i.at);
  }
  // at is the exchange that ran at a time: the last one that had started,
  // or the one without a question before the first.
  const at = (stamp: number) => {
    let lo = 0;
    let hi = starts.length;
    while (lo < hi) { const mid = (lo + hi) >> 1; if (starts[mid] <= stamp) lo = mid + 1; else hi = mid; }
    return lo > 0 ? list[lo - 1] : open("start", null, "", -Infinity, true);
  };
  // Two turns of one stamp keep the order of their ids, so a reply goes by
  // the question before it and not by the clock.
  let last: Exchange | null = early ? list[0] : null;
  const byQuestion = new Map(list.map((e) => [e.question, e]));
  for (const i of items) {
    if (i.act) at(i.at).acts.push(i.act);
    if (!i.turn) continue;
    if (i.turn.kind === "prompt") { last = byQuestion.get(i.turn)!; continue; }
    const [notes, answer] = splitAnswer(i.turn.content, i.turn.answer_at);
    (last || at(-Infinity)).replies.push({ turn: i.turn, notes, answer });
  }
  return { list, at };
}

// agentsOf answers the key of the subagent that a turn or a call belongs
// to, "" for the main agent. A subagent goes by its id. A turn recorded
// before the turns kept that id names the type alone, while the records of
// the calls always carried both. So where a session holds such a turn, all
// that this type said and did in the session is one subagent, keyed by the
// type. The texts of several cannot be told apart, and nothing guesses. The
// key moves from the id to the type once the page with such a turn is read.
function agentsOf(turns: Turn[]): (session: string, id: string, type: string) => string {
  const byType = (session: string, type: string) => "type:" + session + "/" + type;
  const old = new Set(turns.filter((t) => t.agent_type && !t.agent_id).map((t) => byType(t.session_id, t.agent_type!)));
  return (session, id, type) => (type && (!id || old.has(byType(session, type))) ? byType(session, type) : id ? "id:" + id : "");
}

// buildReader reads the turns and the records into the exchanges of the
// main agent, each with the subagents that started in it.
export function buildReader({ turns, records, live, whole }: ReaderInput): ReaderModel {
  const agentOf = agentsOf(turns);
  const items: Item[] = turns.map((t) => {
    const [id, type] = [t.agent_id || "", t.agent_type || ""];
    return { at: stampOf(t.at), iso: t.at, agent: agentOf(t.session_id, id, type), name: type || cutID(id), session: t.session_id, turn: t };
  });
  for (const act of actsOf(records, whole)) {
    const f = factsOf(act.record);
    items.push({ at: f.at, iso: act.time, agent: agentOf(f.session, f.agentID, f.agentType), name: f.agentType || cutID(f.agentID), session: f.session, act });
  }
  items.sort(order);

  const agents = new Map<string, Item[]>();
  for (const i of items) {
    const mine = agents.get(i.agent);
    if (mine) mine.push(i); else agents.set(i.agent, [i]);
  }
  const main = exchangesOf(agents.get("") || [], "", false);
  const open = live && whole;
  const working = (l: Exchange[], on: boolean) => { const e = l[l.length - 1]; if (e && on && e.replies.length === 0) e.working = true; };

  const subs = new Map<string, Subagent>();
  for (const [key, mine] of agents) {
    if (!key) continue;
    const { list } = exchangesOf(mine, key, true);
    const reported = mine.some((i) => i.turn && i.turn.kind !== "prompt");
    const count = (o: Act["outcome"]) => mine.filter((i) => i.act?.outcome === o).length;
    const task = mine.find((i) => i.turn?.kind === "prompt");
    const sub: Subagent = {
      key, name: mine[0].name, order: task ? task.turn!.content : "", from: mine[0].iso, to: mine[mine.length - 1].iso,
      running: open && !reported, denied: count("denied"), held: count("approval"), exchanges: list,
    };
    working(list, sub.running);
    subs.set(key, sub);
    main.at(mine[0].at).subs.push(sub);
  }
  working(main.list, open && main.list.some((e) => e.question));

  // A session starts at its first turn or call of any agent.
  const seen = new Set(items.length ? [items[0].session] : []);
  items.forEach((i, n) => {
    if (seen.has(i.session)) return;
    seen.add(i.session);
    const start: SessionStart = { id: i.session, at: i.iso, dayChanged: dayOf(items[n - 1].iso) !== dayOf(i.iso) };
    const e = main.at(i.at);
    if (e.question === i.turn && i.turn) e.opens.push(start); else e.within.push(start);
  });
  return { exchanges: main.list, subs };
}

// matcher finds a searched text whatever its case, or is null when there is
// none to find.
export const matcher = (search: string): RegExp | null => (search.trim() ? new RegExp(search.replace(/[\\^$.*+?()[\]{}|/]/g, "\\$&"), "giu") : null);

// Spot is a turn that holds the searched text: the subagent that said it, ""
// for the main agent, and its exchange. notes says that only the text
// before the answer holds it, which the work line hides until it is opened.
export type Spot = { turn: string; sub: string; exchange: string; notes: boolean };

const holds = (re: RegExp, text: string) => { re.lastIndex = 0; return re.test(text); };

// eachTurn walks every turn of the conversation with the place it stands
// at. answer is the reply it is part of, null for a question.
function eachTurn(model: ReaderModel, see: (turn: Turn, answer: Reply | null, exchange: string, sub: string) => void) {
  const walk = (list: Exchange[], sub: string) => {
    for (const e of list) {
      if (e.question) see(e.question, null, e.key, sub);
      for (const r of e.replies) see(r.turn, r, e.key, sub);
    }
  };
  walk(model.exchanges, "");
  for (const s of model.subs.values()) walk(s.exchanges, s.key);
}

// hitsIn lists the turns that hold the searched text, in the order they
// were said.
export function hitsIn(model: ReaderModel, search: string): Spot[] {
  const re = matcher(search);
  if (!re) return [];
  const found: { spot: Spot; turn: Turn }[] = [];
  eachTurn(model, (turn, r, exchange, sub) => {
    if (holds(re, turn.content)) found.push({ turn, spot: { turn: turn.id, sub, exchange, notes: !!r && !holds(re, r.answer) && holds(re, r.notes) } });
  });
  return found.sort((a, b) => stampOf(a.turn.at) - stampOf(b.turn.at) || (a.turn.id < b.turn.id ? -1 : 1)).map((f) => f.spot);
}

// spotOf is where a turn stands, for a hit that no searched text marks, or
// null when the turn is not read.
export function spotOf(model: ReaderModel, id: string): Spot | null {
  let spot: Spot | null = null;
  eachTurn(model, (turn, _, exchange, sub) => { if (turn.id === id) spot = { turn: id, sub, exchange, notes: false }; });
  return spot;
}
