import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { parse } from "yaml";
import { ChangeSheet, type ChangeWhich } from "./server-change-sheet";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { DraftSaveOptions } from "@/components/use-draft-save";
import { type AppRow, type ManifestDoc, type SecretRow, dryRunApp, listApps, listProviders, listSecrets } from "@/lib/api";
import { NOTHING_TO_SAVE, NOTHING_YET } from "@/lib/change-words";
import type { SaveItem } from "@/lib/draft-save";
import { EMPTY_FORM, type Form, buildManifest } from "@/lib/manifest";
import { OPENAPI_MAX_BYTES, importOpenAPI } from "@/lib/rest-api";
import type { OpenAPIImport, RestToolDoc } from "@/lib/rest-model";
import {
  ADD_HEADER, BASE_EMPTY, BASE_HINT, BASE_HTTPS, BASE_PARTS, CHANGED_IN_FILE, DROP_SAY, FILE_HINT, FILE_LABEL, FIXED_DROPPED, FIXED_KEPT, HEADERS_HINT, HEADERS_LABEL, HEADERS_LIMIT, HEADER_BAD,
  HEADER_HOST, HEADER_NAME_PH, HEADER_VALUE_PH, HIDDEN, KEY_CHANGE, headerNameLabel, headerValueLabel, NAME_RULE, NAME_THE_HEADER, NEWER_FILE, NOT_IN_FILE, NO_ANSWER, NO_FIXED, OPENAPI_TOO_LARGE,
  OVER_LIMIT, PICK_ONE, REMOVE_HEADER, TOOLS_LINE, TYPE_AGAIN, UPDATED, USE, USE_WORDS, VALUE_BAD, VALUE_MISSING, credentialTravels, headerFrames, headerMissing, headerOverrides,
  listedTwice, onlyStraza, otherMethod, servedTooLong,
} from "@/lib/rest-words";
import { credentialMore } from "@/lib/runtime-words";
import { HOW_THIS_WORKS } from "@/lib/words";
import { FINISH, PLACE, RESERVE, UPLOAD, UPLOAD_KEY } from "@/test/address-fixture";
import { importTool } from "@/test/rest-fixture";

// The three Change sheets of a published REST API server: its tools, also
// from a newer OpenAPI file, its base address, and its credential. Each
// sends the stored document whole with only that part changed, as every
// server change does.

vi.mock("@/lib/api", () => ({ dryRunApp: vi.fn(), listApps: vi.fn(), listProviders: vi.fn(), listSecrets: vi.fn() }));
vi.mock("@/lib/rest-api", async (orig) => ({ ...(await orig<typeof import("@/lib/rest-api")>()), importOpenAPI: vi.fn() }));
const save = vi.hoisted(() => ({
  opts: null as DraftSaveOptions | null,
  draft: vi.fn<(items: SaveItem[]) => Promise<void>>(), publish: vi.fn<(items: SaveItem[]) => Promise<void>>(),
}));
vi.mock("@/components/use-draft-save", async (orig) => ({
  ...(await orig<typeof import("@/components/use-draft-save")>()),
  useDraftSave: (o: DraftSaveOptions) => { save.opts = o; return { busy: null, note: null, saveDraft: save.draft, saveAndPublish: save.publish, dialog: null, edited: () => {} }; },
  useWorkingDraft: () => null,
}));
vi.mock("@/lib/public", () => ({ version: vi.fn(() => Promise.resolve(null)) }));
vi.mock("@/lib/session", () => ({ adminAreas: () => null, adminServers: () => 0, mayWrite: () => true }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const BASE = "https://api.invoicely.example/v2";
const LIST: RestToolDoc = {
  name: "list", access: "read", description: "Lists the invoices.", request: { method: "GET", path: "/invoices" },
  params: { status: { in: "query", type: "string", enum: ["open", "paid"], description: "Only invoices in this state." } }, responseHeaders: ["X-Total-Count"],
};
const SEND: RestToolDoc = {
  name: "send", access: "write", description: "Sends one invoice.", request: { method: "POST", path: "/invoices/{id}/send", encoding: "json" },
  params: { id: { in: "path", type: "string", required: true, description: "Which invoice." } },
  body: { type: "object", properties: { note: { type: "string", description: "Shown above it." } } }, maxResponseBytes: 4096, futureMember: { kept: true },
};
const REMOVE: RestToolDoc = { name: "remove", access: "destructive", description: "Removes one customer.", request: { method: "DELETE", path: "/customers/{id}" } };

// INVOICES is the whole stored document as the servers list answers it:
// fixed headers with one value masked, a credential block, limits, and a
// member this console does not know in the rest block and in a tool.
const INVOICES = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "invoices", description: "The company's invoices." },
  server: { name: "invoices", version: "0" },
  straza: {
    runtime: { kind: "rest", rest: {
      baseUrl: BASE,
      headers: [{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "[REDACTED]" }],
      tools: [LIST, SEND, REMOVE],
      futureBlock: { kept: [1, "two"] },
    } },
    credential: { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } },
    limits: { rps: 10, timeoutSeconds: 45 },
  },
} as ManifestDoc;
const STORED = JSON.stringify(INVOICES);
// stored answers the stored document with its tools changed by change.
const stored = (change: (tools: RestToolDoc[]) => RestToolDoc[]) => {
  const doc = JSON.parse(STORED) as { straza: { runtime: { rest: { tools: RestToolDoc[] } } } };
  doc.straza.runtime.rest.tools = change(doc.straza.runtime.rest.tools);
  return doc;
};

// NEWER is a newer file: GET /invoices again, written otherwise and with a
// note, a new GET /payments, and POST /invoices/{id}/send with another
// body. DELETE /customers/{id} is gone.
const NEWER: OpenAPIImport = {
  name: "invoices", title: "Invoicely API", version: "2.5.0", base_url: BASE, servers: [BASE], credential: null, credential_note: "",
  tools: [
    importTool("GET", "/invoices", "invoices_list", "Lists the invoices of one customer, newest first.", {
      params: { status: { in: "query", type: "string", enum: ["open", "paid", "void"] }, cursor: { in: "query", type: "string", description: "Where the page starts." } },
      tags: ["Invoices"], notes: ["name-shortened"],
    }),
    importTool("GET", "/payments", "payments_list", "Lists the payments.", { tags: ["Payments"], notes: ["name-shortened"] }),
    importTool("POST", "/invoices/{id}/send", "invoice_send", "Sends one finalized invoice.", {
      request: { method: "POST", path: "/invoices/{id}/send", encoding: "json" },
      params: { id: { in: "path", type: "string", required: true } },
      body: { type: "object", properties: { note: { type: "string", description: "A note." }, cc: { type: "string" } } },
      tags: ["Invoices"],
    }),
  ],
  left_out: [{ method: "POST", path: "/invoices/{id}/attachments", reason: "It takes an XML body.", tags: [] }],
  incomplete: false,
};

const RELOAD = "Straza loads the server again from the new document and sends no request to the API.";
const LEFT = "Tools you leave out leave every session's list at once.";
const REACH = "A role reaches an added or renamed tool only when its access covers the new name.";
const KEPT = "Access rows and stored secrets stay as they are.";

const row = (manifest: ManifestDoc, extra: Partial<AppRow> = {}): AppRow =>
  ({ id: "a-invoices", name: "invoices", runtime: "rest", status: "running", reached_by: [], manifest, ...extra });

async function open(which: ChangeWhich, app = row(INVOICES)) {
  vi.mocked(listApps).mockResolvedValue([app]);
  const onClose = vi.fn();
  render(<TooltipProvider><ChangeSheet app={app} which={which} tools={["list", "send", "remove"]} upstreamTimeout={30} remoteRps={20} onClose={onClose} onSaved={vi.fn()} /></TooltipProvider>);
  await waitFor(() => expect(document.querySelector("[data-change-say]")).toBeNull());
  return { onClose };
}
const sheet = () => document.querySelector("[data-change-sheet]") as HTMLElement;
const primary = (name = "Save and publish") => screen.getByRole("button", { name });
// changeRows answers the cells of What changes, a chip in a cell written
// after the cell's words as [tone word].
const cellWords = (c: Element) => {
  const chip = c.querySelector("[data-tone]");
  if (!chip) return c.textContent;
  const bare = c.cloneNode(true) as Element;
  bare.querySelector("[data-tone]")?.remove();
  return (bare.textContent || "").trim() + " [" + chip.getAttribute("data-tone") + " " + chip.textContent + "]";
};
const changeRows = () => [...document.querySelectorAll("[data-change-rows] tbody tr")].map((r) => [...r.children].map(cellWords));
const paragraphs = () => [...document.querySelectorAll("[data-when-save] p")].map((p) => p.textContent);
const toolRow = (key: string) => document.querySelector(`[data-rest-tool="${key}"]`) as HTMLElement;
const rowKeys = () => [...document.querySelectorAll("[data-rest-tool]")].map((r) => r.getAttribute("data-rest-tool"));
const tick = (key: string) => within(toolRow(key)).getByRole("checkbox") as HTMLInputElement;
const nameIn = (key: string) => within(toolRow(key)).getByRole("textbox", { name: "tool name" }) as HTMLInputElement;
const descIn = (key: string) => within(toolRow(key)).getByRole("textbox", { name: "what it does" }) as HTMLInputElement;
const published = () => parse(save.publish.mock.calls[0][0][0].doc || "") as unknown;
const accepted = () => waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());

// fileRead waits for the pills of a newer file the route read.
const fileRead = () => waitFor(() => expect(document.querySelectorAll("[data-file-count]")).toHaveLength(3));

async function readNewer(answer: OpenAPIImport | Error = NEWER) {
  if (answer instanceof Error) vi.mocked(importOpenAPI).mockRejectedValue(answer);
  else vi.mocked(importOpenAPI).mockResolvedValue(answer);
  await userEvent.click(screen.getByRole("button", { name: NEWER_FILE }));
  await userEvent.upload(screen.getByLabelText(DROP_SAY, { selector: "input" }), new File(['{"openapi": "3.1.0"}'], "invoicely-2.5.json", { type: "application/json" }));
}

beforeEach(() => {
  vi.clearAllMocks();
  save.draft.mockResolvedValue(undefined);
  save.publish.mockResolvedValue(undefined);
  vi.mocked(dryRunApp).mockResolvedValue({ name: "invoices", tools: [], runtime: "rest", credential: "static" });
  vi.mocked(listProviders).mockResolvedValue([]);
  vi.mocked(listSecrets).mockResolvedValue([]);
});


describe("the Change tools sheet of a REST API server", () => {
  it("opens wide on the stored tools, every one ticked, in the document's order, with the newer file's link", async () => {
    await open("tools");
    expect(screen.getByRole("dialog", { name: "Change tools of invoices" })).toBeTruthy();
    expect(sheet().className).toContain("sm:max-w-[920px]");
    // The Request column gives What it does room in the sheet.
    expect(document.querySelector("[data-rest-tool]")?.closest("table")?.querySelector("colgroup col:last-child")?.className).toBe("w-[150px]");
    expect(rowKeys()).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]);
    expect(rowKeys().map((k) => tick(k as string).checked)).toEqual([true, true, true]);
    expect(rowKeys().map((k) => nameIn(k as string).value)).toEqual(["list", "send", "remove"]);
    expect(screen.getByRole("button", { name: NEWER_FILE })).toBeTruthy();
    expect(screen.queryByLabelText(DROP_SAY, { selector: "input" })).toBeNull();
    expect(screen.queryByText(TOOLS_LINE)).toBeNull();
    expect(document.querySelector("[data-not-in-file]")).toBeNull();
    expect((document.querySelector("[data-change-rows]") as HTMLElement).textContent).toBe(NOTHING_YET);
    expect(screen.queryByText("When you publish")).toBeNull();
    // The first focus is the sheet's first text field, and never a help.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Filter by name or path" })));
    expect(document.querySelector("[data-help]")).toBeNull();
  });

  it("removes an unticked tool, says so, and publishes the stored document with only that tool gone", async () => {
    await open("tools");
    await userEvent.click(tick("DELETE /customers/{id}"));
    expect(changeRows()).toEqual([["DELETE /customers/{id}", "remove", "none"]]);
    expect(paragraphs()).toEqual([RELOAD, LEFT]);
    await accepted();
    await userEvent.click(primary());
    const items = save.publish.mock.calls[0][0];
    expect(items.map((i) => [i.kind, i.name, i.op])).toEqual([["App", "invoices", "put"]]);
    expect(published()).toEqual(stored((t) => [t[0], t[1]]));
  });

  it("changes one tool's description and publishes the whole stored document with only that changed", async () => {
    await open("tools");
    await userEvent.clear(descIn("POST /invoices/{id}/send"));
    await userEvent.type(descIn("POST /invoices/{id}/send"), "Sends one invoice by mail.");
    expect(changeRows()).toEqual([["POST /invoices/{id}/send", "send", "send [accent changed]"]]);
    expect(paragraphs()).toEqual([RELOAD]);
    await accepted();
    await userEvent.click(primary("Save draft"));
    expect(save.publish).not.toHaveBeenCalled();
    expect(parse(save.draft.mock.calls[0][0][0].doc || "")).toEqual(stored((t) => [t[0], { ...t[1], description: "Sends one invoice by mail." }, t[2]]));
    expect(JSON.stringify(INVOICES)).toBe(STORED);
  });

  it("renames a tool, names the rename by its request, and says which roles reach it", async () => {
    await open("tools");
    await userEvent.clear(nameIn("GET /invoices"));
    await userEvent.type(nameIn("GET /invoices"), "invoices_list");
    expect(changeRows()).toEqual([["GET /invoices", "list", "invoices_list"]]);
    expect(paragraphs()).toEqual([RELOAD, REACH]);
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored((t) => [{ ...t[0], name: "invoices_list" }, t[1], t[2]]));
  });

  // strazad offers only the tools straza.exposure.tools lets through, so on
  // a document that exposes some of its tools a new name stays out.
  it("says a renamed tool stays out of an exposure that does not name it, and keeps the exposure as stored", async () => {
    const narrowed = { ...INVOICES, straza: { ...INVOICES.straza, exposure: { tools: ["list", "send"] } } } as ManifestDoc;
    await open("tools", row(narrowed));
    await userEvent.clear(nameIn("GET /invoices"));
    await userEvent.type(nameIn("GET /invoices"), "invoices_list");
    expect(paragraphs()).toEqual([RELOAD, REACH, "invoices exposes only some of its tools. An added or renamed tool stays out until the Tools exposed setting names it."]);
    await accepted();
    await userEvent.click(primary());
    const want = stored((t) => [{ ...t[0], name: "invoices_list" }, t[1], t[2]]) as { straza: Record<string, unknown> };
    want.straza.exposure = { tools: ["list", "send"] };
    expect(published()).toEqual(want);
  });

  it("says a paused server stays paused in place of the reload", async () => {
    await open("tools", row(INVOICES, { status: "stopped", paused: true }));
    await userEvent.click(tick("GET /invoices"));
    expect(paragraphs()).toEqual(["invoices stays paused. Enable loads it with this change.", LEFT]);
  });

  // The console's own checks hold the save, each with its sentence where
  // the fix goes, and the server is never asked.
  const HELD: [string, () => Promise<void>, string][] = [
    ["every tool unticked", async () => { for (const k of ["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]) await userEvent.click(tick(k)); }, PICK_ONE],
    ["a name emptied", async () => { await userEvent.clear(nameIn("GET /invoices")); }, NAME_RULE],
    ["a name too long with the server's name in front", async () => { await userEvent.type(nameIn("GET /invoices"), "_" + "x".repeat(52)); }, servedTooLong("invoices__list_" + "x".repeat(52))],
    ["two tools of one name", async () => { await userEvent.clear(nameIn("GET /invoices")); await userEvent.type(nameIn("GET /invoices"), "send"); }, "Another ticked tool is also named send. Give one of them another name."],
    ["a description emptied", async () => { await userEvent.clear(descIn("GET /invoices")); }, "Say in one sentence what the tool does. An agent reads it to choose the tool."],
  ];
  it.each(HELD)("holds the save for %s and says why", async (_case, act, words) => {
    await open("tools");
    await act();
    await userEvent.click(primary());
    expect(await screen.findAllByText(words)).not.toHaveLength(0);
    expect(save.publish).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
    if (words !== PICK_ONE) expect(document.activeElement?.getAttribute("aria-invalid")).toBe("true");
  });

  it("holds the save of more than 200 tools with the limit's sentence", async () => {
    const many = Array.from({ length: 201 }, (_, i): RestToolDoc => ({ name: "t" + i, access: "read", description: "T.", request: { method: "GET", path: "/t/" + i } }));
    const doc = JSON.parse(STORED) as ManifestDoc;
    (doc.straza?.runtime?.rest as { tools: RestToolDoc[] }).tools = many;
    await open("tools", row(doc));
    expect(screen.getByText(OVER_LIMIT)).toBeTruthy();
    await userEvent.click(tick("GET /t/0"));
    expect(screen.queryByText(OVER_LIMIT)).toBeNull();
    await userEvent.click(tick("GET /t/0"));
    await userEvent.click(primary());
    expect(save.publish).not.toHaveBeenCalled();
  }, 60000);
});

// A stored tool that sends a file to an address, beside the tool whose
// answer holds the address.
describe("a tool that sends a file to an address in the Change tools sheet", () => {
  const TOOLS = [RESERVE, UPLOAD, FINISH];
  const ASC = stored(() => TOOLS) as unknown as ManifestDoc;
  const RESERVE_KEY = "POST /v1/appAssetLibraryImages";

  it("goes back as stored after a newer file was read and another tool changed", async () => {
    await open("tools", row(ASC));
    await readNewer({ ...NEWER, tools: [importTool("POST", "/v1/appAssetLibraryImages", "images_create", "Creates one.", { request: RESERVE.request, body: RESERVE.body }), ...NEWER.tools] });
    await fileRead();
    expect(rowKeys().slice(0, 3)).toEqual([RESERVE_KEY, UPLOAD_KEY, "PATCH /v1/appAssetLibraryImages/{id}"]);
    expect(tick(UPLOAD_KEY).checked).toBe(true);
    await userEvent.type(descIn("PATCH /v1/appAssetLibraryImages/{id}"), " It is the last step.");
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored(() => [RESERVE, UPLOAD, { ...FINISH, description: FINISH.description + " It is the last step." }]));
  });

  it("publishes the new name of the tool its address comes from in both places", async () => {
    await open("tools", row(ASC));
    await userEvent.clear(nameIn(RESERVE_KEY));
    await userEvent.type(nameIn(RESERVE_KEY), "image_reserve");
    expect(changeRows()).toEqual([[RESERVE_KEY, "asset_image_reserve", "image_reserve"], [UPLOAD_KEY, "upload_send", "upload_send [accent changed]"]]);
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored(() => [{ ...RESERVE, name: "image_reserve" }, { ...UPLOAD, request: { ...UPLOAD.request, address: { hosts: ["*.blobstore.apple.com"], from: { image_reserve: PLACE } } } }, FINISH]));
  });

  it("holds the save while the tool its address comes from is not ticked, with the focus on its row", async () => {
    await open("tools", row(ASC));
    await userEvent.click(tick(RESERVE_KEY));
    expect(within(toolRow(UPLOAD_KEY)).getByText("Takes its address from asset_image_reserve, which is not ticked.")).toBeTruthy();
    await userEvent.click(primary());
    expect(save.publish).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(tick(UPLOAD_KEY));
  });
});

describe("a newer OpenAPI file in the Change tools sheet", () => {
  it("shows the drop zone from the link, with what it takes behind the help beside its label, and hides it again", async () => {
    await open("tools");
    await userEvent.click(screen.getByRole("button", { name: NEWER_FILE }));
    expect(screen.getByLabelText(DROP_SAY, { selector: "input" })).toBeTruthy();
    expect(document.getElementById("cs-openapi-say")).toBeNull();
    expect(screen.queryByText(FILE_HINT)).toBeNull();
    const help = screen.getByRole("button", { name: "Help: " + FILE_LABEL });
    expect(document.activeElement).not.toBe(help);
    await userEvent.click(help);
    expect((await screen.findByRole("tooltip")).textContent).toBe(FILE_HINT);
    await userEvent.click(screen.getByRole("button", { name: NEWER_FILE }));
    expect(screen.queryByLabelText(DROP_SAY, { selector: "input" })).toBeNull();
  });

  it("reads the file under the server's name, keeps the stored tools as stored, then lists the file's new operations unticked", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    expect(vi.mocked(importOpenAPI).mock.calls[0][0]).toBe("invoices");
    expect(new TextDecoder().decode(vi.mocked(importOpenAPI).mock.calls[0][1] as ArrayBuffer)).toBe('{"openapi": "3.1.0"}');
    expect(rowKeys()).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}", "GET /payments"]);
    expect(rowKeys().map((k) => [nameIn(k as string).value, descIn(k as string).value, tick(k as string).checked])).toEqual([
      ["list", "Lists the invoices.", true],
      ["send", "Sends one invoice.", true],
      ["remove", "Removes one customer.", true],
      ["payments_list", "Lists the payments.", false],
    ]);
    // A stored tool carries no note of the file.
    expect(rowKeys().filter((k) => toolRow(k as string).querySelector("[data-note]"))).toEqual(["GET /payments"]);
    expect([...document.querySelectorAll("[data-not-in-file]")].map((c) => [c.closest("[data-rest-tool]")?.getAttribute("data-rest-tool"), c.textContent])).toEqual([["DELETE /customers/{id}", NOT_IN_FILE]]);
    expect(screen.getByRole("button", { name: "1 operation left out" })).toBeTruthy();
    expect(screen.queryByText(TOOLS_LINE)).toBeNull();
  });

  it("changes nothing until the admin ticks or edits a row", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    expect((document.querySelector("[data-change-rows]") as HTMLElement).textContent).toBe(NOTHING_YET);
    await userEvent.click(primary());
    expect(screen.getByText(NOTHING_TO_SAVE)).toBeTruthy();
    expect(save.publish).not.toHaveBeenCalled();
  });

  it("adds an operation the admin ticks and publishes every stored tool member for member as stored", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    await userEvent.click(tick("GET /payments"));
    expect(changeRows()).toEqual([["GET /payments", "none", "payments_list"]]);
    expect(paragraphs()).toEqual([RELOAD, REACH]);
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored((t) => [...t, NEWER.tools[1].tool]));
  });

  it("removes a stored tool the file lacks only once it is unticked", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    await userEvent.click(tick("GET /payments"));
    await userEvent.click(tick("DELETE /customers/{id}"));
    expect(changeRows()).toEqual([["GET /payments", "none", "payments_list"], ["DELETE /customers/{id}", "remove", "none"]]);
    expect(paragraphs()).toEqual([RELOAD, LEFT, REACH]);
  });

  // A stored tool whose operation the newer file holds otherwise offers
  // the file's request, and keeps it as stored until the admin takes it.
  // Its Tool cell holds one chip, and the row under it the switch and the
  // keys the file adds and removes.
  const detail = (key: string) => document.querySelector(`[data-file-update="${key}"]`) as HTMLElement | null;
  // updateOf is the chip of a row's Tool cell and the choice its switch
  // presses, or null for a row the file does not change.
  const updateOf = (key: string) => {
    const chip = toolRow(key).querySelector("[data-update-chip]");
    const box = detail(key);
    if (!chip || !box) return chip || box ? "half drawn" : null;
    const pressed = within(within(box).getByRole("group", { name: USE })).getAllByRole("button").filter((b) => b.getAttribute("aria-pressed") === "true");
    return [chip.getAttribute("data-tone") + " " + chip.textContent, pressed.map((b) => b.textContent).join()];
  };
  const pick = (key: string, choice: string) => userEvent.click(within(within(detail(key) as HTMLElement).getByRole("group", { name: USE })).getByRole("button", { name: choice }));
  const keyRows = (key: string) => [...(detail(key)?.querySelectorAll("[data-key-change]") ?? [])].map((r) => [...r.children].map((c) => {
    const parts = [...c.querySelectorAll("[data-tone], [data-key], [data-where], [data-fixed], [data-kept]")];
    return parts.length ? parts.map((e) => (e.getAttribute("data-tone") ? "[" + e.getAttribute("data-tone") + " " + e.textContent + "]" : e.textContent)).join(" ") : c.textContent;
  }));
  const STORED_PICKED = ["plain " + CHANGED_IN_FILE, USE_WORDS.stored];
  const FILE_PICKED = ["accent " + UPDATED, USE_WORDS.file];
  const LIST_UPDATED = {
    ...LIST,
    params: {
      status: { in: "query", type: "string", enum: ["open", "paid", "void"], description: "Only invoices in this state." },
      cursor: { in: "query", type: "string", description: "Where the page starts." },
    },
  };

  it("marks each stored tool the file holds otherwise with one chip and the row of its update open, and no other row", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    expect(rowKeys().map((k) => [k, updateOf(k as string)])).toEqual([
      ["GET /invoices", STORED_PICKED],
      ["POST /invoices/{id}/send", STORED_PICKED],
      ["DELETE /customers/{id}", null],
      ["GET /payments", null],
    ]);
    expect(keyRows("GET /invoices")).toEqual([["cursor", "query", "[accent " + KEY_CHANGE.added + "]", NO_FIXED]]);
    expect(keyRows("POST /invoices/{id}/send")).toEqual([["cc", "body", "[accent " + KEY_CHANGE.added + "]", NO_FIXED]]);
    // The Tool cell holds the name in its field, one chip and the chevron,
    // and no pill, link or sentence.
    for (const k of ["GET /invoices", "POST /invoices/{id}/send"]) {
      const cell = toolRow(k).children[1] as HTMLElement;
      expect(cell.textContent).toBe(CHANGED_IN_FILE);
      expect(within(cell).getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["parameters"]);
    }
    expect((document.querySelector("[data-change-rows]") as HTMLElement).textContent).toBe(NOTHING_YET);
    expect(document.activeElement?.closest("[data-help]")).toBeNull();
  });

  it("updates a stored tool from the file, lists it as changed and publishes everything else as stored", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    await pick("GET /invoices", USE_WORDS.file);
    expect(updateOf("GET /invoices")).toEqual(FILE_PICKED);
    expect((toolRow("GET /invoices").children[1] as HTMLElement).textContent).toBe(UPDATED);
    expect(updateOf("POST /invoices/{id}/send")).toEqual(STORED_PICKED);
    expect(changeRows()).toEqual([["GET /invoices", "list", "list [accent changed]"]]);
    expect(paragraphs()).toEqual([RELOAD]);
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored((t) => [LIST_UPDATED, t[1], t[2]]));
  });

  it("goes back to the stored request with Stored", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    await pick("GET /invoices", USE_WORDS.file);
    await pick("GET /invoices", USE_WORDS.stored);
    expect(updateOf("GET /invoices")).toEqual(STORED_PICKED);
    expect((document.querySelector("[data-change-rows]") as HTMLElement).textContent).toBe(NOTHING_YET);
  });

  it("puts a rename on top of the update", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    await pick("GET /invoices", USE_WORDS.file);
    await userEvent.clear(nameIn("GET /invoices"));
    await userEvent.type(nameIn("GET /invoices"), "invoices_all");
    expect(changeRows()).toEqual([["GET /invoices", "list", "invoices_all"]]);
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored((t) => [{ ...LIST_UPDATED, name: "invoices_all" }, t[1], t[2]]));
  });

  it("lists a fixed value the update drops, kept with Stored and dropped with From the file, and keeps a hidden fixed value in its place", async () => {
    const fixedList = { ...LIST, params: {
      status: { in: "query", type: "string", enum: ["open", "paid"], description: "Only invoices in this state." },
      lang: { in: "query", type: "string", fixed: "en" },
      tenant: { in: "header", name: "X-Tenant", type: "string", fixed: "[REDACTED]" },
    } };
    await open("tools", row(stored((t) => [fixedList, t[1], t[2]]) as ManifestDoc));
    await readNewer({ ...NEWER, tools: [importTool("GET", "/invoices", "invoices_list", "Lists all.", {
      params: { status: { in: "query", type: "string", enum: ["open", "paid", "void"] }, tenant: { in: "header", name: "X-Tenant", type: "string" } },
    })] });
    await fileRead();
    expect(keyRows("GET /invoices")).toEqual([["lang", "query", "[warn " + KEY_CHANGE.removed + "]", "en " + FIXED_KEPT]]);
    await pick("GET /invoices", USE_WORDS.file);
    expect(updateOf("GET /invoices")).toEqual(FILE_PICKED);
    expect(keyRows("GET /invoices")).toEqual([["lang", "query", "[warn " + KEY_CHANGE.removed + "]", "en [warn " + FIXED_DROPPED + "]"]]);
    expect(document.querySelector(".text-warn:not([data-tone])")).toBeNull();
    await accepted();
    await userEvent.click(primary());
    expect(published()).toEqual(stored((t) => [{ ...LIST, params: {
      status: { in: "query", type: "string", enum: ["open", "paid", "void"], description: "Only invoices in this state." },
      tenant: { in: "header", name: "X-Tenant", type: "string", fixed: "[REDACTED]" },
    } }, t[1], t[2]]));
  });

  it("keeps the rows when the drop zone is hidden", async () => {
    await open("tools");
    await readNewer();
    await fileRead();
    await userEvent.click(screen.getByRole("button", { name: NEWER_FILE }));
    expect(rowKeys()).toHaveLength(4);
    expect(document.querySelector("[data-not-in-file]")).not.toBeNull();
  });

  it.each<[string, Error, string]>([
    ["a refusal of the route", Object.assign(new Error("the file is not valid JSON: unexpected end of JSON input"), { status: 422, unreachable: false }), "the file is not valid JSON: unexpected end of JSON input"],
    ["a read that got no answer", Object.assign(new Error("unreachable"), { status: 0, unreachable: true }), NO_ANSWER],
  ])("says %s under the drop zone and keeps the stored rows", async (_case, err, words) => {
    await open("tools");
    await readNewer(err);
    await waitFor(() => expect(document.getElementById("cs-openapi-say")?.textContent).toBe(words));
    expect(rowKeys()).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]);
    expect(document.querySelector("[data-not-in-file]")).toBeNull();
  });

  // A file over 1 MiB is refused at the drop zone with the route's own
  // sentence, and the route is never asked.
  it.each<[string, number, boolean]>([
    ["a file of exactly 1 MiB", OPENAPI_MAX_BYTES, true],
    ["a file one byte over 1 MiB", OPENAPI_MAX_BYTES + 1, false],
  ])("reads or refuses %s", async (_case, size, kept) => {
    vi.mocked(importOpenAPI).mockResolvedValue(NEWER);
    await open("tools");
    await userEvent.click(screen.getByRole("button", { name: NEWER_FILE }));
    fireEvent.drop(document.querySelector("[data-openapi-drop]") as HTMLElement, { dataTransfer: { files: [new File([new Uint8Array(size)], "invoicely-2.5.json")] } });
    if (kept) {
      await fileRead();
      expect(vi.mocked(importOpenAPI).mock.calls.map(([name, bytes]) => [name, (bytes as ArrayBuffer).byteLength])).toEqual([["invoices", size]]);
      expect(document.getElementById("cs-openapi-say")).toBeNull();
    } else {
      await waitFor(() => expect(document.getElementById("cs-openapi-say")?.textContent).toBe(OPENAPI_TOO_LARGE));
      await new Promise((r) => setTimeout(r, 0));
      expect(importOpenAPI).not.toHaveBeenCalled();
      expect(document.querySelector("[data-file-name]")).toBeNull();
      expect(rowKeys()).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]);
      expect(document.querySelector("[data-not-in-file]")).toBeNull();
    }
  });

  it("shows a stranger's text from the file as text only", async () => {
    const evil = "<img src=x onerror=alert(1)>";
    await open("tools");
    await readNewer({ ...NEWER, tools: [importTool("GET", "/x/" + evil, evil, evil, { tags: [evil], notes: [evil] })], left_out: [{ method: "PUT", path: "/y", reason: evil, tags: [] }] });
    await fileRead();
    expect(nameIn("GET /x/" + evil).value).toBe(evil);
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("the Change address sheet of a REST API server", () => {
  const base = () => screen.getByRole("textbox", { name: "Base address" }) as HTMLInputElement;
  const retype = async (value: string) => {
    await userEvent.clear(base());
    if (value) await userEvent.type(base(), value);
  };
  // The fixed headers list: its rows, each row's fields, its Remove and
  // the sentence under it.
  const list = () => document.querySelector("[data-fixed-headers]") as HTMLElement;
  const hRow = (i: number) => list().querySelectorAll("[data-header-row]")[i] as HTMLElement;
  const hName = (i: number) => within(hRow(i)).getByRole("textbox", { name: headerNameLabel(i + 1) }) as HTMLInputElement;
  const hValue = (i: number) => within(hRow(i)).getByRole("textbox", { name: headerValueLabel(i + 1) }) as HTMLInputElement;
  const hRemove = (i: number) => within(hRow(i)).getByRole("button", { name: REMOVE_HEADER });
  const sayOfRow = (i: number) => hRow(i).querySelector("[data-header-say]")?.textContent ?? "";
  const shownHeaders = () => [...list().querySelectorAll("[data-header-row]")].map((_, i) => [hName(i).value, hValue(i).value, hRow(i).querySelector("[data-hidden]")?.textContent ?? ""]);
  const retypeIn = async (el: HTMLInputElement, value: string) => {
    await userEvent.clear(el);
    if (value) await userEvent.type(el, value);
  };

  it("opens narrow on the stored base address with its hint, then the stored fixed headers, a hidden value empty and marked", async () => {
    await open("connection");
    expect(screen.getByRole("dialog", { name: "Change how Straza reaches invoices" })).toBeTruthy();
    expect(sheet().className).toContain("sm:max-w-[560px]");
    expect(base().value).toBe(BASE);
    await waitFor(() => expect(document.activeElement).toBe(base()));
    expect(document.getElementById("cs-base-say")?.textContent).toBe(BASE_HINT);
    expect(shownHeaders()).toEqual([["Accept-Version", "2024-10", ""], ["X-Tenant", "", HIDDEN]]);
    expect(screen.getByRole("group", { name: HEADERS_LABEL })).toBe(list());
    expect(within(list()).getAllByRole("textbox").map((t) => [t.getAttribute("aria-label"), t.getAttribute("placeholder")])).toEqual([
      ["header 1 name", HEADER_NAME_PH], ["header 1 value", HEADER_VALUE_PH], ["header 2 name", HEADER_NAME_PH], ["header 2 value", HEADER_VALUE_PH],
    ]);
    expect(within(list()).getByText(HEADERS_HINT)).toBeTruthy();
    expect(within(list()).getAllByRole("button", { name: REMOVE_HEADER })).toHaveLength(2);
    expect(within(list()).getByRole("button", { name: ADD_HEADER })).toBeTruthy();
    expect(within(document.querySelector("[data-change-body]") as HTMLElement).getAllByRole("textbox")).toHaveLength(5);
    expect(base().compareDocumentPosition(list()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(document.querySelector("[data-header-say]")).toBeNull();
    expect(screen.queryByRole("radio")).toBeNull();
  });

  it("opens on no header row for a server with none", async () => {
    const doc = JSON.parse(STORED);
    delete doc.straza.runtime.rest.headers;
    await open("connection", row(doc));
    expect(shownHeaders()).toEqual([]);
    expect(within(list()).getByRole("button", { name: ADD_HEADER })).toBeTruthy();
  });

  // Each case changes the stored headers and names the headers published
  // and the Fixed headers row of What changes. The hidden value of
  // X-Tenant goes back as the mask while its name stays and its field
  // stays empty.
  const EDITS: [string, () => Promise<void>, unknown, string[] | null][] = [
    ["a new value of a plain header", async () => { await retypeIn(hValue(0), "2025-01"); },
      [{ name: "Accept-Version", value: "2025-01" }, { name: "X-Tenant", value: "[REDACTED]" }], ["Fixed headers", "Accept-Version, X-Tenant", "Accept-Version (changed), X-Tenant"]],
    ["a new value of the hidden header", async () => { await userEvent.type(hValue(1), "acme"); },
      [{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "acme" }], ["Fixed headers", "Accept-Version, X-Tenant", "Accept-Version, X-Tenant (changed)"]],
    ["an added header", async () => {
      await userEvent.click(within(list()).getByRole("button", { name: ADD_HEADER }));
      await userEvent.type(hName(2), "Notion-Version");
      await userEvent.type(hValue(2), "2022-06-28");
    }, [{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "[REDACTED]" }, { name: "Notion-Version", value: "2022-06-28" }],
    ["Fixed headers", "Accept-Version, X-Tenant", "Accept-Version, X-Tenant, Notion-Version"]],
    ["a removed header", async () => { await userEvent.click(hRemove(0)); },
      [{ name: "X-Tenant", value: "[REDACTED]" }], ["Fixed headers", "Accept-Version, X-Tenant", "X-Tenant"]],
    ["every header removed, which writes no headers member", async () => { await userEvent.click(hRemove(1)); await userEvent.click(hRemove(0)); },
      undefined, ["Fixed headers", "Accept-Version, X-Tenant", "none"]],
    ["a hidden header renamed and named back", async () => { await retypeIn(hName(1), "X-Org"); await retypeIn(hName(1), "X-Tenant"); },
      [{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "[REDACTED]" }], null],
  ];
  it.each(EDITS)("publishes %s and keeps every other member as stored", async (_case, act, headers, changed) => {
    await open("connection");
    await act();
    if (changed === null) {
      await userEvent.click(primary());
      expect(screen.getByText(NOTHING_TO_SAVE)).toBeTruthy();
      expect(save.publish).not.toHaveBeenCalled();
      return;
    }
    expect(changeRows()).toEqual([changed]);
    expect(paragraphs()).toEqual([RELOAD, KEPT]);
    await accepted();
    await userEvent.click(primary());
    const want = JSON.parse(STORED);
    if (headers === undefined) delete want.straza.runtime.rest.headers;
    else want.straza.runtime.rest.headers = headers;
    expect(published()).toEqual(want);
  });

  it("asks for the value again once a hidden header is renamed, and saves nothing", async () => {
    await open("connection");
    await retypeIn(hName(1), "X-Org");
    expect(shownHeaders()[1]).toEqual(["X-Org", "", ""]);
    await userEvent.click(primary());
    expect(sayOfRow(1)).toBe(TYPE_AGAIN);
    expect(document.activeElement).toBe(hValue(1));
    expect(hValue(1).getAttribute("aria-invalid")).toBe("true");
    expect(save.publish).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
    await userEvent.type(hValue(1), "acme");
    expect(sayOfRow(1)).toBe("");
    await accepted();
    await userEvent.click(primary());
    expect((published() as { straza: { runtime: { rest: { headers: unknown } } } }).straza.runtime.rest.headers).toEqual([
      { name: "Accept-Version", value: "2024-10" }, { name: "X-Org", value: "acme" },
    ]);
  });

  // The console's own checks of a fixed header hold the save with the
  // sentence under the row, and the server is never asked. The stored
  // credential travels in X-Api-Key here.
  const keyed = () => {
    const doc = JSON.parse(STORED);
    doc.straza.credential = { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } };
    return row(doc);
  };
  const HEADER_HELD: [string, string, string, string, "name" | "value"][] = [
    ["a value with no name", "", "2022-06-28", NAME_THE_HEADER, "name"],
    ["a name that is not a header name", "Notion Version", "1", HEADER_BAD, "name"],
    ["Host", "host", "api.example.com", HEADER_HOST, "name"],
    ["a header only Straza sets", "Content-Type", "text/plain", onlyStraza("Content-Type"), "name"],
    ["a method override", "X-HTTP-Method-Override", "DELETE", otherMethod("X-HTTP-Method-Override"), "name"],
    ["the header the credential travels in", "x-api-key", "1", credentialTravels("x-api-key"), "name"],
    ["a name listed twice", "accept-version", "2", listedTwice("accept-version"), "name"],
    ["a name with no value", "Notion-Version", "", VALUE_MISSING, "value"],
    ["a value outside plain ASCII", "Notion-Version", "naïve", VALUE_BAD, "value"],
  ];
  it.each(HEADER_HELD)("holds the save for %s and says why under the row", async (_case, name, value, words, field) => {
    await open("connection", keyed());
    await userEvent.click(within(list()).getByRole("button", { name: ADD_HEADER }));
    if (name) await userEvent.type(hName(2), name);
    if (value) await userEvent.type(hValue(2), value);
    await userEvent.click(primary());
    expect(sayOfRow(2)).toBe(words);
    const at = field === "name" ? hName(2) : hValue(2);
    expect(at.getAttribute("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(at);
    expect(save.publish).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
  });

  it("says a row's sentence once the row is left, before any save", async () => {
    await open("connection");
    await userEvent.click(within(list()).getByRole("button", { name: ADD_HEADER }));
    await userEvent.type(hName(2), "Cookie");
    expect(sayOfRow(2)).toBe("");
    await userEvent.tab();
    expect(sayOfRow(2)).toBe(onlyStraza("Cookie"));
  });

  it("leaves a name that marks a secret to the server's verdict", async () => {
    vi.mocked(dryRunApp).mockRejectedValue(Object.assign(new Error("In the server invoices, straza.runtime.rest.headers[X-Api-Token].value holds a value, and its name marks it as a secret."), { status: 422, unreachable: false }));
    await open("connection");
    await userEvent.click(within(list()).getByRole("button", { name: ADD_HEADER }));
    await userEvent.type(hName(2), "X-Api-Token");
    await userEvent.type(hValue(2), "plain words");
    const box = await waitFor(() => { const b = document.querySelector('[data-dry-run="refused"]') as HTMLElement; expect(b).not.toBeNull(); return b; });
    expect(box.textContent).toContain("its name marks it as a secret");
    expect(sayOfRow(2)).toBe("");
  });

  it("turns Add a header off at 16 rows and says the limit", async () => {
    await open("connection");
    const add = within(list()).getByRole("button", { name: ADD_HEADER }) as HTMLButtonElement;
    for (let i = 2; i < 15; i++) await userEvent.click(add);
    expect(add.disabled).toBe(false);
    expect(within(list()).queryByText(HEADERS_LIMIT)).toBeNull();
    await userEvent.click(add);
    expect(shownHeaders()).toHaveLength(16);
    expect(add.disabled).toBe(true);
    expect(within(list()).getByText(HEADERS_LIMIT)).toBeTruthy();
    await userEvent.click(hRemove(15));
    expect(add.disabled).toBe(false);
    expect(within(list()).queryByText(HEADERS_LIMIT)).toBeNull();
  });

  const WRONG: [string, string, string][] = [
    ["an empty address", "", BASE_EMPTY],
    ["an http address on another host", "http://api.invoicely.example/v2", BASE_HTTPS],
    ["no scheme", "api.invoicely.example/v2", BASE_HTTPS],
    ["a user before the host", "https://me@api.invoicely.example/v2", BASE_PARTS],
    ["a query", "https://api.invoicely.example/v2?key=1", BASE_PARTS],
    ["a fragment", "https://api.invoicely.example/v2#top", BASE_PARTS],
  ];
  it.each(WRONG)("says what is wrong with %s under the field, and saves nothing", async (_case, typed, words) => {
    await open("connection");
    await retype(typed);
    expect(document.getElementById("cs-base-say")?.textContent).toBe(words);
    expect(base().getAttribute("aria-invalid")).toBe("true");
    await userEvent.click(primary());
    expect(document.activeElement).toBe(base());
    expect(save.publish).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
  });

  it("publishes the stored document with only the base address changed, and says what publishing does", async () => {
    await open("connection");
    await retype("https://eu.invoicely.example/v2");
    expect(changeRows()).toEqual([["Base address", BASE, "https://eu.invoicely.example/v2"]]);
    expect(paragraphs()).toEqual([RELOAD, KEPT]);
    await accepted();
    await userEvent.click(primary());
    const want = JSON.parse(STORED);
    want.straza.runtime.rest.baseUrl = "https://eu.invoicely.example/v2";
    expect(published()).toEqual(want);
  });

  it("shows the server's refusal in a refused box with no chip of its own, and saves nothing", async () => {
    vi.mocked(dryRunApp).mockRejectedValue(Object.assign(new Error("runtime.rest.baseUrl \"https://10.0.0.1/v2\" names an address Straza does not call"), { status: 400, unreachable: false }));
    const scroll = vi.spyOn(Element.prototype, "scrollIntoView");
    await open("connection");
    await retype("https://10.0.0.1/v2");
    const box = await waitFor(() => { const b = document.querySelector('[data-dry-run="refused"]') as HTMLElement; expect(b).not.toBeNull(); return b; });
    expect(box.querySelector("[data-tone]")).toBeNull();
    expect(box.textContent).toBe('runtime.rest.baseUrl "https://10.0.0.1/v2" names an address Straza does not call');
    expect(box.className).toContain("bg-danger-bg");
    await userEvent.click(primary());
    expect(scroll).toHaveBeenCalled();
    expect(save.publish).not.toHaveBeenCalled();
    scroll.mockRestore();
  });
});

// Each Change sheet of a REST API server says a refusal of the server's
// check with one chip, refused beside What changes, and the server's
// sentence under the table: in a refused box on the address sheet, in red
// on the others.
describe("a refusal of the server's check on the Change sheets of a REST API server", () => {
  const SAID = "manifest: invalid App: the server refuses this document";
  it.each<[string, ChangeWhich, () => Promise<void>, boolean]>([
    ["the address sheet", "connection", async () => {
      const base = screen.getByRole("textbox", { name: "Base address" });
      await userEvent.clear(base);
      await userEvent.type(base, "https://eu.invoicely.example/v2");
    }, true],
    ["the tools sheet", "tools", async () => { await userEvent.click(tick("DELETE /customers/{id}")); }, false],
    ["the server authentication sheet", "credential", async () => { await userEvent.click(screen.getByRole("radio", { name: "None" })); }, false],
  ])("says it on %s with the one chip refused", async (_case, which, edit, boxed) => {
    vi.mocked(dryRunApp).mockRejectedValue(Object.assign(new Error(SAID), { status: 400, unreachable: false }));
    await open(which);
    await edit();
    const line = await waitFor(() => { const l = document.querySelector('[data-dry-run="refused"]') as HTMLElement; expect(l).not.toBeNull(); return l; });
    expect(line.textContent).toBe(SAID);
    expect(line.className).toContain(boxed ? "bg-danger-bg" : "text-danger");
    const refused = [...sheet().querySelectorAll("[data-tone]")].filter((c) => c.textContent === "refused");
    expect(refused).toHaveLength(1);
    expect(refused[0].getAttribute("data-tone")).toBe("danger");
    expect(refused[0].closest('[data-dry-chip="refused"]')).not.toBeNull();
    expect(screen.getByText("What changes").parentElement?.contains(refused[0])).toBe(true);
  });
});

describe("the Change server authentication sheet of a REST API server", () => {
  const radio = (label: string) => screen.getByRole("radio", { name: label });
  const described = (label: string) => document.getElementById(radio(label).getAttribute("aria-describedby") || "")?.textContent ?? "";
  const header = () => screen.getByRole("textbox", { name: "header name" }) as HTMLInputElement;
  const sentAs = async (option: string) => {
    await userEvent.click(screen.getByRole("combobox", { name: "sent as" }));
    await userEvent.click(await screen.findByRole("option", { name: option }));
  };
  const nothingYet = () => expect((document.querySelector("[data-change-rows]") as HTMLElement).textContent).toBe(NOTHING_YET);
  // bare answers the stored document of a server with no credential.
  const bare = () => {
    const doc = JSON.parse(STORED);
    delete doc.straza.credential;
    return doc as ManifestDoc;
  };
  // wizards answers the credential block the wizard's REST API way writes
  // for its answers, undefined for none.
  const wizards = (f: Partial<Form>) => buildManifest({ ...EMPTY_FORM, name: "invoices", runtime: "rest", ...f }).straza?.credential;
  const ROWS = ["None", "One shared secret", "Server's own token", "Each person's own token", "Each person's own sign-in"];
  const KEYCLOAK = [{ name: "keycloak", scopes: ["openid", "profile"], redirect_uri: "http://localhost:8420/v1/connect/callback" }];
  const NONE_NOW = "Calls run without a credential from now on.";
  const UNUSED = "The stored shared secret stays, unused. Remove it on the Server authentication card.";
  const EVERY_CALL = "Every call carries the one shared secret from now on.";
  const REFUSED_UNTIL = "Calls are refused until a shared secret is set on the Server authentication card.";
  const SHARED_ROW: SecretRow = { id: "s1", scope: "app", role: "", fingerprint: "3f9a" };

  it("opens narrow on the rows of the wizard's REST API way, the stored one picked, and no secret field", async () => {
    await open("credential");
    expect(screen.getByRole("dialog", { name: "Change server authentication of invoices" })).toBeTruthy();
    expect(screen.getByText("Set secrets on the Server authentication card.")).toBeTruthy();
    expect(sheet().className).toContain("sm:max-w-[560px]");
    expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual(ROWS);
    expect(radio("One shared secret").getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A bearer token in Authorization");
    expect(document.querySelector("[data-sends]")?.textContent).toBe("SendsAuthorization: Bearer <secret>");
    expect(document.querySelector("input[type=password]")).toBeNull();
    expect(within(document.querySelector("[data-change-body]") as HTMLElement).queryAllByRole("textbox")).toEqual([]);
    nothingYet();
    await userEvent.click(screen.getByRole("button", { name: HOW_THIS_WORKS }));
    expect(screen.getByText(credentialMore("static", "rest"))).toBeTruthy();
  });

  it("opens the server's own token to a global admin with its empty fields and no secret field", async () => {
    const label = "Server's own token";
    await open("credential");
    expect(radio(label).getAttribute("aria-disabled")).toBeNull();
    expect(radio(label).textContent).toBe(label);
    expect((radio(label).closest("[data-row]") as HTMLElement).firstElementChild?.textContent).toBe(label + "one identity");
    expect(described(label)).toBe("");
    await userEvent.click(radio(label));
    expect(radio(label).getAttribute("aria-checked")).toBe("true");
    expect(["Token address", "Client id", "Scopes"].map((n) => (screen.getByRole("textbox", { name: n }) as HTMLInputElement).value)).toEqual(["", "", ""]);
    expect(screen.queryByLabelText("secret")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: HOW_THIS_WORKS }));
    expect(screen.getByText(credentialMore("service_token", "rest"))).toBeTruthy();
  });

  // Each case is a caller row, the fields it opens with, and its long form
  // under How this works, which says the API itself takes the person's
  // token or the provider's.
  const CALLERS: [string, string[], string][] = [
    ["Each person's own token", ["sent as"], "Each person pastes a token the API issued to them, once, under MCP servers on their self-service page. Straza encrypts it and adds it to that person's calls, so two people are two identities at the API. Straza does not test it."],
    ["Each person's own sign-in", ["identity provider"], "Each person signs in once at keycloak, an identity provider you registered a client at, and every call carries their own token, so two people are two identities at the API. The API must accept that provider's tokens. Register http://localhost:8420/v1/connect/callback at the provider."],
  ];
  it.each(CALLERS)("opens %s with the fields of a remote server and says how it works", async (label, combos, words) => {
    vi.mocked(listProviders).mockResolvedValue(KEYCLOAK);
    await open("credential");
    await waitFor(() => expect(radio(label).getAttribute("aria-disabled")).toBeNull());
    await userEvent.click(radio(label));
    expect(radio(label).getAttribute("aria-checked")).toBe("true");
    for (const combo of combos) expect(screen.getByRole("combobox", { name: combo })).toBeTruthy();
    expect(screen.getByRole("radiogroup", { name: "agents" })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: HOW_THIS_WORKS }));
    expect(screen.getByText(words)).toBeTruthy();
  });

  it("goes from one shared secret to none, says what that does, and publishes the stored document without its credential block", async () => {
    vi.mocked(listSecrets).mockResolvedValue([{ id: "s1", scope: "app", role: "", fingerprint: "3f9a" }]);
    await open("credential");
    await userEvent.click(radio("None"));
    expect(screen.queryByRole("combobox", { name: "sent as" })).toBeNull();
    expect(changeRows()).toEqual([["Type", "One shared secret", "None"]]);
    expect(paragraphs()).toEqual([NONE_NOW, UNUSED]);
    await accepted();
    await userEvent.click(primary());
    const want = JSON.parse(STORED);
    delete want.straza.credential;
    expect(published()).toEqual(want);
    expect(JSON.stringify(INVOICES)).toBe(STORED);
  });

  // A call with one shared secret and none stored is refused, so the move
  // to one says what the stored secrets make of it.
  it.each<[string, SecretRow[], string]>([
    ["no secret stored", [], REFUSED_UNTIL],
    ["the shared secret stored", [SHARED_ROW], EVERY_CALL],
  ])("goes from none to one shared secret with %s, says what that does, and publishes the stored document with the wizard's bearer block", async (_case, secrets, words) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    await open("credential", row(bare()));
    expect(radio("None").getAttribute("aria-checked")).toBe("true");
    expect(screen.queryByRole("combobox", { name: "sent as" })).toBeNull();
    nothingYet();
    await userEvent.click(radio("One shared secret"));
    expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A bearer token in Authorization");
    expect(document.querySelector("[data-sends]")?.textContent).toBe("SendsAuthorization: Bearer <secret>");
    expect(changeRows()).toEqual([["Type", "None", "One shared secret"], ["Sent as", "Nothing.", "Authorization: Bearer <secret>"]]);
    await waitFor(() => expect(paragraphs()).toEqual([words]));
    expect(listSecrets).toHaveBeenCalledWith("a-invoices");
    await accepted();
    await userEvent.click(primary("Save draft"));
    expect(parse(save.draft.mock.calls[0][0][0].doc || "")).toEqual(JSON.parse(STORED));
  });

  it("comes back to the stored credential as stored when the person picks it again", async () => {
    await open("credential");
    await sentAs("A named header");
    await userEvent.click(radio("None"));
    await userEvent.click(radio("One shared secret"));
    expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A bearer token in Authorization");
    nothingYet();
  });

  it("says a paused server stays paused, then what the change does", async () => {
    vi.mocked(listSecrets).mockResolvedValue([{ id: "s1", scope: "app", role: "", fingerprint: "3f9a" }]);
    await open("credential", row(INVOICES, { status: "stopped", paused: true }));
    await userEvent.click(radio("None"));
    expect(paragraphs()).toEqual(["invoices stays paused. Enable loads it with this change.", NONE_NOW, UNUSED]);
  });

  // Each case is a stored document, what the person does, and the answers
  // of the wizard's REST API way whose credential block the sheet writes.
  const CHOICES: [string, ManifestDoc, () => Promise<void>, Partial<Form>][] = [
    ["none", INVOICES, async () => { await userEvent.click(radio("None")); }, { cred: "none" }],
    ["one shared secret as a bearer token", bare(), async () => { await userEvent.click(radio("One shared secret")); }, { cred: "static", sentAs: "bearer" }],
    ["one shared secret as basic auth", bare(), async () => {
      await userEvent.click(radio("One shared secret"));
      await sentAs("Basic auth in Authorization");
    }, { cred: "static", sentAs: "basic" }],
    ["one shared secret in a named header", bare(), async () => {
      await userEvent.click(radio("One shared secret"));
      await sentAs("A named header");
      fireEvent.change(header(), { target: { value: "X-Api-Key" } });
      expect(document.querySelector("[data-sends]")?.textContent).toBe("SendsX-Api-Key: <secret>");
    }, { cred: "static", sentAs: "header", headerName: "X-Api-Key" }],
    ["a named header in place of the stored bearer", INVOICES, async () => {
      await sentAs("A named header");
      fireEvent.change(header(), { target: { value: "X-Api-Key" } });
    }, { cred: "static", sentAs: "header", headerName: "X-Api-Key" }],
    ["each person's own token in place of the shared secret", INVOICES, async () => { await userEvent.click(radio("Each person's own token")); }, { cred: "token", sentAs: "bearer" }],
    ["a server's own token in place of the shared secret", INVOICES, async () => {
      await userEvent.click(radio("Server's own token"));
      fireEvent.change(screen.getByRole("textbox", { name: "Token address" }), { target: { value: "https://login.example.com/oauth2/token" } });
      fireEvent.change(screen.getByRole("textbox", { name: "Client id" }), { target: { value: "invoices-client" } });
      fireEvent.change(screen.getByRole("textbox", { name: "Scopes" }), { target: { value: "invoices.read" } });
    }, { cred: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", tokenScopes: "invoices.read" }],
  ];
  it.each(CHOICES)("writes the wizard's credential block for %s and leaves every other member as stored", async (_case, doc, act, form) => {
    await open("credential", row(doc));
    await act();
    await accepted();
    await userEvent.click(primary());
    const want = JSON.parse(STORED);
    const cred = wizards(form);
    if (cred) want.straza.credential = cred;
    else delete want.straza.credential;
    expect(published()).toEqual(want);
  });

  // Each case is a header name the console refuses itself and the sentence
  // under the field. strazad is never asked.
  const HEADERS: [string, string, string][] = [
    ["no name", "", headerMissing("static")],
    ["only white space", "   ", headerMissing("static")],
    ["a space in it", "X Api Key", HEADER_BAD],
    ["more than 64 characters", "X".repeat(65), HEADER_BAD],
    ["Host", "host", HEADER_HOST],
    ["a header that shapes the request", "Content-Type", headerFrames("Content-Type")],
    ["a method override", "X-HTTP-Method-Override", headerOverrides("X-HTTP-Method-Override")],
  ];
  it.each(HEADERS)("says what is wrong with a header name with %s under it, and saves nothing", async (_case, typed, words) => {
    await open("credential");
    await sentAs("A named header");
    expect(header().value).toBe("Authorization");
    vi.mocked(dryRunApp).mockClear();
    fireEvent.change(header(), { target: { value: typed } });
    expect(document.getElementById("cs-header-say")?.textContent).toBe(words);
    expect(header().getAttribute("aria-invalid")).toBe("true");
    await userEvent.click(primary());
    expect(document.activeElement).toBe(header());
    await userEvent.click(primary("Save draft"));
    expect(save.publish).not.toHaveBeenCalled();
    expect(save.draft).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
  });

  it("shows strazad's refusal of a header name as the other sheets show one, and saves nothing", async () => {
    const said = "runtime.rest.headers sets Accept-Version, the header credential.inject.name sends the secret in. Remove it, or send the secret under another name";
    vi.mocked(dryRunApp).mockImplementation((yaml: string) => {
      const doc = parse(yaml) as ManifestDoc;
      return doc.straza?.credential?.inject?.name === "Accept-Version"
        ? Promise.reject(Object.assign(new Error(said), { status: 400, unreachable: false }))
        : Promise.resolve({ name: "invoices", tools: [], runtime: "rest", credential: "static" });
    });
    const scroll = vi.spyOn(Element.prototype, "scrollIntoView");
    await open("credential");
    await sentAs("A named header");
    fireEvent.change(header(), { target: { value: "Accept-Version" } });
    expect(document.getElementById("cs-header-say")).toBeNull();
    await waitFor(() => expect(document.querySelector('[data-dry-run="refused"]')?.textContent).toBe(said));
    await userEvent.click(primary());
    expect(scroll).toHaveBeenCalled();
    expect(save.publish).not.toHaveBeenCalled();
    scroll.mockRestore();
  });
});
