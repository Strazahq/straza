// A period of the reader's own on the Overview: a first and a last day, in
// the zone the header shows. It is held as one word, "2026-12-03..2026-12-09",
// so it compares, keys and stands in the address like the fixed windows.
import type { Zone } from "./timezone";
import { MONTHS } from "./words";

export type OwnWindow = `${string}..${string}`;
export type FixedWindow = "hour" | "day" | "7d" | "30d";
export type DecisionWindow = FixedWindow | OwnWindow;

// COUNT_DAYS is how many days strazad keeps the hourly counts for.
export const COUNT_DAYS = 62;
const HOUR_MS = 3600000;
const DAY_MS = 24 * HOUR_MS;

export const isOwn = (w: DecisionWindow): w is OwnWindow => w.includes("..");
export const ownWindow = (first: string, last: string): OwnWindow => `${first}..${last}`;
export const ownDays = (w: OwnWindow) => { const [first, last] = w.split(".."); return { first, last }; };

const partsOf = (day: string) => {
  const m = /^(\d{4})-(\d\d)-(\d\d)$/.exec(day);
  return m ? [Number(m[1]), Number(m[2]), Number(m[3])] : null;
};

// isDay says whether day is a date of the calendar, as 2026-02-30 is not.
export function isDay(day: string): boolean {
  const p = partsOf(day);
  return !!p && new Date(Date.UTC(p[0], p[1] - 1, p[2])).toISOString().slice(0, 10) === day;
}

// dayBegins is the midnight in zone that starts the day after days after
// day, NaN for no day.
function dayBegins(day: string, zone: Zone, after = 0): number {
  const p = partsOf(day);
  if (!p) return NaN;
  return zone === "utc" ? Date.UTC(p[0], p[1] - 1, p[2] + after) : new Date(p[0], p[1] - 1, p[2] + after).getTime();
}

// dayOf is the day of the instant t in zone, and dayBefore the day before
// days before day.
export function dayOf(t: number, zone: Zone): string {
  const d = new Date(t);
  const pad = (n: number) => String(n).padStart(2, "0");
  return zone === "utc" ? d.toISOString().slice(0, 10) : d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
}
const dayBefore = (day: string, days: number) => dayOf(dayBegins(day, "utc", -days), "utc");

// ownRange is the first and the last day a period may have now: the first
// whole day of the last COUNT_DAYS days, and today.
export function ownRange(zone: Zone, now = Date.now()): { min: string; max: string } {
  const max = dayOf(now, zone);
  const min = dayOf(now - COUNT_DAYS * DAY_MS, zone);
  return { min: dayBegins(min, zone) < now - COUNT_DAYS * DAY_MS ? dayBefore(min, -1) : min, max };
}

// lastDays is the period of the last n days up to today.
export const lastDays = (n: number, zone: Zone, now = Date.now()): OwnWindow => ownWindow(dayBefore(dayOf(now, zone), n - 1), dayOf(now, zone));

// ownTrouble says why strazad would not count a period, "" when it does.
// A year typed halfway reads as a day long past, so old covers it.
export function ownTrouble(first: string, last: string, zone: Zone, now = Date.now()): "" | "empty" | "old" | "late" | "reversed" {
  if (!isDay(first) || !isDay(last)) return "empty";
  const { min, max } = ownRange(zone, now);
  if (first < min) return "old";
  if (last > max) return "late";
  return first > last ? "reversed" : "";
}

// ownSpan is the period as the overview asks for it: the start of the first
// day and the end of the last one in zone.
export function ownSpan(w: OwnWindow, zone: Zone): { from: string; to: string } {
  const { first, last } = ownDays(w);
  return { from: new Date(dayBegins(first, zone)).toISOString(), to: new Date(dayBegins(last, zone, 1)).toISOString() };
}

// answers says whether a block that starts at since is the period's: its
// oldest hour is the first that starts in the first day.
export const answersOwn = (since: string, w: OwnWindow, zone: Zone) =>
  Date.parse(since) === Math.ceil(Date.parse(ownSpan(w, zone).from) / HOUR_MS) * HOUR_MS;

// ownLength is how many days the period holds, both ends included.
export function ownLength(w: OwnWindow): number {
  const { first, last } = ownDays(w);
  return Math.round((dayBegins(last, "utc") - dayBegins(first, "utc")) / DAY_MS) + 1;
}

const dayWord = (day: string) => { const p = partsOf(day); return p ? p[2] + " " + MONTHS[p[1] - 1] : day; };

// ownWords names the period as WINDOW_WORD names a fixed window.
export function ownWords(w: OwnWindow): { label: string; words: string; before: string } {
  const { first, last } = ownDays(w);
  const before = "the period before";
  if (first === last) return { label: dayWord(first), words: "on " + dayWord(first), before };
  const label = dayWord(first) + " to " + dayWord(last);
  return { label, words: "from " + label, before };
}
export const ownDay = dayWord;

// windowAt reads the window from the query of an address, and addressOf
// writes it there. The 24 hours are the page's own window and stand in no
// address, and a query that names no window reads as them.
export function windowAt(search: string): DecisionWindow {
  const q = new URLSearchParams(search);
  const [first, last] = [q.get("from") || "", q.get("to") || ""];
  if (isDay(first) && isDay(last)) return ownWindow(first, last);
  const w = q.get("window");
  return w === "hour" || w === "7d" || w === "30d" ? w : "day";
}
export function addressOf(w: DecisionWindow): string {
  if (w === "day") return "";
  if (!isOwn(w)) return "?window=" + w;
  const { first, last } = ownDays(w);
  return "?from=" + first + "&to=" + last;
}
