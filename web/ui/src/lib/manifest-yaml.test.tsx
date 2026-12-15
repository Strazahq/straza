import { readFileSync, writeFileSync } from "node:fs";
import { env } from "node:process";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import { EMPTY_FORM, type Form, buildManifest, manifestYAML, toYAML } from "./manifest";
import { type RestToolDoc, restRuntime } from "./rest-model";

// The YAML the console writes holds a stranger's text: the keys and values
// of a pasted registry record, and the parameter keys, body member names,
// descriptions and enum members of an OpenAPI file. Each hostile string
// below must come back as it was written, read as YAML 1.1 with merge keys
// and as YAML 1.2, and strazad's own decoder must read the whole document
// the same way. TestConsoleYAMLGolden in internal/manager reads the golden
// files this test writes when STRAZA_WRITE_GOLDEN is set.

const repo = (rel: string) => fileURLToPath(new URL("../../../../" + rel, import.meta.url));
const GOLDEN_YAML = repo("internal/manager/testdata/console-yaml-golden.yaml");
const GOLDEN_JSON = repo("internal/manager/testdata/console-yaml-golden.json");

// LONG is a line of 5,000 characters, longer than the 1,024 a YAML implicit
// key may hold.
const LONG = "ab ".repeat(1667).slice(0, 5000);

const CORPUS: string[] = [
  "<<", "=", "~", "null", "Null", "yes", "NO", "y", "on", "1e3", "0x1f", "0o17", "1_000", ".5", "+.inf", ".NaN", "2001-01-01", "1:30", "190:20:30.15",
  "- x", "? x", "a: b", "a #b", "#x", "x:", "!!str x", "&a", "*a", "%x", "@x", "`x`", "'", "\"", "it's \"quoted\"", "[x]", "{x}", "|", ">",
  " lead", "trail ", "a\tb", "\n", "a\r\nb", "a\u0000b", "\u0007", "\u001b[31m", "a\u007fb", "a\u0085b", "a\u00a0b", "\u00a0",
  "a\u2028b", "a\u2029b", "\ufeffa", "a\ufeffb", "a\ufffeb", "\u{1f642}", "a\u{1f642}b", "\ud83d", "x\ud83dy", "---", "...", "{{x}}", "", LONG,
  // yaml.v3 removes the underscores of a scalar that opens with a digit or
  // a sign before it tries a number, and takes a sign after 0b and 0o.
  "1e3_", "1_e3", "+_7", "0_x10", "0o-7", "0b+1", "1__0", "_1",
];

// sent is a string as the document carries it: a lone surrogate, which no
// UTF-8 text can hold, becomes U+FFFD, as the browser would send it.
const sent = (s: string) => s.replace(/[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/g, "\ufffd");
function carried(v: unknown): unknown {
  if (typeof v === "string") return sent(v);
  if (Array.isArray(v)) return v.map(carried);
  if (v && typeof v === "object") return Object.fromEntries(Object.entries(v).map(([k, x]) => [sent(k), carried(x)]));
  return v;
}

// tool puts s in every place of a rest tool that holds a stranger's text.
const tool = (s: string, i: number): RestToolDoc => ({
  name: "t" + i,
  access: "read",
  description: s,
  request: { method: "POST", path: "/x" },
  params: { [s]: { in: "query", type: "string", enum: [s] } },
  body: { type: "object", properties: { [s]: { type: "string", enum: [s] } } },
});

// one is the document of one string: as a mapping key, as a mapping value,
// as a list item, in a list inside a list and in a mapping inside a list,
// and in a rest tool.
const one = (s: string, i: number) => ({ map: { [s]: s }, list: [s, [s], { [s]: [s] }], tool: tool(s, i) });

// label names a string in a case's title in plain ASCII.
const label = (s: string) => JSON.stringify(s).replace(/[\u007f-\uffff]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0")).slice(0, 40);

const read11 = (text: string) => parse(text, { version: "1.1", merge: true });
const read12 = (text: string) => parse(text, { version: "1.2" });

describe("the YAML the console writes for a stranger's text", () => {
  it.each(CORPUS.map((s, i) => [label(s), s, i] as const))("reads %s back as written in YAML 1.1 and 1.2", (_case, s, i) => {
    const text = toYAML(one(s, i));
    expect(read11(text)).toEqual(carried(one(s, i)));
    expect(read12(text)).toEqual(carried(one(s, i)));
  });

  it("writes no raw character that YAML reads as a line break, a control or a byte order mark", () => {
    const text = toYAML(CORPUS.map((s, i) => one(s, i)));
    expect(text.match(/[\u0000-\u0009\u000b-\u001f\u007f-\u009f\u2028\u2029\ufeff\ufffe\uffff\ud800-\udfff]/gu)).toBeNull();
  });

  // A lone surrogate is written as U+FFFD, and both readers answer that.
  it.each(["\ud83d", "x\ud83dy", "\ude00"])("writes the lone surrogate of %j as U+FFFD", (s) => {
    const text = toYAML({ a: s });
    expect(text).toBe("a: " + JSON.stringify(s.replace(/[\ud800-\udfff]/g, "\ufffd")).replace("\ufffd", "\\ufffd") + "\n");
    expect(read11(text).a).toBe(s.replace(/[\ud800-\udfff]/g, "\ufffd"));
    expect(read12(text).a).toBe(s.replace(/[\ud800-\udfff]/g, "\ufffd"));
  });

  it("writes a key longer than an implicit key may be as an explicit key", () => {
    expect(toYAML({ [LONG]: "x" })).toBe("? " + LONG + "\n: x\n");
    expect(toYAML({ [LONG]: { a: "b" } })).toBe("? " + LONG + "\n:\n  a: b\n");
    expect(toYAML({ ["k".repeat(1024)]: "x" })).toBe("k".repeat(1024) + ": x\n");
  });
});

// OLD is a simpler scalar writer: it quotes a string as JSON when it matches
// one of these patterns and writes it bare otherwise. The test pins that
// toYAML writes every corpus string outside CHANGED byte for byte as OLD
// does, and every string in CHANGED otherwise.
const OLD_NOT_A_STRING = /^(?:true|false|yes|no|on|off|y|n|null|~)$|^[-+]?(?:0x[0-9a-f_]+|0o[0-7_]+|0b[01_]+|\d[\d_]*)$|^[-+]?\d[\d_]*\.[\d_]*(?:e[-+]?\d+)?$|^[-+]?\.[\d_]+(?:e[-+]?\d+)?$|^[-+]?\d[\d_]*e[-+]?\d+$|^[-+]?\.(?:inf|nan)$|^\d{4}-\d{1,2}-\d{1,2}/i;
const OLD = (v: string) => (v === "" || /[\n\r\t]|: | #|:$|^[-?:,[\]{}#&*!|>'"%@`]|^\s|\s$|\{\{/.test(v) || OLD_NOT_A_STRING.test(v) ? JSON.stringify(v) : v);

// CHANGED are the corpus strings that toYAML writes otherwise than OLD,
// because OLD's form of each reads back as something else or does not read
// at all. The second line holds numbers with underscores or a signed binary
// or octal, which yaml.v3 reads as a number, and _1, which yaml.v3 reads as
// text and toYAML quotes as well.
const CHANGED = new Set([
  "<<", "=", "1:30", "190:20:30.15", "a\u0000b", "\u0007", "\u001b[31m", "a\u007fb", "a\u0085b", "a\u2028b", "a\u2029b", "\ufeffa", "a\ufeffb", "a\ufffeb",
  "\ud83d", "x\ud83dy", LONG,
  "1e3_", "+_7", "0_x10", "0o-7", "0b+1", "_1",
]);

describe("the strings the console wrote right before", () => {
  it.each(CORPUS.filter((s) => !CHANGED.has(s)).map((s) => [label(s), s] as const))("still writes %s byte for byte", (_case, s) => {
    expect(toYAML({ [s]: s })).toBe(OLD(s) + ": " + OLD(s) + "\n");
    expect(toYAML([s])).toBe("- " + OLD(s) + "\n");
  });

  it.each([...CHANGED].map((s) => [label(s), s] as const))("writes %s otherwise than before", (_case, s) => {
    expect(toYAML({ [s]: s })).not.toBe(OLD(s) + ": " + OLD(s) + "\n");
  });
});

// NUMBERS are 583 short strings of digits, signs, dots, underscores and the
// letters b, e, o and x that yaml.v3 reads as a number when they are
// written bare.
const NUMBERS = readFileSync(repo("web/ui/src/test/testdata/yaml-number-strings.txt"), "utf8").split("\n").filter(Boolean);

describe("a string yaml.v3 would read as a number", () => {
  it("is written quoted, for each of the 583", () => {
    expect(NUMBERS).toHaveLength(583);
    const bare = NUMBERS.filter((s) => toYAML([s]) !== "- " + JSON.stringify(s) + "\n");
    expect(bare).toEqual([]);
    expect(read12(toYAML({ numbers: NUMBERS })).numbers).toEqual(NUMBERS);
    expect(read11(toYAML({ numbers: NUMBERS })).numbers).toEqual(NUMBERS);
  });

  // A name with underscores is not a number without them, so it stays bare.
  it.each(["pay_api", "list_pets", "invoices_list", "customer_id", "page_size", "x_api_key", "repos_get-content", "_id", "__typename", "v1_beta", "e_1", "o_1"])("leaves the name %s bare", (s) => {
    expect(toYAML({ [s]: s })).toBe(s + ": " + s + "\n");
  });
});

// The corpus document is a REST API server's manifest as the wizard builds
// it: a registry record's server block with every string as a key, as a
// value and as a list item, and a tool for every string.
const FORM: Form = { ...EMPTY_FORM, name: "corpus", mode: "rest", runtime: "rest", base: "https://api.example.com" };
const RECORD = {
  apiVersion: "straza.dev/v1beta1",
  kind: "App",
  metadata: { name: "corpus" },
  server: {
    name: "corpus",
    version: "0",
    keys: Object.fromEntries(CORPUS.map((s, i) => [s, "k" + i])),
    values: Object.fromEntries(CORPUS.map((s, i) => ["v" + i, s])),
    items: CORPUS,
  },
  straza: { runtime: { kind: "rest" } },
};
const DOC = buildManifest({ ...FORM, imported: { doc: RECORD, text: "" } }, restRuntime(FORM.base, CORPUS.map(tool)));

// ascii writes JSON with every character outside printable ASCII as a \u
// escape, so the golden JSON is plain text.
const ascii = (v: unknown) => JSON.stringify(v, null, 2).replace(/[\u007f-\uffff]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0")) + "\n";

describe("the corpus document strazad reads", () => {
  const text = manifestYAML(DOC);
  const want = carried(DOC);

  it("reads back as written in YAML 1.1 and 1.2", () => {
    expect(read11(text)).toEqual(want);
    expect(read12(text)).toEqual(want);
  });

  it("is the golden document, with the object it means beside it", () => {
    if (env.STRAZA_WRITE_GOLDEN) {
      writeFileSync(GOLDEN_YAML, text);
      writeFileSync(GOLDEN_JSON, ascii(want));
    }
    expect(readFileSync(GOLDEN_YAML, "utf8")).toBe(text);
    expect(readFileSync(GOLDEN_JSON, "utf8")).toBe(ascii(want));
    expect(JSON.parse(readFileSync(GOLDEN_JSON, "utf8"))).toEqual(want);
  });
});
