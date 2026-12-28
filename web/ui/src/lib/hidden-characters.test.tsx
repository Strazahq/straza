// The list of characters that nobody can see. strazad's Neutralize is held
// to the same file in internal/redact/hidden_test.go, so the server's
// escapes, visible() and the table of a call cannot drift apart.
import { describe, expect, it } from "vitest";
import list from "@/test/testdata/hidden-characters.json";
import { visible, written } from "./approval-model";
import { argsTable } from "./args-table";

const within = (ranges: string[][]) => {
  const spans = ranges.map(([first, last]) => [parseInt(first, 16), parseInt(last, 16)]);
  return (cp: number) => spans.some(([first, last]) => cp >= first && cp <= last);
};
const hidden = within(list.hidden);
const selector = within(list.selectors);

// drawn is a text as the table draws it, in the value of an argument.
const drawn = (text: string) => argsTable('{\n  "a": ' + JSON.stringify(text) + "\n}")?.[0].rows[0].values[0];

describe("the characters nobody can see", () => {
  // A code point this browser's tables do not assign is escaped too, and a
  // selector is escaped after an ASCII letter.
  it("are the shared list, over every code point", () => {
    const wrong: string[] = [];
    let escaped = 0;
    for (let cp = 0; cp <= 0x10ffff; cp++) {
      const c = String.fromCodePoint(cp);
      const want = hidden(cp) || selector(cp) || /\p{Cn}/u.test(c);
      const got = visible("a" + c + "b") !== "a" + c + "b";
      if (got) escaped++;
      if (got !== want) wrong.push("U+" + cp.toString(16) + " escaped " + got);
    }
    expect(wrong.slice(0, 20)).toEqual([]);
    expect(escaped).toBeGreaterThan(1000);
  });

  it.each(list.cases.map((c) => [c.what, c] as const))("leaves what people read and escapes the rest: %s", (_what, c) => {
    expect(visible(c.text)).toBe(c.want);
    expect(visible(c.want)).toBe(c.want);
    expect(drawn(c.text)?.text).toBe(c.want);
  });

  it("stand in the table with the place of each escape", () => {
    expect(written("a\uFFFCb\u{E0001}")).toEqual({ text: "a\\uFFFCb\\uDB40\\uDC01", hidden: [1, 8, 14] });
    expect(drawn("a\uFFFCb\u{E0001}")?.hidden).toEqual([1, 8, 14]);
    expect(written("a\\uFFFCb")).toEqual({ text: "a\\uFFFCb", hidden: [] });
  });
});
