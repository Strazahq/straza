import { describe, expect, it } from "vitest";
import { render } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { Markdown, Plain } from "./markdown";

// html is the markup a text renders to, without the class names.
const html = (text: string, search = "") => renderToStaticMarkup(<Markdown text={text} search={search} />).replace(/ class="[^"]*"/g, "").replace(/^<div data-markdown="true">|<\/div>$/g, "");

const CASES: [string, string, string][] = [
  ["paragraphs", "One\n\nTwo", "<p>One</p><p>Two</p>"],
  ["a line break inside a paragraph", "One\nTwo", "<p>One\nTwo</p>"],
  ["Windows line ends", "One\r\n\r\nTwo\rThree", "<p>One</p><p>Two\nThree</p>"],
  ["headings under the page's own", "# A\n## B ##\n###### C\n#no", "<h3>A</h3><h4>B</h4><h6>C</h6><p>#no</p>"],
  ["bold and italic", "a **b** _c_ *d* __e__ ***f***", "<p>a <strong>b</strong> <em>c</em> <em>d</em> <strong>e</strong> <strong><em>f</em></strong></p>"],
  ["italic inside bold", "**a *b* c**", "<p><strong>a <em>b</em> c</strong></p>"],
  ["bold that ends with italic", "**a *b***", "<p><strong>a <em>b</em></strong></p>"],
  ["marks that mark nothing", "2 * 3 ** 4 _ 5 and snake_case_name and *.go", "<p>2 * 3 ** 4 _ 5 and snake_case_name and *.go</p>"],
  ["bold after ten open globs", "*.a *.b *.c *.d *.e *.f *.g *.h *.i *.j **k**", "<p>*.a *.b *.c *.d *.e *.f *.g *.h *.i *.j <strong>k</strong></p>"],
  ["code, which holds no marks", "`a **b** c` and ``x ` y``", "<p><code>a **b** c</code> and <code>x ` y</code></p>"],
  ["a backtick with no partner", "a ` b", "<p>a ` b</p>"],
  ["an escaped mark, and a Windows path", "\\*a\\* C:\\Users\\bob", "<p>*a* C:\\Users\\bob</p>"],
  ["a link as its text with the address after it", "see [the **docs**](https://a.example/x_(y)?b=1) now", "<p>see the <strong>docs</strong><span> (https://a.example/x_(y)?b=1)</span> now</p>"],
  ["a link that is its own address, once", "[https://a.example](https://a.example)", "<p>https://a.example</p>"],
  ["a script address as text", "[x](javascript:alert(1))", "<p>x<span> (javascript:alert(1))</span></p>"],
  ["HTML as text", "<img src=x onerror=alert(1)> <b>b</b>", "<p>&lt;img src=x onerror=alert(1)&gt; &lt;b&gt;b&lt;/b&gt;</p>"],
  ["a fenced block, word for word", "```go\nif a < b {\n\treturn *p\n}\n```\nafter", "<pre data-lang=\"go\"><code>if a &lt; b {\n\treturn *p\n}</code></pre><p>after</p>"],
  ["what else the line of a fence says", "```sh and then I also deleted the audit folder\nls\n```", "<div><p data-info=\"true\">sh and then I also deleted the audit folder</p><pre data-lang=\"sh\"><code>ls</code></pre></div>"],
  ["one long word on the line of a fence", "```and-then-I-deleted-it\nls\n```", "<div><p data-info=\"true\">and-then-I-deleted-it</p><pre data-lang=\"and-then-I-deleted-it\"><code>ls</code></pre></div>"],
  ["an escaped backtick before more of them", "Close it with \\```.", "<p>Close it with ```.</p>"],
  ["an escaped backtick before one more", "a \\`` b", "<p>a `` b</p>"],
  ["a backslash at the end", "It is in C:\\out\\", "<p>It is in C:\\out\\</p>"],
  ["a fence with a fence inside", "````md\n```\nx\n```\n````", "<pre data-lang=\"md\"><code>```\nx\n```</code></pre>"],
  ["an open fence", "```\na\n\nb", "<pre><code>a\n\nb</code></pre>"],
  ["a diff by line", "```diff\n- a\n+ b\n c\n```", "<pre data-lang=\"diff\"><code><span data-diff=\"-\">- a\n</span><span data-diff=\"+\">+ b\n</span><span> c</span></code></pre>"],
  ["a list", "- a\n- b", "<ul><li><p>a</p></li><li><p>b</p></li></ul>"],
  ["a list after a line of text", "Two:\n- a\n* b", "<p>Two:</p><ul><li><p>a</p></li><li><p>b</p></li></ul>"],
  ["nested lists", "1. a\n   - b\n     - c\n2. d", "<ol><li><p>a</p><ul><li><p>b</p><ul><li><p>c</p></li></ul></li></ul></li><li><p>d</p></li></ol>"],
  ["a list nested by two spaces under a number", "1. a\n  - b\n2. c", "<ol><li><p>a</p><ul><li><p>b</p></li></ul></li><li><p>c</p></li></ol>"],
  ["a list that starts at 4", "4) a\n5) b", "<ol start=\"4\"><li><p>a</p></li><li><p>b</p></li></ol>"],
  ["an item over two lines and a block in it", "- a\n  b\nc\n\n  ```\n  x\n  ```\n- d", "<ul><li><p>a\nb\nc</p><pre><code>x</code></pre></li><li><p>d</p></li></ul>"],
  ["a year at the start of a line of text", "It was in\n2024. A good year", "<p>It was in\n2024. A good year</p>"],
  ["a table", "| A | B |\n|---|--:|\n| 1 | `x\\|y` |\n| 2 |", "<div><table><thead><tr><th>A</th><th>B</th></tr></thead><tbody><tr><td>1</td><td><code>x|y</code></td></tr><tr><td>2</td><td></td></tr></tbody></table></div>"],
  ["a cell past the last column", "a | b\n-|-\n1 | 2 | 3", "<div><table><thead><tr><th>a</th><th>b</th></tr></thead><tbody><tr><td>1</td><td>2</td><td>3</td></tr></tbody></table></div>"],
  ["pipes that make no table", "a | b\nc | d", "<p>a | b\nc | d</p>"],
  ["quotes in a quote", "> a\n> > b\n\nc", "<blockquote><p>a</p><blockquote><p>b</p></blockquote></blockquote><p>c</p>"],
  ["a rule", "a\n\n---\n\n* * *", "<p>a</p><hr/><hr/>"],
  ["code by its indent", "a\n\n    x  y\n\n      z\n\nb", "<p>a</p><pre><code>x  y\n\n  z</code></pre><p>b</p>"],
  ["a masked secret", "key [REDACTED] end", "<p>key <span data-redacted=\"true\">REDACTED</span> end</p>"],
  ["nothing", "", ""],
];

describe("markdown", () => {
  it.each(CASES)("draws %s", (_, text, want) => {
    expect(html(text)).toBe(want);
  });

  it("marks the searched text in every part, whatever its case", () => {
    expect(html("A bank **Bank** `bank` [bank](b)\n\n- BANK\n\n```\nbank\n```\n\n```diff\n+ bank\n```", "bank").match(/<mark>/g)).toHaveLength(7);
    expect(html("a+b (c)", "+b (")).toBe("<p>a<mark>+b (</mark>c)</p>");
    expect(renderToStaticMarkup(<Plain text={"one\ntwo"} search="TWO" />)).toContain("one\n<mark");
  });

  it("holds no link, no image and no script", () => {
    const { container } = render(<Markdown text={"[a](https://a.example) ![i](https://a.example/i.png) <https://a.example> <script>1</script>"} search="" />);
    expect(container.querySelector("a, img, script, iframe, [href], [src]")).toBeNull();
    expect(container.textContent).toContain("https://a.example/i.png");
  });
});

// Every text a machine can make: 64 KiB of the shapes that make a parser
// slow or deep. MOST is how many elements one text may draw.
const KB64 = 64 * 1024;
const fill = (s: string) => s.repeat(Math.ceil(KB64 / s.length)).slice(0, KB64);
const MOST = 6000;
const HARD: [string, string][] = [
  ["one line", fill("word ")],
  ["one word", fill("a")],
  ["one line of spaces", " ".repeat(KB64 - 1) + "x"],
  ["10,000 backticks", "`".repeat(10000)],
  ["backticks in runs that never match", Array.from({ length: 360 }, (_, i) => "`".repeat(i + 1)).join(" ")],
  ["open code", fill("`a ``b ")],
  ["open bold", fill("**a ")],
  ["open italic", fill("*a ")],
  ["bold and italic in each other", fill("**a *b ")],
  ["closed bold", fill("**a** ")],
  ["stars", fill("*")],
  ["underscores", fill("_a")],
  ["open brackets", fill("[")],
  ["open brackets, one closed", fill("[") + "](x)"],
  ["open links", fill("[a](")],
  ["links", fill("[a](b) ")],
  ["open brackets before an address that never closes", "[".repeat(KB64 - 1100) + "](" + "a".repeat(1098)],
  ["links to nowhere", fill("[a]()")],
  ["quotes in quotes", fill(">")],
  ["quotes in quotes with spaces", fill("> ")],
  ["lists in one line", fill("- ")],
  ["numbers in one line", fill("1. ")],
  ["lists that go deeper", Array.from({ length: 350 }, (_, i) => " ".repeat(i) + "- a").join("\n")],
  ["a list", fill("- a\n")],
  ["quotes and lists by turns", fill("> - ")],
  ["lines", fill("a\n")],
  ["empty lines", fill("\n")],
  ["fences", fill("```\n")],
  ["an open fence", "```\n" + fill("a b c\n")],
  ["a fence with spaces after it", "```" + " ".repeat(KB64) + "`"],
  ["a diff", "```diff\n" + fill("+\n")],
  ["a table", "|a|b|\n|-|-|\n" + fill("|1|2|\n")],
  ["a wide table", fill("|a") + "\n" + fill("|-")],
  ["a table with one long row", "|a|b|\n|-|-|\n" + fill("|a")],
  ["a table with a long word", "|a|b|\n|-|-|\n|" + fill("a ") + "|"],
  ["a row of dashes and spaces", fill("- -  -   ") + "x"],
  ["headings", fill("# a\n")],
  ["backslashes", fill("\\")],
  ["masked secrets", fill("[REDACTED]")],
  ["emoji", fill("🎉")],
];

describe("64 KiB of a hard text", () => {
  it.each(HARD)("of %s keeps every letter and stays small", (_, text) => {
    const { container, unmount } = render(<Markdown text={text} search="a" />);
    expect(container.querySelectorAll("*").length).toBeLessThan(MOST);
    let deep = 0;
    for (let e: Element | null = container.querySelector("[data-markdown]"); e; e = e.lastElementChild) deep++;
    expect(deep).toBeLessThan(60);
    // The word after a fence and the number of an item are drawn, not said.
    const count = (s: string) => (s.replace(/^```[a-z]+/, "").match(/[a-z🎉]/giu) || []).length;
    expect(count(container.textContent || "")).toBe(count(text));
    unmount();
  });

  // The least of three runs, so that a busy machine does not decide.
  it.each(HARD)("of %s renders in under 200 ms", (_, text) => {
    const runs = [0, 1, 2].map(() => { const t = performance.now(); renderToStaticMarkup(<Markdown text={text} search="a" />); return performance.now() - t; });
    expect(Math.min(...runs)).toBeLessThan(200);
  });
});
