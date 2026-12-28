import * as React from "react";
import { matcher } from "./reader-model";
import { cn } from "./utils";

// The markdown of a recorded reply, drawn as React elements. An agent wrote
// the text, so nothing in it becomes HTML, an address stays text beside its
// link's words, and every step is linear in the length of the text. What
// goes over a bound below is still drawn, as plain text.

// DEPTH is how many lists, quotes or marks may stand in each other, and
// ELEMENTS how many elements one text may draw.
const DEPTH = 8;
const ELEMENTS = 4000;
// MARKS is how many times one text shows the searched text marked.
const MARKS = 500;
// ADDRESS is the longest address a link may carry, and COLUMNS the most
// cells a row of a table draws. A longer row keeps the rest in its last cell.
const ADDRESS = 1024;
const COLUMNS = 60;

const REDACTED = "[REDACTED]";

type Draw = { left: number; marks: number; key: number; re: RegExp | null };
type Nodes = React.ReactNode[];

const drawing = (search: string): Draw => ({ left: ELEMENTS, marks: MARKS, key: 0, re: matcher(search) });

function el(cx: Draw, tag: string, props: Record<string, unknown> | null, children?: React.ReactNode): React.ReactNode {
  cx.left--;
  return React.createElement(tag, { key: cx.key++, ...props }, children);
}

const CODE = "rounded-md bg-pill px-[5px] py-0.5 font-mono text-dense [overflow-wrap:anywhere]";
const PRE = "m-0 overflow-x-auto rounded-md border border-border bg-background px-3.5 py-3 font-mono text-dense leading-[22px] whitespace-pre text-foreground";
const HEADING: Record<number, string> = { 1: "text-title leading-7", 2: "text-section leading-7", 3: "" };

// marked cuts text at the searched text and marks each place.
function marked(text: string, cx: Draw): React.ReactNode {
  if (!cx.re || cx.marks <= 0) return text;
  const out: Nodes = [];
  let i = 0;
  for (const m of text.matchAll(cx.re)) {
    if (cx.marks-- <= 0) break;
    if (m.index > i) out.push(text.slice(i, m.index));
    out.push(<mark key={cx.key++} className="rounded-none bg-accent-bg text-inherit shadow-[inset_0_-2px_var(--accent)]">{m[0]}</mark>);
    i = m.index + m[0].length;
  }
  if (i === 0) return text;
  if (i < text.length) out.push(text.slice(i));
  return out;
}

// leaf is a piece of text without markup. The word that stands for a masked
// secret gets a frame of its own.
function leaf(text: string, cx: Draw): React.ReactNode {
  if (!text.includes(REDACTED)) return marked(text, cx);
  const out: Nodes = [];
  let i = 0;
  for (let j = text.indexOf(REDACTED); j >= 0 && cx.left > 0; j = text.indexOf(REDACTED, i)) {
    if (j > i) out.push(<React.Fragment key={cx.key++}>{marked(text.slice(i, j), cx)}</React.Fragment>);
    out.push(el(cx, "span", { className: "rounded-md border border-dashed border-input px-[5px] py-px font-mono text-caption font-semibold text-muted-foreground", "data-redacted": true }, marked(REDACTED.slice(1, -1), cx)));
    i = j + REDACTED.length;
  }
  if (i < text.length) out.push(<React.Fragment key={cx.key++}>{marked(text.slice(i), cx)}</React.Fragment>);
  return out;
}

// ---- inside a line ----

const SPECIAL = /[\\`*_[]/g;
const SPACE = /\s/;
const PUNCTUATION = /[!-/:-@[-`{-~]/;

// tickRuns lists where the runs of backticks stand, by their length, so the
// partner of a run is found without a second look at the text.
function tickRuns(src: string): Map<number, number[]> {
  const out = new Map<number, number[]>();
  for (const m of src.matchAll(/`+/g)) {
    const list = out.get(m[0].length);
    if (list) list.push(m.index); else out.set(m[0].length, [m.index]);
  }
  for (const list of out.values()) list.reverse();
  return out;
}

// addressEnd is where the bracket opened before from closes, or -1.
function addressEnd(src: string, from: number): number {
  let open = 1;
  for (let i = from; i < src.length && i - from <= ADDRESS; i++) {
    const c = src[i];
    if (c === "\n") return -1;
    if (c === "(") open++;
    if (c === ")" && --open === 0) return i;
  }
  return -1;
}

// inline draws the marks inside a paragraph, a cell or a heading. An opened
// mark waits in a frame, and one that never closes goes back to being text.
function inline(src: string, cx: Draw, links = true): Nodes {
  const root: Nodes = [];
  const frames: { mark: string; out: Nodes }[] = [];
  let text = "";
  const top = () => (frames.length ? frames[frames.length - 1].out : root);
  const flush = () => { if (text) { cx.left--; top().push(<React.Fragment key={cx.key++}>{leaf(text, cx)}</React.Fragment>); } text = ""; };
  // spill gives back the frames from a place on as text and what they hold.
  const spill = (from: number, to: Nodes) => {
    for (const f of frames.splice(from)) { to.push(f.mark); for (const n of f.out) to.push(n); }
  };
  const ticks = src.includes("`") ? tickRuns(src) : null;
  // bracket is the next "]", and closed where the address behind it ends, or -1.
  let [bracket, closed] = [-1, -1];
  let i = 0;
  while (i < src.length) {
    SPECIAL.lastIndex = i;
    const hit = SPECIAL.exec(src);
    if (!hit || cx.left <= 0) { text += src.slice(i); break; }
    text += src.slice(i, hit.index);
    i = hit.index;
    const c = src[i];
    if (c === "\\") {
      const next = src[i + 1] || "";
      const escaped = !!next && "\\`*_[]".includes(next) && next !== "\\";
      text += escaped ? next : c;
      i += escaped ? 2 : 1;
      continue;
    }
    if (c === "[") {
      if (links && bracket < i) {
        bracket = src.indexOf("]", i);
        if (bracket < 0) bracket = src.length;
        closed = src[bracket + 1] === "(" ? addressEnd(src, bracket + 2) : -1;
      }
      const end = links ? closed : -1;
      if (end < 0) { text += c; i++; continue; }
      const [label, address] = [src.slice(i + 1, bracket), src.slice(bracket + 2, end)];
      flush();
      for (const n of inline(label, cx, false)) top().push(n);
      if (address && address !== label) top().push(el(cx, "span", { className: "text-muted-foreground [overflow-wrap:anywhere]" }, marked(" (" + address + ")", cx)));
      i = end + 1;
      continue;
    }
    let n = 1;
    while (src[i + n] === c) n++;
    if (c === "`") {
      // An escaped backtick can stand before this run, which no list holds then.
      const list = ticks!.get(n) || [];
      while (list.length && list[list.length - 1] <= i) list.pop();
      const end = list.length ? list[list.length - 1] : -1;
      if (end < 0) { text += src.slice(i, i + n); i += n; continue; }
      let code = src.slice(i + n, end);
      if (code.length > 2 && code.startsWith(" ") && code.endsWith(" ")) code = code.slice(1, -1);
      flush();
      top().push(el(cx, "code", { className: CODE }, leaf(code, cx)));
      i = end + n;
      continue;
    }
    const before = src[i - 1] || " ";
    const after = src[i + n] || " ";
    i += n;
    if (n > 3) { text += c.repeat(n); continue; }
    const opens = !SPACE.test(after) && (!PUNCTUATION.test(after) || SPACE.test(before) || PUNCTUATION.test(before));
    const closes = !SPACE.test(before) && (!PUNCTUATION.test(before) || SPACE.test(after) || PUNCTUATION.test(after));
    let left = n;
    // An underscore inside a word is a letter of a name.
    while (left > 0 && closes && (c === "*" || !opens || PUNCTUATION.test(after))) {
      let f = frames.length - 1;
      while (f >= 0 && (frames[f].mark[0] !== c || frames[f].mark.length > left)) f--;
      if (f < 0) break;
      flush();
      const { mark, out } = frames[f];
      spill(f + 1, out);
      frames.pop();
      top().push(el(cx, mark.length === 2 ? "strong" : "em", mark.length === 2 ? { className: "font-semibold" } : null, out));
      left -= mark.length;
    }
    if (left > 0 && opens && (c === "*" || !closes || PUNCTUATION.test(before))) {
      flush();
      for (const mark of left === 3 ? [c + c, c] : [c.repeat(left)]) {
        if (frames.length >= DEPTH) { const [first] = frames.splice(0, 1); root.push(first.mark); for (const x of first.out) root.push(x); }
        frames.push({ mark, out: [] });
      }
    } else text += c.repeat(left);
  }
  flush();
  spill(0, root);
  return root;
}

// ---- the blocks ----

const ITEM = /^( *)([-*+]|\d{1,9}[.)])( +|$)/;

// spaced is a line with the tabs at its start written as four spaces.
const spaced = (line: string) => { const n = line.length - line.trimStart().length; return line.slice(0, n).replace(/\t/g, "    ") + line.slice(n); };
const indentOf = (line: string) => line.length - line.trimStart().length;
const dedent = (line: string, n: number) => { const s = spaced(line); return s.slice(Math.min(n, indentOf(s))); };

// info is the rest of the line that opens a fence, and lang its first word.
type Fence = { mark: string; indent: number; info: string; lang: string };

function fenceOf(line: string): Fence | null {
  const s = line.trimStart();
  const c = s[0];
  if ((c !== "`" && c !== "~") || !s.startsWith(c.repeat(3))) return null;
  let n = 3;
  while (s[n] === c) n++;
  const info = s.slice(n).trim();
  return c === "`" && info.includes("`") ? null : { mark: c.repeat(n), indent: line.length - s.length, info, lang: info.split(/\s/)[0] };
}

const closesFence = (line: string, f: Fence) => { const s = line.trim(); return s.startsWith(f.mark) && s === f.mark[0].repeat(s.length); };

function headingOf(line: string): { level: number; text: string } | null {
  const s = line.trimStart();
  let n = 0;
  while (s[n] === "#") n++;
  if (n === 0 || n > 6 || (s.length > n && !SPACE.test(s[n]))) return null;
  const text = s.slice(n).trim();
  // A row of # at the end closes the heading and says nothing.
  let end = text.length;
  while (text[end - 1] === "#") end--;
  return { level: n, text: end === 0 || SPACE.test(text[end - 1]) ? text.slice(0, end).trimEnd() : text };
}

const isRule = (line: string) => /^(?:-{3,}|\*{3,}|_{3,})$/.test(line.replace(/\s/g, ""));
const isQuote = (line: string) => line.trimStart().startsWith(">");

// cellsOf cuts a row of a table at its bars. An escaped bar is a letter.
function cellsOf(line: string): string[] {
  let s = line.trim();
  if (s.startsWith("|")) s = s.slice(1);
  if (s.endsWith("|") && !s.endsWith("\\|")) s = s.slice(0, -1);
  return s.split(/(?<!\\)\|/).map((c) => c.trim().replaceAll("\\|", "|"));
}

// tableAt answers which columns of the table that opens at line i stand
// right, or null when no table does.
function tableAt(lines: string[], i: number): boolean[] | null {
  if (!lines[i].includes("|") || i + 1 >= lines.length || !lines[i + 1].includes("-")) return null;
  const rule = cellsOf(lines[i + 1]);
  return rule.length <= COLUMNS && rule.every((c) => /^:?-+:?$/.test(c)) && rule.length === cellsOf(lines[i]).length ? rule.map((c) => c.endsWith(":") && !c.startsWith(":")) : null;
}

// breaks says whether line i ends the paragraph before it. A numbered list
// does so only when it starts at 1, because a sentence can wrap at a year.
function breaks(lines: string[], i: number): boolean {
  const line = spaced(lines[i]);
  const item = ITEM.exec(line);
  return (!!item && !!item[3] && (!/\d/.test(item[2]) || parseInt(item[2], 10) === 1)) ||
    isQuote(line) || !!fenceOf(line) || !!headingOf(line) || isRule(line) || !!tableAt(lines, i);
}

const paragraph = (text: string, cx: Draw, children?: Nodes) => el(cx, "p", { className: "m-0 whitespace-pre-line text-pretty" }, children || inline(text, cx));
const plain = (text: string, cx: Draw) => el(cx, "p", { className: "m-0 whitespace-pre-wrap" }, marked(text, cx));

// LANG is what a language is called. Anything else beside a fence is a text
// of the agent, which is drawn over the block, so that nothing it said is
// missing here.
const LANG = /^[\w+#.]{0,16}$/;

function fenced(body: string[], { info, lang }: Pick<Fence, "info" | "lang">, cx: Draw): React.ReactNode {
  let inside: React.ReactNode;
  if (!/^(?:diff|patch)$/i.test(lang)) inside = marked(body.join("\n"), cx);
  else {
    const out: Nodes = [];
    let i = 0;
    for (; i < body.length && cx.left > 0; i++) {
      const sign = body[i][0] === "+" || body[i][0] === "-" ? body[i][0] : undefined;
      out.push(el(cx, "span", { className: sign === "+" ? "text-ok" : sign ? "text-danger" : undefined, "data-diff": sign }, marked(body[i] + (i < body.length - 1 ? "\n" : ""), cx)));
    }
    if (i < body.length) out.push(marked(body.slice(i).join("\n"), cx));
    inside = out;
  }
  const block = el(cx, "pre", { className: PRE, "data-lang": lang || undefined }, el(cx, "code", { className: "font-mono" }, inside));
  if (LANG.test(info)) return block;
  const said = el(cx, "p", { className: "m-0 mb-1 font-mono text-caption text-muted-foreground [overflow-wrap:anywhere]", "data-info": true }, marked(info, cx));
  return el(cx, "div", null, [said, block]);
}

// listAt draws the list that opens at line i and answers the line after it.
function listAt(lines: string[], i: number, cx: Draw, depth: number): [React.ReactNode, number] {
  const first = ITEM.exec(spaced(lines[i]))!;
  const [base, numbered] = [first[1].length, /\d/.test(first[2])];
  const items: string[][] = [];
  let width = 0;
  let empty = false;
  for (; i < lines.length; i++) {
    const line = spaced(lines[i]);
    if (!line.trim()) { empty = true; items[items.length - 1].push(""); continue; }
    const m = ITEM.exec(line);
    const indent = indentOf(line);
    if (items.length && (indent >= width || (m && indent >= base + 2))) items[items.length - 1].push(dedent(lines[i], width));
    else if (m && /\d/.test(m[2]) === numbered && !(items.length && isRule(line))) {
      width = m[1].length + m[2].length + (m[3].length > 0 && m[3].length < 5 ? m[3].length : 1);
      items.push([line.slice(width)]);
    } else if (!empty && !breaks(lines, i)) items[items.length - 1].push(line.trimStart());
    else break;
    empty = false;
  }
  const drawn = items.map((item) => (cx.left > 0 ? el(cx, "li", { className: "my-0.5 pl-0.5 marker:text-muted-foreground [&>*+*]:mt-1.5" }, blocks(item, cx, depth + 1)) : null));
  const cut = drawn.indexOf(null);
  if (cut >= 0) drawn.splice(cut, drawn.length, el(cx, "li", null, plain(items.slice(cut).map((l) => l.join("\n")).join("\n"), cx)));
  const start = parseInt(first[2], 10);
  return [el(cx, numbered ? "ol" : "ul", { className: cn("m-0 pl-[22px]", numbered ? "list-decimal" : "list-disc"), start: numbered && start !== 1 ? start : undefined }, drawn), i];
}

// tableFrom draws the table that opens at line i and answers the line after
// it. A row with more cells than the head keeps them all.
function tableFrom(lines: string[], i: number, right: boolean[], cx: Draw): [React.ReactNode, number] {
  const cell = "border-b border-border py-[7px] pr-6 text-left align-top tabular-nums";
  const row = (tag: "th" | "td", line: string, extra: string) => {
    const cells = cellsOf(line);
    if (cells.length > COLUMNS) cells.push(cells.splice(COLUMNS - 1).join(" | "));
    while (cells.length < right.length) cells.push("");
    return el(cx, "tr", null, cells.map((c, n) => el(cx, tag, { className: cn(cell, extra, right[n] && "text-right") }, inline(c, cx))));
  };
  const head = row("th", lines[i], "text-caption font-semibold text-muted-foreground");
  const body: Nodes = [];
  for (i += 2; i < lines.length && lines[i].includes("|") && cx.left > 0; i++) body.push(row("td", lines[i], ""));
  return [
    <div key={cx.key++} className="overflow-x-auto">
      <table className="border-collapse text-body [&_tbody_tr:last-child_td]:border-b-0"><thead>{head}</thead><tbody>{body}</tbody></table>
    </div>,
    i,
  ];
}

function blocks(lines: string[], cx: Draw, depth: number): Nodes {
  const out: Nodes = [];
  let i = 0;
  while (i < lines.length) {
    if (!lines[i].trim()) { i++; continue; }
    if (cx.left <= 0 || depth > DEPTH) { out.push(plain(lines.slice(i).join("\n"), cx)); break; }
    const line = spaced(lines[i]);
    const from = i;
    const fence = fenceOf(line);
    if (fence) {
      for (i++; i < lines.length && !closesFence(lines[i], fence); i++);
      out.push(fenced(lines.slice(from + 1, i).map((l) => (fence.indent ? dedent(l, fence.indent) : l)), fence, cx));
      i++;
      continue;
    }
    if (indentOf(line) >= 4 && !ITEM.test(line)) {
      for (i++; i < lines.length && (!lines[i].trim() || indentOf(spaced(lines[i])) >= 4); i++);
      out.push(fenced(lines.slice(from, i).join("\n").trimEnd().split("\n").map((l) => dedent(l, 4)), { info: "", lang: "" }, cx));
      continue;
    }
    const heading = headingOf(line);
    if (heading) {
      out.push(el(cx, "h" + Math.min(6, heading.level + 2), { className: cn("m-0 font-semibold text-balance", HEADING[Math.min(3, heading.level)]) }, inline(heading.text, cx)));
      i++;
      continue;
    }
    if (isRule(line)) { out.push(el(cx, "hr", { className: "border-border" })); i++; continue; }
    if (isQuote(line)) {
      for (i++; i < lines.length && isQuote(lines[i]); i++);
      out.push(el(cx, "blockquote", { className: "m-0 border-l-2 border-border pl-3.5 text-text-2 [&>*+*]:mt-2" }, blocks(lines.slice(from, i).map((l) => l.trimStart().replace(/^> ?/, "")), cx, depth + 1)));
      continue;
    }
    const right = tableAt(lines, i);
    if (right) { const [table, next] = tableFrom(lines, i, right, cx); out.push(table); i = next; continue; }
    if (ITEM.test(line)) { const [list, next] = listAt(lines, i, cx, depth); out.push(list); i = next; continue; }
    for (i++; i < lines.length && lines[i].trim() && !breaks(lines, i); i++);
    out.push(paragraph(lines.slice(from, i).map((l) => l.trim()).join("\n"), cx));
  }
  return out;
}

// Markdown draws a reply. search is the text to mark, "" for none, and quiet
// the smaller size of what stands beside the answer.
export const Markdown = React.memo(function Markdown({ text, search, quiet }: { text: string; search: string; quiet?: boolean }) {
  return <div data-markdown className={cn("[overflow-wrap:anywhere] [&>*+*]:mt-3.5", quiet ? "text-body leading-6" : "text-read leading-[27px]")}>{blocks(text.replace(/\r\n?/g, "\n").split("\n"), drawing(search), 0)}</div>;
});

// Plain draws a text as it was typed, with the searched text marked.
export const Plain = React.memo(function Plain({ text, search }: { text: string; search: string }) {
  return <>{leaf(text, drawing(search))}</>;
});
