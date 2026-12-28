import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import { Reader } from "./reader";
import { ApiError, type AuditRow } from "@/lib/api";
import { copyText } from "@/lib/clipboard";
import { type Conversation, type ConversationDetail, type Hit, type ReaderList, type Turn, conversationCalls, conversationTurns, getConversation } from "@/lib/conversations";
import { LIVE_MS } from "@/lib/reader-read";
import { INDEXING, READING_CALLS, READING_CONVERSATION } from "@/lib/reader-words";
import { needsArea } from "@/lib/say";
import { adminAreas } from "@/lib/session";
import { downloadText } from "@/lib/utils";

vi.mock("@/lib/conversations", async (orig) => ({ ...(await orig<typeof import("@/lib/conversations")>()), getConversation: vi.fn(), conversationTurns: vi.fn(), conversationCalls: vi.fn() }));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), adminAreas: vi.fn() }));
vi.mock("@/lib/clipboard", () => ({ copyText: vi.fn() }));
vi.mock("@/lib/utils", async (orig) => ({ ...(await orig<typeof import("@/lib/utils")>()), downloadText: vi.fn() }));

const S1 = "01a1da3d-934c-7be8-bd1a-92e51c045044";
const S2 = "01a1dd57-9a2d-7b44-8e10-4c7d1f905b22";
const T0 = Date.parse("2026-12-21T13:10:00Z");
const at = (min: number) => new Date(T0 + min * 60000).toISOString();
const turn = (id: string, min: number, kind: string, content: string, extra: Partial<Turn> = {}): Turn =>
  ({ id, session_id: S1, at: at(min), kind, mode: "redact", content, content_hash: "sha256:" + id, ...extra });
const rec = (seq: number, min: number, command: string, data: Record<string, unknown> = {}): AuditRow =>
  ({ seq, username: "mara", ce: JSON.stringify({ id: "r" + seq, type: "straza.audit.tool", time: at(min), data: { session: S1, tool: "shell.exec", command, effect: "allow", ...data } }) });
const DENY = { effect: "deny", ruleId: "no-push", setName: "base", reason: "Only a person pushes to main." };
const LEDGER = { agent_type: "worker", agent_id: "a-2" };

const TURNS = [
  turn("p1", 0, "prompt", "Move the packages\n  one by one"),
  turn("w1", 14, "prompt", "Move invoices. Keep the formats.", { agent_type: "worker", agent_id: "a-1" }),
  turn("w2", 14.5, "reply", "Invoices moved.", { agent_type: "worker", agent_id: "a-1" }),
  turn("l1", 16, "prompt", "Move ledger. Keep the formats.", LEDGER),
  turn("l2", 17, "reply", "The **summer time** rule was wrong.", LEDGER),
  turn("r1", 23, "reply", "I look at `summer time` first.\nAll moved.", { answer_at: 31 }),
  turn("p2", 30, "prompt", "Good, summer time too?", { session_id: S2 }),
  turn("r2", 31, "reply", "Yes. Summer time holds.", { session_id: S2 }),
];
const CALLS = [
  rec(1, 1, "rg old-dates"),
  rec(2, 2, "npm test", { agentType: "worker", agentId: "a-1" }),
  rec(3, 3, "git push origin main", { ...DENY, agentType: "worker", agentId: "a-2" }),
  rec(4, 20, "git push origin next", DENY),
];

const row = (extra: Partial<Conversation> = {}): Conversation =>
  ({ id: S1, user_id: "u-mara", username: "mara", kind: "person", harness: "claude-code", host: "iris", folder: "~/billing-web", question: "Move the packages", first_at: at(0), last_at: at(31), calls: 4, denied: 2, approvals: 0, ...extra });
const detailOf = (extra: Partial<ConversationDetail> = {}): ConversationDetail =>
  ({ ...row(), sessions: [{ id: S1, first_at: at(0), last_at: at(23), turns: 6 }, { id: S2, first_at: at(30), last_at: at(31), turns: 2 }], ...extra });

let areas: Record<string, true> | null = null;
let turns = TURNS;
let calls = CALLS;
let detail = detailOf();

beforeEach(() => {
  [areas, turns, calls, detail] = [null, TURNS, CALLS, detailOf()];
  vi.mocked(adminAreas).mockImplementation(() => areas);
  vi.mocked(getConversation).mockReset().mockImplementation(async () => ({ ...detail }));
  vi.mocked(conversationTurns).mockReset().mockImplementation(async (_id, { cursor }) => {
    const from = Number(cursor || 0);
    const next = turns[from + PAGE];
    return { items: turns.slice(from, from + PAGE), next_cursor: next ? String(from + PAGE) : "", ...(next ? { until: next.at } : {}) };
  });
  vi.mocked(conversationCalls).mockReset().mockImplementation(async (_id, from, to) => calls.filter((c) => {
    const t = (JSON.parse(c.ce) as { time: string }).time;
    return (!from || t >= from) && (!to || t < to);
  }));
  vi.mocked(downloadText).mockReset();
  vi.mocked(copyText).mockReset();
  window.history.replaceState(null, "", "/transcripts/" + S1);
});
afterEach(() => { vi.useRealTimers(); PAGE = 100; vi.restoreAllMocks(); });
let PAGE = 100;

const OTHER = row({ id: "other", question: "Why 500?", last_at: at(-1000), denied: 0, live: true });
const listOf = (extra: Partial<ReaderList> = {}): ReaderList => ({
  title: "All conversations", tags: ["Denied"], rows: [row(), OTHER, row({ id: "third", question: "Third", last_at: at(-2000), denied: 0 })], total: 709614, more: true, busy: false,
  onMore: vi.fn(), onBack: vi.fn(), onOpen: vi.fn(), ...extra,
});
const mount = async (props: { id?: string; search?: string; hit?: Hit | null; list?: ReaderList } = {}) => {
  const list = props.list || listOf();
  const ui = (p: typeof props) => <TooltipProvider><Reader id={p.id || S1} search={p.search || ""} hit={p.hit || null} list={p.list || list} /></TooltipProvider>;
  const view = render(ui(props));
  await waitFor(() => expect(document.querySelector("[data-exchange], [data-reader-missing], [data-reader-problem]")).not.toBeNull(), { timeout: 3000 });
  return { list, again: (p: typeof props) => view.rerender(ui(p)) };
};
const pane = () => document.querySelector<HTMLElement>("[data-reader-pane]")!;
const title = () => document.querySelector<HTMLElement>("[data-reader-title]")!;
const facts = () => document.querySelector("[data-reader-facts]")!.textContent;
const exchanges = () => [...document.querySelectorAll<HTMLElement>("[data-exchange]")];
const marks = () => [...pane().querySelectorAll("mark")].map((m) => m.textContent);
const current = () => [...document.querySelectorAll("[data-current]")].map((e) => e.getAttribute("data-turn") || "notes of " + e.getAttribute("data-notes"));
const place = () => document.querySelector("[data-reader-find]")?.textContent;
const hit = (id: string, min: number, extra: Partial<Hit> = {}): Hit => ({ turn: id, at: at(min), kind: "reply", text: "", ...extra });

describe("a conversation in the reader", () => {
  it("draws the question, one line for the work with what was stopped, the subagents and the answer", async () => {
    await mount();
    const [first] = exchanges();
    expect(first.textContent).toContain("mara13:10Move the packages\n  one by one");
    const line = within(first).getByRole("button", { name: /^2 actions/ });
    expect([line.textContent, line.getAttribute("aria-expanded")]).toEqual(["2 actions · 1 denied", "false"]);
    expect([...first.querySelectorAll("[data-act]")].map((e) => e.textContent)).toEqual(["git push origin nextDenied Only a person pushes to main.13:30"]);
    expect([...first.querySelectorAll("[data-sub]")].map((e) => e.textContent)).toEqual(["workerMove invoices13:12 to 13:24", "workerMove ledger1 denied13:13 to 13:27"]);
    expect(first.querySelector("[data-answer]")!.textContent).toBe("Claude Code13:33All moved.");
    expect(first.textContent).toContain("2 subagents");
  });

  it("opens the work line to what the agent wrote and then to every call", async () => {
    await mount();
    const [first] = exchanges();
    await userEvent.click(within(first).getByRole("button", { name: /2 actions/ }));
    const parts = [...first.querySelectorAll("[data-notes], [data-act]")].map((e) => e.textContent);
    expect(parts).toEqual(["I look at summer time first.", "rg old-dates13:11", "git push origin nextDenied Only a person pushes to main.13:30"]);
    await userEvent.click(within(first).getByRole("button", { name: /2 actions/ }));
    expect(first.querySelectorAll("[data-notes]")).toHaveLength(0);
  });

  it("draws a thin line where the next session starts", async () => {
    await mount();
    expect([...document.querySelectorAll("[data-new-session]")].map((e) => [e.getAttribute("data-new-session"), e.textContent])).toEqual([[S2, "New session, 13:40"]]);
    expect(exchanges()[1].querySelector("[data-new-session]")).not.toBeNull();
  });

  it("names the conversation, whose it is, where it ran and when", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-12-22T10:00:00Z"));
    detail = detailOf({ sponsor: "carol", live: true });
    await mount();
    expect(title().textContent).toBe("Move the packages");
    expect(facts()).toBe("mara, sponsor carol · Claude Code on iris · ~/billing-web · Yesterday 13:10 to 13:41 · secrets masked · live");
    expect(document.querySelector("[data-reader-user]")!.getAttribute("href")).toBe("/transcripts/user/u-mara");
    expect(document.querySelector("[data-open-session]")!.getAttribute("href")).toBe("/sessions/" + S2);
    expect(document.querySelector("[data-open-audit]")!.getAttribute("href")).toBe("/audit/" + S2);
  });

  it("says that only a part of the text is masked", async () => {
    turns = TURNS.map((t, i) => (i ? t : { ...t, mode: "verbatim" }));
    await mount();
    expect(facts()).toContain("partly masked");
  });

  it("says when a text is missing or cut, with its hash", async () => {
    turns = [turn("p1", 0, "prompt", "", { body_missing: true }), turn("r1", 1, "reply", "All moved.", { truncated: true })];
    calls = [];
    await mount();
    expect(document.querySelector("[data-body-missing]")!.textContent).toBe("The text of this turn is missing from the message store. Its hash on the audit chain proves the loss. Check the store and its retention. Hash sha256:p1");
    expect(document.querySelector("[data-truncated]")!.textContent).toBe("Truncated. Full content hash sha256:r1");
  });

  it("opens the audit record of a call", async () => {
    await mount();
    await userEvent.click(document.querySelector<HTMLElement>("[data-act]")!);
    expect((await screen.findByRole("dialog")).textContent).toContain("git push origin next");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("shows the server's sentence for a conversation that is not there", async () => {
    vi.mocked(getConversation).mockRejectedValue(new ApiError("No recorded conversation has this id.", 404));
    await mount({ id: "gone" });
    expect(document.querySelector("[data-reader-missing]")!.textContent).toBe("No recorded conversation has this id.");
    expect(title()).toBeNull();
  });

  it("shows why the text was not sent", async () => {
    const says = "strazad could not write the audit record of this read, so it did not send the recorded text. Check that the database takes writes, then try again.";
    vi.mocked(conversationTurns).mockRejectedValueOnce(new ApiError(says, 503));
    await mount();
    expect(document.querySelector("[data-reader-problem]")!.textContent).toContain("The conversation could not be read: " + says);
    expect(exchanges()).toHaveLength(0);
  });

  it("reads again on demand after a failed read", async () => {
    vi.mocked(getConversation).mockRejectedValueOnce(new ApiError("busy", 503));
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reload now" }));
    expect(await screen.findByText("All moved.")).toBeTruthy();
    expect(document.querySelector("[data-reader-problem]")).toBeNull();
  });
});

describe("a subagent", () => {
  it("opens as a conversation of its own, and the way back leads to its row and place", async () => {
    await mount();
    pane().scrollTop = 340;
    await userEvent.click(document.querySelector<HTMLElement>("[data-sub='id:a-2']")!);
    expect(title().textContent).toBe("worker");
    expect(facts()).toBe("Subagent of Claude Code · 13:13 to 13:27");
    expect(exchanges().map((e) => e.textContent)).toEqual(["Claude Code13:13Move ledger. Keep the formats.1 action · 1 deniedgit push origin mainDenied Only a person pushes to main.13:13worker13:27The summer time rule was wrong."]);
    expect(document.activeElement).toBe(title());
    expect(pane().scrollTop).toBe(0);
    await userEvent.click(within(pane()).getByRole("button", { name: "Move the packages" }));
    expect(document.activeElement).toBe(document.querySelector("[data-sub='id:a-2']"));
    expect(pane().scrollTop).toBe(340);
    expect(exchanges()).toHaveLength(2);
  });

  it("is left with Escape first, and the conversation with the next one", async () => {
    const { list } = await mount();
    await userEvent.click(document.querySelector<HTMLElement>("[data-sub='id:a-1']")!);
    await userEvent.keyboard("{Escape}");
    expect(title().textContent).toBe("Move the packages");
    expect(document.activeElement).toBe(document.querySelector("[data-sub='id:a-1']"));
    expect(list.onBack).not.toHaveBeenCalled();
    await userEvent.keyboard("{Escape}");
    expect(list.onBack).toHaveBeenCalledTimes(1);
  });

  it("stays open when Escape has closed something else", async () => {
    await mount();
    await userEvent.click(document.querySelector<HTMLElement>("[data-sub='id:a-1']")!);
    pane().addEventListener("keydown", (e) => e.preventDefault(), { once: true });
    fireEvent.keyDown(title(), { key: "Escape" });
    expect(title().textContent).toBe("worker");
  });

  // Codex records what a subagent answered and not what it was asked.
  it("shows how its answer starts when no task is recorded", async () => {
    turns = [turn("p1", 0, "prompt", "Check both"), turn("r1", 2, "reply", "I look first.\n## The `ledger` is **whole**. No row is lost.", { agent_id: "c-1", agent_type: "default", answer_at: 14 }), turn("r2", 3, "reply", "Done.")];
    calls = [];
    await mount();
    expect(document.querySelector("[data-sub]")!.textContent).toMatch(/^defaultThe ledger is whole\d/);
  });

  it("shows that it runs while the conversation is live", async () => {
    detail = detailOf({ live: true });
    turns = [turn("p1", 0, "prompt", "Move ledger")];
    calls = CALLS.slice(0, 2);
    await mount();
    expect(document.querySelector("[data-sub]")!.textContent).toBe("workerrunning");
    expect(document.querySelector("[data-working]")!.textContent).toBe("Claude Codeworking");
    await userEvent.click(document.querySelector<HTMLElement>("[data-sub]")!);
    expect(facts()).toBe("Subagent of Claude Code · 13:12 to now · running");
  });
});

describe("the search", () => {
  it("opens at a hit of the main agent and marks every place", async () => {
    const into = vi.spyOn(Element.prototype, "scrollIntoView");
    await mount({ search: "summer time", hit: hit("r2", 31) });
    expect(place()).toBe("4 of 4");
    expect(current()).toEqual(["r2"]);
    expect(marks()).toEqual(["summer time", "Summer time"]);
    expect(into.mock.instances.some((e) => (e as unknown as Element).textContent === "Summer time")).toBe(true);
    expect(document.querySelector("[data-sub='id:a-2']")!.textContent).toContain("1 hit");
  });

  it("opens inside the subagent that said it, in bold too, and steps on through the notes", async () => {
    await mount({ search: "summer time", hit: hit("l2", 17, LEDGER) });
    expect(title().textContent).toBe("worker");
    expect([place(), current(), marks()]).toEqual(["1 of 4", ["l2"], ["summer time"]]);
    expect(pane().querySelector("strong mark")).not.toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(title().textContent).toBe("Move the packages");
    expect([place(), current()]).toEqual(["2 of 4", ["notes of r1", "r1"]]);
    expect(pane().querySelector("[data-notes] code mark")).not.toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Previous" }));
    await userEvent.click(screen.getByRole("button", { name: "Previous" }));
    expect([place(), current()]).toEqual(["4 of 4", ["r2"]]);
  });

  it("goes from a subagent that a hit opened back to its row", async () => {
    const into = vi.spyOn(Element.prototype, "scrollIntoView");
    await mount({ search: "summer time", hit: hit("l2", 17, LEDGER) });
    into.mockClear();
    await userEvent.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.querySelector("[data-sub='id:a-2']"));
    expect(into.mock.instances).toContain(document.querySelector("[data-sub='id:a-2']"));
  });

  it("counts the hits when none was opened, and shows no control without one", async () => {
    const { again } = await mount({ search: "summer time" });
    expect(place()).toBe("4 hits");
    again({ search: "nowhere" });
    expect(place()).toBeUndefined();
  });

  it("opens at the turn of an exact value, which nothing marks", async () => {
    await mount({ hit: hit("l2", 17, LEDGER) });
    expect(title().textContent).toBe("worker");
    expect([place(), marks(), current()]).toEqual([undefined, [], ["l2"]]);
  });
});

describe("a hit whose text is gone", () => {
  it("opens at its turn, inside the subagent that said it", async () => {
    turns = TURNS.map((t) => (t.id === "l2" ? { ...t, content: "", body_missing: true } : t));
    await mount({ search: "summer time", hit: hit("l2", 17, LEDGER) });
    expect(title().textContent).toBe("worker");
    expect(current()).toEqual(["l2"]);
    expect(document.querySelector("[data-body-missing]")).not.toBeNull();
    expect(place()).toBe("3 hits");
  });

  it("reads everything of the conversation that the first answer named", async () => {
    PAGE = 3;
    await mount({ id: S2 });
    await waitFor(() => expect(exchanges()).toHaveLength(2));
    expect(vi.mocked(getConversation).mock.calls).toEqual([[S2]]);
    expect(new Set([...vi.mocked(conversationTurns).mock.calls, ...vi.mocked(conversationCalls).mock.calls].map((c) => c[0]))).toEqual(new Set([S1]));
  });
});

describe("the pages of a long conversation", () => {
  // A pane of 800 px that stands far from its end.
  const tall = (left: number) => {
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(800 + left);
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(800);
  };

  it("reads the next page only when the end comes near", async () => {
    PAGE = 6;
    tall(5000);
    await mount();
    expect(conversationTurns).toHaveBeenCalledTimes(1);
    expect(exchanges()).toHaveLength(1);
    expect(pane().textContent).toContain(READING_CONVERSATION);
    pane().scrollTop = 4000;
    fireEvent.scroll(pane());
    await waitFor(() => expect(exchanges()).toHaveLength(2));
    expect(vi.mocked(conversationCalls).mock.calls).toEqual([[S1, undefined, at(30), undefined], [S1, at(30), undefined, undefined]]);
    expect(pane().textContent).not.toContain(READING_CONVERSATION);
  });

  it("reads on by itself while the turns do not fill the pane", async () => {
    PAGE = 2;
    await mount();
    await waitFor(() => expect(exchanges()).toHaveLength(2));
    expect(conversationTurns).toHaveBeenCalledTimes(4);
  });

  it("reads the page of the hit before it shows a turn", async () => {
    PAGE = 2;
    tall(5000);
    await mount({ search: "summer time", hit: hit("l2", 17, LEDGER) });
    expect(title().textContent).toBe("worker");
    expect(conversationTurns).toHaveBeenCalledTimes(3);
  });

  it("drops the answer for a conversation that was left", async () => {
    let late: (d: ConversationDetail) => void = () => undefined;
    vi.mocked(getConversation).mockImplementationOnce(() => new Promise((r) => { late = r; }));
    const list = listOf();
    const ui = (id: string) => <TooltipProvider><Reader id={id} search="" hit={null} list={list} /></TooltipProvider>;
    const view = render(ui("slow"));
    await waitFor(() => expect(getConversation).toHaveBeenCalledTimes(1));
    detail = detailOf({ id: "other", question: "Only this" });
    view.rerender(ui("other"));
    await waitFor(() => expect(title()?.textContent).toBe("Only this"));
    await act(async () => late(detailOf({ id: "slow", question: "The slow one" })));
    expect(title().textContent).toBe("Only this");
    expect(vi.mocked(conversationTurns).mock.calls.every((c) => c[0] === "other")).toBe(true);
  });
});

describe("a live conversation", () => {
  it("adds what is new without a jump, and keeps what is open", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    detail = detailOf({ live: true });
    turns = TURNS.slice(0, 7);
    await mount();
    await act(async () => { fireEvent.click(document.querySelector("[data-work-line]")!); });
    pane().scrollTop = 120;
    const before = exchanges()[0];
    const focus = document.activeElement;
    turns = TURNS;
    calls = [...CALLS, rec(5, 30.5, "git status")];
    await act(async () => { await vi.advanceTimersByTimeAsync(LIVE_MS); });
    expect(exchanges()[1].textContent).toContain("Yes. Summer time holds.");
    expect(exchanges()[1].textContent).toContain("1 action");
    expect(exchanges()[0]).toBe(before);
    expect(before.querySelector("[data-notes]")).not.toBeNull();
    expect(pane().scrollTop).toBe(120);
    expect(document.activeElement).toBe(focus);
  });

  it("is not read again while the tab is hidden", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    detail = detailOf({ live: true });
    await mount();
    const n = vi.mocked(getConversation).mock.calls.length;
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    await act(async () => { await vi.advanceTimersByTimeAsync(3 * LIVE_MS); });
    expect(getConversation).toHaveBeenCalledTimes(n);
  });

  it("is read once when it has ended", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await mount();
    await act(async () => { await vi.advanceTimersByTimeAsync(3 * LIVE_MS); });
    expect(getConversation).toHaveBeenCalledTimes(1);
  });
});

describe("a right that is missing", () => {
  const all: Record<string, true> = { transcripts: true, audit: true, sessions: true, identity: true };
  const without = (area: string) => { const rest = { ...all }; delete rest[area]; areas = rest; };

  it("audit: no call is read or drawn, and one line says why", async () => {
    without("audit");
    await mount();
    expect(conversationCalls).not.toHaveBeenCalled();
    expect(document.querySelector("[data-needs-area]")!.textContent).toBe(needsArea("The tool calls are", "audit"));
    expect(document.querySelectorAll("[data-act]")).toHaveLength(0);
    expect(document.querySelector("[data-open-audit]")).toBeNull();
    // What the agent wrote before its answer is text, and stays in reach.
    await userEvent.click(screen.getByRole("button", { name: "Notes" }));
    expect(document.querySelector("[data-notes]")!.textContent).toBe("I look at summer time first.");
  });

  it("sessions: no machine, no folder and no way to the session", async () => {
    without("sessions");
    detail = detailOf({ host: undefined, folder: undefined });
    await mount();
    expect(facts()).toContain("mara · Claude Code · ");
    expect(document.querySelector("[data-open-session]")).toBeNull();
    expect(document.querySelector("[data-open-audit]")).not.toBeNull();
  });

  it("identity: no sponsor, and everything else stays", async () => {
    without("identity");
    await mount();
    expect(facts()).toContain("mara · Claude Code on iris · ");
    expect(document.querySelectorAll("[data-act]")).toHaveLength(1);
  });

  it("none: no line about a right", async () => {
    areas = all;
    await mount();
    expect(document.querySelector("[data-needs-area]")).toBeNull();
  });

  it("shows the text of a page whose calls are slow, and says so until they are there", async () => {
    const answer = vi.mocked(conversationCalls).getMockImplementation()!;
    let go: () => void = () => undefined;
    vi.mocked(conversationCalls).mockImplementationOnce(async (...asked) => { await new Promise<void>((r) => { go = r; }); return answer(...asked); });
    await mount();
    expect(document.querySelector("[data-behind]")!.textContent).toBe(READING_CALLS);
    expect(exchanges().length).toBeGreaterThan(0);
    expect(document.querySelector("[data-reader-problem]")).toBeNull();
    go();
    await waitFor(() => expect(document.querySelector("[data-behind]")).toBeNull());
  });

  it("says that older calls are still being read, only where calls show", async () => {
    detail = detailOf({ indexing: true });
    await mount();
    expect(document.querySelector("[data-indexing]")!.textContent).toBe(INDEXING);
  });
});

describe("the menu", () => {
  const pick = async (name: string) => {
    await userEvent.click(screen.getByRole("button", { name: "Export or copy" }));
    await userEvent.click(await screen.findByRole("menuitem", { name }));
  };

  it("exports every page, also those not read yet, with a header for each session", async () => {
    PAGE = 3;
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(9000);
    render(<TooltipProvider><Reader id={S1} search="" hit={null} list={listOf()} /></TooltipProvider>);
    await waitFor(() => expect(exchanges()).toHaveLength(1));
    await pick("Export as text");
    await waitFor(() => expect(downloadText).toHaveBeenCalledTimes(1));
    const [name, text, type] = vi.mocked(downloadText).mock.calls[0];
    expect([name, type]).toEqual(["straza-conversation-" + S1 + ".txt", "text/plain"]);
    expect(text.match(/^Session .*$/gm)).toEqual(["Session " + S1, "Session " + S2]);
    await pick("Export as JSON lines");
    await waitFor(() => expect(downloadText).toHaveBeenCalledTimes(2));
    const [lines, body] = vi.mocked(downloadText).mock.calls[1];
    expect(lines).toBe("straza-conversation-" + S1 + ".jsonl");
    expect(body.trimEnd().split("\n").map((l) => JSON.parse(l).id)).toEqual(TURNS.map((t) => t.id));
  });

  it("copies the id of the conversation, also when a session's id opened it", async () => {
    await mount({ id: S2 });
    await pick("Copy the conversation id");
    expect(copyText).toHaveBeenCalledWith(S1, "Copied.");
  });

  it("closes with Escape and leaves the conversation open", async () => {
    const { list } = await mount();
    await userEvent.click(screen.getByRole("button", { name: "Export or copy" }));
    await screen.findByRole("menu");
    await userEvent.keyboard("{Escape}");
    expect(list.onBack).not.toHaveBeenCalled();
  });
});

describe("the left column", () => {
  const rows = () => [...document.querySelectorAll<HTMLElement>("[data-reader-row]")];

  it("holds the way back, the number, the filters and the rows by day", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-12-21T20:00:00Z"));
    const { list } = await mount();
    const column = document.querySelector<HTMLElement>("[data-reader-list]")!;
    expect(document.querySelector("[data-reader-total]")!.textContent).toBe("709,614 conversations");
    expect([...document.querySelectorAll("[data-reader-tag]")].map((t) => t.textContent)).toEqual(["Denied"]);
    expect([...column.querySelectorAll("h3")].map((h) => h.textContent)).toEqual(["Today", "Yesterday"]);
    expect(rows().map((r) => r.textContent)).toEqual(["Move the packagesmara · ~/billing-web13:412 denied", "Why 500?mara · ~/billing-weblive", "Thirdmara · ~/billing-web03:50"]);
    expect(rows().map((r) => r.getAttribute("aria-current"))).toEqual(["true", null, null]);
    await userEvent.click(within(column).getByRole("button", { name: "All conversations" }));
    expect(list.onBack).toHaveBeenCalledTimes(1);
    await userEvent.click(within(column).getByRole("button", { name: "Load 50 more" }));
    expect(list.onMore).toHaveBeenCalledTimes(1);
    await userEvent.click(rows()[1]);
    expect(list.onOpen).toHaveBeenCalledWith(OTHER);
  });

  it("leaves the name out of a list that is one person's", async () => {
    await mount({ list: listOf({ title: "mara", total: null, tags: [], more: false }) });
    expect(rows()[0].textContent).toBe("Move the packages~/billing-web13:412 denied");
    expect(document.querySelector("[data-reader-total]")).toBeNull();
    expect(screen.queryByRole("button", { name: "Load 50 more" })).toBeNull();
  });

  it("shows the hit of a row with the text marked, at the time of the hit", async () => {
    await mount({ search: "summer", list: listOf({ rows: [row({ hit: hit("l2", 17, { text: "… the summer time rule" }), denied: undefined })] }) });
    expect(rows()[0].textContent).toBe("Move the packagesmara · ~/billing-web13:27… the summer time rule");
    expect(rows()[0].querySelector("mark")!.textContent).toBe("summer");
  });

  it("draws no line for a hit whose text is gone", async () => {
    await mount({ list: listOf({ rows: [row({ hit: hit("l2", 17), denied: undefined })] }) });
    expect(rows()[0].textContent).toBe("Move the packagesmara · ~/billing-web13:27");
    expect(document.querySelector("[data-reader-hit]")).toBeNull();
  });

  it("moves between its rows with the arrow keys, and Enter opens one", async () => {
    const { list } = await mount();
    rows()[0].focus();
    await userEvent.keyboard("{ArrowDown}{ArrowDown}{ArrowDown}{ArrowUp}");
    expect(document.activeElement).toBe(rows()[1]);
    await userEvent.keyboard("{Enter}");
    expect(list.onOpen).toHaveBeenCalledWith(OTHER);
  });

  it("gives the focus to the title of the conversation that opens", async () => {
    const { again } = await mount();
    expect(document.activeElement).toBe(title());
    rows()[1].focus();
    detail = detailOf({ id: "other", question: "Why 500?" });
    again({ id: "other" });
    await waitFor(() => expect(document.activeElement).toBe(title()));
    expect(title().textContent).toBe("Why 500?");
    expect(rows()[1].getAttribute("aria-current")).toBe("true");
  });

  it("draws no focus line around the title, which nobody can press", async () => {
    await mount();
    expect(document.activeElement).toBe(title());
    expect(title().getAttribute("tabindex")).toBe("-1");
    expect(title().className.split(" ")).toContain("outline-none!");
    expect(title().className).not.toContain("ring");
  });

  it("marks the row of the conversation when a session's id opened it", async () => {
    await mount({ id: S2 });
    expect(rows()[0].getAttribute("aria-current")).toBe("true");
  });
});
