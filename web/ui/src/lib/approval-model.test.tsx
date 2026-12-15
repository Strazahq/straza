import { describe, expect, it } from "vitest";
import type { ApprovalRow } from "./api";
import { callOf, dayLeft, decidersOf, durationWords, holdLeft, mine, paramsOf, phaseOf, stuck, timeLeft, windowWords, withinWords } from "./approval-model";

const NOW = Date.parse("2026-09-14T10:00:00Z");
const at = (s: number) => new Date(NOW + s * 1000).toISOString();

const base: ApprovalRow = {
  id: "apr_1", state: "pending", createdAt: at(-30), expiresAt: at(90), decidedAt: null,
  user: "u-joe", username: "joe-java-developer-agent", session: "0199c1a2-7e3f-7000-8000-000000000001",
  rule: "dev-mcp-sum-approval-showcase", set: "dev-guardrails", lane: "gateway",
  summary: "mcp.call demo-tools:get-sum", justification: "", approverRoles: [], approverUsers: ["alice"],
  selfApproval: false, mode: "approve", decidedBy: "", decidedByName: "",
};
const alice = { user: "alice", roles: ["straza-admin"] };
const bob = { user: "bob", roles: ["dev-tools"] };
const sec = { user: "carol", roles: ["sec-approvers"] };

describe("callOf", () => {
  it("reads the gateway and hook summaries and keeps anything else as stored", () => {
    expect(callOf("mcp.call demo-tools:get-sum")).toEqual({ where: "demo-tools", call: "get-sum", whereKind: "server" });
    expect(callOf("shell.exec: printf lf-q4-x")).toEqual({ where: "shell", call: "printf lf-q4-x", whereKind: "shell" });
    expect(callOf("file.write: /etc/hosts, /etc/passwd")).toEqual({ where: "files", call: "/etc/hosts, /etc/passwd", whereKind: "other" });
    expect(callOf("net.fetch")).toEqual({ where: "network", call: "fetch", whereKind: "other" });
    expect(callOf("something odd")).toEqual({ where: "", call: "something odd", whereKind: "other" });
  });

  it("reads a tool Straza does not classify as its name alone", () => {
    expect(callOf("other: refund_order")).toEqual({ where: "", call: "refund_order", whereKind: "other" });
  });

  // A record stored before the server escaped every hidden character can
  // hold one raw in its summary. The call still reads by its kind, and the
  // character reads as its escape wherever the call is shown.
  it.each([
    ["a command with a raw line separator", "shell.exec: echo a rm -rf ~/src", { where: "shell", call: "echo a\\u2028rm -rf ~/src", whereKind: "shell" }],
    ["a command with a raw paragraph separator", "shell.exec: echo a rm -rf ~/src", { where: "shell", call: "echo a\\u2029rm -rf ~/src", whereKind: "shell" }],
    ["a command with a raw line break", "shell.exec: echo a\nrm -rf ~/src", { where: "shell", call: "echo a\nrm -rf ~/src", whereKind: "shell" }],
    ["a tool with a raw direction override", "mcp.call demo-tools:get‮sum", { where: "demo-tools", call: "get\\u202Esum", whereKind: "server" }],
    ["a file path with a raw zero-width space", "file.write: /etc/ho​sts", { where: "files", call: "/etc/ho\\u200Bsts", whereKind: "other" }],
    ["an unclassified tool with a raw tag character", "other: refund\u{E0001}", { where: "", call: "refund\\uDB40\\uDC01", whereKind: "other" }],
    ["a summary of no known shape with a raw line separator", "odd text", { where: "", call: "odd\\u2028text", whereKind: "other" }],
  ])("reads %s as a call of its kind, with every hidden character escaped", (_what, summary, want) => {
    expect(callOf(summary)).toEqual(want);
  });
});

describe("whose decision it is", () => {
  it("is the sponsor's alone, never every admin's", () => {
    expect(decidersOf(base)).toEqual({ users: ["alice"], roles: [], kind: "sponsor" });
    expect(mine(base, alice)).toBe(true);
    expect(mine(base, bob)).toBe(false);
    expect(mine(base, { user: "root", roles: ["straza-admin"] })).toBe(false);
  });

  it("is any holder's when the rule names an approver role", () => {
    const r = { ...base, approverUsers: undefined, approverRoles: ["sec-approvers"] };
    expect(decidersOf(r)).toEqual({ users: [], roles: ["sec-approvers"], kind: "role" });
    expect(mine(r, sec)).toBe(true);
    expect(mine(r, alice)).toBe(false);
  });

  it("is either when the rule names the sponsor and a role", () => {
    const r = { ...base, approverRoles: ["sec-approvers"] };
    expect(decidersOf(r).kind).toBe("both");
    expect(mine(r, alice)).toBe(true);
    expect(mine(r, sec)).toBe(true);
    expect(mine(r, bob)).toBe(false);
  });

  it("falls to straza-admin only when the record names nobody", () => {
    const r = { ...base, approverUsers: undefined, approverRoles: [] };
    expect(decidersOf(r).kind).toBe("admins");
    expect(mine(r, alice)).toBe(true);
    expect(mine(r, bob)).toBe(false);
  });

  it("keeps the requester out of their own request unless the rule allows it", () => {
    const r = { ...base, username: "alice", user: "u-alice" };
    expect(mine(r, alice)).toBe(false);
    expect(mine({ ...r, selfApproval: true }, alice)).toBe(true);
  });

  it("gives a confirm record to the requester alone", () => {
    const r = { ...base, mode: "confirm", approverUsers: undefined, username: "bob" };
    expect(decidersOf(r)).toEqual({ users: ["bob"], roles: [], kind: "requester" });
    expect(mine(r, bob)).toBe(true);
    expect(mine(r, alice)).toBe(false);
  });

  it("is stuck when every named role has no holder and no user is named", () => {
    const r = { ...base, approverUsers: undefined, approverRoles: ["sec-approvers"] };
    expect(stuck(r, {})).toBe(true);
    expect(stuck(r, { "sec-approvers": 2 })).toBe(false);
    expect(stuck(base, {})).toBe(false);
    expect(stuck({ ...r, state: "expired" }, {})).toBe(false);
  });
});

describe("phases and clocks", () => {
  it("reads a hold through waiting, approved, denied and expired", () => {
    expect(phaseOf(base, NOW)).toBe("waiting");
    expect(phaseOf({ ...base, state: "approved" }, NOW)).toBe("approved");
    expect(phaseOf({ ...base, state: "denied" }, NOW)).toBe("denied");
    expect(phaseOf({ ...base, state: "expired" }, NOW)).toBe("expired");
  });

  it("reads an approved standing approval as granted, used or lapsed", () => {
    const t = { ...base, class: "ticket", state: "approved", grantExpiresAt: at(3480) };
    expect(phaseOf(t, NOW)).toBe("granted");
    expect(phaseOf({ ...t, consumedAt: at(-10), consumedBy: "ses" }, NOW)).toBe("used");
    expect(phaseOf({ ...t, grantExpiresAt: at(-1) }, NOW)).toBe("lapsed");
  });

  it("shows seconds and minutes for a hold and hours and days for a standing approval", () => {
    expect(holdLeft(at(45), NOW)).toBe("45 s left");
    expect(holdLeft(at(92), NOW)).toBe("1 m 32 s left");
    expect(holdLeft(at(-1), NOW)).toBe("expired");
    expect(dayLeft(at(82800), NOW)).toBe("23 h 00 min left");
    expect(dayLeft(at(90000), NOW)).toBe("1 d 1 h left");
    expect(dayLeft(at(600), NOW)).toBe("10 min left");
    expect(timeLeft({ ...base, class: "ticket", expiresAt: at(82800) }, NOW)).toBe("23 h 00 min left");
    expect(timeLeft(base, NOW)).toBe("1 m 30 s left");
  });

  it("words the open grant window and the record's own window", () => {
    expect(withinWords(at(3480), NOW)).toBe("58 min left for the same call");
    expect(withinWords(at(7260), NOW)).toBe("2 h 01 min left for the same call");
    expect(withinWords(at(-5), NOW)).toBe("the window closed");
    expect(windowWords({ createdAt: at(0), expiresAt: at(120) })).toBe("2 minutes");
    expect(windowWords({ createdAt: at(0), expiresAt: at(90) })).toBe("90 seconds");
    expect(windowWords({ createdAt: at(0), expiresAt: at(86400) })).toBe("1 day");
    expect(durationWords(3600)).toBe("1 hour");
    expect(durationWords(7200)).toBe("2 hours");
  });
});

describe("paramsOf", () => {
  it("writes hidden and direction characters of a name or value as visible escapes, as the stored text has them", () => {
    const rows = paramsOf('{"fi\\u200Ble":"invoice_\\u202Egnp.exe","list":["a\\u2066b"],"mark":"x [12 bytes\\u200B elided] y","esc":"\\u001B[31m","keeps":"line one\\n\\ttwo"}')!;
    const by = Object.fromEntries(rows.map((r) => [r.name, r.value]));
    expect(by["fi\\u200Ble"]).toBe("invoice_\\u202Egnp.exe");
    expect(by.list).toBe("a\\u2066b");
    expect(by.mark).toBe("x [12 bytes\\u200B elided] y");
    expect(by.esc).toBe("\\u001B[31m");
    expect(by.keeps).toBe("line one\n\ttwo");
    expect(JSON.stringify(rows)).not.toMatch(/[\u200B\u202E\u2066\u001B]/);
  });

  // The characters the server's list escapes as well: separators that break
  // a line, invisible operators, characters that draw only a blank and tag
  // characters. A variation selector draws nothing after an ASCII character,
  // after an escape and at the start, and picks the form of any other.
  it.each([
    ["a line separator", "a\u2028b", "a\\u2028b"],
    ["a paragraph separator", "a\u2029b", "a\\u2029b"],
    ["the first invisible operator", "a\u2061b", "a\\u2061b"],
    ["the last invisible operator", "a\u2064b", "a\\u2064b"],
    ["a combining grapheme joiner", "a\u034Fb", "a\\u034Fb"],
    ["a Hangul filler", "a\u3164b", "a\\u3164b"],
    ["a Hangul choseong filler", "a\u115Fb", "a\\u115Fb"],
    ["a Hangul jungseong filler", "a\u1160b", "a\\u1160b"],
    ["a halfwidth Hangul filler", "a\uFFA0b", "a\\uFFA0b"],
    ["a Mongolian vowel separator", "a\u180Eb", "a\\u180Eb"],
    ["a Braille blank", "a\u2800b", "a\\u2800b"],
    ["the first tag character, as its surrogate pair", "a\u{E0000}b", "a\\uDB40\\uDC00b"],
    ["a language tag, as its surrogate pair", "path\u{E0001}", "path\\uDB40\\uDC01"],
    ["the last tag character, as its surrogate pair", "a\u{E007F}b", "a\\uDB40\\uDC7Fb"],
    ["a variation selector after a letter", "path\uFE0F", "path\\uFE0F"],
    ["the first variation selector after a digit", "1\uFE00", "1\\uFE00"],
    ["a variation selector that starts the text", "\uFE0Ex", "\\uFE0Ex"],
    ["a variation selector after a line break", "a\n\uFE0F", "a\n\\uFE0F"],
    ["a variation selector after an escaped character", "a\u200B\uFE0F", "a\\u200B\\uFE0F"],
    ["two variation selectors after a letter", "a\uFE0F\uFE0F", "a\\uFE0F\\uFE0F"],
    ["an emoji with its variation selector", "\u2764\uFE0F ok", "\u2764\uFE0F ok"],
    ["a text style selector after a symbol", "\u263A\uFE0E", "\u263A\uFE0E"],
    ["a letter with a variation selector after it", "caf\u00E9\uFE0F", "caf\u00E9\uFE0F"],
    ["the form after the last variation selector, after a letter", "a\uFE10", "a\uFE10"],
    ["a word in another script", "\u0436\u0443\u043A", "\u0436\u0443\u043A"],
  ])("writes %s in a value and a name as the server stores it", (_what, raw, want) => {
    expect(paramsOf(JSON.stringify({ [raw]: raw }))).toEqual([{ name: want, value: want }]);
  });

  it("writes a tag character the server stored in a JSON preview as its surrogate pair escapes, once parsed", () => {
    expect(paramsOf('{"path\\uDB40\\uDC01":"/b\\uDB40\\uDC7F"}')).toEqual([{ name: "path\\uDB40\\uDC01", value: "/b\\uDB40\\uDC7F" }]);
  });

  // JSON.parse rounds an integer past 2^53, so the table reads an integer
  // literal of 16 or more digits as the preview has it, as a number. A
  // string, a fraction and an exponent are left to the parser.
  it.each([
    ["an integer past 2^53", '{"channel_id":1234567890123456789}', "1234567890123456789"],
    ["the other id the audit read as the same", '{"channel_id":1234567890123456800}', "1234567890123456800"],
    ["the first integer JSON.parse rounds", '{"n":9007199254740993}', "9007199254740993"],
    ["a negative integer past 2^53", '{"n":-1234567890123456789}', "-1234567890123456789"],
    ["the largest safe integer", '{"n":9007199254740991}', "9007199254740991"],
    ["an integer of 15 digits", '{"n":123456789012345}', "123456789012345"],
    ["an integer past 2^53 in a list", '{"n":[1234567890123456789,2]}', "1234567890123456789, 2"],
    ["an integer past 2^53 in a nested object", '{"o":{"n":1234567890123456789}}', "1234567890123456789"],
    ["an integer past 2^53 in an object in a list, as a number", '{"to":[{"id":1234567890123456789,"s":"1234567890123456789"}]}', '{"id":1234567890123456789,"s":"1234567890123456789"}'],
    ["an integer past 2^53 in a list in an object in a list", '{"to":[{"ids":[1234567890123456789,-1234567890123456789]}]}', '{"ids":[1234567890123456789,-1234567890123456789]}'],
    ["an integer past 2^53 inside a string, which stays a string", '{"q":"id 1234567890123456789 x"}', "id 1234567890123456789 x"],
    ["an integer past 2^53 after an escaped quote in a string", '{"q":"a\\" 1234567890123456789 \\"b"}', 'a" 1234567890123456789 "b'],
    ["an integer past 2^53 written as a string", '{"n":"1234567890123456789"}', "1234567890123456789"],
    ["an integer past 2^53 with a fraction, to the parser", '{"n":12345678901234567.5}', String(12345678901234567.5)],
    ["a fraction of 17 digits, to the parser", '{"n":0.12345678901234567}', String(0.12345678901234567)],
    ["an integer past 2^53 with an exponent, to the parser", '{"n":12345678901234567e2}', String(12345678901234567e2)],
    ["an exponent of 17 digits, to the parser", '{"n":1e-12345678901234567}', "0"],
    ["a fraction", '{"n":0.5}', "0.5"],
    ["a small integer", '{"n":3}', "3"],
  ])("writes %s with its digits", (_what, preview, want) => {
    expect(paramsOf(preview)![0].value).toBe(want);
  });

  it("tells apart the two ids the audit found JSON.parse reads as one", () => {
    expect(paramsOf('{"channel_id":1234567890123456789}')![0].value).not.toBe(paramsOf('{"channel_id":1234567890123456800}')![0].value);
  });

  it("answers null for a text that is no JSON once an integer past 2^53 is kept", () => {
    expect(paramsOf('{"a":"1234567890123456789}')).toBe(null);
    expect(paramsOf("echo 1234567890123456789")).toBe(null);
  });

  it("flattens a JSON object into dotted names with lists and booleans as words", () => {
    const rows = paramsOf('{"user":"jdoe","options":{"recompute":true,"ticket":"CHG-1"},"notify":["a@x","b@x"],"n":3,"empty":null}');
    expect(rows).toEqual([
      { name: "user", value: "jdoe" },
      { name: "options.recompute", value: "yes" },
      { name: "options.ticket", value: "CHG-1" },
      { name: "notify", value: "a@x, b@x" },
      { name: "n", value: "3" },
      { name: "empty", value: "none" },
    ]);
  });

  it("answers null for a command line, a list and nothing", () => {
    expect(paramsOf("printf lf-q4-x")).toBe(null);
    expect(paramsOf("[1,2]")).toBe(null);
    expect(paramsOf("")).toBe(null);
    expect(paramsOf(undefined)).toBe(null);
    expect(paramsOf("{}")).toEqual([]);
  });
});
