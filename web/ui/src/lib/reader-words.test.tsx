import { afterEach, describe, expect, it, vi } from "vitest";
import { clocks, dayName, firstSentence, harnessName, newSession, spanWords, titleOf, waited } from "./reader-words";
import { setTimeZone } from "./timezone";

const NOW = Date.parse("2026-12-22T14:31:00Z");

afterEach(() => { setTimeZone("utc"); vi.unstubAllEnvs(); });

describe("the times of the reader", () => {
  it.each([
    ["2026-12-22T00:00:00Z", "Today"], ["2026-12-21T23:59:59Z", "Yesterday"], ["2026-12-20T12:00:00Z", "Sunday 20 December"], ["2026-01-01T12:00:00Z", "Thursday 1 January"],
    ["2025-12-18T12:00:00Z", "Thursday 18 December 2025"], ["2026-12-23T00:00:00Z", "Wednesday 23 December"], ["not a time", "not a time"],
  ])("names the day of %s", (iso, want) => {
    expect(dayName(iso, NOW)).toBe(want);
  });

  it("calls the last day of a year yesterday on the first of the next", () => {
    expect(dayName("2025-12-31T10:00:00Z", Date.parse("2026-01-01T10:00:00Z"))).toBe("Yesterday");
  });

  it("reads the day in the zone the console shows", () => {
    vi.stubEnv("TZ", "Pacific/Auckland");
    expect(dayName("2026-12-21T12:00:00Z", NOW)).toBe("Yesterday");
    setTimeZone("local");
    expect(dayName("2026-12-21T12:00:00Z", NOW)).toBe("Yesterday");
    expect(dayName("2026-12-22T12:00:00Z", NOW)).toBe("Today");
    expect(clocks("2026-12-22T12:00:00Z", "2026-12-22T12:05:00Z")).toBe("01:00 to 01:05");
  });

  it.each([
    ["2026-12-22T13:10:00Z", "2026-12-22T13:44:00Z", "Today 13:10 to 13:44"], ["2026-12-22T13:10:01Z", "2026-12-22T13:10:59Z", "Today 13:10"],
    ["2026-12-21T23:50:00Z", "2026-12-22T00:10:00Z", "Yesterday 23:50 to today 00:10"], ["2026-12-18T08:00:00Z", "2026-12-20T08:00:00Z", "Friday 18 December 08:00 to Sunday 20 December 08:00"],
  ])("says when a conversation ran, from %s to %s", (from, to, want) => {
    expect(spanWords(from, to, NOW)).toBe(want);
  });

  it("says where the next session starts, with the day when it changed", () => {
    expect(newSession("2026-12-22T14:02:00Z", false, NOW)).toBe("New session, 14:02");
    expect(newSession("2026-12-22T14:02:00Z", true, NOW)).toBe("New session, today 14:02");
    expect(newSession("2026-12-18T14:02:00Z", true, NOW)).toBe("New session, Friday 18 December 14:02");
  });

  it.each([[0, "0 s"], [400, "0 s"], [24000, "24 s"], [60000, "1 min"], [70000, "1 min 10 s"], [331000, "5 min 31 s"], [3600000, "1 h"], [3725000, "1 h 2 min"]])("says that a call waited %i ms", (ms, want) => {
    expect(waited(ms)).toBe("Waited " + want + ".");
  });
});

describe("the names of the reader", () => {
  it.each([["claude-code", "Claude Code"], ["claude-code/2.2.0", "Claude Code"], ["codex", "Codex"], ["homemade", "homemade"], ["", ""], [undefined, ""]])("reads the harness %s", (harness, want) => {
    expect(harnessName(harness)).toBe(want);
  });

  it.each([
    ["Move ledger. Keep the formats.", "Move ledger"], ["Why? Say so.", "Why?"], ["Read config.go and say", "Read config.go and say"], ["  One line\nand another", "One line"], ["Done.", "Done"], ["", ""],
    ["## **Billing** runs on `main`. More", "Billing runs on main"], ["2 * 3 * 4 is #24", "2 * 3 * 4 is #24"],
  ])("takes the first sentence of %j", (text, want) => {
    expect(firstSentence(text)).toBe(want);
  });

  it("calls a conversation by its question, its latest turn, or whose it is", () => {
    const c = { id: "1", user_id: "0199aa00-1111", harness: "codex", first_at: "", last_at: "" };
    expect(titleOf({ ...c, question: "Q", preview: "P" })).toBe("Q");
    expect(titleOf({ ...c, preview: "P" })).toBe("P");
    expect(titleOf({ ...c, username: "mara" })).toBe("mara on Codex");
    expect(titleOf(c)).toBe("0199aa00 on Codex");
  });
});
