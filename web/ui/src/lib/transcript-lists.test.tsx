import { describe, expect, it } from "vitest";
import type { ConversationGroup } from "./conversations";
import {
  type Rights, type View, clearFields, clearSearch, fieldsFor, groupColumns, groupView, hits, keyOf, peopleColumns, personView, pickField, questionOf, rightsOf,
  setDays, setGroup, showTab, sinceOf, sortBy, startView, tagsOf, talkColumns, totalsFilter, turnOrder, valuesFilter,
} from "./transcript-lists";

const ALL: Rights = { audit: true, sessions: true, identity: true, policies: true };
const without = (...areas: (keyof Rights)[]): Rights => ({ ...ALL, ...Object.fromEntries(areas.map((a) => [a, false])) });
const SINCE = "2026-12-15T14:31:00.000Z";
const start = startView(ALL);
const talks: View = { ...start, tab: "conversations" };
const USERS = { since: SINCE, sort: "denied", order: "desc", limit: 50 } as const;
const TALKS = { since: SINCE, order: "desc", limit: 50 } as const;

describe("the start", () => {
  it.each([
    ["root sees every part", null, ALL],
    ["a reader of transcripts alone sees none of them", { transcripts: true } as Record<string, true>, { audit: false, sessions: false, identity: false, policies: false }],
    ["each area opens its part", { transcripts: true, audit: true, identity: true } as Record<string, true>, { audit: true, sessions: false, identity: true, policies: false }],
  ])("%s", (_name, areas, want) => {
    expect(rightsOf(areas)).toEqual(want);
  });

  it("sorts by denied with the audit right and by the last activity without it", () => {
    expect([start.tab, start.days, start.sort, start.sortOrder]).toEqual(["people", 7, "denied", "desc"]);
    expect(startView(without("audit")).sort).toBe("last");
  });
});

// Every control of the lists, and the one question each asks strazad.
describe("what a view asks", () => {
  it.each<[string, View, ReturnType<typeof questionOf>]>([
    ["the start", start, { list: "users", query: USERS }],
    ["no audit right", startView(without("audit")), { list: "users", query: { ...USERS, sort: "last" } }],
    ["a name", { ...start, typed: "bot", text: "bot" }, { list: "users", query: { ...USERS, name: "bot" } }],
    ["a typed name that is not asked yet", { ...start, typed: "bot" }, { list: "users", query: USERS }],
    ["only denied", { ...start, had: "denied" }, { list: "users", query: { ...USERS, had: "denied" } }],
    ["only live", { ...start, had: "live" }, { list: "users", query: { ...USERS, had: "live" } }],
    ["a column of names, A first", sortBy(start, "name"), { list: "users", query: { ...USERS, sort: "name", order: "asc" } }],
    ["a column of sponsors, A first", sortBy(start, "sponsor"), { list: "users", query: { ...USERS, sort: "sponsor", order: "asc" } }],
    ["a column of numbers, most first", sortBy(start, "conversations"), { list: "users", query: { ...USERS, sort: "conversations" } }],
    ["the sorted column again", sortBy(start, "denied"), { list: "users", query: { ...USERS, order: "asc" } }],
    ["the sorted column a third time", sortBy(sortBy(start, "denied"), "denied"), { list: "users", query: USERS }],
    ["a kind", pickField(start, "kind", "agent"), { list: "users", query: { ...USERS, kind: "agent" } }],
    ["a sponsor", pickField(start, "sponsor", "carol"), { list: "users", query: { ...USERS, sponsor: "carol" } }],
    ["no sponsor", pickField(start, "sponsor", null), { list: "users", query: { ...USERS, none: "sponsor" } }],
    ["no sponsor, then a sponsor", pickField(pickField(start, "sponsor", null), "sponsor", "carol"), { list: "users", query: { ...USERS, sponsor: "carol" } }],
    ["a sponsor, then no sponsor", pickField(pickField(start, "sponsor", "carol"), "sponsor", null), { list: "users", query: { ...USERS, none: "sponsor" } }],
    ["no sponsor picked twice", pickField(pickField(start, "sponsor", null), "sponsor", null), { list: "users", query: USERS }],
    ["no sponsor and no swarm, in either order", pickField(pickField(start, "swarm", null), "sponsor", null), { list: "users", query: { ...USERS, none: "sponsor,swarm" } }],
    ["no sponsor and no swarm, and then a swarm", pickField(pickField(pickField(start, "sponsor", null), "swarm", null), "swarm", "log-watch"), { list: "users", query: { ...USERS, swarm: "log-watch", none: "sponsor" } }],
    ["no sponsor and no swarm, and no sponsor again", pickField(pickField(pickField(start, "sponsor", null), "swarm", null), "sponsor", null), { list: "users", query: { ...USERS, none: "swarm" } }],
    ["no swarm in a sponsor", pickField(pickField(start, "sponsor", "carol"), "swarm", null), { list: "users", query: { ...USERS, sponsor: "carol", none: "swarm" } }],
    ["a swarm, a harness, a machine and a folder", [["swarm", "log-watch"], ["harness", "codex"], ["host", "runner-057"], ["folder", "/srv/a b"]].reduce((v, [k, x]) => pickField(v, k as "swarm", x), start),
      { list: "users", query: { ...USERS, swarm: "log-watch", harness: "codex", host: "runner-057", folder: "/srv/a b" } }],
    ["the picked value again", pickField(pickField(start, "host", "runner-057"), "host", "runner-057"), { list: "users", query: USERS }],
    ["Clear all", clearFields(pickField(pickField(start, "host", "runner-057"), "swarm", null)), { list: "users", query: USERS }],
    ["groups by sponsor", setGroup(start, "sponsor"), { list: "groups", by: "sponsor", query: { since: SINCE } }],
    ["groups count what the segments hide", setGroup({ ...start, had: "denied", text: "bot" }, "swarm"), { list: "groups", by: "swarm", query: { since: SINCE, name: "bot" } }],
    ["no groups again", setGroup(setGroup(start, "sponsor"), ""), { list: "users", query: USERS }],
    ["the conversations", talks, { list: "conversations", query: TALKS }],
    ["the conversations, oldest first", turnOrder(talks), { list: "conversations", query: { ...TALKS, order: "asc" } }],
    ["the conversations while the people are grouped", { ...talks, by: "sponsor" }, { list: "conversations", query: TALKS }],
    ["a searched text", { ...talks, text: "bank details" }, { list: "conversations", query: { since: SINCE, q: "bank details", limit: 50 } }],
    ["a searched text has one order", { ...talks, text: "bank details", order: "asc" }, { list: "conversations", query: { since: SINCE, q: "bank details", limit: 50 } }],
    ["a searched text keeps the filters", pickField({ ...talks, text: "bank", had: "denied" }, "host", "runner-057"), { list: "conversations", query: { since: SINCE, host: "runner-057", had: "denied", q: "bank", limit: 50 } }],
    ["an exact value sends the hash alone", { ...talks, text: "bank", hash: "sha256:9f2c" }, { list: "conversations", query: { since: SINCE, hash: "sha256:9f2c", limit: 50 } }],
    ["one user", personView("u-1", null, ""), { list: "conversations", query: { ...TALKS, user: "u-1" } }],
  ])("%s", (_name, view, want) => {
    expect(questionOf(view, SINCE)).toEqual(want);
  });

  it("names one question the same way until something it asks changes", () => {
    expect(keyOf({ ...start, typed: "bo" }, "utc")).toBe(keyOf(start, "utc"));
    expect(keyOf(setDays(start, 30), "utc")).not.toBe(keyOf(start, "utc"));
    // Only Today depends on the zone that the console shows.
    expect(keyOf(start, "local")).toBe(keyOf(start, "utc"));
    expect(keyOf(setDays(start, 1), "local")).not.toBe(keyOf(setDays(start, 1), "utc"));
  });

  it("asks for the numbers of the tabs without the segment, the search and the user", () => {
    expect(totalsFilter(pickField({ ...start, had: "denied", text: "bot" }, "host", "runner-057"), SINCE)).toEqual({ since: SINCE, host: "runner-057" });
  });

  it("asks for the values of a field under every other filter", () => {
    const v = pickField(pickField({ ...start, had: "live" }, "sponsor", "carol"), "host", "runner-057");
    expect(valuesFilter(v, "host", SINCE)).toEqual({ since: SINCE, had: "live", sponsor: "carol" });
    expect(valuesFilter(pickField(start, "sponsor", null), "sponsor", SINCE)).toEqual({ since: SINCE });
    expect(valuesFilter(pickField(start, "sponsor", null), "swarm", SINCE)).toEqual({ since: SINCE, none: "sponsor" });
    expect(valuesFilter(pickField(pickField(start, "sponsor", null), "swarm", null), "swarm", SINCE)).toEqual({ since: SINCE, none: "sponsor" });
  });
});

describe("the first moment of the days", () => {
  const now = Date.parse("2026-12-22T00:30:15Z");
  it.each([
    ["today in UTC starts at midnight UTC", 1, "utc", "2026-12-22T00:00:00.000Z"],
    ["seven days go back from the full ten minutes before now", 7, "utc", "2026-12-15T00:30:00.000Z"],
    ["thirty days go back from there too", 30, "local", "2026-11-22T00:30:00.000Z"],
    ["all days have none", 0, "utc", ""],
  ] as const)("%s", (_name, days, zone, want) => {
    expect(sinceOf(days, now, zone)).toBe(want);
  });

  // strazad writes one record of a read for the same request in ten minutes,
  // and the start of the days is a part of the request.
  it.each([1, 7, 30, 0] as const)("asks at most two questions in any ten minutes and loses no row, for %s days", (days) => {
    for (let from = now; from < now + 600000; from += 7001) {
      const starts = new Set<string>();
      for (let at = from; at < from + 600000; at += 1003) {
        const start = sinceOf(days, at, "utc");
        starts.add(start);
        const early = at - days * 86400000 - Date.parse(start);
        if (days > 1 && (early < 0 || early >= 600000)) throw new Error(start + " is " + early + " ms before the first moment of the days");
      }
      expect(starts.size).toBeLessThanOrEqual(2);
    }
  });

  it("starts today at the midnight of this computer when the console shows local time", () => {
    const d = new Date(now);
    expect(sinceOf(1, now, "local")).toBe(new Date(d.getFullYear(), d.getMonth(), d.getDate()).toISOString());
  });
});

describe("where a row leads", () => {
  const from = pickField(pickField(pickField({ ...start, days: 30, text: "bot", typed: "bot" }, "host", "runner-057"), "sponsor", "carol"), "harness", "codex");

  it("opens a user with the days and what narrows the conversations, and drops the rest", () => {
    expect(questionOf(personView("u-1", from, ""), SINCE)).toEqual({ list: "conversations", query: { ...TALKS, user: "u-1", host: "runner-057", harness: "codex" } });
    expect(personView("u-1", from, "").days).toBe(30);
    expect(personView("u-1", setDays(from, 0), "").days).toBe(0);
    expect(personView("u-1", { ...from, had: "live" }, "denied").had).toBe("denied");
  });

  const group = (over: Partial<ConversationGroup>): ConversationGroup => ({ name: "", users: 3, live: 0, conversations: 9, ...over });
  // A group opens exactly the users it counts. The rows without a name are
  // one for each kind, so the kind goes along with "no sponsor".
  it.each([
    ["a sponsor", "sponsor", group({ name: "carol" }), { sponsor: "carol" }],
    ["a swarm", "swarm", group({ name: "log-watch" }), { swarm: "log-watch" }],
    ["the people", "sponsor", group({ kind: "person" }), { kind: "person" }],
    ["the agents without a sponsor", "sponsor", group({ kind: "agent" }), { kind: "agent", none: "sponsor" }],
    ["the services without a sponsor", "sponsor", group({ kind: "service" }), { kind: "service", none: "sponsor" }],
    ["the agents without a swarm", "swarm", group({ kind: "agent" }), { kind: "agent", none: "swarm" }],
  ] as const)("opens %s", (_name, by, g, want) => {
    const v = setGroup(pickField(start, "host", "runner-057"), by);
    expect(questionOf(groupView(v, g, ""), SINCE)).toEqual({ list: "users", query: { ...USERS, host: "runner-057", ...want } });
    expect(questionOf(groupView(v, g, "denied"), SINCE)).toEqual({ list: "users", query: { ...USERS, host: "runner-057", had: "denied", ...want } });
  });

  it("opens the agents without a sponsor under No swarm with both filters", () => {
    const v = setGroup(pickField(start, "swarm", null), "sponsor");
    const opened = groupView(v, group({ kind: "agent" }), "");
    expect(questionOf(opened, SINCE)).toEqual({ list: "users", query: { ...USERS, kind: "agent", none: "sponsor,swarm" } });
    expect(tagsOf(opened).map((t) => t.value)).toEqual(["Agents", "No sponsor", "No swarm"]);
  });

  it("keeps the filters over a change of the tab and drops the search", () => {
    const v = showTab({ ...from, had: "denied" }, "conversations");
    expect(questionOf(v, SINCE)).toEqual({ list: "conversations", query: { ...TALKS, had: "denied", host: "runner-057", harness: "codex", sponsor: "carol" } });
    expect(v.typed).toBe("");
    expect(clearSearch({ ...talks, typed: "a", text: "a", hash: "sha256:9f2c" })).toEqual(talks);
  });
});

describe("the tags of what is set", () => {
  it("names each filter in the order of the menu, a harness by its name, and an exact value by its hash", () => {
    let v = pickField(pickField(pickField(start, "folder", "~/dev/pay"), "kind", "agent"), "harness", "claude-code");
    v = { ...pickField(v, "swarm", null), hash: "sha256:9f2c1d0a0b0c0d0e0f" };
    expect(tagsOf(v).map((t) => [t.key, t.label, t.value])).toEqual([
      ["hash", "Exact value", "9f2c1d0a0b0c…"],
      ["kind", "Type", "Agents"],
      ["swarm", "Swarm", "No swarm"],
      ["harness", "Harness", "Claude Code"],
      ["folder", "Folder", "~/dev/pay"],
    ]);
    expect(tagsOf(start)).toEqual([]);
  });
});

describe("what each right opens", () => {
  it.each([
    ["everything", ALL, ["kind", "sponsor", "swarm", "harness", "host", "folder"], ["host", "folder"]],
    ["no sessions", without("sessions"), ["kind", "sponsor", "swarm", "harness"], []],
    ["no identity", without("identity"), ["kind", "harness", "host", "folder"], ["host", "folder"]],
    ["no audit", without("audit"), ["kind", "sponsor", "swarm", "harness", "host", "folder"], ["host", "folder"]],
  ])("offers the filters with %s", (_name, rights, lists, person) => {
    expect(fieldsFor(rights, false)).toEqual(lists);
    expect(fieldsFor(rights, true)).toEqual(person);
  });

  const ids = (l: { id: string }[]) => l.map((c) => c.id);
  it.each([
    ["everything, wide", ALL, false, ["name", "sponsor", "machine", "latest", "conversations", "denied", "approvals", "last"], ["question", "who", "machine", "folder", "harness", "result", "last"], ["question", "machine", "folder", "calls", "result", "last"], ["group", "users", "live", "conversations", "denied", "approvals"]],
    ["everything, narrow", ALL, true, ["name", "machine", "latest", "conversations", "denied", "approvals", "last"], ["question", "who", "machine", "folder", "result", "last"], ["question", "machine", "folder", "calls", "result", "last"], ["group", "users", "live", "conversations", "denied", "approvals"]],
    ["no audit", without("audit"), false, ["name", "sponsor", "machine", "latest", "conversations", "last"], ["question", "who", "machine", "folder", "harness", "last"], ["question", "machine", "folder", "last"], ["group", "users", "live", "conversations"]],
    ["no sessions", without("sessions"), false, ["name", "sponsor", "latest", "conversations", "denied", "approvals", "last"], ["question", "who", "harness", "result", "last"], ["question", "calls", "result", "last"], ["group", "users", "live", "conversations", "denied", "approvals"]],
    ["no identity", without("identity"), false, ["name", "machine", "latest", "conversations", "denied", "approvals", "last"], ["question", "who", "machine", "folder", "harness", "result", "last"], ["question", "machine", "folder", "calls", "result", "last"], ["group", "users", "live", "conversations", "denied", "approvals"]],
  ])("draws the columns with %s", (_name, rights, narrow, people, all, person, groups) => {
    expect(ids(peopleColumns(rights, narrow))).toEqual(people);
    expect(ids(talkColumns(rights, narrow, false))).toEqual(all);
    expect(ids(talkColumns(rights, narrow, true))).toEqual(person);
    expect(ids(groupColumns(rights, narrow))).toEqual(groups);
  });

  it("leaves one column of each table without a width, which takes the rest", () => {
    for (const cols of [peopleColumns(ALL, false), peopleColumns(ALL, true), talkColumns(ALL, false, false), talkColumns(ALL, true, true)]) {
      expect(cols.filter((c) => !c.width)).toHaveLength(1);
    }
  });
});

describe("the searched text in a line", () => {
  it.each([
    ["one match", "The new bank details", "bank details", [["The new ", false], ["bank details", true]]],
    ["any case", "Bank and BANK", "bank", [["Bank", true], [" and ", false], ["BANK", true]]],
    ["no match", "nothing here", "bank", [["nothing here", false]]],
    ["no search", "bank", "", [["bank", false]]],
    // A letter that gets longer in lower case must not move the mark.
    ["a letter that lowers to two", "İ bank", "bank", [["İ ", false], ["bank", true]]],
  ])("marks %s", (_name, line, q, want) => {
    expect(hits(line, q)).toEqual(want);
  });
});
