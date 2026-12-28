// The table an approver reads for the arguments of a call. strazad stores
// them as one JSON object in a fixed layout, with one entry on each line.
// The agent chose the names and the values and a person decides by what the
// table shows. So a text that is anything but that layout, or that holds a
// name nobody could read as it is, answers null and the caller shows the
// stored text. The phone draws the same table from the same cases
// (args-table.test.tsx names both).
import { written } from "./approval-model";

// Step is one level of a heading, or the name of a row: the agent's name,
// the place of an entry in its list, or both. of is 0 where no list counts,
// and name is null for an entry of a list that stands in a list itself.
export type Step = { name: string | null; at: number; of: number };

// ArgValue is one value and how it is drawn. A literal is a number, true,
// false or null as sent. text is what the table draws, with an escape for
// each character that draws nothing, and hidden is where those escapes start.
// They get a look of their own, since the agent can type the same letters.
// cut is how many bytes the server left out of a text, 0 for a whole one.
export type ArgValue = { look: "text" | "literal" | "empty"; text: string; hidden: number[]; cut: number };

// ArgRow is one row, with several values for a list of plain values.
export type ArgRow = { step: Step; values: ArgValue[] };

// ArgGroup is the rows of one object under the path to it. The path of the
// call itself is empty.
export type ArgGroup = { path: Step[]; rows: ArgRow[] };

// Open is an object or a list as it is read, its entries in the order of the
// text. An entry of a list has no name.
type Open = { list: boolean; entries: Map<string | number, Node> };
type Node = ArgValue | Open;

// LONG is the length past which a text is long, so its row stands under the
// short ones of its group.
const LONG = 90;

// MAX_DEPTH is the deepest nesting that is drawn. The server cuts no value
// of a call past the same 64 levels.
const MAX_DEPTH = 64;

// MORE is the name of the last member of a call that strazad shortened by
// leaving values out. Its text says how many.
const MORE = "…";

const LITERAL = /^(?:true|false|null|-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)$/;

// MARK is the server's mark in a text it cut, in ASCII only, so a look-alike
// space or digit is not one.
const MARK = / \.\.\.\[([0-9]{1,10}) bytes elided\]\.\.\. /;

// argsTable reads a stored preview as the groups of the table, in the order
// they are drawn, or answers null when the stored text must be shown
// instead. A call with no arguments has no group. truncated says that the
// server cut the preview: it must then say what is missing, with a mark in a
// text or with the last member MORE.
export function argsTable(preview: string | undefined, truncated = false): ArgGroup[] | null {
  if (preview === "{}") return [];
  let cuts = 0;
  const leaf = (raw: string): ArgValue | null => {
    if (raw === "{}" || raw === "[]") return { look: "empty", text: "", hidden: [], cut: 0 };
    if (LITERAL.test(raw)) return { look: "literal", text: raw, hidden: [], cut: 0 };
    const sent = textOf(raw);
    if (sent === undefined) return null;
    const { text, hidden } = written(sent.replaceAll("\r\n", "\n"));
    const mark = truncated ? MARK.exec(text) : null;
    if (!mark) return { look: "text", text, hidden, cut: 0 };
    // The server writes one mark in a text at most. The second search starts
    // inside the first mark, so two that share a space count as two.
    if (MARK.test(text.slice(mark.index + 1))) return null;
    cuts++;
    return { look: "text", text, hidden, cut: Number(mark[1]) };
  };
  const call = read(preview || "", leaf);
  if (!call) return null;
  if (truncated && !cuts) {
    const [name, value] = [...call.entries].pop()!;
    if (name !== MORE || "list" in value || value.look !== "text") return null;
  }
  return groupsOf([], [...call.entries].map(([name, node]) => [{ name: String(name), at: 0, of: 0 }, node]));
}

// read walks the lines of a preview and answers the call, or null at the
// first line that is not as the server writes it. Going by lines and not
// through JSON.parse keeps the order of the names and the digits of a
// number, and sees a name that stands twice.
function read(preview: string, leaf: (raw: string) => ArgValue | null): Open | null {
  const lines = preview.split("\n");
  if (lines[0] !== "{") return null;
  const call: Open = { list: false, entries: new Map() };
  const open = [call];
  // more says that an entry must follow, after an opening bracket and after
  // a comma. Without it the innermost bracket must close.
  let more = true;
  for (const line of lines.slice(1)) {
    const top = open.at(-1);
    if (!top) return null;
    const comma = line.endsWith(",");
    let rest = comma ? line.slice(0, -1) : line;
    const indent = "  ".repeat(more ? open.length : open.length - 1);
    if (!rest.startsWith(indent)) return null;
    rest = rest.slice(indent.length);
    if (!more) {
      if (rest !== (top.list ? "]" : "}")) return null;
      open.pop();
      if (comma && !open.length) return null;
      more = comma;
      continue;
    }
    let name: string | number = top.entries.size;
    if (!top.list) {
      const token = /^"[^"\\]*(?:\\.[^"\\]*)*"(?=: )/.exec(rest);
      const text = token ? textOf(token[0]) : undefined;
      if (!token || text === undefined || /[\n\t]/.test(text) || written(text).hidden.length || top.entries.has(text)) return null;
      name = text;
      rest = rest.slice(token[0].length + 2);
    }
    if (rest === "{" || rest === "[") {
      if (comma || open.length === MAX_DEPTH) return null;
      const inner: Open = { list: rest === "[", entries: new Map() };
      top.entries.set(name, inner);
      open.push(inner);
      continue;
    }
    const value = leaf(rest);
    if (!value) return null;
    top.entries.set(name, value);
    more = comma;
  }
  return open.length ? null : call;
}

// textOf answers the text of one JSON string, or undefined when raw is
// anything but that string with its two quotes.
function textOf(raw: string): string | undefined {
  if (!raw.startsWith('"') || !raw.endsWith('"')) return undefined;
  try { return JSON.parse(raw) as string; } catch { return undefined; }
}

const isLong = (v: ArgValue) => v.look === "text" && (v.cut > 0 || v.text.length > LONG || v.text.includes("\n"));

// groupsOf answers the group of one object or counted list, its plain values
// first and the long ones last, and then the groups inside it. A group with
// no row of its own is left out, since the headings under it name it.
function groupsOf(path: Step[], entries: [Step, Node][]): ArgGroup[] {
  const rows: ArgRow[] = [];
  const inner: ArgGroup[] = [];
  const place = (step: Step, node: Node) => {
    if (!("list" in node)) {
      rows.push({ step, values: [node] });
      return;
    }
    if (!node.list) {
      inner.push(...groupsOf([...path, step], [...node.entries].map(([name, v]) => [{ name: String(name), at: 0, of: 0 }, v])));
      return;
    }
    const items = [...node.entries.values()];
    const of = items.length;
    if (of === 1) place(step, items[0]);
    else if (items.every((v): v is ArgValue => !("list" in v) && v.look !== "empty")) rows.push({ step, values: items });
    // An entry of a list that is counted itself gets a heading for the outer
    // count, so each heading and each name holds one count at most.
    else if (step.of) inner.push(...groupsOf([...path, step], items.map((v, i) => [{ name: null, at: i + 1, of }, v])));
    else items.forEach((v, i) => place({ ...step, at: i + 1, of }, v));
  };
  for (const [step, node] of entries) place(step, node);
  const long = (r: ArgRow) => r.values.some(isLong);
  return [...(rows.length ? [{ path, rows: [...rows.filter((r) => !long(r)), ...rows.filter(long)] }] : []), ...inner];
}

// ArgList is a whole list drawn once, whose entries hold one value each
// under the same name. The counted step of its path has the place 0.
export type ArgList = { path: Step[]; step: Step; entries: ArgValue[] };

// foldLists draws a list of objects with one plain value each as one list of
// those values, in place of a heading for every entry. A list with a cut, a
// long or an empty value, or with anything else in an entry, stays as it is.
// The place of a value in entries is its place in the list.
export function foldLists(groups: ArgGroup[]): (ArgGroup | ArgList)[] {
  const out: (ArgGroup | ArgList)[] = [];
  for (let i = 0; i < groups.length;) {
    const { path, rows } = groups[i];
    const counted = path.map((s) => s.of > 0).lastIndexOf(true);
    if (!startsList(groups, i, counted)) {
      out.push(groups[i++]);
      continue;
    }
    const { of } = path[counted];
    out.push({
      path: path.map((s, n) => (n === counted ? { ...s, at: 0 } : s)),
      step: rows[0].step,
      entries: groups.slice(i, i + of).map((g) => g.rows[0].values[0]),
    });
    i += of;
  }
  return out;
}

const isShort = (v: ArgValue) => v.look !== "empty" && v.text.length <= LONG && !isLong(v);
const sameSteps = (a: Step[], b: Step[]) => a.length === b.length && a.every((s, i) => s.name === b[i].name && s.at === b[i].at && s.of === b[i].of);

// startsList says whether the group at i opens a list that foldLists draws
// once: it is the first entry, the groups after it are the other entries in
// order, and no group beside them belongs to the list too. counted is the
// step of its path that holds the place in the list.
function startsList(groups: ArgGroup[], i: number, counted: number): boolean {
  if (counted < 0) return false;
  const { path, rows } = groups[i];
  const { name, of } = path[counted];
  const inList = (g: ArgGroup | undefined) =>
    !!g && g.path.length > counted && g.path[counted].name === name && g.path[counted].of === of && sameSteps(g.path.slice(0, counted), path.slice(0, counted));
  const isEntry = (g: ArgGroup | undefined, at: number) =>
    !!g && inList(g) && g.path[counted].at === at && sameSteps(g.path.slice(counted + 1), path.slice(counted + 1)) &&
    g.rows.length === 1 && g.rows[0].step.of === 0 && g.rows[0].step.name === rows[0].step.name &&
    g.rows[0].values.length === 1 && isShort(g.rows[0].values[0]);
  for (let at = 1; at <= of; at++) if (!isEntry(groups[i + at - 1], at)) return false;
  return !inList(groups[i - 1]) && !inList(groups[i + of]);
}

// drawnName is a name as the table draws it. The mark between two names and
// the place in a list hold white space, so a name that holds any, or the
// mark itself, stands in quotes and cannot read as a heading or a count.
export const drawnName = (name: string) => (/^$|[\s›"]/.test(name) ? JSON.stringify(name) : name);

// apart says whether lines must stand between the values of a list, because
// one of them draws nothing or could read as more than one entry.
export const apart = (values: ArgValue[]) => values.length > 1 && values.some((v) => isLong(v) || (v.look === "text" && !v.text.trim()));
