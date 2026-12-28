import { afterEach, describe, expect, it } from "vitest";
import { type DecisionWindow, addressOf, answersOwn, isDay, isOwn, lastDays, ownLength, ownRange, ownSpan, ownTrouble, ownWords, windowAt } from "./own-period";

const tz = process.env.TZ;
afterEach(() => { process.env.TZ = tz; });

// A quarter past ten in the morning in UTC on 23 December, 11:15 in Prague.
const NOW = Date.parse("2026-12-23T10:15:00Z");

describe("a period of the reader's own", () => {
  it("knows a day of the calendar from a text that is none", () => {
    for (const day of ["2026-12-03", "2028-02-29"]) expect(isDay(day)).toBe(true);
    for (const day of ["", "2026-02-30", "2026-13-01", "0002-01-01", "2026-1-3", "12/03/2026", "2026-12-03T00:00:00Z"]) expect(isDay(day)).toBe(false);
  });

  it("goes back to the first whole day of the 62 the server counts, and ends today, in the zone of the header", () => {
    process.env.TZ = "Europe/Prague";
    expect(ownRange("utc", NOW)).toEqual({ min: "2026-10-23", max: "2026-12-23" });
    expect(ownRange("local", Date.parse("2026-12-23T23:30:00Z"))).toEqual({ min: "2026-10-24", max: "2026-12-24" });
    expect(ownRange("utc", Date.parse("2026-12-23T00:00:00Z"))).toEqual({ min: "2026-10-22", max: "2026-12-23" });
    // The clocks went back an hour on 25 October, so 62 days before 23:30 is 00:30 in the summer time of that day.
    expect(ownRange("local", Date.parse("2026-12-23T22:30:00Z")).min).toBe("2026-10-24");
    expect(lastDays(7, "utc", NOW)).toBe("2026-12-17..2026-12-23");
    expect(lastDays(1, "utc", NOW)).toBe("2026-12-23..2026-12-23");
  });

  it.each<[string, string, string, string]>([
    ["the last week", "2026-12-17", "2026-12-23", ""],
    ["today alone", "2026-12-23", "2026-12-23", ""],
    ["the oldest day", "2026-10-23", "2026-10-23", ""],
    ["a day too old", "2026-10-22", "2026-12-23", "old"],
    ["a day after today", "2026-12-20", "2026-12-24", "late"],
    ["a last day before the first", "2026-12-20", "2026-12-19", "reversed"],
    ["a first day ahead", "2026-12-25", "2026-12-23", "reversed"],
    ["no first day", "", "2026-12-23", "empty"],
    ["half a last day", "2026-12-20", "0002-01-01", "empty"],
  ])("takes %s as the server would", (_name, first, last, trouble) => {
    expect(ownTrouble(first, last, "utc", NOW)).toBe(trouble);
  });

  it("asks for the instants its days have in the zone, a day of 25 hours and a zone half an hour off among them", () => {
    process.env.TZ = "Europe/Prague";
    expect(ownSpan("2026-12-03..2026-12-09", "utc")).toEqual({ from: "2026-12-03T00:00:00.000Z", to: "2026-12-10T00:00:00.000Z" });
    expect(ownSpan("2026-12-03..2026-12-09", "local")).toEqual({ from: "2026-12-02T23:00:00.000Z", to: "2026-12-09T23:00:00.000Z" });
    expect(ownSpan("2026-10-25..2026-10-25", "local")).toEqual({ from: "2026-10-24T22:00:00.000Z", to: "2026-10-25T23:00:00.000Z" });
    expect(ownSpan("2026-12-31..2026-12-31", "utc").to).toBe("2027-01-01T00:00:00.000Z");
    process.env.TZ = "Asia/Kolkata";
    expect(ownSpan("2026-12-03..2026-12-03", "local")).toEqual({ from: "2026-12-02T18:30:00.000Z", to: "2026-12-03T18:30:00.000Z" });
    // The server answers the first hour that starts in the day.
    expect(answersOwn("2026-12-02T19:00:00Z", "2026-12-03..2026-12-03", "local")).toBe(true);
    expect(answersOwn("2026-12-02T18:00:00Z", "2026-12-03..2026-12-03", "local")).toBe(false);
  });

  it("counts its days with both ends", () => {
    expect(ownLength("2026-12-23..2026-12-23")).toBe(1);
    expect(ownLength("2026-12-17..2026-12-23")).toBe(7);
    expect(ownLength("2026-10-23..2026-12-23")).toBe(62);
  });

  it("names itself as the fixed windows do", () => {
    expect(ownWords("2026-12-03..2026-12-09")).toEqual({ label: "3 Dec to 9 Dec", words: "from 3 Dec to 9 Dec", before: "the period before" });
    expect(ownWords("2026-12-31..2027-01-02").label).toBe("31 Dec to 2 Jan");
    expect(ownWords("2026-12-09..2026-12-09")).toEqual({ label: "9 Dec", words: "on 9 Dec", before: "the period before" });
  });

  it.each<[DecisionWindow, string]>([["day", ""], ["hour", "?window=hour"], ["7d", "?window=7d"], ["30d", "?window=30d"], ["2026-12-03..2026-12-09", "?from=2026-12-03&to=2026-12-09"]])(
    "writes %s into the address and reads it back", (win, address) => {
      expect(addressOf(win)).toBe(address);
      expect(windowAt(address)).toBe(win);
      expect(isOwn(win)).toBe(win.includes(".."));
    });

  it.each(["?window=14d", "?window=own", "?from=2026-12-03", "?from=2026-12-03&to=soon", "?from=&to=", "?code=c-1&state=s"])("reads %s as the 24 hours", (address) => {
    expect(windowAt(address)).toBe("day");
  });
});
