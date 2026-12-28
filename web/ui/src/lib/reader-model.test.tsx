import { afterEach, describe, expect, it } from "vitest";
import type { AuditRow } from "./api";
import type { Turn } from "./conversations";
import { type Exchange, buildReader, hitsIn, splitAnswer, spotOf } from "./reader-model";
import { WAITING_PLAIN, approvedBy, deniedBy, noRoleReaches } from "./session-words";
import { setTimeZone } from "./timezone";

const S = "01a1da3d-934c-7be8-bd1a-92e51c045044";
const S2 = "01a1dd57-9a2d-7b44-8e10-4c7d1f905b22";
const T0 = Date.parse("2026-12-21T13:00:00Z");
const at = (s: number) => new Date(T0 + s * 1000).toISOString();

type Who = { agent_type?: string; agent_id?: string };
const turn = (kind: string) => (s: number, content: string, extra: Partial<Turn> = {}): Turn =>
  ({ id: "t" + String(s).padStart(6, "0") + kind, session_id: S, at: at(s), kind, mode: "verbatim", content, content_hash: "sha256:00", ...extra });
const ask = turn("prompt");
const reply = turn("reply");

const rec = (seq: number, type: string, s: number, data: Record<string, unknown>, session = S, extra: Partial<AuditRow> = {}): AuditRow =>
  ({ seq, ce: JSON.stringify({ type, time: at(s), data: { session, user: "u-mara", ...data } }), username: "mara", ...extra });
const of = (who: Who) => ({ ...(who.agent_type ? { agentType: who.agent_type } : {}), ...(who.agent_id ? { agentId: who.agent_id } : {}) });
const ran = (seq: number, s: number, command: string, who: Who = {}, session = S) =>
  rec(seq, "straza.audit.tool", s, { tool: "shell.exec", command, effect: "allow", ruleId: "", ...of(who) }, session);
const stopped = (seq: number, s: number, command: string, who: Who = {}) =>
  rec(seq, "straza.audit.tool", s, { tool: "shell.exec", command, effect: "deny", ruleId: "no-push", setName: "base", reason: "Only a person pushes to main.", ...of(who) });
const RULE = { rule: "deploys", set: "base" };
const asked = (seq: number, s: number, id: string, command = "helm upgrade api") =>
  rec(seq, "straza.audit.approval", s, { ...RULE, phase: "request", approvalId: id, state: "pending", summary: "shell.exec: " + command });
const answered = (seq: number, s: number, id: string, state = "approved") =>
  rec(seq, "straza.audit.approval", s, { ...RULE, phase: "resolution", approvalId: id, state, decidedBy: "u-carol" }, S, { decidedByUsername: "carol" });
const heldCall = (seq: number, s: number, who: Who = {}, command = "helm upgrade api") =>
  rec(seq, "straza.audit.tool", s, { tool: "shell.exec", command, effect: "deny", ruleId: RULE.rule, setName: RULE.set, reason: "Straza: approval pending", ...of(who) });

const A: Who = { agent_type: "worker", agent_id: "a-1" };
const B: Who = { agent_type: "worker", agent_id: "a-2" };
const TYPED: Who = { agent_type: "explorer" };
// OLD is a subagent's turn from before the turns kept its id. The records of
// its calls always carried both.
const OLD: Who = { agent_type: "worker" };
const oldKey = (session: string) => "type:" + session + "/worker";

// shape is an exchange in one line for each part, so a case reads as what
// stands on the page. The line of a session start opens with "|".
function shape(e: Exchange): string[] {
  return [
    ...e.opens.map((s) => "|" + s.id.slice(0, 8) + (s.dayChanged ? " new day" : "")),
    e.question ? "? " + e.question.content : "?",
    ...e.acts.map((a) => (a.outcome === "allowed" ? "" : a.outcome + " ") + (a.call.kind === "shell" ? a.call.command : "")),
    ...e.subs.map((s) => "> " + s.name + ": " + s.order + (s.running ? " (running)" : "")),
    ...e.within.map((s) => "|" + s.id.slice(0, 8) + (s.dayChanged ? " new day" : "")),
    ...e.replies.flatMap((r) => [...(r.notes ? ["~ " + r.notes] : []), "= " + r.answer]),
    ...(e.working ? ["..."] : []),
  ];
}

type Case = { name: string; turns: Turn[]; records?: AuditRow[]; live?: boolean; whole?: boolean; want: string[][]; subs?: Record<string, string[][]> };

const CASES: Case[] = [
  { name: "a question, its calls and the answer", turns: [ask(0, "Deploy"), reply(60, "Done.")], records: [ran(1, 10, "git status"), stopped(2, 20, "git push")], want: [["? Deploy", "git status", "denied git push", "= Done."]] },
  { name: "two exchanges, each with its own calls", turns: [ask(0, "One"), reply(60, "1"), ask(100, "Two"), reply(160, "2")], records: [ran(1, 10, "a"), ran(2, 110, "b")], want: [["? One", "a", "= 1"], ["? Two", "b", "= 2"]] },
  { name: "a call after the answer stays with the exchange that ran last", turns: [ask(0, "One"), reply(60, "1"), ask(100, "Two")], records: [ran(1, 70, "late")], want: [["? One", "late", "= 1"], ["? Two"]] },
  { name: "a call at the time of a question belongs to that question", turns: [ask(0, "One"), ask(100, "Two")], records: [ran(1, 100, "a")], want: [["? One"], ["? Two", "a"]] },
  { name: "calls before the first question make an exchange without one", turns: [ask(100, "One"), reply(160, "1")], records: [ran(1, 10, "early"), ran(2, 110, "a")], want: [["?", "early"], ["? One", "a", "= 1"]] },
  { name: "a reply without a question", turns: [reply(0, "Late."), ask(100, "One")], want: [["?", "= Late."], ["? One"]] },
  { name: "calls alone", turns: [], records: [ran(1, 10, "a")], want: [["?", "a"]] },
  { name: "nothing", turns: [], want: [] },
  { name: "two replies in one exchange", turns: [ask(0, "One"), reply(60, "1a"), reply(90, "1b")], want: [["? One", "= 1a", "= 1b"]] },
  { name: "a question that got no answer", turns: [ask(0, "One"), ask(50, "Two"), reply(60, "Both.")], want: [["? One"], ["? Two", "= Both."]] },
  {
    name: "a reply split at its answer, after an emoji", want: [["? One", "~ I look 🔎 first.\n", "= Done 🎉."]],
    turns: [ask(0, "One"), reply(60, "I look 🔎 first.\nDone 🎉.", { answer_at: new TextEncoder().encode("I look 🔎 first.\n").length })],
  },
  { name: "notes with no call", turns: [ask(0, "One"), reply(60, "Note.\nAnswer.", { answer_at: 6 })], want: [["? One", "~ Note.\n", "= Answer."]] },
  { name: "a place inside a character is no place", turns: [reply(0, "é!", { answer_at: 1 })], want: [["?", "= é!"]] },

  { name: "a held call with who decided", turns: [ask(0, "One"), reply(200, "1")], records: [asked(1, 10, "p1"), heldCall(2, 10), answered(3, 80, "p1")], want: [["? One", "approval helm upgrade api", "= 1"]] },
  {
    name: "a subagent in the exchange in which it started, its task before its work", want: [["? Move", "rg old", "> worker: Move invoices.", "= All done."], ["? Good"]],
    turns: [ask(0, "Move"), ask(120, "Move invoices.", A), reply(120, "Invoices done.", A), reply(150, "All done."), ask(200, "Good")],
    records: [ran(1, 5, "rg old"), ran(2, 20, "edit", A), stopped(3, 100, "git push", A)],
    subs: { "id:a-1": [["? Move invoices.", "edit", "denied git push", "= Invoices done."]] },
  },
  {
    name: "a subagent that ends in a later exchange stays where it started", want: [["? Move", "> worker: Move invoices.", "= Started."], ["? Good", "= Yes."]],
    turns: [ask(0, "Move"), reply(50, "Started."), ask(100, "Good"), ask(120, "Move invoices.", A), reply(120, "Invoices done.", A), reply(130, "Yes.")],
    records: [ran(1, 20, "edit", A)],
    subs: { "id:a-1": [["? Move invoices.", "edit", "= Invoices done."]] },
  },
  {
    name: "two subagents of one type stay apart by their ids", want: [["? Move", "> worker: Invoices", "> worker: Ledger", "= Done."]],
    turns: [ask(0, "Move"), ask(60, "Ledger", B), reply(61, "l", B), ask(70, "Invoices", A), reply(71, "i", A), reply(90, "Done.")],
    records: [ran(1, 10, "a1", A), ran(2, 12, "b1", B), ran(3, 14, "a2", A)],
    subs: { "id:a-1": [["? Invoices", "a1", "a2", "= i"]], "id:a-2": [["? Ledger", "b1", "= l"]] },
  },
  {
    name: "a subagent without an id goes by its type", want: [["? Find", "> explorer: ", "= Done."]],
    turns: [ask(0, "Find"), reply(60, "Found.", TYPED), reply(90, "Done.")], records: [ran(1, 10, "rg", TYPED)],
    subs: { ["type:" + S + "/explorer"]: [["?", "rg", "= Found."]] },
  },
  {
    name: "an old recording: a report by the type and calls by the id are one subagent", want: [["? Move", "> worker: ", "= Done."]],
    turns: [ask(0, "Move"), reply(60, "Moved.", OLD), reply(90, "Done.")], records: [ran(1, 10, "a1", A), stopped(2, 20, "git push", A)],
    subs: { [oldKey(S)]: [["?", "a1", "denied git push", "= Moved."]] },
  },
  {
    name: "an old recording: two subagents of one type are one row, since nothing tells their texts apart", want: [["? Move", "> worker: ", "= Done."]],
    turns: [ask(0, "Move"), reply(60, "i", OLD), reply(61, "l", OLD), reply(90, "Done.")], records: [ran(1, 10, "a1", A), ran(2, 12, "b1", B), ran(3, 14, "a2", A)],
    subs: { [oldKey(S)]: [["?", "a1", "b1", "a2", "= i", "= l"]] },
  },
  {
    name: "an old session and a new one with the same type, each by its own rule", want: [["? One", "> worker: ", "= 1"], ["|01a1dd57", "? Two", "> worker: Ledger", "= 2"]],
    turns: [ask(0, "One"), reply(60, "i", OLD), reply(90, "1"), ask(100, "Two", { session_id: S2 }), ask(150, "Ledger", { ...B, session_id: S2 }), reply(151, "l", { ...B, session_id: S2 }), reply(160, "2", { session_id: S2 })],
    records: [ran(1, 10, "a1", A), ran(2, 110, "b1", B, S2)],
    subs: { [oldKey(S)]: [["?", "a1", "= i"]], "id:a-2": [["? Ledger", "b1", "= l"]] },
  },
  {
    name: "two old sessions with the same type, each with its own subagent", want: [["? One", "> worker: ", "= 1"], ["|01a1dd57", "? Two", "> worker: ", "= 2"]],
    turns: [ask(0, "One"), reply(60, "i", OLD), reply(90, "1"), ask(100, "Two", { session_id: S2 }), reply(151, "l", { ...OLD, session_id: S2 }), reply(160, "2", { session_id: S2 })],
    records: [ran(1, 10, "a1", A), ran(2, 110, "b1", B, S2)],
    subs: { [oldKey(S)]: [["?", "a1", "= i"]], [oldKey(S2)]: [["?", "b1", "= l"]] },
  },
  {
    name: "an old recording: a call with an id and no type stays by its id, and so does another type", want: [["? Move", "> worker: ", "> a-9: ", "> explorer: ", "= Done."]],
    turns: [ask(0, "Move"), reply(60, "Moved.", OLD), reply(90, "Done.")], records: [ran(1, 10, "a1", A), ran(2, 12, "x", { agent_id: "a-9" }), ran(3, 14, "rg", { agent_type: "explorer", agent_id: "a-3" })],
    subs: { [oldKey(S)]: [["?", "a1", "= Moved."]], "id:a-9": [["?", "x"]], "id:a-3": [["?", "rg"]] },
  },
  {
    name: "a subagent that got a second task", want: [["? Go", "> worker: One"]],
    turns: [ask(0, "Go"), ask(20, "One", A), reply(21, "1", A), ask(40, "Two", A), reply(60, "2", A)], records: [ran(1, 10, "a", A), ran(2, 50, "b", A)],
    subs: { "id:a-1": [["? One", "a", "= 1"], ["? Two", "b", "= 2"]] },
  },
  {
    name: "a subagent without a report while the conversation is live", live: true, want: [["? Find", "> explorer:  (running)", "..."]],
    turns: [ask(0, "Find")], records: [ran(1, 10, "rg", TYPED)], subs: { ["type:" + S + "/explorer"]: [["?", "rg", "..."]] },
  },
  { name: "a subagent without a report in a conversation that ended", want: [["? Find", "> explorer: "]], turns: [ask(0, "Find")], records: [ran(1, 10, "rg", TYPED)] },
  { name: "a live conversation with a later page still unread says nothing of its end", live: true, whole: false, want: [["? Find", "> explorer: "]], turns: [ask(0, "Find")], records: [ran(1, 10, "rg", TYPED)] },
  { name: "a live conversation with its last question answered", live: true, want: [["? Find", "= Found."]], turns: [ask(0, "Find"), reply(9, "Found.")] },

  {
    name: "the next session starts with a question", want: [["? One", "= 1"], ["|01a1dd57", "? Two", "b", "= 2"]],
    turns: [ask(0, "One"), reply(60, "1"), ask(100, "Two", { session_id: S2 }), reply(160, "2", { session_id: S2 })], records: [ran(1, 110, "b", {}, S2)],
  },
  {
    name: "the next session starts on the next day", want: [["? One", "= 1"], ["|01a1dd57 new day", "? Two"]],
    turns: [ask(0, "One"), reply(60, "1"), ask(50000, "Two", { session_id: S2 })],
  },
  {
    name: "the next session starts in the middle of the work", want: [["? One", "a", "b", "|01a1dd57", "= 1"]],
    turns: [ask(0, "One"), reply(60, "1", { session_id: S2 })], records: [ran(1, 10, "a"), ran(2, 50, "b", {}, S2)],
  },
  { name: "calls of two sessions with the seqs the wrong way round", turns: [ask(0, "One"), reply(60, "1", { session_id: S2 })], records: [ran(2, 10, "a"), ran(1, 50, "b", {}, S2)], want: [["? One", "a", "b", "|01a1dd57", "= 1"]] },
];

const read = (c: Case, turns = c.turns, records = c.records || []) => buildReader({ turns, records, live: !!c.live, whole: c.whole !== false });

// shuffled is a fixed reordering, so a failure repeats.
const shuffled = <T,>(l: T[]) => l.map((x, i) => [((i + 1) * 7919) % 101, x] as const).sort((a, b) => a[0] - b[0]).map(([, x]) => x);

afterEach(() => setTimeZone("utc"));

describe("a conversation as exchanges", () => {
  it.each(CASES)("$name", (c) => {
    const m = read(c);
    expect(m.exchanges.map(shape)).toEqual(c.want);
    for (const [key, want] of Object.entries(c.subs || {})) expect(m.subs.get(key)!.exchanges.map(shape)).toEqual(want);
  });

  it.each(CASES)("reads the same from turns and calls in any order: $name", (c) => {
    for (const mix of [shuffled, <T,>(l: T[]) => [...l].reverse()]) {
      const m = read(c, mix(c.turns), mix(c.records || []));
      expect(m.exchanges.map(shape)).toEqual(c.want);
      for (const [key, want] of Object.entries(c.subs || {})) expect(m.subs.get(key)!.exchanges.map(shape)).toEqual(want);
    }
  });

  it("completes an exchange and a subagent that a page boundary cut", () => {
    const c = CASES.find((x) => x.name.startsWith("two subagents of one type"))!;
    const first = buildReader({ turns: c.turns.slice(0, 2), records: c.records!.slice(0, 2), live: false, whole: false });
    expect(first.exchanges.map(shape)).toEqual([["? Move", "> worker: ", "> worker: Ledger"]]);
    const then = read(c);
    expect(then.exchanges.map(shape)).toEqual(c.want);
    // The keys hold, so what a person opened stays open.
    expect(then.exchanges[0].key).toBe(first.exchanges[0].key);
    expect(then.exchanges[0].subs.map((s) => s.key)).toEqual(first.exchanges[0].subs.map((s) => s.key));
  });

  it("keeps the order of two stamps inside one millisecond", () => {
    const turns = [ask(0, "One"), { ...reply(60, "1"), at: "2026-12-21T13:01:00.000201Z", id: "z" }, { ...ask(60, "Two"), at: "2026-12-21T13:01:00.0004Z", id: "a" }];
    expect(buildReader({ turns, records: [], live: false, whole: true }).exchanges.map(shape)).toEqual([["? One", "= 1"], ["? Two"]]);
  });

  it("shows the time a subagent started over its task, which is recorded when it stops", () => {
    const m = read(CASES.find((x) => x.name.startsWith("a subagent in the exchange"))!);
    const s = m.subs.get("id:a-1")!;
    expect([s.from, s.to, s.exchanges[0].at]).toEqual([at(20), at(120), at(20)]);
    expect([s.denied, s.held]).toEqual([1, 0]);
  });
});

describe("the time of a call", () => {
  // The laptop's clock is two hours fast. strazad keeps the time it took the
  // turns and the calls, and the record says the laptop's own.
  const late = (r: AuditRow, s: number): AuditRow => ({ ...r, ce: r.ce.replace(at(s), at(s + 7200)), at: at(s) });
  const turns = [ask(0, "One"), reply(60, "1"), ask(100, "Two"), reply(160, "2")];

  it("is the one that strazad names beside the record", () => {
    const m = buildReader({ turns, records: [late(ran(1, 10, "a"), 10), late(stopped(2, 20, "git push"), 20), late(ran(3, 110, "b"), 110)], live: false, whole: true });
    expect(m.exchanges.map(shape)).toEqual([["? One", "a", "denied git push", "= 1"], ["? Two", "b", "= 2"]]);
    expect(m.exchanges[0].acts.map((a) => a.time)).toEqual([at(10), at(20)]);
  });

  it("pairs a held call by the times of the records themselves", () => {
    const m = buildReader({ turns, records: [late(asked(1, 10, "a-1"), 10), late(answered(2, 30, "a-1"), 30), late(heldCall(3, 31), 31)], live: false, whole: true });
    expect(m.exchanges[0].acts.map((a) => [a.outcome, a.waited, a.time])).toEqual([["approval", 20000, at(31)]]);
  });
});

describe("a held or denied call", () => {
  const one = (records: AuditRow[], whole = true) => buildReader({ turns: [ask(0, "One")], records, live: true, whole }).exchanges[0].acts.map((a) => [a.outcome, a.line, a.waited]);

  it("says who decided and how long it waited, on both lanes", () => {
    const gate = rec(3, "straza.audit.mcp", 81, { tool: "mcp.call", app: "erp", toolName: "invoices_pay", effect: "allow", ruleId: RULE.rule, setName: RULE.set });
    expect(one([asked(1, 10, "p1"), heldCall(2, 10), answered(3, 80, "p1")])).toEqual([["approval", approvedBy("carol"), 70000]]);
    expect(one([asked(1, 10, "p1"), answered(2, 80, "p1"), gate])).toEqual([["approval", approvedBy("carol"), 70000]]);
    expect(one([asked(1, 10, "p1"), heldCall(2, 10), answered(3, 22, "p1", "denied")])).toEqual([["approval", deniedBy("carol"), 12000]]);
  });

  it("pairs two holds of one rule with their own answers", () => {
    expect(one([asked(1, 10, "p1"), heldCall(2, 10), answered(3, 40, "p1"), asked(4, 50, "p2"), heldCall(5, 50), answered(6, 55, "p2", "denied")]))
      .toEqual([["approval", approvedBy("carol"), 30000], ["approval", deniedBy("carol"), 5000]]);
  });

  it("gives no wait without the record of the answer, or of the request", () => {
    expect(one([asked(1, 10, "p1"), heldCall(2, 10)])).toEqual([["approval", WAITING_PLAIN, null]]);
    expect(one([heldCall(2, 10), answered(3, 80, "p1")])).toEqual([["denied", "Straza: approval pending", null]]);
  });

  it("does not call a request waiting while its answer can stand on the next page", () => {
    expect(one([asked(1, 10, "p1"), heldCall(2, 10)], false)).toEqual([["approval", "", null]]);
  });

  it("counts a call no role reaches as denied", () => {
    const none = rec(1, "straza.audit.mcp", 10, { app: "erp", toolName: "invoices_pay", effect: "deny", granted: false, reason: "unknown tool: no access row for this session's roles admits it" });
    expect(one([none])).toEqual([["denied", noRoleReaches("mara"), null]]);
  });
});

describe("the place of the answer", () => {
  it.each<[string, number | undefined, [string, string]]>([
    ["ab", 1, ["a", "b"]], ["ab", undefined, ["", "ab"]], ["ab", 0, ["", "ab"]], ["ab", -1, ["", "ab"]], ["ab", 2, ["", "ab"]], ["ab", 9, ["", "ab"]],
    ["éa", 2, ["é", "a"]], ["éa", 1, ["", "éa"]], ["€a", 3, ["€", "a"]], ["🎉a", 4, ["🎉", "a"]], ["🎉a", 2, ["", "🎉a"]],
  ])("%j at byte %s", (text, place, want) => {
    expect(splitAnswer(text, place)).toEqual(want);
  });
});

describe("the hits of a search", () => {
  const m = buildReader({
    turns: [ask(0, "Move the packages"), ask(60, "Move reminders", A), reply(61, "It kept summer time.", A), reply(90, "I checked Summer Time.\nDone.", { answer_at: 23 }), ask(100, "summer time?"), reply(110, "", { body_missing: true })],
    records: [], live: false, whole: true,
  });
  it("name each turn once, in the order they were said, with the place to open", () => {
    expect(hitsIn(m, "summer time").map((h) => [h.turn, h.sub, h.notes])).toEqual([["t000061reply", "id:a-1", false], ["t000090reply", "", true], ["t000100prompt", "", false]]);
  });
  it("find a turn by its id alone, for a hit of an exact value", () => {
    expect(spotOf(m, "t000061reply")).toEqual({ turn: "t000061reply", sub: "id:a-1", exchange: "id:a-1/t000060prompt", notes: false });
    expect(spotOf(m, "gone")).toBeNull();
  });
  it.each(["", "  ", "nowhere", "(", "summer.time"])("finds nothing for %j", (q) => {
    expect(hitsIn(m, q)).toEqual([]);
  });
});
