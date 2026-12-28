import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Rights } from "./transcript-lists";
import { harnessWords } from "./harness-words";
import { harnessName } from "./reader-words";
import { sessionHarness } from "./session-words";
import { agoShort, footWords, groupName, harnessWord, lastWord, missingLine, moreMachines, moreValues, resultOf, whoLine } from "./transcript-list-words";

const ALL: Rights = { audit: true, sessions: true, identity: true, policies: true };

// A client sends the name of its harness, so it can be one that every object
// of JavaScript has, and a screen that drew what stands there would crash.
describe("a harness that no word stands for", () => {
  it.each(["__proto__", "constructor", "toString", "some-harness"])("is called %s", (name) => {
    expect([harnessWord(name), harnessName(name), harnessWords([name]), sessionHarness(name)]).toEqual([name, name, name, name]);
  });
});

describe("times in the lists", () => {
  beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(new Date("2026-12-22T14:31:00Z")); });
  afterEach(() => vi.useRealTimers());
  it.each([
    ["2026-12-22T14:30:20Z", "just now", "just now"],
    ["2026-12-22T14:10:00Z", "21 min ago", "21 min ago"],
    ["2026-12-22T11:20:00Z", "3 h ago", "3 h ago"],
    ["2026-12-21T14:00:00Z", "1 day ago", "Yesterday 14:00"],
    ["2026-12-18T09:05:00Z", "4 days ago", "18 Dec 09:05"],
    ["2026-12-22T14:35:00Z", "just now", "just now"],
    ["not a time", "not a time", "not a time"],
  ])("reads %s", (iso, user, talk) => {
    expect(agoShort(iso)).toBe(user);
    expect(lastWord(iso)).toBe(talk);
  });
});

describe("numbers and names", () => {
  it.each([
    [footWords("people", 50, 10242, undefined), "50 of 10,242 agents and people"],
    [footWords("people", 40, 40, undefined), "40 agents and people"],
    [footWords("people", 1, 1, "agent"), "1 agent"],
    [footWords("people", 1, 1, "person"), "1 person"],
    [footWords("people", 1, 1, "service"), "1 service"],
    [footWords("conversations", 50, 709614, undefined), "50 of 709,614 conversations"],
    [footWords("conversations", 1, 1, undefined), "1 conversation"],
    // A search does not know its total, so the foot names what is loaded.
    [footWords("conversations", 50, null, undefined), "50 conversations"],
    [footWords("sponsor", 500, 1204, undefined), "500 of 1,204 sponsors"],
    [footWords("swarm", 500, 501, undefined), "500 of 501 swarms"],
    [moreMachines(2), "2 more machines in these days"],
    [moreMachines(1), "1 more machine in these days"],
    [moreValues(635), "635 more. Type to find one."],
    [groupName({ name: "carol" }, "sponsor"), "carol"],
    [groupName({ name: "", kind: "person" }, "sponsor"), "People"],
    [groupName({ name: "", kind: "agent" }, "swarm"), "No swarm"],
    [groupName({ name: "", kind: "service" }, "sponsor"), "Services without a sponsor"],
  ])("reads %s", (got, want) => {
    expect(got).toBe(want);
  });

  it.each([
    [{ kind: "agent", sponsor: "carol", swarm: "invoice-check" }, ["Agent, sponsor carol", "swarm invoice-check"]],
    [{ kind: "agent" }, ["Agent"]],
    [{ kind: "person" }, ["Person"]],
    [{ kind: "service", sponsor: "joe" }, ["Service, sponsor joe"]],
    [{}, []],
  ])("says who a user is: %j", (facts, want) => {
    expect(whoLine(facts)).toEqual(want);
  });

  it.each([
    [{ denied: 1, approvals: 2 }, ["denied", "1 denied"]],
    [{ denied: 0, approvals: 1 }, ["approval", "1 approval"]],
    [{ denied: 0, approvals: 1200 }, ["approval", "1,200 approvals"]],
    [{ denied: 0, approvals: 0 }, null],
    [{}, null],
  ])("says how a conversation went: %j", (c, want) => {
    expect(resultOf(c)).toEqual(want);
  });
});

describe("the line about a missing right", () => {
  it.each([
    ["nothing", ALL, ""],
    ["audit", { ...ALL, audit: false }, "Denied calls and approvals are not shown, because your role does not include Audit."],
    ["sessions", { ...ALL, sessions: false }, "Machines and folders are not shown, because your role does not include Sessions."],
    ["identity", { ...ALL, identity: false }, "Sponsors and swarms are not shown, because your role does not include Users and Roles."],
    ["two of them", { ...ALL, audit: false, sessions: false }, "Denied calls and approvals are not shown, because your role does not include Audit. Machines and folders are not shown, because your role does not include Sessions."],
    ["policies, which hides no column", { ...ALL, policies: false }, ""],
  ])("with %s missing", (_name, rights, want) => {
    expect(missingLine(rights)).toBe(want);
  });
});
