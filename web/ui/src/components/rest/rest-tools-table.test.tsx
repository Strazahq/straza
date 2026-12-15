import * as React from "react";
import { describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { RestToolsTable } from "./rest-tools-table";
import { type FileUpdate, type ImportTool, type KeyChange, type LeftOutOp, NO_SELECTION, type Selection, keysOf, toolProblems, withEdit, withTick } from "@/lib/rest-model";
import { NO_TOOL_MATCHES } from "@/lib/role-words";
import {
  AT_MOST, CHANGED_IN_FILE, DESCRIBE, FIXED_DROPPED, FIXED_KEPT, KEY_CHANGE, KEY_HEAD, NAME_RULE, NOT_IN_FILE, NO_FIXED, OVER_LIMIT, READ_OFF, TOOLS_LINE, UPDATED, USE, USE_WORDS,
  servedTooLong, twinNamed,
} from "@/lib/rest-words";
import { INVOICES, importTool, manyTools } from "@/test/rest-fixture";

// The Tools step's body: the operations of an OpenAPI file as rows that
// are ticked and edited in place. toolProblems is counted, because each row
// works out its own sentences once for each time it renders.
vi.mock("@/lib/rest-model", async (importOriginal) => {
  const m = await importOriginal<typeof import("@/lib/rest-model")>();
  return { ...m, toolProblems: vi.fn(m.toolProblems) };
});

type Draw = { tools?: ImportTool[]; leftOut?: LeftOutOp[]; incomplete?: boolean; server?: string; checked?: boolean; start?: Selection; notInFile?: ReadonlySet<string>; narrow?: boolean };

// draw holds the selection the way the wizard does, and hands the table a
// new onSelection on each render, as a caller that does not memo it would.
function draw({ tools = INVOICES.tools, leftOut = INVOICES.left_out, incomplete = false, server = "invoices", checked = false, start = NO_SELECTION, notInFile, narrow }: Draw = {}) {
  const now = { selection: start };
  function Harness() {
    const [selection, setSelection] = React.useState(start);
    now.selection = selection;
    return <RestToolsTable tools={tools} leftOut={leftOut} incomplete={incomplete} selection={selection} onSelection={(u) => setSelection(u)} server={server} checked={checked} notInFile={notInFile} narrow={narrow} />;
  }
  render(<Harness />);
  return now;
}

const KEYS = keysOf(INVOICES.tools);
const row = (key: string) => document.querySelector(`[data-rest-tool="${key}"]`) as HTMLElement;
const shownKeys = () => [...document.querySelectorAll("[data-rest-tool]")].map((r) => r.getAttribute("data-rest-tool"));
const nameIn = (key: string) => within(row(key)).getByRole("textbox", { name: "tool name" }) as HTMLInputElement;
const descIn = (key: string) => within(row(key)).getByRole("textbox", { name: "what it does" }) as HTMLInputElement;
const tick = (key: string) => within(row(key)).getByRole("checkbox") as HTMLInputElement;
const says = (key: string) => [...row(key).querySelectorAll("[data-say]")].map((p) => p.getAttribute("data-say") + ": " + p.textContent);
const pills = () => [...document.querySelectorAll("[data-tools-pill]")].map((p) => p.textContent);

describe("the Tools step", () => {
  it("opens with the line, the pills, the columns and nothing ticked", () => {
    draw();
    expect(screen.getByText(TOOLS_LINE)).toBeTruthy();
    expect(pills()).toEqual(["0 of 5 ticked", AT_MOST]);
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["", "Tool", "What it does", "Access", "Request"]);
    expect(shownKeys()).toEqual(KEYS);
    expect(screen.getAllByRole("checkbox").filter((c) => (c as HTMLInputElement).checked)).toEqual([]);
    expect(nameIn(KEYS[0]).value).toBe("invoices_list");
    expect(descIn(KEYS[0]).value).toBe("Lists the invoices of one customer, newest first.");
    expect(within(row(KEYS[2])).getByText("PATCH /invoices/{invoiceId}")).toBeTruthy();
    expect(within(row(KEYS[0])).getByRole("button", { name: "read" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("ticks and unticks a tool, and counts it", async () => {
    const user = userEvent.setup();
    const now = draw();
    await user.click(tick(KEYS[1]));
    expect(tick(KEYS[1]).checked).toBe(true);
    expect(row(KEYS[1]).getAttribute("data-on")).toBe("true");
    expect(pills()[0]).toBe("1 of 5 ticked");
    expect([...now.selection.ticked]).toEqual([KEYS[1]]);
    await user.click(tick(KEYS[1]));
    expect(pills()[0]).toBe("0 of 5 ticked");
    expect(now.selection.ticked.size).toBe(0);
  });

  it("edits the name, the description and the access in the row", async () => {
    const user = userEvent.setup();
    const now = draw();
    await user.clear(nameIn(KEYS[0]));
    await user.type(nameIn(KEYS[0]), "list invoices");
    await user.clear(descIn(KEYS[0]));
    await user.type(descIn(KEYS[0]), "Lists invoices.");
    await user.click(within(row(KEYS[0])).getByRole("button", { name: "write" }));
    // A tool name holds no space, so a typed space is dropped.
    expect(nameIn(KEYS[0]).value).toBe("listinvoices");
    expect(now.selection.edits.get(KEYS[0])).toEqual({ name: "listinvoices", description: "Lists invoices.", access: "write" });
    expect(within(row(KEYS[0])).getByRole("button", { name: "write" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("holds a name to 61 characters", () => {
    draw();
    expect(nameIn(KEYS[0]).maxLength).toBe(61);
  });

  // What it does takes the room the fixed columns leave. The Request
  // column is 150 px in the 920 px Change tools sheet, and keeps its share
  // in the wizard, which has the room for a long path on one line.
  it.each<[string, boolean | undefined, string]>([
    ["the wizard's Tools step", undefined, "w-[22%]"],
    ["the Change tools sheet", true, "w-[150px]"],
  ])("gives What it does the room the fixed columns leave in %s", (_case, narrow, request) => {
    draw({ narrow });
    expect([...document.querySelectorAll("colgroup col")].map((c) => c.className)).toEqual(["w-[34px]", "w-[204px]", "", "w-[186px]", request]);
  });

  // A description that does not fit ends in an ellipsis while its field is
  // not focused, and the full text is the field's title. Each case is what
  // is typed over the file's description, null for nothing, and the title.
  it.each<[string, string | null, string | null]>([
    ["a description from the file", null, "Lists the invoices of one customer, newest first."],
    ["an edited description", "Lists every invoice of one customer, newest first, with its lines and its payments.", "Lists every invoice of one customer, newest first, with its lines and its payments."],
    ["a cleared description", "", null],
  ])("titles %s with its full text and ends it in an ellipsis", async (_case, typed, title) => {
    const user = userEvent.setup();
    draw();
    if (typed !== null) {
      await user.clear(descIn(KEYS[0]));
      if (typed) await user.type(descIn(KEYS[0]), typed);
    }
    expect(descIn(KEYS[0]).getAttribute("title")).toBe(title);
    expect(descIn(KEYS[0]).className).toContain("text-ellipsis");
  });
});

describe("the sentences under a row's fields", () => {
  const blank = (s: Selection, k: string, field: "name" | "description") => withEdit(withTick(s, k, true), k, { [field]: "" });

  it.each<[string, Draw, string[]]>([
    ["a checked step, under each field of a ticked tool", { checked: true, start: blank(blank(NO_SELECTION, KEYS[0], "name"), KEYS[0], "description") }, ["name: " + NAME_RULE, "description: " + DESCRIBE]],
    ["a step not checked yet, under no field of a tool not edited", { checked: false, start: blank(NO_SELECTION, KEYS[0], "name") }, []],
    ["a checked step, under no field of a tool not ticked", { checked: true, start: withEdit(NO_SELECTION, KEYS[0], { name: "" }) }, []],
    ["a server name that makes the served name too long", { checked: true, server: "x".repeat(50), start: withTick(NO_SELECTION, KEYS[0], true) }, ["name: " + servedTooLong("x".repeat(50) + "__invoices_list")]],
  ])("show for %s", (_case, props, want) => {
    draw(props);
    expect(says(KEYS[0])).toEqual(want);
  });

  it("show under an edited field of a ticked tool before the step is checked, and mark the field", async () => {
    const user = userEvent.setup();
    draw();
    await user.click(tick(KEYS[0]));
    await user.clear(nameIn(KEYS[0]));
    expect(says(KEYS[0])).toEqual(["name: " + NAME_RULE]);
    expect(nameIn(KEYS[0]).getAttribute("aria-invalid")).toBe("true");
    const id = nameIn(KEYS[0]).getAttribute("aria-describedby") as string;
    expect(document.getElementById(id)?.textContent).toBe(NAME_RULE);
    await user.type(nameIn(KEYS[0]), "list");
    expect(says(KEYS[0])).toEqual([]);
    expect(nameIn(KEYS[0]).getAttribute("aria-invalid")).toBeNull();
  });

  it("leave a tool that is not ticked without a sentence when it is edited", async () => {
    const user = userEvent.setup();
    draw();
    await user.clear(descIn(KEYS[1]));
    expect(says(KEYS[1])).toEqual([]);
    await user.click(tick(KEYS[1]));
    expect(says(KEYS[1])).toEqual(["description: " + DESCRIBE]);
  });
});

describe("the access of a tool", () => {
  it.each<[string, number, boolean]>([
    ["GET", 0, false],
    ["POST", 1, false],
    ["PATCH", 2, true],
    ["DELETE", 4, true],
  ])("offers read on a %s %s", (_method, i, off) => {
    draw();
    const read = within(row(KEYS[i])).getByRole("button", { name: "read" }) as HTMLButtonElement;
    expect(read.disabled).toBe(off);
    expect(read.title).toBe(off ? READ_OFF : "");
  });

  it("names the group by the tool", () => {
    draw();
    expect(within(row(KEYS[2])).getByRole("group", { name: "access of invoice_update" })).toBeTruthy();
  });
});

describe("the notes and the operations left out", () => {
  it("shows each note of a tool under its name", () => {
    draw({ tools: [INVOICES.tools[0], importTool("GET", "/a", "a", "A.", { notes: ["name-shortened", "credential-parameter-dropped"] })] });
    expect([...row("GET /a").querySelectorAll("[data-note]")].map((n) => n.textContent)).toEqual(["name shortened", "credential parameter dropped"]);
    expect(row(KEYS[0]).querySelectorAll("[data-note]")).toHaveLength(0);
  });

  it("folds the operations left out, each with its reason", async () => {
    const user = userEvent.setup();
    draw();
    await user.click(screen.getByRole("button", { name: "2 operations left out" }));
    const fold = [...document.querySelectorAll("[data-left-out]")].map((l) => l.textContent);
    expect(fold).toEqual(["POST /invoices/{invoiceId}/attachmentsIt uploads a file.", "/reports/exportIts entry in the file is not an operation."]);
  });

  it.each<[string, LeftOutOp[], string | null]>([
    ["one operation", [INVOICES.left_out[0]], "1 operation left out"],
    ["no operation", [], null],
  ])("names the fold of %s", (_case, leftOut, title) => {
    draw({ leftOut });
    expect(screen.queryByRole("button", { name: /left out/ })?.textContent ?? null).toBe(title);
  });
});

// The Change tools sheet of a published server opens on its stored tools,
// every one ticked, and marks a stored tool a newer file does not hold.
describe("the rows of a published server's tools", () => {
  it("open ticked when the caller's selection ticks them, and an untick counts", async () => {
    const user = userEvent.setup();
    const now = draw({ start: KEYS.reduce((s, k) => withTick(s, k, true), NO_SELECTION) });
    expect(pills()[0]).toBe("5 of 5 ticked");
    expect(KEYS.map((k) => tick(k).checked)).toEqual([true, true, true, true, true]);
    await user.click(tick(KEYS[4]));
    expect(pills()[0]).toBe("4 of 5 ticked");
    expect(now.selection.ticked.has(KEYS[4])).toBe(false);
  });

  it.each<[string, boolean | undefined, boolean]>([
    ["the Tools step", undefined, true],
    ["the Change tools sheet", true, false],
  ])("say the line about a tool not ticked in %s: %s", (_case, hideTickLine, shown) => {
    render(<RestToolsTable tools={INVOICES.tools} leftOut={[]} incomplete={false} selection={NO_SELECTION} onSelection={() => {}} server="invoices" checked={false} hideTickLine={hideTickLine} />);
    expect(screen.queryByText(TOOLS_LINE) !== null).toBe(shown);
  });

  it.each<[string, ReadonlySet<string> | undefined, string[]]>([
    ["a stored tool the file does not hold", new Set([KEYS[4]]), [KEYS[4]]],
    ["two of them", new Set([KEYS[0], KEYS[4]]), [KEYS[0], KEYS[4]]],
    ["no set", undefined, []],
  ])("mark %s with the chip, and no other row", (_case, notInFile, marked) => {
    draw({ notInFile });
    expect(KEYS.filter((k) => row(k).querySelector("[data-not-in-file]"))).toEqual(marked);
    for (const k of marked) expect(row(k).querySelector("[data-not-in-file]")?.textContent).toBe(NOT_IN_FILE);
  });
});

// A stored tool a newer file holds otherwise: one chip in its Tool cell,
// and under its row, open without a click, the switch between the stored
// request and the file's and the table of the keys the file adds and
// removes. A removed key's fixed value is dropped with the file's request
// and kept with the stored one.
describe("a stored tool a newer file changes", () => {
  const FIELDS: KeyChange = { place: "params", name: "fields", where: "query", change: "added", fixed: [] };
  const MODE: KeyChange = { place: "params", name: "mode", where: "query", change: "removed", fixed: ["fast"] };
  const PAGE: KeyChange = { place: "params", name: "page", where: "query", change: "removed", fixed: [] };
  const META: KeyChange = { place: "body", name: "meta", where: "body", change: "removed", fixed: ["straza", "a"] };
  const ODD: KeyChange = { place: "params", name: "off", where: "query", change: "removed", fixed: [false, { a: 1 }] };
  const update = (keys: KeyChange[]): FileUpdate => ({ stored: INVOICES.tools[0].tool, tool: INVOICES.tools[0].tool, keys });
  const detail = (key: string) => document.querySelector(`[data-file-update="${key}"]`) as HTMLElement | null;
  const toolCell = (key: string) => row(key).children[1] as HTMLElement;
  const chips = (key: string) => [...toolCell(key).querySelectorAll("[data-update-chip]")].map((c) => c.getAttribute("data-tone") + " " + c.textContent);
  // shapes names each shape in a cell of the keys table by its look: the
  // tone of a chip, a key's tag, a place's pill, a fixed value's code and
  // the pill kept.
  const shape = (e: Element) => (e.getAttribute("data-tone") || ["data-key", "data-where", "data-fixed", "data-kept"].find((a) => e.hasAttribute(a))?.slice(5) || "?") + " " + e.textContent;
  const shapes = (cell: Element) => (cell.querySelector("[data-tone], [data-key], [data-where], [data-fixed], [data-kept]") ? [...cell.querySelectorAll("[data-tone], [data-key], [data-where], [data-fixed], [data-kept]")].map(shape) : [cell.textContent]);
  const keyRows = (key: string) => [...(detail(key)?.querySelectorAll("[data-key-change]") ?? [])].map((r) => [...r.children].map(shapes));
  const use = (key: string) => within(detail(key) as HTMLElement).getByRole("group", { name: USE });
  const pressed = (key: string) => within(use(key)).getAllByRole("button").filter((b) => b.getAttribute("aria-pressed") === "true").map((b) => b.textContent);
  const drawUpdates = (u: FileUpdate, updated: boolean, onUpdate = vi.fn(), tools = INVOICES.tools) => {
    render(<RestToolsTable tools={tools} leftOut={[]} incomplete={false} selection={NO_SELECTION} onSelection={() => {}} server="invoices" checked={false}
      updates={new Map([[keysOf(tools)[0], u]])} updated={new Set(updated ? [keysOf(tools)[0]] : [])} onUpdate={onUpdate} hideTickLine />);
    return onUpdate;
  };
  const FIELDS_ROW = [["key fields"], ["where query"], ["accent " + KEY_CHANGE.added], [NO_FIXED]];

  it.each<[string, KeyChange[], boolean, string, string, string[][][]]>([
    ["the stored request in use", [FIELDS, MODE], false, "plain " + CHANGED_IN_FILE, USE_WORDS.stored,
      [FIELDS_ROW, [["key mode"], ["where query"], ["warn " + KEY_CHANGE.removed], ["fixed fast", "kept " + FIXED_KEPT]]]],
    ["the request taken from the file", [FIELDS, MODE], true, "accent " + UPDATED, USE_WORDS.file,
      [FIELDS_ROW, [["key mode"], ["where query"], ["warn " + KEY_CHANGE.removed], ["fixed fast", "warn " + FIXED_DROPPED]]]],
    ["a removed key without a fixed value, taken from the file", [PAGE], true, "accent " + UPDATED, USE_WORDS.file,
      [[["key page"], ["where query"], ["warn " + KEY_CHANGE.removed], [NO_FIXED]]]],
    ["a removed body member with two consts, stored", [META], false, "plain " + CHANGED_IN_FILE, USE_WORDS.stored,
      [[["key meta"], ["where body"], ["warn " + KEY_CHANGE.removed], ["fixed straza", "fixed a", "kept " + FIXED_KEPT]]]],
    ["fixed values that are no text, as JSON", [ODD], true, "accent " + UPDATED, USE_WORDS.file,
      [[["key off"], ["where query"], ["warn " + KEY_CHANGE.removed], ["fixed false", 'fixed {"a":1}', "warn " + FIXED_DROPPED]]]],
    ["a file that adds and removes no key", [], false, "plain " + CHANGED_IN_FILE, USE_WORDS.stored, []],
  ])("shows %s with one chip in the Tool cell, and the switch and the keys under the row", (_case, keys, updated, chip, picked, rows) => {
    drawUpdates(update(keys), updated);
    expect(chips(KEYS[0])).toEqual([chip]);
    // The Tool cell holds the name in its field, the chip and the chevron,
    // and no pill, link or sentence.
    expect(toolCell(KEYS[0]).textContent).toBe(chip.slice(chip.indexOf(" ") + 1));
    expect(within(toolCell(KEYS[0])).getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["parameters"]);
    expect(toolCell(KEYS[0]).querySelector("p, [data-tools-pill], .rounded-pill")).toBeNull();
    expect(detail(KEYS[0])?.previousElementSibling).toBe(row(KEYS[0]));
    expect((detail(KEYS[0])?.firstElementChild as HTMLTableCellElement).colSpan).toBe(5);
    expect(within(detail(KEYS[0]) as HTMLElement).getByText(USE)).toBeTruthy();
    expect(within(use(KEYS[0])).getAllByRole("button").map((b) => b.textContent)).toEqual([USE_WORDS.stored, USE_WORDS.file]);
    expect(pressed(KEYS[0])).toEqual([picked]);
    expect(keyRows(KEYS[0])).toEqual(rows);
    const heads = within(detail(KEYS[0]) as HTMLElement).queryAllByRole("columnheader").map((h) => h.textContent);
    expect(heads).toEqual(rows.length ? [KEY_HEAD.key, KEY_HEAD.where, KEY_HEAD.file, KEY_HEAD.fixed] : []);
    expect(KEYS.slice(1).map((k) => [chips(k), detail(k)])).toEqual(KEYS.slice(1).map(() => [[], null]));
  });

  it.each<[string, boolean, string, boolean]>([
    ["the request from the file", false, USE_WORDS.file, true],
    ["the stored request", true, USE_WORDS.stored, false],
  ])("asks for %s by the row's key", async (_case, updated, button, on) => {
    const onUpdate = drawUpdates(update([FIELDS]), updated);
    await userEvent.click(within(use(KEYS[0])).getByRole("button", { name: button }));
    expect(onUpdate).toHaveBeenCalledTimes(1);
    expect(onUpdate).toHaveBeenCalledWith(KEYS[0], on);
  });

  it.each<[string, boolean, string]>([
    ["the stored request", false, USE_WORDS.stored],
    ["the request from the file", true, USE_WORDS.file],
  ])("asks nothing for %s picked again", async (_case, updated, button) => {
    const onUpdate = drawUpdates(update([FIELDS]), updated);
    await userEvent.click(within(use(KEYS[0])).getByRole("button", { name: button }));
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it("shows the parameters under the keys table in the same row once the chevron opens them", async () => {
    const send = importTool("POST", "/invoices/{id}/send", "invoice_send", "Sends one invoice.", {
      params: { id: { in: "path", type: "string", required: true, description: "The invoice's id." } },
      body: { type: "object", properties: { message: { type: "string", description: "A note." } } },
    });
    drawUpdates(update([FIELDS, MODE]), false, vi.fn(), [send]);
    const key = keysOf([send])[0];
    expect(document.querySelector("[data-members-of]")).toBeNull();
    await userEvent.click(within(row(key)).getByRole("button", { name: "parameters" }));
    const list = (detail(key) as HTMLElement).querySelector(`[data-members-of="${key}"]`) as HTMLElement;
    expect([...list.querySelectorAll("[data-member]")].map((m) => m.getAttribute("data-member"))).toEqual(["id", "message"]);
    expect((detail(key) as HTMLElement).querySelector("table")?.compareDocumentPosition(list)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(document.querySelectorAll("[data-members-of]")).toHaveLength(1);
    expect(detail(key)?.nextElementSibling).toBeNull();
  });

  it("shows a stranger's key and fixed value as text only", () => {
    const evil = "<img src=x onerror=alert(1)>";
    drawUpdates(update([{ place: "params", name: evil, where: evil, change: "removed", fixed: [evil] }]), true);
    expect(keyRows(KEYS[0])).toEqual([[["key " + evil], ["where " + evil], ["warn " + KEY_CHANGE.removed], ["fixed " + evil, "warn " + FIXED_DROPPED]]]);
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("the limit of 200 tools", () => {
  it.each<[number, boolean]>([
    [200, false],
    [201, true],
  ])("with %i ticked says the limit: %s", (n, over) => {
    const tools = manyTools(n);
    draw({ tools, leftOut: [], start: keysOf(tools).reduce((s, k) => withTick(s, k, true), NO_SELECTION) });
    expect(pills()[0]).toBe(n + " of " + n + " ticked");
    expect(screen.queryByText(OVER_LIMIT) !== null).toBe(over);
  });
});

describe("the filters", () => {
  it.each<[string, string, string[]]>([
    ["a part of a name", "SEARCH", [KEYS[1]]],
    ["a part of a path", "/customers", [KEYS[4]]],
    ["a method and a path", "post /invoices/{", [KEYS[3]]],
  ])("keep the rows that match %s", async (_case, text, keys) => {
    const user = userEvent.setup();
    draw();
    await user.type(screen.getByRole("textbox", { name: "Filter by name or path" }), text.replace(/[{[]/g, "$&$&"));
    expect(shownKeys()).toEqual(keys);
  });

  it("say when no row matches", async () => {
    const user = userEvent.setup();
    draw();
    await user.type(screen.getByRole("textbox", { name: "Filter by name or path" }), "nothing like it");
    expect(shownKeys()).toEqual([]);
    expect(screen.getByText(NO_TOOL_MATCHES)).toBeTruthy();
  });

  it("count and keep the rows of one access", async () => {
    const user = userEvent.setup();
    draw();
    const group = screen.getByRole("group", { name: "access" });
    expect(within(group).getAllByRole("button").map((b) => b.textContent)).toEqual(["All 5", "Read 1", "Write 3", "Destructive 1"]);
    await user.click(within(group).getByRole("button", { name: "Destructive 1" }));
    expect(shownKeys()).toEqual([KEYS[4]]);
    await user.click(within(group).getByRole("button", { name: "All 5" }));
    expect(shownKeys()).toEqual(KEYS);
  });

  it("keep the rows of one tag", async () => {
    const user = userEvent.setup();
    draw();
    await user.click(screen.getByRole("combobox", { name: "Tag" }));
    await user.click(await screen.findByRole("option", { name: "Customers" }));
    expect(shownKeys()).toEqual([KEYS[4]]);
  });

  it("show every row again when a newer file no longer holds the tag picked", async () => {
    const user = userEvent.setup();
    const fixed = { leftOut: [], incomplete: false, selection: NO_SELECTION, onSelection: () => {}, server: "invoices", checked: false };
    const { rerender } = render(<RestToolsTable tools={INVOICES.tools} {...fixed} />);
    await user.click(screen.getByRole("combobox", { name: "Tag" }));
    await user.click(await screen.findByRole("option", { name: "Customers" }));
    expect(shownKeys()).toEqual([KEYS[4]]);
    const newer = INVOICES.tools.slice(0, 4);
    rerender(<RestToolsTable tools={newer} {...fixed} />);
    expect(shownKeys()).toEqual(keysOf(newer));
    expect(screen.getByRole("combobox", { name: "Tag" }).textContent).toBe("Tag");
  });

  it("take a tag of the file named like the choice of any tag as a tag", async () => {
    const user = userEvent.setup();
    draw({ tools: [importTool("GET", "/a", "a", "A.", { tags: ["*"] }), importTool("GET", "/b", "b", "B.", { tags: ["Other"] })] });
    await user.click(screen.getByRole("combobox", { name: "Tag" }));
    await user.click(await screen.findByRole("option", { name: "*" }));
    expect(shownKeys()).toEqual(["GET /a"]);
  });

  it("offer no tag filter for a file without tags", () => {
    draw({ tools: [importTool("GET", "/a", "a", "A.")] });
    expect(screen.queryByRole("combobox", { name: "Tag" })).toBeNull();
  });
});

describe("the parameters of a tool", () => {
  const members = (key: string) => document.querySelector(`[data-members-of="${key}"]`) as HTMLElement | null;
  const memberRows = (key: string) =>
    [...(members(key)?.querySelectorAll("[data-member]") ?? [])].map((m) => [
      m.getAttribute("data-member"),
      [...m.querySelectorAll("[data-member-pill]")].map((p) => p.textContent).join(" "),
      (m.querySelector("input") as HTMLInputElement | null)?.value ?? "read-only: " + m.querySelector("[data-member-text]")?.textContent,
    ]);
  const open = async (key: string) => userEvent.setup().click(within(row(key)).getByRole("button", { name: "parameters" }));
  const sendTool = importTool("POST", "/invoices/{id}/send", "invoice_send", "Sends one invoice.", {
    params: { id: { in: "path", type: "string", required: true, description: "The invoice's id." }, cc: { in: "query", type: "string" } },
    body: { type: "object", required: ["message"], properties: { message: { type: "string", description: "A note." }, anything: true } },
  });

  it("opens closed, and shows each parameter and body member under the row it opens", async () => {
    draw({ tools: [sendTool] });
    const key = keysOf([sendTool])[0];
    const button = within(row(key)).getByRole("button", { name: "parameters" });
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(members(key)).toBeNull();
    await open(key);
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(memberRows(key)).toEqual([
      ["id", "path required", "The invoice's id."],
      ["cc", "query", ""],
      ["message", "body required", "A note."],
      ["anything", "body", "read-only: No description"],
    ]);
    expect((within(members(key) as HTMLElement).getAllByRole("textbox", { name: "parameter description" })[1] as HTMLInputElement).placeholder).toBe("No description");
    await open(key);
    expect(members(key)).toBeNull();
  });

  it("edits the description of a parameter and of a body member into the selection", async () => {
    const user = userEvent.setup();
    const now = draw({ tools: [sendTool] });
    const key = keysOf([sendTool])[0];
    await open(key);
    const [id, cc, message] = within(members(key) as HTMLElement).getAllByRole("textbox", { name: "parameter description" });
    await user.clear(id);
    await user.type(id, "Which invoice.");
    await user.type(cc, "Who gets a copy.");
    await user.clear(message);
    await user.type(message, "Shown above it.");
    expect(now.selection.edits.get(key)).toEqual({ params: { id: "Which invoice.", cc: "Who gets a copy." }, body: { message: "Shown above it." } });
    expect(memberRows(key).map((m) => m[2])).toEqual(["Which invoice.", "Who gets a copy.", "Shown above it.", "read-only: No description"]);
  });

  // A parameter's description ends in an ellipsis and carries its full
  // text as title, as a tool's does. Each case is the field, what is typed
  // over its description, null for nothing, and the title.
  it.each<[string, number, string | null, string | null]>([
    ["a parameter's description from the file", 0, null, "The invoice's id."],
    ["a parameter's edited description", 0, "The id of the invoice to send, as the list of invoices names it.", "The id of the invoice to send, as the list of invoices names it."],
    ["a parameter with no description", 1, null, null],
    ["a body member's description from the file", 2, null, "A note."],
  ])("titles %s with its full text and ends it in an ellipsis", async (_case, at, typed, title) => {
    const user = userEvent.setup();
    draw({ tools: [sendTool] });
    const key = keysOf([sendTool])[0];
    await open(key);
    const field = () => within(members(key) as HTMLElement).getAllByRole("textbox", { name: "parameter description" })[at];
    if (typed !== null) {
      await user.clear(field());
      await user.type(field(), typed);
    }
    expect(field().getAttribute("title")).toBe(title);
    expect(field().className).toContain("text-ellipsis");
  });

  it("offers no parameters button for a tool with none", () => {
    draw();
    expect(within(row(KEYS[3])).queryByRole("button", { name: "parameters" })).toBeNull();
    expect(within(row(KEYS[0])).getByRole("button", { name: "parameters" })).toBeTruthy();
  });
});

describe("two ticked tools of one name", () => {
  it("say the name under the name field of each", () => {
    const start = withEdit(withTick(withTick(NO_SELECTION, KEYS[0], true), KEYS[1], true), KEYS[1], { name: "invoices_list" });
    draw({ checked: true, start });
    expect(says(KEYS[0])).toEqual(["name: " + twinNamed("invoices_list")]);
    expect(says(KEYS[1])).toEqual(["name: Another ticked tool is also named invoices_list. Give one of them another name."]);
  });

  it("say nothing once one of them is renamed or unticked", async () => {
    const user = userEvent.setup();
    const start = withEdit(withTick(withTick(NO_SELECTION, KEYS[0], true), KEYS[1], true), KEYS[1], { name: "invoices_list" });
    draw({ checked: true, start });
    await user.type(nameIn(KEYS[1]), "_2");
    expect(says(KEYS[0])).toEqual([]);
    expect(says(KEYS[1])).toEqual([]);
    await user.clear(nameIn(KEYS[1]));
    await user.type(nameIn(KEYS[1]), "invoices_list");
    expect(says(KEYS[0])).toEqual(["name: " + twinNamed("invoices_list")]);
    await user.click(tick(KEYS[1]));
    expect(says(KEYS[0])).toEqual([]);
  });
});

describe("a file Straza stopped reading", () => {
  it.each<[boolean, string | null]>([
    [true, "Straza stopped reading before the end of this file. Later operations are not listed. Pick the part you need on your machine: strazactl apps import --openapi FILE --tag TAG -o server.yaml"],
    [false, null],
  ])("with incomplete %s says so above the table", (incomplete, want) => {
    draw({ incomplete });
    const line = document.querySelector("[data-incomplete]");
    expect(line?.textContent ?? null).toBe(want);
    if (line) {
      expect(line.querySelector("pre")?.textContent).toBe("strazactl apps import --openapi FILE --tag TAG -o server.yaml");
      expect(line.compareDocumentPosition(document.querySelector("table") as Node) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
  });
});

describe("a stranger's text", () => {
  const evil = "<img src=x onerror=alert(1)>";
  it("shows every text of the file as text, never as markup", async () => {
    const user = userEvent.setup();
    const tools = [importTool("POST", "/x/" + evil, evil, evil + " deletes everything.", {
      tags: [evil],
      notes: [evil],
      params: { [evil]: { in: "query", type: "string", description: evil } },
      body: { type: "object", properties: { [evil]: { type: "string", description: evil } } },
    })];
    draw({ tools, leftOut: [{ method: "PUT", path: "/y/" + evil, reason: evil, tags: [evil] }], checked: true, start: withTick(NO_SELECTION, keysOf(tools)[0], true) });
    const key = keysOf(tools)[0];
    expect(nameIn(key).value).toBe(evil);
    expect(descIn(key).value).toBe(evil + " deletes everything.");
    expect(within(row(key)).getByText("POST /x/" + evil)).toBeTruthy();
    expect(within(row(key)).getByRole("checkbox").getAttribute("aria-label")).toBe("tool " + evil);
    await user.click(within(row(key)).getByRole("button", { name: "parameters" }));
    const sub = document.querySelector(`[data-members-of="${key}"]`) as HTMLElement;
    expect(within(sub).getAllByText(evil)).toHaveLength(2);
    expect(within(sub).getAllByRole("textbox").map((i) => (i as HTMLInputElement).value)).toEqual([evil, evil]);
    await user.click(screen.getByRole("button", { name: "1 operation left out" }));
    expect(screen.getByText("PUT /y/" + evil)).toBeTruthy();
    await user.click(screen.getByRole("combobox", { name: "Tag" }));
    expect(await screen.findByRole("option", { name: evil })).toBeTruthy();
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("a file of 1,200 operations", () => {
  it("renders only the row a tick or a keystroke changes", { timeout: 60000 }, async () => {
    const user = userEvent.setup();
    const tools = manyTools(1200);
    const keys = keysOf(tools);
    draw({ tools, leftOut: [] });
    expect(shownKeys()).toHaveLength(1200);
    expect(document.querySelectorAll("[data-members-of]")).toHaveLength(0);
    const rendered = vi.mocked(toolProblems);
    expect(rendered).toHaveBeenCalledTimes(1200);

    rendered.mockClear();
    await user.click(within(row(keys[800])).getByRole("button", { name: "parameters" }));
    expect(rendered.mock.calls.map((c) => c[0].name)).toEqual(["thing_800"]);
    expect(document.querySelectorAll("[data-members-of]")).toHaveLength(1);

    rendered.mockClear();
    await user.click(tick(keys[600]));
    expect(rendered.mock.calls.map((c) => c[0].name)).toEqual(["thing_600"]);
    expect(pills()[0]).toBe("1 of 1200 ticked");

    rendered.mockClear();
    await user.type(nameIn(keys[700]), "_x");
    expect(rendered.mock.calls.map((c) => c[0].name)).toEqual(["thing_700_", "thing_700_x"]);
    expect(nameIn(keys[700]).value).toBe("thing_700_x");
  });
});
