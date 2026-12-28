// The phone reads the same list of cases in ArgsTableCasesTest.kt of the
// straza-mobile repository, under shared/src/androidHostTest/kotlin/dev/straza/
// approver/shared/flow, from its copy of the file, args-table-cases.json under
// shared/src/androidHostTest/resources. Change both copies together.
import { describe, expect, it } from "vitest";
import cases from "@/test/testdata/args-table-cases.json";
import { type ArgGroup, type ArgList, type ArgValue, type Step, apart, argsTable, drawnName, foldLists } from "./args-table";

// Case is one entry of the shared list, as its about field explains it.
type StepCase = string | [string | null, number, number];
type ValueCase = string | { literal: string } | { empty: true } | { text: string; cut?: number };
type Case = { what: string; truncated?: boolean; phone?: boolean; preview: string[]; quoted?: string[]; table: { path: StepCase[]; rows: [StepCase, ...ValueCase[]][] }[] | null };
const CASES = cases.cases as unknown as Case[];

const stepOf = (s: StepCase): Step => (Array.isArray(s) ? { name: s[0], at: s[1], of: s[2] } : { name: s, at: 0, of: 0 });
const plain = (look: ArgValue["look"], text: string): ArgValue => ({ look, text, hidden: [], cut: 0 });
// marked reads a text in which each escape the table writes stands between
// the two marks of the case file.
const marked = (text: string, cut = 0): ArgValue => {
  const [first, ...rest] = text.split("⟦");
  const hidden: number[] = [];
  let out = first;
  for (const part of rest) { hidden.push(out.length); out += part.replace("⟧", ""); }
  return { look: "text", text: out, hidden, cut };
};
const valueOf = (v: ValueCase): ArgValue =>
  typeof v === "string" ? plain("text", v) : "literal" in v ? plain("literal", v.literal) : "empty" in v ? plain("empty", "") : marked(v.text, v.cut);
const wantOf = (c: Case): ArgGroup[] | null =>
  c.table && c.table.map((g) => ({ path: g.path.map(stepOf), rows: g.rows.map(([name, ...values]) => ({ step: stepOf(name), values: values.map(valueOf) })) }));

const rowCount = (groups: ArgGroup[]) => groups.reduce((n, g) => n + g.rows.length, 0);
const steps = (groups: ArgGroup[]) => groups.flatMap((g) => [...g.path, ...g.rows.map((r) => r.step)]);
const laid = (v: unknown) => JSON.stringify(v, null, 2);

describe("argsTable over the cases the phone reads too", () => {
  it.each(CASES.map((c) => [c.what, c] as const))("%s", (_what, c) => {
    const got = argsTable(c.preview.join("\n"), !!c.truncated);
    expect(got).toEqual(wantOf(c));
    // Every name the case lists is drawn in quotes, and no other one is.
    const drawn = new Map(steps(got || []).flatMap((s) => (s.name === null ? [] : [[s.name, drawnName(s.name)] as const])));
    expect([...drawn].filter(([name, d]) => d !== name).map(([name]) => name).sort()).toEqual([...(c.quoted || [])].sort());
    for (const name of c.quoted || []) expect(drawn.get(name)).toBe(JSON.stringify(name));
    if (c.table) expect(rowCount(got!)).toBe(c.table.reduce((n, g) => n + g.rows.length, 0));
  });
});

describe("argsTable on large and deep previews", () => {
  it("draws a thousand rows, each once and in order", () => {
    const rows = argsTable(laid(Object.fromEntries(Array.from({ length: 1000 }, (_, i) => ["k" + i, i]))))!;
    expect(rowCount(rows)).toBe(1000);
    expect(rows[0].rows.map((r) => r.step.name + "=" + r.values[0].text)).toEqual(Array.from({ length: 1000 }, (_, i) => "k" + i + "=" + i));
  });

  it("counts a thousand entries of a list to the last one", () => {
    const rows = argsTable(laid({ ops: Array.from({ length: 1000 }, (_, i) => ({ id: i })) }))!;
    expect(rowCount(rows)).toBe(1000);
    expect(rows[999]).toEqual({ path: [{ name: "ops", at: 1000, of: 1000 }], rows: [{ step: { name: "id", at: 0, of: 0 }, values: [plain("literal", "999")] }] });
  });

  // nested is a value inside n objects, the call itself among them.
  const nested = (n: number, open: (v: unknown) => unknown) => { let v: unknown = "end"; for (let i = 0; i < n; i++) v = open(v); return { a: v }; };
  it.each([
    ["objects", (v: unknown) => ({ a: v })],
    ["lists of two", (v: unknown) => [v, 0]],
  ])("draws 64 levels of nested %s and falls back past them, however deep", (_what, open) => {
    expect(argsTable(laid(nested(63, open)))).not.toBe(null);
    expect(argsTable(laid(nested(64, open)))).toBe(null);
    expect(argsTable(laid(nested(1500, open)))).toBe(null);
  });

  it("falls back on ten thousand brackets on one line and on ten thousand lines of them", () => {
    expect(argsTable('{\n  "a": ' + "[".repeat(10000) + "]".repeat(10000) + "\n}")).toBe(null);
    expect(argsTable("{\n" + '  "a": [\n'.repeat(10000))).toBe(null);
  });
});

describe("argsTable leaves no value out", () => {
  // rand is a small fixed generator, so a failure repeats.
  const rand = (seed: number) => () => { seed = (seed * 1103515245 + 12345) % 2147483648; return seed / 2147483648; };
  const TEXTS = ["a", "", "empty", "false", "2 of 3", "x › y", "l1\nl2", "w".repeat(95), "{", "],", "\"q\"", "z\u200Dz", "z\\u200Dz"];
  const NAMES = ["a", "b", "1", "0", "x › y", "1 of 2", "", "__proto__", "…", "d e"];
  const make = (r: () => number, depth: number): unknown => {
    const pick = Math.floor(r() * (depth > 4 ? 4 : 7));
    if (pick === 0) return TEXTS[Math.floor(r() * TEXTS.length)];
    if (pick === 1) return Math.floor(r() * 100) - 50;
    if (pick === 2) return [true, false, null][Math.floor(r() * 3)];
    if (pick === 3) return r() < 0.5 ? {} : [];
    if (pick === 4) return Array.from({ length: 1 + Math.floor(r() * 4) }, () => make(r, depth + 1));
    return obj(r, depth);
  };
  const obj = (r: () => number, depth: number): Record<string, unknown> => {
    const out: Record<string, unknown> = Object.create(null);
    for (let n = 1 + Math.floor(r() * 4); n > 0; n--) out[NAMES[Math.floor(r() * NAMES.length)]] = make(r, depth + 1);
    return out;
  };
  const key = (s: Step) => JSON.stringify([s.name, s.at, s.of]);

  // leaves lists every plain or empty value of a call as path and value. A
  // list of one entry adds no step, as in the table.
  const leaves = (v: unknown, path: string[], name: string | null, at: number, of: number, out: string[]) => {
    const here = [...path, key({ name, at, of })];
    if (Array.isArray(v) && v.length === 1) leaves(v[0], path, name, at, of, out);
    else if (Array.isArray(v) && v.length && v.every((x) => x === null || typeof x !== "object")) for (const x of v) out.push([...here, look(x)].join(" "));
    else if (Array.isArray(v) && v.length) v.forEach((x, i) => (of ? leaves(x, here, null, i + 1, v.length, out) : leaves(x, path, name, i + 1, v.length, out)));
    else if (v && typeof v === "object" && Object.keys(v).length) for (const [k, x] of Object.entries(v)) leaves(x, here, k, 0, 0, out);
    else out.push([...here, look(v)].join(" "));
  };
  const look = (v: unknown) => (v && typeof v === "object" ? "empty:" : typeof v === "string" ? "text:" + v.replace("\u200D", "<\\u200D>") : "literal:" + v);
  const wanted = (call: Record<string, unknown>) => { const out: string[] = []; for (const [k, x] of Object.entries(call)) leaves(x, [], k, 0, 0, out); return out.sort(); };
  // tagged is a drawn text with a mark around each escape the table wrote.
  const tagged = (v: ArgValue) => v.hidden.reduceRight((t, at) => t.slice(0, at) + "<" + t.slice(at, at + 6) + ">" + t.slice(at + 6), v.text);
  const drawn = (groups: ArgGroup[]) => groups.flatMap((g) => g.rows.flatMap((r) => r.values.map((v) => [...g.path.map(key), key(r.step), v.look + ":" + tagged(v)].join(" ")))).sort();

  it("draws every value of 2,000 made-up calls once, under its own path", () => {
    const r = rand(7);
    for (let i = 0; i < 2000; i++) {
      const call = obj(r, 0);
      expect(drawn(argsTable(laid(call))!), laid(call)).toEqual(wanted(call));
    }
  });

  it("gives each value a place of its own, so no two rows of a call read the same", () => {
    const r = rand(11);
    for (let i = 0; i < 500; i++) {
      const rows = argsTable(laid(obj(r, 0)))!.flatMap((g) => g.rows.map((x) => [...g.path.map(key), key(x.step)].join(" ")));
      expect(new Set(rows).size).toBe(rows.length);
    }
  });

  // A stored text that lost or gained something anywhere is either still the
  // JSON it reads as, with every value drawn, or it falls back.
  it("falls back or draws every value when one line or one character of a call is taken out or doubled", () => {
    const r = rand(23);
    let kept = 0;
    for (let i = 0; i < 1500; i++) {
      const text = laid(obj(r, 0));
      const at = Math.floor(r() * text.length);
      const lines = text.split("\n");
      const line = Math.floor(r() * lines.length);
      const changed = [
        text.slice(0, at) + text.slice(at + 1), text.slice(0, at) + text[at] + text.slice(at),
        lines.filter((_, n) => n !== line).join("\n"), lines.flatMap((l, n) => (n === line ? [l, l] : [l])).join("\n"),
      ];
      for (const t of changed) {
        const got = argsTable(t);
        if (!got || got.length === 0) continue;
        kept++;
        const read = JSON.parse(t) as Record<string, unknown>;
        // A name that stood twice would read as fewer lines.
        expect(laid(read).split("\n").length, t).toBe(t.split("\n").length);
        expect(drawn(got).length, t).toBe(wanted(read).length);
      }
    }
    expect(kept).toBeGreaterThan(100);
  });
});

describe("foldLists", () => {
  const isList = (g: ArgGroup | ArgList): g is ArgList => "entries" in g;
  const step = (name: string | null, at = 0, of = 0): Step => ({ name, at, of });
  const text = (t: string) => plain("text", t);
  const list = (path: Step[], name: string, entries: ArgValue[]): ArgList => ({ path, step: step(name), entries });
  const caseOf = (part: string) => CASES.find((c) => c.what.includes(part))!;
  const ids = (n: number, from = 1) => Array.from({ length: n }, (_, i) => ({ id: "v" + (from + i) }));
  const entries = (n: number, from = 1) => ids(n, from).map((x) => text(x.id));

  it("draws the 18 videos of the server's case as one list of 18 values in order", () => {
    const groups = argsTable(caseOf("a call to 18 videos").preview.join("\n"))!;
    const folded = foldLists(groups);
    expect(folded.slice(0, 3)).toEqual(groups.slice(0, 3));
    expect(folded.slice(3)).toEqual([list(
      [step("body"), step("operations"), step("update"), step("appAd"), step("youtubeVideos", 0, 18)],
      "asset",
      Array.from({ length: 18 }, (_, i) => text("customers/1234567890/assets/" + (334000000025 + i * 17))),
    )]);
  });

  it("leaves the 40 videos of the server's case as they are, since each value is cut", () => {
    const groups = argsTable(caseOf("a call to 40 videos").preview.join("\n"), true)!;
    expect(groups.length).toBe(43);
    expect(foldLists(groups)).toEqual(groups);
  });

  // Each call folds into the groups named here. A list names the steps of
  // its path, with 0 for the place and the count of its entries.
  it.each<[string, unknown, (ArgGroup | ArgList)[]]>([
    ["a list of two", { ops: ids(2) }, [list([step("ops", 0, 2)], "id", entries(2))]],
    ["numbers, true, false and null", { ops: [{ id: 1 }, { id: true }, { id: null }] }, [list([step("ops", 0, 3)], "id", [plain("literal", "1"), plain("literal", "true"), plain("literal", "null")])]],
    ["the same value twice", { ops: [{ id: "a" }, { id: "a" }] }, [list([step("ops", 0, 2)], "id", [text("a"), text("a")])]],
    ["an escaped character, which keeps its place in the value", { ops: [{ id: "a\u200Bb" }, { id: "c" }] }, [list([step("ops", 0, 2)], "id", [marked("a⟦\\u200B⟧b"), text("c")])]],
    ["an empty text and one that looks like a number of the list", { ops: [{ id: "" }, { id: "1. x" }] }, [list([step("ops", 0, 2)], "id", [text(""), text("1. x")])]],
    ["an object inside each entry", { ops: [{ create: { id: "v1" } }, { create: { id: "v2" } }] }, [list([step("ops", 0, 2), step("create")], "id", entries(2))]],
    ["two lists after each other", { a: ids(2), b: ids(3, 7) }, [list([step("a", 0, 2)], "id", entries(2)), list([step("b", 0, 3)], "id", entries(3, 7))]],
    ["a list in a list", { m: [ids(2), ids(3, 3)] }, [list([step("m", 1, 2), step(null, 0, 2)], "id", entries(2)), list([step("m", 2, 2), step(null, 0, 3)], "id", entries(3, 3))]],
    ["a list in an entry of a list", { m: [{ in: ids(2) }, { in: ids(2, 3) }] }, [list([step("m", 1, 2), step("in", 0, 2)], "id", entries(2)), list([step("m", 2, 2), step("in", 0, 2)], "id", entries(2, 3))]],
    ["a list between other parameters", { a: 1, ops: ids(2), z: { b: 2 } }, [
      { path: [], rows: [{ step: step("a"), values: [plain("literal", "1")] }] },
      list([step("ops", 0, 2)], "id", entries(2)),
      { path: [step("z")], rows: [{ step: step("b"), values: [plain("literal", "2")] }] },
    ]],
  ])("draws as one list: %s", (_what, call, want) => {
    expect(foldLists(argsTable(laid(call))!)).toEqual(want);
  });

  const LONG = "w".repeat(91);
  it.each<[string, unknown]>([
    ["a call with no list", { a: 1, b: { c: 2 } }],
    ["a list of plain values, which is one row already", { a: ["x", "y"] }],
    ["a list of one entry, which has no count", { ops: ids(1) }],
    ["a second name in one entry", { ops: [{ id: "v1" }, { id: "v2", x: 1 }, { id: "v3" }] }],
    ["another name in one entry", { ops: [{ id: "v1" }, { ID: "v2" }] }],
    ["an object beside the value in the first entry", { ops: [{ id: "v1", x: { y: 1 } }, { id: "v2" }] }],
    ["an object beside the value in the last entry", { ops: [{ id: "v1" }, { id: "v2", x: { y: 1 } }] }],
    ["a value before the object of the first entry", { ops: [{ x: 1, create: { id: "v1" } }, { create: { id: "v2" } }] }],
    ["an entry that is a plain value", { ops: [{ id: "v1" }, 5, { id: "v3" }] }],
    ["a plain value as the last entry", { ops: [{ id: "v1" }, { id: "v2" }, 5] }],
    ["an empty object as an entry", { ops: [{ id: "v1" }, {}] }],
    ["an empty object as a value", { ops: [{ id: "v1" }, { id: {} }] }],
    ["several values in one entry", { ops: [{ id: "v1" }, { id: ["v2", "v3"] }] }],
    ["a long value", { ops: [{ id: "v1" }, { id: LONG }] }],
    ["a long number", { ops: [{ id: "v1" }, { id: "@" }] }],
    ["a value of two lines", { ops: [{ id: "v1" }, { id: "a\nb" }] }],
  ])("leaves as it is: %s", (_what, call) => {
    const groups = argsTable(laid(call).replace('"@"', "9".repeat(91)))!;
    expect(foldLists(groups)).toEqual(groups);
  });

  it("leaves a list with a cut value as it is", () => {
    const groups = argsTable(laid({ ops: [{ id: "v1" }, { id: "a ...[9 bytes elided]... b" }, { id: "v3" }] }), true)!;
    expect(groups[1].rows[0].values[0].cut).toBe(9);
    expect(foldLists(groups)).toEqual(groups);
  });

  // argsTable never answers these groups, and the count of a list must still
  // be the number of values under it.
  const entry = (at: number, of: number, name = "ops"): ArgGroup => ({ path: [step(name, at, of)], rows: [{ step: step("id"), values: [text("v" + at)] }] });
  it.each<[string, ArgGroup[]]>([
    ["a gap in the middle", [entry(1, 3), entry(3, 3)]],
    ["no first entry", [entry(2, 3), entry(3, 3)]],
    ["no last entry", [entry(1, 3), entry(2, 3)]],
    ["an entry twice", [entry(1, 2), entry(1, 2)]],
    ["entries in another order", [entry(2, 2), entry(1, 2)]],
    ["another count in one entry", [entry(1, 2), entry(2, 3)]],
    ["the entries of two lists", [entry(1, 2, "a"), entry(2, 2, "b")]],
    ["nothing at all", []],
  ])("leaves groups that do not make a whole list as they are: %s", (_what, groups) => {
    expect(foldLists(groups)).toEqual(groups);
  });

  it("folds a thousand entries and changes no group it was given", () => {
    const groups = argsTable(laid({ ops: Array.from({ length: 1000 }, (_, i) => ({ id: i })) }))!;
    const before = JSON.stringify(groups);
    const folded = foldLists(groups);
    expect(folded).toEqual([list([step("ops", 0, 1000)], "id", Array.from({ length: 1000 }, (_, i) => plain("literal", String(i))))]);
    expect(JSON.stringify(groups)).toBe(before);
  });

  // unfold writes a list out again as the groups it was made of.
  const unfold = (g: ArgGroup | ArgList): ArgGroup[] => (isList(g)
    ? g.entries.map((v, i) => ({ path: g.path.map((s) => (s.of && !s.at ? { ...s, at: i + 1 } : s)), rows: [{ step: g.step, values: [v] }] }))
    : [g]);
  it("keeps every value of 3,000 made-up calls at its own place", () => {
    let seed = 5;
    const r = () => { seed = (seed * 1103515245 + 12345) % 2147483648; return seed / 2147483648; };
    const VALUES = ["a", "", 7, "l1\nl2", LONG, {}, "z\u200Dz"];
    const make = (depth: number): unknown => {
      const pick = r();
      if (depth > 3 || pick < 0.45) return VALUES[Math.floor(r() * VALUES.length * (r() < 0.8 ? 0.43 : 1))];
      if (pick < 0.8) return Array.from({ length: 1 + Math.floor(r() * 3) }, () => ({ ["n" + Math.floor(r() * 1.3)]: make(depth + 1) }));
      return { ["o" + Math.floor(r() * 2)]: make(depth + 1), ["p" + Math.floor(r() * 2)]: make(depth + 1) };
    };
    let lists = 0;
    for (let i = 0; i < 3000; i++) {
      const groups = argsTable(laid({ a: make(0), b: make(0) }))!;
      const folded = foldLists(groups);
      for (const g of folded) {
        if (!isList(g)) continue;
        lists++;
        expect(g.path.filter((s) => s.of && !s.at)).toEqual([expect.objectContaining({ of: g.entries.length })]);
      }
      expect(folded.flatMap(unfold)).toEqual(groups);
    }
    expect(lists).toBeGreaterThan(200);
  });
});

describe("argsTable on what is no call", () => {
  it("answers null for a command, a list and nothing, and no group for a call with no arguments", () => {
    for (const none of ["printf lf-q4-x", "[1,2]", "", undefined, "null", "{\n}"]) expect(argsTable(none)).toBe(null);
    expect(argsTable("{}")).toEqual([]);
    expect(argsTable("{}", true)).toEqual([]);
  });
});

describe("apart", () => {
  const text = (t: string) => plain("text", t);
  it.each([
    ["two short texts", [text("a"), text("b")], false],
    ["one value alone", [text("a\nb")], false],
    ["a text with a line break, which could read as two entries", [text("a\nb"), text("c")], true],
    ["an empty text, which draws nothing", [text("a"), text("")], true],
    ["a text of spaces", [text(" \u3000"), text("b")], true],
    ["a long text, which wraps", [text("a"), text("x".repeat(91))], true],
    ["a cut text", [marked("a ...[4 bytes elided]... b", 4), text("b")], true],
    ["literals", [plain("literal", "1"), plain("literal", "2")], false],
    ["a text of hidden characters, which are drawn as escapes", [marked("⟦\\u200B⟧"), text("b")], false],
  ] as [string, ArgValue[], boolean][])("says whether lines must stand between the entries of a list: %s", (_what, values, want) => {
    expect(apart(values)).toBe(want);
  });
});
