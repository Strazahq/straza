import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, type AuditRow } from "./api";
import { type ConversationDetail, type Turn, conversationCalls, conversationTurns, getConversation } from "./conversations";
import { ENDED, type Reading, openReading } from "./reader-read";

vi.mock("./conversations", async (orig) => ({ ...(await orig<typeof import("./conversations")>()), getConversation: vi.fn(), conversationTurns: vi.fn(), conversationCalls: vi.fn() }));

const at = (n: number) => new Date(Date.parse("2026-12-22T10:00:00Z") + n * 60000).toISOString();
const turn = (n: number, content = "turn " + n): Turn => ({ id: "t" + n, session_id: "s1", at: at(n), kind: n % 2 ? "reply" : "prompt", mode: "verbatim", content, content_hash: "sha256:" + n });
const call = (n: number): AuditRow => ({ seq: n, ce: "{}" });
const detail = (extra: Partial<ConversationDetail> = {}): ConversationDetail =>
  ({ id: "c1", user_id: "u1", first_at: at(0), last_at: at(9), sessions: [{ id: "s1", first_at: at(0), last_at: at(9), turns: 6 }], ...extra });

// The store a fake server reads from: pages of two turns, and calls that
// name the minute they were made at.
let turns: Turn[] = [];
let calls: { min: number; seq: number; unfiled?: boolean }[] = [];
let info = detail();

beforeEach(() => {
  turns = [0, 1, 2, 3, 4, 5].map((n) => turn(n));
  calls = [{ min: 0, seq: 10 }, { min: 2, seq: 12 }, { min: 5, seq: 15 }];
  info = detail();
  vi.mocked(getConversation).mockReset().mockImplementation(async () => ({ ...info }));
  vi.mocked(conversationTurns).mockReset().mockImplementation(async (_id, { cursor }) => {
    const from = Number(cursor || 0);
    const next = turns[from + 2];
    return { items: turns.slice(from, from + 2), next_cursor: next ? String(from + 2) : "", ...(next ? { until: next.at } : {}) };
  });
  vi.mocked(conversationCalls).mockReset().mockImplementation(async (_id, from, to, after) =>
    calls.filter((c) => !c.unfiled && (!from || at(c.min) >= from) && (!to || at(c.min) < to) && c.seq > (after || 0)).map((c) => call(c.seq)));
});

const start = (opts: Partial<Parameters<typeof openReading>[1]> = {}) => {
  const seen: Reading[] = [];
  const reading = openReading("c1", { audit: true, hit: null, ...opts }, (s) => seen.push(s));
  return { reading, seen, now: () => seen[seen.length - 1] };
};
const idle = () => new Promise((r) => setTimeout(r, 0));
const ready = (s: Reading) => { if (s.kind !== "ready") throw new Error("the reading is " + s.kind); return s; };
const ids = (s: Reading) => ready(s).turns.map((t) => t.id).join(" ");
const seqs = (s: Reading) => ready(s).records.map((r) => r.seq).join(" ");

describe("reading a conversation", () => {
  it("reads page by page, each with the calls between its turns", async () => {
    const { reading, now } = start();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).whole]).toEqual(["t0 t1", "10", false]);
    reading.more();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).whole]).toEqual(["t0 t1 t2 t3", "10 12", false]);
    reading.more();
    reading.more();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).whole]).toEqual(["t0 t1 t2 t3 t4 t5", "10 12 15", true]);
    reading.more();
    await idle();
    expect(vi.mocked(conversationTurns).mock.calls.map((c) => c[1])).toEqual([{ limit: 100, cursor: undefined }, { limit: 100, cursor: "2" }, { limit: 100, cursor: "4" }]);
    expect(vi.mocked(conversationCalls).mock.calls).toEqual([["c1", undefined, at(2), undefined], ["c1", at(2), at(4), undefined], ["c1", at(4), undefined, undefined]]);
  });

  it("reads the pages of the conversation that the server names, not of the id it was asked with", async () => {
    info = detail({ id: "first-session" });
    start();
    await idle();
    expect(vi.mocked(conversationTurns).mock.calls[0][0]).toBe("first-session");
    expect(vi.mocked(conversationCalls).mock.calls[0][0]).toBe("first-session");
  });

  it("reads on to the page that holds the hit before it shows a turn", async () => {
    const { seen, now } = start({ hit: { turn: "t4", at: at(4) } });
    await idle();
    expect(seen.filter((s) => s.kind === "ready")).toHaveLength(1);
    expect(ids(now())).toBe("t0 t1 t2 t3 t4 t5");
  });

  it("shows the pages before one that failed on the way to a hit", async () => {
    const pages = vi.mocked(conversationTurns).getMockImplementation()!;
    vi.mocked(conversationTurns).mockImplementationOnce(pages).mockRejectedValueOnce(new ApiError("busy", 503));
    const { reading, now } = start({ hit: { turn: "t4", at: at(4) } });
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).problem]).toEqual(["t0 t1", "10", "The conversation could not be read: busy. Reload to try again."]);
    reading.retry();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).problem]).toEqual(["t0 t1 t2 t3 t4 t5", "10 12 15", ""]);
  });

  it("stops at the time of a hit whose turn is gone", async () => {
    const { now } = start({ hit: { turn: "gone", at: at(1) } });
    await idle();
    expect(ids(now())).toBe("t0 t1");
  });

  it("asks for no call without the audit right", async () => {
    const { reading, now } = start({ audit: false });
    await idle();
    reading.more();
    await idle();
    expect(conversationCalls).not.toHaveBeenCalled();
    expect(ids(now())).toBe("t0 t1 t2 t3");
  });

  it("says nothing more once it is closed", async () => {
    const { reading, seen } = start();
    reading.close();
    await idle();
    expect(seen).toEqual([]);
  });

  it("drops the page whose calls answer after it is closed", async () => {
    let answer: (r: AuditRow[]) => void = () => undefined;
    vi.mocked(conversationCalls).mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const { reading, seen } = start();
    await idle();
    reading.close();
    answer([call(10)]);
    await idle();
    expect(seen).toEqual([]);
  });

  describe("while the calls keep the page waiting", () => {
    beforeEach(() => { vi.useFakeTimers(); });
    afterEach(() => { vi.useRealTimers(); });
    const states = (seen: Reading[]) => seen.map((s) => ready(s)).map((s) => [ids(s), seqs(s), s.behind]);
    // slow lets the calls of one page answer after ms.
    const slow = (ms: number) => {
      const answer = vi.mocked(conversationCalls).getMockImplementation()!;
      vi.mocked(conversationCalls).mockImplementationOnce(async (...asked) => { await new Promise((r) => setTimeout(r, ms)); return answer(...asked); });
    };

    it("shows a page once, with its calls, when they answer within a second", async () => {
      slow(900);
      const { seen } = start();
      await vi.advanceTimersByTimeAsync(5000);
      expect(states(seen)).toEqual([["t0 t1", "10", false]]);
    });

    it("shows the text after a second, says that the calls are on their way, and then adds them", async () => {
      slow(6000);
      const { seen, reading } = start();
      await vi.advanceTimersByTimeAsync(999);
      expect(seen).toEqual([]);
      await vi.advanceTimersByTimeAsync(1);
      expect(states(seen)).toEqual([["t0 t1", "", true]]);
      await vi.advanceTimersByTimeAsync(5000);
      expect(states(seen).slice(1)).toEqual([["t0 t1", "10", false]]);
      slow(6000);
      reading.more();
      await vi.advanceTimersByTimeAsync(6000);
      expect(states(seen).slice(2)).toEqual([["t0 t1 t2 t3", "10", true], ["t0 t1 t2 t3", "10 12", false]]);
    });

    it("says that they are missing when they fail after the text shows", async () => {
      vi.mocked(conversationCalls).mockImplementationOnce(() => new Promise((_, no) => { setTimeout(() => no(new ApiError("busy", 503)), 6000); }));
      const { seen } = start();
      await vi.advanceTimersByTimeAsync(6000);
      expect(states(seen)).toEqual([["t0 t1", "", true], ["t0 t1", "", false]]);
      expect(seen.map((s) => ready(s).problem)).toEqual(["", "The tool calls could not be read: busy. Reload to try again."]);
    });

    it("reads the pages up to a hit at once, and their calls in one read behind them", async () => {
      slow(3000);
      const { seen } = start({ hit: { turn: "t4", at: at(4) } });
      await vi.advanceTimersByTimeAsync(1000);
      expect(states(seen)).toEqual([["t0 t1 t2 t3 t4 t5", "", true]]);
      await vi.advanceTimersByTimeAsync(19000);
      expect(states(seen).slice(1)).toEqual([["t0 t1 t2 t3 t4 t5", "10 12 15", false]]);
      expect(vi.mocked(conversationCalls).mock.calls).toEqual([["c1", undefined, undefined, undefined]]);
    });

    it("shows nothing once it is closed", async () => {
      slow(6000);
      const { reading, seen } = start();
      await vi.advanceTimersByTimeAsync(500);
      reading.close();
      await vi.advanceTimersByTimeAsync(20000);
      expect(seen).toEqual([]);
    });

    it("reads the calls again that an ended sign-in kept back", async () => {
      vi.mocked(conversationCalls).mockRejectedValueOnce(new ApiError("Sign in again.", 401));
      const { reading, now } = start();
      await vi.advanceTimersByTimeAsync(0);
      reading.retry();
      await vi.advanceTimersByTimeAsync(0);
      expect([ids(now()), seqs(now()), ready(now()).problem]).toEqual(["t0 t1", "10", ""]);
    });
  });

  it("shows the server's sentence for a conversation that is not there", async () => {
    vi.mocked(getConversation).mockRejectedValue(new ApiError("No recorded conversation has this id.", 404));
    const { now } = start();
    await idle();
    expect(now()).toEqual({ kind: "missing", message: "No recorded conversation has this id." });
  });

  it("leaves an ended sign-in to the session module", async () => {
    vi.mocked(getConversation).mockRejectedValue(new ApiError("Sign in again.", 401));
    const { seen } = start();
    await idle();
    expect(seen).toEqual([]);
  });

  it("reads again after a first read that failed", async () => {
    vi.mocked(getConversation).mockRejectedValueOnce(new ApiError("busy", 503));
    const { reading, now } = start();
    await idle();
    expect(now()).toEqual({ kind: "error", message: "The conversation could not be read: busy. Reload to try again." });
    reading.retry();
    await idle();
    expect(ids(now())).toBe("t0 t1");
  });

  it("keeps the turns when a later page fails, and reads it again on demand", async () => {
    const { reading, now } = start();
    await idle();
    vi.mocked(conversationTurns).mockRejectedValueOnce(new ApiError("busy", 503));
    reading.more();
    await idle();
    expect([ids(now()), ready(now()).problem]).toEqual(["t0 t1", "The conversation could not be read: busy. Reload to try again."]);
    // A scroll does not repeat the failure.
    reading.more();
    await idle();
    expect(ids(now())).toBe("t0 t1");
    reading.retry();
    await idle();
    expect([ids(now()), ready(now()).problem]).toEqual(["t0 t1 t2 t3", ""]);
  });

  it("shows the text when its calls could not be read, and reads them again on demand", async () => {
    vi.mocked(conversationCalls).mockRejectedValueOnce(new ApiError("busy", 503));
    const { reading, now } = start();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).problem]).toEqual(["t0 t1", "", "The tool calls could not be read: busy. Reload to try again."]);
    reading.retry();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).problem]).toEqual(["t0 t1", "10", ""]);
  });
});

describe("a live conversation", () => {
  const atEnd = async () => {
    info = detail({ live: true });
    turns = [0, 1, 2].map((n) => turn(n));
    const s = start();
    await idle();
    s.reading.more();
    await idle();
    expect(ready(s.now()).whole).toBe(true);
    return s;
  };

  it("reads the last page again, and the calls recorded since", async () => {
    const { reading, now } = await atEnd();
    const before = ready(now());
    turns.push(turn(3));
    calls.push({ min: 3, seq: 16 });
    reading.tick();
    await idle();
    expect([ids(now()), seqs(now())]).toEqual(["t0 t1 t2 t3", "10 12 15 16"]);
    // What was read stays the same object, so its drawing stays as it is.
    expect(ready(now()).turns.slice(0, 3).every((t, i) => t === before.turns[i])).toBe(true);
    expect(vi.mocked(conversationTurns).mock.lastCall![1].cursor).toBe("2");
    expect(vi.mocked(conversationCalls).mock.lastCall!).toEqual(["c1", undefined, undefined, 10]);
    // The calls are read up to the end now, so the next read asks for newer ones alone.
    reading.tick();
    await idle();
    expect(vi.mocked(conversationCalls).mock.lastCall!).toEqual(["c1", undefined, undefined, 16]);
  });

  it("asks again for the calls it could not read, and then drops the sentence", async () => {
    const { reading, now } = await atEnd();
    calls.push({ min: 3, seq: 16 });
    vi.mocked(conversationCalls).mockRejectedValueOnce(new ApiError("", 0, true));
    reading.tick();
    await idle();
    expect([seqs(now()), ready(now()).problem]).toEqual(["10 12 15", "The tool calls could not be read because Straza did not answer. Check that it is running, then reload."]);
    reading.tick();
    await idle();
    expect([seqs(now()), ready(now()).problem]).toEqual(["10 12 15 16", ""]);
  });

  it("says nothing when nothing is new", async () => {
    const { reading, seen } = await atEnd();
    const n = seen.length;
    reading.tick();
    await idle();
    expect(seen).toHaveLength(n);
  });

  it("goes on with a next page once the last one is full", async () => {
    const { reading, now } = await atEnd();
    turns.push(turn(3), turn(4), turn(5));
    reading.tick();
    await idle();
    expect([ids(now()), ready(now()).whole]).toEqual(["t0 t1 t2 t3", false]);
    reading.more();
    await idle();
    expect([ids(now()), ready(now()).whole]).toEqual(["t0 t1 t2 t3 t4 t5", true]);
  });

  it("finds a call that arrived after the turn that followed it", async () => {
    const { reading, now } = await atEnd();
    calls.push({ min: 1, seq: 16 });
    reading.tick();
    await idle();
    expect(seqs(now())).toBe("10 12 15 16");
  });

  it("hears that it ended, reads on for a minute, and then no more", async () => {
    const { reading, now } = await atEnd();
    info = detail({ live: false });
    turns.push(turn(3));
    reading.tick();
    await idle();
    expect([ids(now()), !!ready(now()).detail.live]).toEqual(["t0 t1 t2 t3", false]);
    // strazad files the last call some seconds after it was made.
    calls.push({ min: 3, seq: 16 });
    const n = vi.mocked(getConversation).mock.calls.length;
    for (let i = 0; i < 2 * ENDED; i++) { reading.tick(); await idle(); }
    expect(seqs(now())).toBe("10 12 15 16");
    expect(vi.mocked(getConversation).mock.calls).toHaveLength(n + ENDED);
  });

  it("keeps the reads after its end until the last page is read", async () => {
    const { reading, now } = await atEnd();
    turns.push(turn(3), turn(4));
    reading.tick();
    await idle();
    expect(ready(now()).whole).toBe(false);
    info = detail({ live: false });
    for (let i = 0; i < 2 * ENDED; i++) { reading.tick(); await idle(); }
    // Filed late, and made before the first turn of the page that is unread.
    calls.push({ min: 3, seq: 16 });
    reading.more();
    await idle();
    reading.tick();
    await idle();
    expect([ready(now()).whole, seqs(now())]).toEqual([true, "10 12 15 16"]);
  });

  it("asks for nothing more while a read is under way", async () => {
    const { reading } = await atEnd();
    const n = vi.mocked(getConversation).mock.calls.length;
    let answer = () => {};
    vi.mocked(getConversation).mockImplementationOnce(() => new Promise((ok) => { answer = () => ok({ ...info }); }));
    for (let i = 0; i < 5; i++) { reading.tick(); await idle(); }
    answer();
    await idle();
    expect(vi.mocked(getConversation).mock.calls).toHaveLength(n + 1);
    reading.tick();
    await idle();
    expect(vi.mocked(getConversation).mock.calls).toHaveLength(n + 2);
  });

  it("asks for one missing span of calls at a time while none can be read", async () => {
    info = detail({ live: true });
    turns.push(turn(6), turn(7));
    vi.mocked(conversationCalls).mockRejectedValue(new ApiError("busy", 503));
    const { reading } = start();
    await idle();
    for (let i = 0; i < 2; i++) { reading.more(); await idle(); }
    const n = vi.mocked(conversationCalls).mock.calls.length;
    expect(n).toBe(3);
    reading.tick();
    await idle();
    expect(vi.mocked(conversationCalls).mock.calls).toHaveLength(n + 1);
  });

  it("reads one that had ended when it was opened no second time", async () => {
    info = detail({ live: false });
    const { reading } = start();
    await idle();
    const n = vi.mocked(getConversation).mock.calls.length;
    reading.tick();
    await idle();
    expect(vi.mocked(getConversation).mock.calls).toHaveLength(n);
  });

  it("reads the calls of a session that joined it, also those recorded before the newest one", async () => {
    const { reading, now } = await atEnd();
    calls.push({ min: 3, seq: 16, unfiled: true }, { min: 3, seq: 17 });
    reading.tick();
    await idle();
    expect(seqs(now())).toBe("10 12 15 17");
    calls.forEach((c) => { c.unfiled = false; });
    info = { ...info, sessions: [...info.sessions, { id: "s2", first_at: at(3), last_at: at(3), turns: 1 }] };
    reading.tick();
    await idle();
    expect(seqs(now())).toBe("10 12 15 16 17");
  });

  it("asks for the calls of a failed page by itself", async () => {
    info = detail({ live: true });
    const { reading, now } = start();
    await idle();
    vi.mocked(conversationCalls).mockRejectedValueOnce(new ApiError("busy", 503));
    reading.more();
    await idle();
    expect([seqs(now()), ready(now()).problem]).toEqual(["10", "The tool calls could not be read: busy. Reload to try again."]);
    reading.tick();
    await idle();
    expect([seqs(now()), ready(now()).problem]).toEqual(["10 12", ""]);
  });

  it("reads the last turns when the conversation ended while they could not be read", async () => {
    const { reading, now } = await atEnd();
    info = detail({ live: false });
    turns.push(turn(3));
    vi.mocked(conversationTurns).mockRejectedValueOnce(new ApiError("busy", 503));
    reading.tick();
    await idle();
    expect([ids(now()), ready(now()).problem]).toEqual(["t0 t1 t2", "The conversation could not be read: busy. Reload to try again."]);
    reading.retry();
    await idle();
    expect([ids(now()), ready(now()).problem]).toEqual(["t0 t1 t2 t3", ""]);
  });

  it("keeps the sentence of the calls that are missing while a page is read behind it", async () => {
    info = detail({ live: true });
    const { reading, now } = start();
    await idle();
    vi.mocked(conversationTurns).mockRejectedValueOnce(new ApiError("busy", 503));
    reading.more();
    await idle();
    reading.tick();
    await idle();
    // The scroll reads the page again, and the person asks for the same at once.
    vi.mocked(conversationCalls).mockRejectedValueOnce(new ApiError("busy", 503)).mockRejectedValueOnce(new ApiError("busy", 503));
    reading.more();
    reading.retry();
    await idle();
    expect([ids(now()), seqs(now()), ready(now()).problem]).toEqual(["t0 t1 t2 t3", "10", "The tool calls could not be read: busy. Reload to try again."]);
    reading.retry();
    await idle();
    expect([seqs(now()), ready(now()).problem]).toEqual(["10 12", ""]);
  });

  it("keeps the text when a read fails, and drops the sentence with the next one", async () => {
    const { reading, now } = await atEnd();
    vi.mocked(getConversation).mockRejectedValueOnce(new ApiError("", 0, true));
    reading.tick();
    await idle();
    expect([ids(now()), ready(now()).problem]).toEqual(["t0 t1 t2", "The conversation could not be read because Straza did not answer. Check that it is running, then reload."]);
    reading.tick();
    await idle();
    expect(ready(now()).problem).toBe("");
  });
});

describe("every turn for a file", () => {
  it("reads the pages that are left and shows none of them", async () => {
    const { reading, seen } = start();
    await idle();
    const n = seen.length;
    expect((await reading.all()).map((t) => t.id).join(" ")).toBe("t0 t1 t2 t3 t4 t5");
    expect(seen).toHaveLength(n);
  });
});
