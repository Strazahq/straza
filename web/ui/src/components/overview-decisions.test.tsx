import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Decisions, type Shown, Stopped } from "./overview-decisions";
import { MINUTE_MS, chartCeiling, dayBuckets, decisionHour } from "./overview-decision-chart";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { DecisionBucket, DecisionsBlock } from "@/lib/api";
import {
  DECIDED_NONE, DECIDED_PANEL, DECIDED_UNREAD, type DecisionWindow, LAST_HOUR_NONE, LAST_HOUR_READING, LAST_HOUR_UNREAD, LAST_HOUR_UNSUPPORTED, STOPPED_TITLE, STOPPED_UNREAD,
  bucketTitle, seatLine, stoppedRowLabel,
} from "@/lib/config-words";
import { take } from "@/lib/handoff";
import { navigate } from "@/lib/router";
import { setTimeZone } from "@/lib/timezone";

vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));

const HOUR_MS = 3600000;

const bucket = (hour: number, allowed: number, approval: number, denied: number) =>
  ({ start: "2026-09-13T" + String(hour).padStart(2, "0") + ":00:00Z", allowed, approval, denied });

// block fills the fields every window's answer carries.
const block = (buckets: DecisionBucket[], more: Partial<DecisionsBlock> = {}): DecisionsBlock => ({
  since: buckets[0]?.start || "", buckets, stopped: [], approvals: { approved: 0, denied: 0, expired: 0 }, servers: [], ...more,
});

const BLOCK: DecisionsBlock = block([bucket(0, 10, 0, 0), bucket(1, 4, 2, 1), bucket(2, 0, 0, 0)], {
  stopped: [{ app: "demo-tools", tool: "get-env", outcome: "denied", count: 23, reason: "dumps the process environment", seq: 4214 }],
});

const QUIET: DecisionsBlock = block([bucket(0, 0, 0, 0), bucket(1, 0, 0, 0)]);

// hoursTo is n hourly buckets, oldest first, the newest starting at last,
// one allowed call in each unless at says otherwise.
const hoursTo = (last: string, n: number, at: (start: string) => Partial<DecisionBucket> = () => ({})): DecisionBucket[] =>
  Array.from({ length: n }, (_, i) => {
    const start = new Date(Date.parse(last) - (n - 1 - i) * HOUR_MS).toISOString();
    return { start, allowed: 1, approval: 0, denied: 0, ...at(start) };
  });

// The last hour from 10:00: one call a minute, a busy minute at 10:30 and
// seven calls so far in the minute that is still running.
const minutesFrom = (first: number): DecisionBucket[] => Array.from({ length: 60 }, (_, i) => {
  const at = first + i;
  return { start: new Date(Date.parse("2026-09-13T10:00:00Z") + at * MINUTE_MS).toISOString(), allowed: at === 30 ? 5 : at === 59 ? 7 : 1, approval: at === 30 ? 2 : 0, denied: at === 30 ? 1 : 0, catalog: at === 30 ? 4 : 0 };
});
const MINUTES = minutesFrom(0);

// The four windows as the server answers them: the hour adds its minutes,
// 7 days sends 168 hours and 30 days sends 720.
const WEEK = block(hoursTo("2026-11-29T20:00:00Z", 168));
const MONTH = block(hoursTo("2026-11-29T20:00:00Z", 720));
const HOUR = { ...BLOCK, minutes: MINUTES };

const ready = (win: DecisionWindow, b: DecisionsBlock): Shown => ({ win, block: b, why: "" });
const panel = (shown: Shown, onWindow: (w: DecisionWindow) => void = () => {}) => <TooltipProvider><Decisions shown={shown} onWindow={onWindow} /></TooltipProvider>;
const strip = (shown: Shown) => render(panel(shown));
const table = (shown: Shown) => render(<TooltipProvider><Stopped shown={shown} /></TooltipProvider>);
const bars = () => Array.from(document.querySelectorAll<HTMLElement>("[data-bucket]"));
const total = (word: string) => document.querySelector('[data-total="' + word + '"]')?.textContent ?? null;

describe("the decisions strip", () => {
  it("draws one bar an hour, with the hour's numbers on it", () => {
    strip(ready("day", BLOCK));
    expect(bars().length).toBe(3);
    expect(bars()[1].getAttribute("aria-label")).toBe(bucketTitle("01:00", "02:00", 4, 2, 1));
    // The hour that held and denied carries three bars; a quiet hour one.
    expect(bars()[1].querySelectorAll(".chart-stack > span").length).toBe(3);
    expect(bars()[0].querySelectorAll(".chart-stack > span").length).toBe(1);
  });

  it("scales low and high traffic without clipping, and labels midnight in UTC", () => {
    for (const [count, ceiling] of [[0, 2], [3, 5], [11, 20], [625, 1000], [15001, 20000]]) {
      expect(chartCeiling(count)).toBe(ceiling);
    }
    expect(decisionHour("2026-09-13T23:00:00Z", 1)).toBe("00:00");
  });

  it("supports keyboard inspection, exact hourly evidence and return focus", async () => {
    strip(ready("day", BLOCK));
    const hourBars = screen.getAllByRole("button", { name: /UTC:/ });
    await userEvent.click(hourBars[0]);
    expect(screen.getByRole("dialog").textContent).toContain("Hourly tool decisions");
    await userEvent.keyboard("{Escape}");
    expect(document.activeElement).toBe(hourBars[0]);
    await userEvent.keyboard("{ArrowRight}");
    expect(document.activeElement).toBe(hourBars[1]);
    expect(screen.getByRole("tooltip").textContent).toContain("Allowed4Denied1Needs approval2");
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).toBeNull();
    await userEvent.keyboard("{Enter}");
    const evidence = screen.getByRole("dialog");
    expect(evidence.textContent).toContain("Allowed4Denied1Needs approval2");
    expect(within(evidence).getByRole("link", { name: "Open Audit" })).toBeTruthy();
  });

  it.each<[DecisionWindow, string]>([
    ["hour", "Tool decisions recorded by the gateway and hooks in the last hour, one bar per minute, counted again every 5 s. A call that waited for a person counts as allowed once approved, as denied once denied or expired, and as needs approval while it waits. A read of the tool list runs no tool, so it is counted apart."],
    ["day", "Tool decisions recorded by the gateway and hooks in the last 24 hours. A call that waited for a person counts as allowed once approved, as denied once denied or expired, and as needs approval while it waits. A read of the tool list runs no tool, so it is counted apart."],
    ["7d", "Tool decisions recorded by the gateway and hooks in the last 7 days, one bar per hour. A call that waited for a person counts as allowed once approved, as denied once denied or expired, and as needs approval while it waits. A read of the tool list runs no tool, so it is counted apart."],
    ["30d", "Tool decisions recorded by the gateway and hooks in the last 30 days, one bar per day. A call that waited for a person counts as allowed once approved, as denied once denied or expired, and as needs approval while it waits. A read of the tool list runs no tool, so it is counted apart."],
  ])("says in its help for %s what a bar is and that a held call counts by how its hold ended", async (win, sentence) => {
    strip(ready(win, win === "hour" ? HOUR : win === "7d" ? WEEK : win === "30d" ? MONTH : BLOCK));
    await userEvent.pointer({ keys: "[MouseLeft]", target: screen.getByRole("button", { name: "Help: " + DECIDED_PANEL }) });
    expect(screen.getByRole("tooltip").textContent).toBe(sentence);
  });

  it.each<[string, Shown, string]>([
    ["no call was decided in the 24 hours", ready("day", QUIET), DECIDED_NONE],
    ["no call was decided in the 7 days", ready("7d", block(hoursTo("2026-11-29T20:00:00Z", 168, () => ({ allowed: 0 })))), "No tool decisions recorded in the last 7 days."],
    ["no call was decided in the 30 days", ready("30d", block(hoursTo("2026-11-29T20:00:00Z", 720, () => ({ allowed: 0 })))), "No tool decisions recorded in the last 30 days."],
    ["the server sends no block", { win: "day", block: null, why: "unread" }, DECIDED_UNREAD],
    ["this session may not read the counts", { win: "day", block: null, why: "denied" }, seatLine(DECIDED_PANEL, "config")],
    ["this session may not read the counts of 7 days", { win: "7d", block: null, why: "denied" }, seatLine(DECIDED_PANEL, "config")],
    ["the first read of 30 days failed", { win: "30d", block: null, why: "unread" }, DECIDED_UNREAD],
  ])("says what would be here when %s", (_name, shown, sentence) => {
    strip(shown);
    expect(screen.getByText(sentence)).toBeTruthy();
    expect(bars()).toHaveLength(0);
    expect(total("allowed")).toBeNull();
  });

  it("shows neither a sentence nor bars while the first read of 7 days is on its way", () => {
    strip({ win: "7d", block: null, why: "reading" });
    expect(document.querySelector("[data-panel-note]")).toBeNull();
    expect(bars()).toHaveLength(0);
  });

  it.each<[string, (number | undefined)[], string | null]>([
    ["the sum of the hours beside the totals", [200, 20, 0], "220Tool list reads"],
    ["nothing when no catalog was read", [0, 0, 0], null],
    ["nothing when the server sends no catalog count", [undefined, undefined, undefined], null],
    ["the hours that carry a count when others carry none", [undefined, 1500, undefined], "1,500Tool list reads"],
  ])("counts catalog reads apart from the tool calls: %s", (_name, reads, want) => {
    strip(ready("day", { ...BLOCK, buckets: BLOCK.buckets.map((b, i) => (reads[i] === undefined ? b : { ...b, catalog: reads[i] })) }));
    expect(total("allowed")).toBe("14Allowed");
    expect(total("denied")).toBe("1Denied");
    expect(total("needs approval")).toBe("2Needs approval");
    expect(total("catalog")).toBe(want);
    // The catalog sits in the totals' row as its fourth cell, apart from the three outcomes.
    expect(document.querySelectorAll("[data-decided-totals] > [data-total]:not([data-total=catalog])")).toHaveLength(3);
  });

  it("reads a day of catalog reads alone as no tool decisions", () => {
    strip(ready("day", { ...QUIET, buckets: QUIET.buckets.map((b) => ({ ...b, catalog: 40 })) }));
    expect(screen.getByText(DECIDED_NONE)).toBeTruthy();
    expect(document.querySelector("[data-total]")).toBeNull();
  });
});

describe("the window switch", () => {
  const pressed = () => within(screen.getByRole("group", { name: "Window" })).getAllByRole("button").map((b) => b.textContent + ":" + b.getAttribute("aria-pressed"));

  it("offers the four windows and a period of one's own, and reports the window that was picked", async () => {
    const onWindow = vi.fn();
    const view = render(panel(ready("day", BLOCK), onWindow));
    expect(pressed()).toEqual(["1 hour:false", "24 hours:true", "7 days:false", "30 days:false", "Custom:false"]);
    for (const [label, win] of [["1 hour", "hour"], ["7 days", "7d"], ["30 days", "30d"], ["24 hours", "day"]]) {
      await userEvent.click(screen.getByRole("button", { name: label }));
      expect(onWindow).toHaveBeenLastCalledWith(win);
    }
    view.rerender(panel(ready("7d", WEEK), onWindow));
    expect(pressed()).toEqual(["1 hour:false", "24 hours:false", "7 days:true", "30 days:false", "Custom:false"]);
  });

  it.each<[DecisionWindow, DecisionsBlock, number, string]>([
    ["hour", HOUR, 60, "Decisions per minute"],
    ["day", block(hoursTo("2026-11-29T20:00:00Z", 24)), 24, "Decisions per hour"],
    ["7d", WEEK, 168, "Decisions per hour"],
    // 720 hours from 21:00 touch 31 days, the oldest and the newest in part.
    ["30d", MONTH, 31, "Decisions per day"],
    // 720 hours from midnight fill 30 days.
    ["30d", block(hoursTo("2026-11-29T23:00:00Z", 720)), 30, "Decisions per day"],
  ])("draws the bars of %s, one for each bucket or day the window touches, and totals that are their sums", (win, b, count, caption) => {
    strip(ready(win, b));
    expect(bars()).toHaveLength(count);
    expect(document.querySelector(".chart-caption")?.textContent).toBe(caption + "UTC");
    const drawn = bars().map((bar) => Number(/: (\d+) allowed/.exec(bar.getAttribute("aria-label") || "")?.[1]));
    expect(total("allowed")).toBe(drawn.reduce((a, c) => a + c, 0).toLocaleString("en-US") + "Allowed");
  });

  it("labels an hour of the 7 days with its day, and the days of the 7 days at their midnight in UTC", () => {
    strip(ready("7d", WEEK));
    expect(bars()[0].getAttribute("aria-label")).toBe("22 Nov 21:00 to 22:00 UTC: 1 allowed, 0 needs approval, 0 denied");
    expect(Array.from(document.querySelectorAll(".chart-x span")).map((x) => x.textContent)).toEqual(["23 Nov", "24 Nov", "25 Nov", "26 Nov", "27 Nov", "28 Nov", "29 Nov"]);
  });

  it("labels five days of 30 days under their own bars, from the oldest to the newest", () => {
    strip(ready("30d", MONTH));
    expect(Array.from(document.querySelectorAll(".chart-x span")).map((x) => x.textContent)).toEqual(["30 Oct", "6 Nov", "14 Nov", "22 Nov", "29 Nov"]);
    expect(document.querySelector('.chart-x span[data-edge="first"]')?.textContent).toBe("30 Oct");
    expect(document.querySelector('.chart-x span[data-edge="last"]')?.textContent).toBe("29 Nov");
  });

  it("opens the sheet of one day in 30 days", async () => {
    strip(ready("30d", MONTH));
    await userEvent.click(bars()[30]);
    const sheet = screen.getByRole("dialog");
    expect(sheet.textContent).toContain("Tool decisions in one day");
    expect(sheet.textContent).toContain("2026-11-29");
    expect(sheet.textContent).toContain("Allowed21Denied0Needs approval0");
  });
});

describe("a period of one's own", () => {
  const NOW = Date.parse("2026-11-29T20:20:00Z");
  const field = (label: string) => screen.getByLabelText(label) as HTMLInputElement;
  const say = () => document.querySelector("[data-own-say]") as HTMLElement;
  const tz = process.env.TZ;
  beforeEach(() => { vi.useFakeTimers({ toFake: ["Date"], now: NOW }); });
  afterEach(() => {
    vi.useRealTimers();
    act(() => setTimeZone("utc"));
    process.env.TZ = tz;
  });

  it("opens on the last 7 days and offers its fields only then", async () => {
    const onWindow = vi.fn();
    const view = render(panel(ready("30d", MONTH), onWindow));
    expect(document.querySelector("[data-own-days]")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Custom" }));
    expect(onWindow).toHaveBeenLastCalledWith("2026-11-23..2026-11-29");
    view.rerender(panel({ win: "2026-11-23..2026-11-29", block: null, why: "reading" }, onWindow));
    expect(screen.getByRole("button", { name: "Custom" }).getAttribute("aria-pressed")).toBe("true");
    expect([field("First day").value, field("Last day").value]).toEqual(["2026-11-23", "2026-11-29"]);
    expect([field("First day").min, field("Last day").max]).toEqual(["2026-09-29", "2026-11-29"]);
    expect(document.querySelector("[data-own-days]")?.textContent).toContain("UTC");
    expect(say().textContent).toBe("Straza keeps these counts for 62 days, back to 29 Sep.");
    await userEvent.click(screen.getByRole("button", { name: "Custom" }));
    expect(onWindow).toHaveBeenCalledTimes(1);
  });

  it("hands over each period the server counts, and says what is wrong with every other", () => {
    const onWindow = vi.fn();
    render(panel(ready("2026-11-23..2026-11-29", WEEK), onWindow));
    const steps: [string, string, string | null, string][] = [
      ["First day", "2026-11-10", "2026-11-10..2026-11-29", "Straza keeps these counts for 62 days, back to 29 Sep."],
      ["Last day", "2026-11-09", null, "The first day is after the last day."],
      ["First day", "2026-11-09", "2026-11-09..2026-11-09", "Straza keeps these counts for 62 days, back to 29 Sep."],
      ["Last day", "2026-11-30", null, "The last day is later than today."],
      ["Last day", "", null, "Straza keeps these counts for 62 days, back to 29 Sep."],
      ["Last day", "2026-11-29", "2026-11-09..2026-11-29", "Straza keeps these counts for 62 days, back to 29 Sep."],
      ["First day", "2026-09-28", null, "Straza keeps these counts for 62 days, back to 29 Sep."],
    ];
    for (const [label, day, want, sentence] of steps) {
      onWindow.mockClear();
      fireEvent.change(field(label), { target: { value: day } });
      expect(onWindow.mock.calls).toEqual(want ? [[want]] : []);
      expect(say().textContent).toBe(sentence);
    }
    expect(field("First day").getAttribute("aria-invalid")).toBe("true");
    expect(field("First day").getAttribute("aria-describedby")).toBe(say().id);
    expect(say().className).toContain("text-danger");
  });

  it("follows the zone of the header in its fields", () => {
    process.env.TZ = "Pacific/Kiritimati";
    render(panel(ready("2026-11-23..2026-11-29", WEEK)));
    expect(field("Last day").max).toBe("2026-11-29");
    act(() => setTimeZone("local"));
    expect(field("Last day").max).toBe("2026-11-30");
    expect(document.querySelector("[data-own-days]")?.textContent).toContain("Local");
  });

  it.each<[string, DecisionWindow, DecisionBucket[], number, string, string[]]>([
    ["one day by the hour, with the clock under it", "2026-11-29..2026-11-29", hoursTo("2026-11-29T20:00:00Z", 21), 21, "Decisions per hour", ["00:00", "05:00", "10:00", "15:00", "21:00"]],
    ["7 days by the hour", "2026-11-23..2026-11-29", hoursTo("2026-11-29T20:00:00Z", 165), 165, "Decisions per hour", ["23 Nov", "24 Nov", "25 Nov", "26 Nov", "27 Nov", "28 Nov", "29 Nov"]],
    ["8 days by the day", "2026-11-22..2026-11-29", hoursTo("2026-11-29T20:00:00Z", 189), 8, "Decisions per day", ["22 Nov", "24 Nov", "26 Nov", "28 Nov", "29 Nov"]],
  ])("draws %s", (_name, win, hours, count, caption, axis) => {
    strip(ready(win, block(hours)));
    expect(bars()).toHaveLength(count);
    expect(document.querySelector(".chart-caption")?.textContent).toBe(caption + "UTC");
    expect(screen.getByRole("group", { name: caption })).toBeTruthy();
    expect(Array.from(document.querySelectorAll(".chart-x span")).map((x) => x.textContent)).toEqual(axis);
    expect(total("allowed")).toBe(hours.length + "Allowed");
  });

  it("names the period in the help, the empty sentence and the pill of the period before", async () => {
    const days = "2026-11-10..2026-11-29" as const;
    const view = strip(ready(days, block(hoursTo("2026-11-29T20:00:00Z", 477), { before: { allowed: 3, approval: 0, denied: 0 } })));
    expect(document.querySelector('[data-total="allowed"] [data-before]')?.textContent).toBe("3 the period before");
    await userEvent.pointer({ keys: "[MouseLeft]", target: screen.getByRole("button", { name: "Help: " + DECIDED_PANEL }) });
    expect(screen.getByRole("tooltip").textContent).toContain("Tool decisions recorded by the gateway and hooks from 10 Nov to 29 Nov, one bar per day. A call that waited");
    view.unmount();
    strip(ready("2026-11-29..2026-11-29", block(hoursTo("2026-11-29T20:00:00Z", 21, () => ({ allowed: 0 })))));
    expect(screen.getByText("No tool decisions recorded on 29 Nov.")).toBeTruthy();
  });

  it("says that older records are still counted, as 30 days do", () => {
    strip(ready("2026-11-10..2026-11-29", { ...block(hoursTo("2026-11-29T20:00:00Z", 477)), counting: { through: "2026-11-21T00:00:00Z" } }));
    expect(document.querySelector("[data-counting]")?.textContent).toBe("Counting older records");
    expect(document.querySelector("[data-counted-to]")?.textContent).toBe("counted up to 21 Nov");
    expect(bars().filter((b) => b.hasAttribute("data-off"))).toHaveLength(9);
  });
});

describe("the days of 30 days", () => {
  // One denied call at 23:00 UTC on 28 Nov, which is midnight of 29 Nov in Prague.
  const LATE = block(hoursTo("2026-11-29T20:00:00Z", 720, (start) => (start === "2026-11-28T23:00:00.000Z" ? { denied: 5 } : {})));
  const tz = process.env.TZ;
  afterEach(() => {
    act(() => setTimeZone("utc"));
    process.env.TZ = tz;
  });

  it("sums the hours into the days of the zone the header shows, and counts all 720 of them", () => {
    process.env.TZ = "Europe/Prague";
    strip(ready("30d", LATE));
    expect(bars()).toHaveLength(31);
    expect(bars()[0].getAttribute("aria-label")).toBe("30 Oct: 3 allowed, 0 needs approval, 0 denied");
    expect(bars()[29].getAttribute("aria-label")).toBe("28 Nov: 24 allowed, 0 needs approval, 5 denied");
    expect(bars()[30].getAttribute("aria-label")).toBe("29 Nov: 21 allowed, 0 needs approval, 0 denied");
    expect(total("allowed")).toBe("720Allowed");
    expect(total("denied")).toBe("5Denied");

    act(() => setTimeZone("local"));
    expect(bars()).toHaveLength(31);
    expect(document.querySelector(".chart-caption")?.textContent).toBe("Decisions per dayLocal");
    expect(bars()[0].getAttribute("aria-label")).toBe("30 Oct: 2 allowed, 0 needs approval, 0 denied");
    expect(bars()[29].getAttribute("aria-label")).toBe("28 Nov: 24 allowed, 0 needs approval, 0 denied");
    expect(bars()[30].getAttribute("aria-label")).toBe("29 Nov: 22 allowed, 0 needs approval, 5 denied");
    expect(total("allowed")).toBe("720Allowed");
    expect(total("denied")).toBe("5Denied");
  });

  it("keeps every day the hours touch, the oldest in part", () => {
    const days = dayBuckets(hoursTo("2026-11-29T20:00:00Z", 720), "utc");
    expect(days).toHaveLength(31);
    expect(days[0].start).toBe("2026-10-30T00:00:00.000Z");
    expect(days[0].allowed).toBe(3);
    expect(days[30].allowed).toBe(21);
    expect(days.reduce((n, d) => n + d.allowed, 0)).toBe(720);
  });
});

describe("the period before", () => {
  it("shows a pill under Allowed and Denied with the count of the period before", () => {
    strip(ready("7d", { ...WEEK, before: { allowed: 21916, approval: 4, denied: 0 } }));
    const pill = (word: string) => document.querySelector('[data-total="' + word + '"] [data-before]');
    expect(pill("allowed")?.textContent).toBe("21,916 the 7 days before");
    expect(pill("allowed")?.getAttribute("data-trend")).toBe("down");
    expect(pill("denied")?.textContent).toBe("0 the 7 days before");
    expect(pill("denied")?.getAttribute("data-trend")).toBe("same");
    expect(pill("needs approval")).toBeNull();
  });

  it("names the window's period before in each window", () => {
    strip(ready("day", { ...BLOCK, before: { allowed: 3, approval: 0, denied: 1 } }));
    expect(document.querySelector('[data-total="allowed"] [data-before]')?.textContent).toBe("3 the 24 hours before");
    expect(document.querySelector('[data-total="allowed"] [data-before]')?.getAttribute("data-trend")).toBe("up");
  });

  it("shows no pill when the server sends no period before", () => {
    strip(ready("30d", MONTH));
    expect(document.querySelector("[data-before]")).toBeNull();
  });
});

describe("the state while older records are counted", () => {
  const chip = () => document.querySelector("[data-counting]")?.textContent ?? null;
  const pill = () => document.querySelector("[data-counted-to]")?.textContent ?? null;
  const off = () => bars().filter((b) => b.hasAttribute("data-off")).length;

  it("hatches the hours after the date 7 days are counted up to, and leaves them out of the totals", () => {
    strip(ready("7d", { ...WEEK, counting: { through: "2026-11-27T00:00:00Z" } }));
    expect(chip()).toBe("Counting older records");
    expect(pill()).toBe("counted up to 27 Nov");
    expect(document.querySelector("[data-hatch]")).toBeTruthy();
    expect(bars()).toHaveLength(168);
    expect(off()).toBe(69);
    expect(total("allowed")).toBe("99Allowed");
  });

  it("hatches the days of 30 days after the date, in the zone the header shows", () => {
    strip(ready("30d", { ...MONTH, counting: { through: "2026-11-21T00:00:00Z" } }));
    expect(chip()).toBe("Counting older records");
    expect(pill()).toBe("counted up to 21 Nov");
    expect(bars()).toHaveLength(31);
    expect(off()).toBe(9);
    expect(total("allowed")).toBe((3 + 21 * 24).toLocaleString("en-US") + "Allowed");
  });

  it.each<[DecisionWindow, DecisionsBlock, string, string, number]>([
    ["7d", WEEK, "2026-11-21T00:00:00Z", "counted up to 21 Nov", 168],
    ["30d", MONTH, "2026-10-01T00:00:00Z", "counted up to 1 Oct", 31],
  ])("hatches every bar of %s and claims neither a total nor an empty window when the count has not reached the window yet", (win, b, through, upTo, count) => {
    strip(ready(win, { ...b, counting: { through } }));
    expect(chip()).toBe("Counting older records");
    expect(pill()).toBe(upTo);
    expect(screen.queryByText(/^No tool decisions recorded/)).toBeNull();
    expect(bars()).toHaveLength(count);
    expect(off()).toBe(count);
    expect(document.querySelector("[data-total]")).toBeNull();
  });

  // Right after an upgrade the server counts older records before it has
  // stored a first position, and sends counting with no date.
  it.each<[DecisionWindow, DecisionsBlock, number]>([["7d", WEEK, 168], ["30d", MONTH, 31]])("reads counting with no date in %s as nothing counted yet", (win, b, count) => {
    strip(ready(win, { ...b, counting: {} }));
    expect(chip()).toBe("Counting older records");
    expect(pill()).toBeNull();
    expect(document.querySelector("[data-hatch]")).toBeTruthy();
    expect(bars()).toHaveLength(count);
    expect(off()).toBe(count);
    expect(document.querySelector("[data-total]")).toBeNull();
    expect(screen.queryByText(/^No tool decisions recorded/)).toBeNull();
  });

  it.each<[DecisionWindow, DecisionsBlock]>([["day", BLOCK], ["hour", HOUR]])("shows nothing of it in %s", (win, b) => {
    strip(ready(win, { ...b, counting: { through: "2026-09-13T00:00:00Z" } }));
    expect(chip()).toBeNull();
    expect(document.querySelector("[data-hatch]")).toBeNull();
    expect(off()).toBe(0);
  });

  it("shows nothing of it once every record is counted", () => {
    strip(ready("30d", MONTH));
    expect(chip()).toBeNull();
    expect(pill()).toBeNull();
    expect(document.querySelector("[data-hatch]")).toBeNull();
  });
});

describe("the last hour view", () => {
  it("draws one bar a minute and counts the same hour in the totals", () => {
    strip(ready("hour", HOUR));
    expect(bars()).toHaveLength(60);
    expect(total("allowed")).toBe("70Allowed");
    expect(total("denied")).toBe("1Denied");
    expect(total("needs approval")).toBe("2Needs approval");
    expect(total("catalog")).toBe("4Tool list reads");
    const chart = screen.getByRole("group", { name: "Calls decided per minute over the last hour" });
    expect(chart.querySelector(".chart-caption")?.textContent).toBe("Decisions per minuteUTC");
    expect(Array.from(chart.querySelectorAll(".chart-x span")).map((x) => x.textContent)).toEqual(["10:00", "10:15", "10:30", "10:45", "11:00"]);
    expect(bars()[30].getAttribute("aria-label")).toBe(bucketTitle("10:30", "10:31", 5, 2, 1));
    expect(decisionHour("2026-09-13T23:59:00Z", 1, MINUTE_MS)).toBe("00:00");
  });

  it("says so far on the minute that is still running, on its bar, its tooltip and its sheet", async () => {
    strip(ready("hour", HOUR));
    expect(bars()[59].getAttribute("aria-label")).toBe("10:59 to 11:00 UTC, so far: 7 allowed, 0 needs approval, 0 denied");
    act(() => bars()[59].focus());
    expect(screen.getByRole("tooltip").textContent).toContain("10:59 to 11:00 UTC, so far");
    await userEvent.keyboard("{Enter}");
    const running = screen.getByRole("dialog");
    expect(running.textContent).toContain("Tool decisions in one minute");
    expect(running.textContent).toContain("2026-09-13 · 10:59 to 11:00 UTC, so far");
    expect(running.textContent).toContain("Allowed7Denied0Needs approval0");
    expect(within(running).getByRole("link", { name: "Open Audit" })).toBeTruthy();
    await userEvent.keyboard("{Escape}");
    expect(document.activeElement).toBe(bars()[59]);

    await userEvent.click(bars()[30]);
    const ended = screen.getByRole("dialog");
    expect(ended.textContent).toContain("2026-09-13 · 10:30 to 10:31 UTC");
    expect(ended.textContent).not.toContain("so far");
  });

  it("moves between minutes with the arrow keys and keeps the tooltip on its minute when the window moves on", async () => {
    const view = strip(ready("hour", HOUR));
    act(() => bars()[58].focus());
    await userEvent.keyboard("{ArrowRight}");
    expect(document.activeElement).toBe(bars()[59]);
    await userEvent.keyboard("{Home}");
    expect(document.activeElement).toBe(bars()[0]);
    await userEvent.keyboard("{End}");
    expect(screen.getByRole("tooltip").textContent).toContain("10:59 to 11:00 UTC, so far");
    // A refresh one minute later: 10:59 has ended and sits one column to the left.
    view.rerender(panel(ready("hour", { ...BLOCK, minutes: minutesFrom(1) })));
    expect(document.activeElement).toBe(bars()[58]);
    expect(screen.getByRole("tooltip").textContent).toContain("10:59 to 11:00 UTC");
    expect(screen.getByRole("tooltip").textContent).not.toContain("so far");
    expect(bars()[58].getAttribute("aria-describedby")).toBe(screen.getByRole("tooltip").id);
  });

  it.each<[string, Shown, string]>([
    ["the first read has not answered", { win: "hour", block: null, why: "reading" }, LAST_HOUR_READING],
    ["the server sends no minutes", { win: "hour", block: null, why: "unsupported" }, LAST_HOUR_UNSUPPORTED],
    ["the read failed before any minutes arrived", { win: "hour", block: null, why: "unread" }, LAST_HOUR_UNREAD],
    ["no call was decided in the hour", ready("hour", { ...BLOCK, minutes: MINUTES.map((m) => ({ ...m, allowed: 0, approval: 0, denied: 0 })) }), LAST_HOUR_NONE],
  ])("says one sentence in place of the chart when %s", (_name, shown, sentence) => {
    strip(shown);
    expect(screen.getByText(sentence)).toBeTruthy();
    expect(bars()).toHaveLength(0);
    expect(total("allowed")).toBeNull();
  });
});

describe("what was stopped", () => {
  it("opens Audit on the newest record of the row that carries the reason it shows", async () => {
    table(ready("day", BLOCK));
    await userEvent.click(screen.getByRole("button", { name: stoppedRowLabel("demo-tools / get-env") }));
    expect(screen.getByRole("dialog").textContent).toContain("dumps the process environment");
    await userEvent.click(screen.getByRole("button", { name: "Open in Audit" }));
    expect(take<{ seq: number }>("audit")).toEqual({ seq: 4214 });
    expect(vi.mocked(navigate)).toHaveBeenCalledWith("audit");
  });

  it.each<[DecisionWindow, string]>([
    ["hour", "Newest recorded reason for this tool and outcome in the last hour."],
    ["day", "Newest recorded reason for this tool and outcome in the last 24 hours."],
    ["7d", "Newest recorded reason for this tool and outcome in the last 7 days."],
    ["30d", "Newest recorded reason for this tool and outcome in the last 30 days."],
  ])("names the newest reason of the %s window in the reason sheet", async (win, sentence) => {
    table(ready(win, BLOCK));
    await userEvent.click(screen.getByRole("button", { name: stoppedRowLabel("demo-tools / get-env") }));
    expect(within(screen.getByRole("dialog")).getByText(sentence)).toBeTruthy();
  });

  it("lists the approved tools after the stopped ones, and the other tools last", () => {
    table(ready("30d", block([], {
      stopped: [{ app: "erp", tool: "drop_table", outcome: "denied", count: 1, reason: "Straza: no", seq: 5 }, { app: "", tool: "shell.exec", outcome: "approval", count: 1, reason: "", seq: 6 }],
      approved: [{ app: "ghapp", tool: "pr_merge", count: 19, by: "alice", at: "2026-11-29T09:12:00Z", reason: "", seq: 7 }, { app: "", tool: "shell.exec", count: 4, by: "bob", at: "2026-11-28T09:12:00Z", reason: "", seq: 8 }],
      approvedOther: 1200,
    })));
    const lines = Array.from(document.querySelectorAll("[data-panel=stopped] tbody tr")).map((tr) => Array.from(tr.querySelectorAll("td")).map((td) => td.textContent));
    expect(lines).toEqual([
      ["erp / drop_table", "1", "denied", "View reason"], ["shell.exec", "1", "needs approval", "View reason"],
      ["ghapp / pr_merge", "19", "approved", "View reason"], ["shell.exec", "4", "approved", "View reason"], ["other tools", "1,200", "approved", ""],
    ]);
    const chips = Array.from(document.querySelectorAll('[data-panel=stopped] [data-outcome="approved"]'));
    expect(chips.every((c) => c.querySelector("svg.lucide-check"))).toBe(true);
    expect(chips.map((c) => c.getAttribute("data-tone"))).toEqual(["ok", "ok", "ok"]);
  });

  it("leaves the reason out for a reader who may read neither approvals nor the audit log", async () => {
    table(ready("7d", block([], { approved: [{ app: "ghapp", tool: "pr_merge", count: 19, by: "alice", reason: "", seq: 4711 }] })));
    await userEvent.click(screen.getByRole("button", { name: stoppedRowLabel("ghapp / pr_merge") }));
    const sheet = screen.getByRole("dialog");
    expect(Array.from(sheet.querySelectorAll("dt")).map((dt) => dt.textContent)).toEqual(["Outcome", "Count", "Decided by"]);
    expect(sheet.querySelector("[data-approved-by]")?.textContent).toBe("alice");
  });

  it.each<[string, string, string]>([
    ["with the reason they gave", "Checked with the team", "“Checked with the team”"],
    ["who gave no reason", "", "none given"],
  ])("names who approved the newest request, %s, and opens its record", async (_name, reason, want) => {
    table(ready("7d", block([], { approved: [{ app: "ghapp", tool: "pr_merge", count: 19, by: "alice", at: "2026-11-29T09:12:00Z", reason, seq: 4711 }] })));
    await userEvent.click(screen.getByRole("button", { name: stoppedRowLabel("ghapp / pr_merge") }));
    const sheet = screen.getByRole("dialog");
    expect(Array.from(sheet.querySelectorAll("dt")).map((dt) => dt.textContent)).toEqual(["Outcome", "Count", "Decided by", "Their reason"]);
    expect(sheet.querySelector("dd")?.textContent).toBe("approved");
    expect(sheet.querySelector("[data-approved-by]")?.textContent).toMatch(/^alice · 2026-11-29 09:12:00 UTC · /);
    // The line breaks before the date and never inside the age.
    const when = sheet.querySelector("[data-approved-by] .inline-block");
    expect(when?.textContent).toMatch(/^2026-11-29 09:12:00 UTC · .+ ago$/);
    expect(when?.querySelector(".whitespace-nowrap")?.textContent).toMatch(/^\d+ \S+ ago$/);
    expect(sheet.querySelector("[data-approved-reason]")?.textContent).toBe(want);
    await userEvent.click(within(sheet).getByRole("button", { name: "Open in Audit" }));
    expect(take<{ seq: number }>("audit")).toEqual({ seq: 4711 });
  });

  it("lists approved requests alone, and an older server's answer without them", () => {
    const view = table(ready("day", block([], { approvedOther: 2 })));
    expect(document.querySelectorAll("[data-panel=stopped] tbody tr")).toHaveLength(1);
    expect(document.querySelector("[data-stopped-other]")?.textContent).toBe("other tools2approved");
    view.unmount();
    table(ready("day", BLOCK));
    expect(document.querySelectorAll("[data-panel=stopped] tbody tr")).toHaveLength(1);
    expect(document.querySelector('[data-outcome="approved"]')).toBeNull();
  });

  it("reads the outcome as a word in its hue", () => {
    table(ready("day", { ...BLOCK, stopped: [{ app: "", tool: "shell.exec", outcome: "approval", count: 3, reason: "held for sec-approvers", seq: 4215 }] }));
    const row = document.querySelector("[data-stopped]") as HTMLElement;
    expect(row.getAttribute("data-stopped")).toBe("shell.exec");
    expect(within(row).getByText("needs approval").getAttribute("data-tone")).toBe("warn");
  });

  it.each<[string, Shown, string]>([
    ["no call was stopped in the 24 hours", ready("day", QUIET), "No call was denied or sent for approval in the last 24 hours."],
    ["no call was stopped in the hour", ready("hour", { ...QUIET, minutes: MINUTES }), "No call was denied or sent for approval in the last hour."],
    ["no call was stopped in the 30 days", ready("30d", block(MONTH.buckets)), "No call was denied or sent for approval in the last 30 days."],
    ["the counts did not load", { win: "day", block: null, why: "unread" }, STOPPED_UNREAD],
    ["the role lacks Overview and Settings", { win: "7d", block: null, why: "denied" }, "Calls denied or sent for approval are not shown, because your role does not include Overview and Settings."],
  ])("keeps its column heads and says why it has no rows when %s", (_name, shown, sentence) => {
    table(shown);
    const t = document.querySelector("[data-panel=stopped] table") as HTMLElement;
    expect(Array.from(t.querySelectorAll("thead th")).map((th) => th.textContent)).toEqual(["Tool", "Count", "Outcome", "Evidence"]);
    expect(t.querySelectorAll("col")).toHaveLength(4);
    expect(within(t).getByText(sentence)).toBeTruthy();
    expect(t.querySelectorAll("[data-stopped]")).toHaveLength(0);
  });

  it("keeps its heads and says nothing while the first read of a window is on its way", () => {
    table({ win: "30d", block: null, why: "reading" });
    expect(document.querySelectorAll("[data-panel=stopped] thead th")).toHaveLength(4);
    expect(document.querySelector("[data-panel=stopped] [data-panel-note]")).toBeNull();
  });

  it.each<[DecisionWindow, string]>([["hour", "1 hour"], ["day", "24 hours"], ["7d", "7 days"], ["30d", "30 days"], ["2026-11-20..2026-11-26", "20 Nov to 26 Nov"]])("carries the pill of the %s window", (win, pill) => {
    table(ready(win, BLOCK));
    expect(document.querySelector("[data-panel=stopped] [data-window-pill]")?.textContent).toBe(pill);
  });

  it("says when an hour in the window had more names than were counted", () => {
    const view = table(ready("7d", { ...BLOCK, namesCut: true }));
    expect(document.querySelector("[data-panel=stopped] [data-names-cut]")?.textContent).toBe("500 names an hour counted");
    view.unmount();
    table(ready("7d", BLOCK));
    expect(document.querySelector("[data-names-cut]")).toBeNull();
  });

  it("names the grant in its seat sentence", () => {
    table({ win: "day", block: null, why: "denied" });
    expect(screen.getByText(seatLine(STOPPED_TITLE, "config"))).toBeTruthy();
  });
});
