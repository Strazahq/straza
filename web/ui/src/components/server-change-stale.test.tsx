import * as React from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ChangeSheet, type ChangeWhich } from "./server-change-sheet";
import { TooltipProvider } from "@/components/ui/tooltip";
import { type AppRow, listApps } from "@/lib/api";
import { navigate } from "@/lib/router";
import { checkin, logout } from "@/lib/session";
import { CREDENTIAL_CHOICES } from "@/lib/words";
import { VERDICT } from "@/test/drafts-fixture";

// Every Change sheet over the real save, session and API client, against a
// stand-in for strazad that keeps one server: what a save sends of the
// document the sheet read, what the sheet does when someone else published
// a change of the server while it was open, and when closing it asks.

vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn(), undo: vi.fn() } }));

const HEAD = { apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "tickets", description: "The tickets." }, server: { name: "tickets", version: "0" } };
const TOKEN = { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } };
const REMOTE = { ...HEAD, straza: { runtime: { kind: "remote", remote: { url: "https://tickets.example/mcp" } }, credential: TOKEN, exposure: { tools: ["*"] } } };
const TOOLS = [
  { name: "list", access: "read", description: "Lists the tickets.", request: { method: "GET", path: "/tickets" }, params: { tenant: { in: "query", type: "integer", fixed: 7 } } },
  { name: "open", access: "write", description: "Opens a ticket.", request: { method: "POST", path: "/tickets", encoding: "json" }, body: { type: "object", properties: { queue: { type: "integer", maximum: 9 } } } },
];
const REST = { ...HEAD, straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.tickets.example/v2", tools: TOOLS } }, credential: TOKEN, exposure: { tools: ["*"] } } };

// strazad is the one server the stand-in holds, with what it answers to a
// publish and every request it got. hold keeps a check of a draft open.
let strazad: { runtime: "remote" | "rest"; fingerprint: string | undefined; publish: [number, unknown]; hold?: Promise<void>; sent: { method: string; path: string; body: string }[] };
const MOVED = "The server tickets changed after you read it, so saving this would undo that change. Open it again and make your change on what is live now.";
const EMPTY = { ...VERDICT, draft: "", revision: 0, refused: [], risks: [], warnings: [], unchecked: [], passed: [], info: [], gains: [], needs: [], risk_digest: "" };

function answer(method: string, path: string, body: string): [number, string] {
  const json = (status: number, v: unknown): [number, string] => [status, JSON.stringify(v)];
  if (path === "/v1/checkin") return json(200, { session_token: "tok", user: "alice", admin_grants: "full" });
  if (path === "/version") return json(200, { version: "t", runtimes: ["remote", "command", "rest"] });
  if (path === "/v1/admin/apps" && method === "GET") {
    const { runtime, fingerprint } = strazad;
    return json(200, [{ id: "a-1", name: "tickets", runtime, status: "running", reached_by: [], offered: ["list", "open"], fingerprint, manifest: runtime === "rest" ? REST : REMOTE }]);
  }
  if (path === "/v1/admin/apps?dryRun=1") return json(200, { name: "tickets", runtime: strazad.runtime, credential: "static", tools: [] });
  if (path.endsWith("/publish")) return json(...strazad.publish);
  if (path.startsWith("/v1/admin/drafts") && method === "POST") {
    const items = (JSON.parse(body) as { items: { expected_base?: string }[] }).items;
    if (items.some((it) => it.expected_base && it.expected_base !== strazad.fingerprint)) return json(409, { error: MOVED });
    return path.endsWith("/check") ? json(200, { items: [], verdict: EMPTY }) : json(201, { draft: { id: "7", revision: 1, items: [] }, verdict: EMPTY });
  }
  if (path.startsWith("/v1/admin/drafts")) return json(200, { items: [], next_cursor: "" });
  return json(200, []);
}

// Page holds the sheet as the server page does: onClose takes it away, and
// the button opens it again.
function Page({ app, which }: { app: AppRow; which: ChangeWhich }) {
  const [card, setCard] = React.useState<ChangeWhich | null>(which);
  return (
    <TooltipProvider>
      <button type="button" onClick={() => setCard(which)}>Change</button>
      <ChangeSheet app={app} which={card} tools={["list", "open"]} upstreamTimeout={30} remoteRps={20} onClose={() => setCard(null)} onSaved={vi.fn()} />
    </TooltipProvider>
  );
}

async function open(which: ChangeWhich) {
  const app = (await listApps())[0] as AppRow;
  render(<Page app={app} which={which} />);
}
const ready = () => waitFor(() => expect(document.querySelector("[data-change-say]")).toBeNull());
const box = (name: string) => screen.getByRole("textbox", { name }) as HTMLInputElement;
const type = (field: () => HTMLInputElement, value: string) => () => { fireEvent.change(field(), { target: { value } }); };
const none = () => screen.getByRole("radio", { name: (CREDENTIAL_CHOICES.find((c) => c.kind === "none") as { label: string }).label }) as HTMLInputElement;
const picked = (radio: HTMLInputElement) => String(radio.checked || radio.getAttribute("aria-checked") === "true" || radio.getAttribute("data-state") === "checked");
const toolName = () => within(document.querySelector('[data-rest-tool="GET /tickets"]') as HTMLElement).getByRole("textbox", { name: "tool name" }) as HTMLInputElement;
const note = () => document.querySelector("[data-save-note]") as HTMLElement | null;
const posts = () => strazad.sent.filter((c) => c.method === "POST" && c.path.startsWith("/v1/admin/drafts"));

// Sheet is one sheet: its name, the document it opens on, the card, an edit
// a person makes in it, the value the field shows after, and what the sent
// document holds for the edit.
type Sheet = [name: string, runtime: "remote" | "rest", which: ChangeWhich, edit: () => void | Promise<void>, shows: () => string, value: string, sent: string];
const SHEETS: Sheet[] = [
  ["connection", "remote", "connection", type(() => box("Address"), "https://new.example/mcp"), () => box("Address").value, "https://new.example/mcp", "url: https://new.example/mcp"],
  ["server authentication", "remote", "credential", () => userEvent.click(none()), () => picked(none()), "true", "exposure:"],
  ["tools and limits", "remote", "settings", type(() => box("Description"), "Other words"), () => box("Description").value, "Other words", "description: Other words"],
  ["REST address", "rest", "connection", type(() => box("Base address"), "https://api.new.example"), () => box("Base address").value, "https://api.new.example", "baseUrl: https://api.new.example"],
  ["REST authentication", "rest", "credential", () => userEvent.click(none()), () => picked(none()), "true", "exposure:"],
  ["REST limits", "rest", "settings", type(() => box("Description"), "Other words"), () => box("Description").value, "Other words", "description: Other words"],
  ["REST tools", "rest", "tools", type(toolName, "list_tickets"), () => toolName().value, "list_tickets", "name: list_tickets"],
];

beforeEach(async () => {
  vi.clearAllMocks();
  sessionStorage.clear();
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const call = { method: init?.method || "GET", path: String(input), body: String(init?.body ?? "") };
    strazad.sent.push(call);
    if (call.path.endsWith("/drafts/check")) await strazad.hold;
    const [status, text] = answer(call.method, call.path, call.body);
    return new Response(text, { status, headers: { "Content-Type": "application/json" } });
  });
  strazad = { runtime: "remote", fingerprint: "fp-1", publish: [200, { draft: { id: "7", revision: 1, items: [] } }], sent: [] };
  await checkin("id-token");
});
afterEach(() => {
  vi.unstubAllGlobals();
  logout();
});

describe("a Change sheet and the server as it was read", () => {
  it.each(SHEETS)("%s: sends the fingerprint it read with the changed document", async (_name, runtime, which, edit, _shows, _value, sent) => {
    strazad.runtime = runtime;
    await open(which);
    await ready();
    await edit();
    fireEvent.click(screen.getByRole("button", { name: "Save draft" }));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("drafts", ["7"]));
    expect(posts().map((c) => c.path)).toEqual(["/v1/admin/drafts/check", "/v1/admin/drafts"]);
    for (const c of posts()) {
      const [item, ...more] = (JSON.parse(c.body) as { items: { kind: string; name: string; op: string; doc: string; expected_base: string }[] }).items;
      expect(more).toEqual([]);
      expect([item.kind, item.name, item.op, item.expected_base]).toEqual(["App", "tickets", "put", "fp-1"]);
      expect(item.doc).toContain(sent);
    }
  });

  it.each(SHEETS.flatMap((s) => (["Save draft", "Save and publish"].map((button): [string, string, Sheet] => [s[0], button, s]))))(
    "%s, %s: says that someone else changed the server, keeps what was typed and stores nothing", async (_name, button, [, runtime, which, edit, shows, value]) => {
      strazad.runtime = runtime;
      await open(which);
      await ready();
      await edit();
      strazad.fingerprint = "fp-2";
      fireEvent.click(screen.getByRole("button", { name: button }));
      await waitFor(() => expect(note()).not.toBeNull());
      expect(note()!.getAttribute("data-save-note")).toBe("refused");
      expect([...note()!.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["Nothing was saved.", MOVED]);
      expect(note()!.querySelector("button")).toBeNull();
      expect(shows()).toBe(value);
      expect(posts().map((c) => c.path)).toEqual(["/v1/admin/drafts/check"]);
      expect(navigate).not.toHaveBeenCalled();
      expect(document.querySelector("[data-change-sheet]")).not.toBeNull();
      // A second press compares the same read again, so it is refused again.
      await waitFor(() => expect((screen.getByRole("button", { name: button }) as HTMLButtonElement).disabled).toBe(false));
      fireEvent.click(screen.getByRole("button", { name: button }));
      await waitFor(() => expect(posts()).toHaveLength(2));
      expect(posts().every((c) => c.path === "/v1/admin/drafts/check")).toBe(true);
    });

  it.each<[string, string | undefined]>([["an empty one", ""], ["none, as an older strazad", undefined]])("sends no expected_base when the row carries %s", async (_name, fingerprint) => {
    strazad.fingerprint = fingerprint;
    await open("settings");
    await ready();
    fireEvent.change(box("Description"), { target: { value: "Other words" } });
    fireEvent.click(screen.getByRole("button", { name: "Save draft" }));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("drafts", ["7"]));
    for (const c of posts()) expect(c.body).not.toContain("expected_base");
  });
});

const sheet = () => document.querySelector("[data-change-sheet]");
const question = () => screen.queryByRole("alertdialog");
const answerWith = async (button: string) => userEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: button }));
const chip = () => document.querySelector("[data-dry-chip]")?.getAttribute("data-dry-chip") || "";
const accepted = () => waitFor(() => expect(chip()).toBe("ok"));
const describeAs = (value: string) => fireEvent.change(box("Description"), { target: { value } });

// WAYS is every way a person closes the sheet.
const WAYS: [string, () => Promise<void>][] = [
  ["Escape", async () => { await userEvent.keyboard("{Escape}"); }],
  ["a click beside it", () => userEvent.click(document.querySelector("[data-slot=sheet-overlay]") as HTMLElement)],
  ["the close button", () => userEvent.click(within(sheet() as HTMLElement).getByRole("button", { name: "Close" }))],
  ["Cancel", () => userEvent.click(within(sheet() as HTMLElement).getByRole("button", { name: "Cancel" }))],
];

describe("closing a Change sheet", () => {
  it.each(WAYS)("asks on %s before typed text is lost, keeps it, or closes", async (_way, leave) => {
    await open("settings");
    await ready();
    describeAs("Other words");
    await leave();
    const ask = await screen.findByRole("alertdialog");
    expect(within(ask).getByRole("heading", { name: "Close without saving?" })).toBeTruthy();
    expect(ask.textContent).toContain("Your changes are lost.");
    await answerWith("Keep editing");
    await waitFor(() => expect(question()).toBeNull());
    expect(box("Description").value).toBe("Other words");
    await leave();
    await answerWith("Discard changes");
    await waitFor(() => expect(sheet()).toBeNull());
    expect(posts()).toEqual([]);
    // The next opening starts from the live server and has nothing to lose.
    await userEvent.click(screen.getByRole("button", { name: "Change" }));
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
    expect(question()).toBeNull();
  });

  it.each(SHEETS)("%s: asks on Escape once a field changed", async (_name, runtime, which, edit, shows, value) => {
    strazad.runtime = runtime;
    await open(which);
    await ready();
    await edit();
    await userEvent.keyboard("{Escape}");
    await answerWith("Keep editing");
    await waitFor(() => expect(question()).toBeNull());
    expect(shows()).toBe(value);
  });

  it.each(SHEETS)("%s: closes on Escape at once when nothing was typed", async (_name, runtime, which) => {
    strazad.runtime = runtime;
    await open(which);
    await ready();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
    expect(question()).toBeNull();
  });

  it.each(WAYS)("closes on %s at once when the text is back to what is live", async (_way, leave) => {
    await open("settings");
    await ready();
    describeAs("Other words");
    describeAs("The tickets.");
    await leave();
    await waitFor(() => expect(sheet()).toBeNull());
    expect(question()).toBeNull();
  });

  it("asks when the typed text is one no save would take", async () => {
    await open("settings");
    await ready();
    fireEvent.change(box("Rate limit"), { target: { value: "fast" } });
    await userEvent.keyboard("{Escape}");
    expect(await screen.findByRole("alertdialog")).toBeTruthy();
    expect(sheet()).not.toBeNull();
  });

  it("asks after a save that was refused because someone else changed the server", async () => {
    await open("settings");
    await ready();
    describeAs("Other words");
    strazad.fingerprint = "fp-2";
    fireEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    await waitFor(() => expect(note()?.textContent).toContain(MOVED));
    await userEvent.keyboard("{Escape}");
    await answerWith("Keep editing");
    await waitFor(() => expect(question()).toBeNull());
    expect([box("Description").value, note()?.textContent]).toEqual(["Other words", "Nothing was saved." + MOVED]);
  });

  it("closes at once while a draft holds the change, and asks again after the next edit", async () => {
    strazad.publish = [403, { error: "You cannot publish draft 7: a person has to." }];
    await open("settings");
    await ready();
    const wait = async () => {
      fireEvent.click(screen.getByRole("button", { name: "Save and publish" }));
      await waitFor(() => expect(note()?.getAttribute("data-save-note")).toBe("waits"));
    };
    describeAs("Other words");
    await wait();
    describeAs("More words");
    await waitFor(() => expect(note()).toBeNull());
    await userEvent.keyboard("{Escape}");
    await answerWith("Discard changes");
    await waitFor(() => expect(sheet()).toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Change" }));
    await ready();
    describeAs("Other words");
    await wait();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
    expect(question()).toBeNull();
  });

  it("closes with no question once the change is published", async () => {
    await open("settings");
    await ready();
    describeAs("Other words");
    fireEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    await waitFor(() => expect(sheet()).toBeNull());
    expect(question()).toBeNull();
  });

  it("neither closes nor asks while a save is under way", async () => {
    let go = () => {};
    strazad.hold = new Promise<void>((done) => { go = done; });
    await open("settings");
    await ready();
    describeAs("Other words");
    fireEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    await waitFor(() => expect((screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(true));
    await userEvent.keyboard("{Escape}");
    expect(sheet()).not.toBeNull();
    expect(question()).toBeNull();
    go();
    await waitFor(() => expect(sheet()).toBeNull());
  });
});

describe("the chip of the check beside a refused save", () => {
  it.each(["Save draft", "Save and publish"])("%s: goes with the refusal and stays away while the sheet says nothing was saved", async (button) => {
    await open("settings");
    await ready();
    describeAs("Other words");
    await accepted();
    strazad.fingerprint = "fp-2";
    fireEvent.click(screen.getByRole("button", { name: button }));
    await waitFor(() => expect(note()?.textContent).toContain("Nothing was saved."));
    expect(chip()).toBe("");
    // An edit is checked again, and the refused save stands until the next one.
    const checks = () => strazad.sent.filter((c) => c.path === "/v1/admin/apps?dryRun=1").length;
    const before = checks();
    describeAs("More words");
    await waitFor(() => expect(chip()).toBe("pending"));
    await waitFor(() => expect(checks()).toBe(before + 1));
    await waitFor(() => expect(chip()).toBe(""));
    expect(note()?.textContent).toContain("Nothing was saved.");
  });
});
