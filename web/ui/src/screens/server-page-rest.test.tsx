import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ServerPage } from "./server-page";
import type { ChangeSheetProps } from "@/components/server-change-sheet";
import { TooltipProvider } from "@/components/ui/tooltip";
import { type AppRow, type ManifestDoc, type ToolRow, catalogPreview, disableApp, enableApp, getConfig, listApps, listAudit, listBindings, listChanges, listRoles, listSecrets, listTools, listUsers } from "@/lib/api";
import { adminAreas } from "@/lib/session";
import { notify } from "@/lib/notify";

// A REST API server's page beside the page's own suite: what its Overview
// and its Tools tab show, the Change doors it holds back, and the words of
// Pause and Enable, each against the kinds that keep their own.

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApps: vi.fn(), listTools: vi.fn(), listBindings: vi.fn(), listAudit: vi.fn(), listChanges: vi.fn(), listSecrets: vi.fn(), listRoles: vi.fn(), listUsers: vi.fn(),
  catalogPreview: vi.fn(), getConfig: vi.fn(), enableApp: vi.fn(), disableApp: vi.fn(),
}));
vi.mock("@/lib/session", () => {
  const adminAreas = vi.fn<() => Record<string, true> | null>();
  // An area these suites name is one the session may write too.
  const mayWrite = (area: string) => { const areas = adminAreas(); return areas === null || !!areas[area]; };
  return { adminAreas, mayWrite, mayChange: (row?: { may_change?: boolean }) => mayWrite("apps") || !!row?.may_change };
});
vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("@/components/origin-line", () => ({ OriginLine: () => null }));
vi.mock("@/components/server-change-sheet", () => ({
  ChangeSheet: ({ which }: ChangeSheetProps) => <div data-change-sheet={which} />,
}));

const NOW = Date.now();
const iso = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString();
const BASE = "https://api.invoicely.example/v2";
const BEARER = { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } };

const restDoc = (headers?: { name: string; value: string }[]): ManifestDoc => ({
  apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "invoices" }, server: { name: "invoices", version: "0" },
  straza: {
    runtime: { kind: "rest", rest: { baseUrl: BASE, ...(headers ? { headers } : {}), tools: [
      { name: "invoices_list", access: "read", description: "Lists the invoices", request: { method: "GET", path: "/invoices" } },
      { name: "invoice_send", access: "write", description: "Sends one invoice", request: { method: "POST", path: "/invoices/{invoiceId}/send" } },
      { name: "invoice_delete", access: "destructive", description: "Deletes one invoice", request: { method: "DELETE", path: "/invoices/{invoiceId}" } },
    ] } },
    credential: BEARER,
  },
});
const NAMES = ["invoices_list", "invoice_send", "invoice_delete"];
const server = (id: string, name: string, runtime: string, manifest: ManifestDoc | undefined, extra: Partial<AppRow> = {}): AppRow => ({
  id, name, runtime, version: "0", status: "running", detail: "", tools: NAMES, offered: NAMES, reached_by: [], last_probe_at: iso(5), status_since: iso(600), url: BASE,
  ...(manifest ? { manifest } : {}), ...extra,
});
const remoteDoc: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "notes" }, server: { name: "notes", version: "0" },
  straza: { runtime: { kind: "remote", remote: { url: "https://notes.example/mcp" } }, credential: BEARER, exposure: { tools: ["*"] } },
};
const commandDoc: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "files" }, server: { name: "files", version: "0" },
  straza: { runtime: { kind: "command", command: { exec: "/usr/local/bin/files" } }, exposure: { tools: ["*"] } },
};
const APPS: AppRow[] = [
  server("app-r", "invoices", "rest", restDoc([{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "[REDACTED]" }])),
  server("app-bare", "billing", "rest", restDoc()),
  server("app-n", "notes", "remote", remoteDoc, { url: "https://notes.example/mcp" }),
  server("app-c", "files", "command", commandDoc, { url: undefined }),
  server("app-rp", "ledger", "rest", restDoc(), { status: "stopped", paused: true }),
  server("app-cp", "sleeper", "command", commandDoc, { status: "stopped", paused: true, url: undefined }),
  server("app-r0", "empty-api", "rest", restDoc(), { status: "degraded", detail: "the document of empty-api cannot be run", tools: [], offered: [] }),
  server("app-n0", "flaky", "remote", remoteDoc, { status: "degraded", detail: "dial tcp: connection refused", tools: [], offered: [], url: "http://flaky:3001/mcp" }),
  server("app-rx", "receipts", "rest", { ...restDoc(), straza: { ...restDoc().straza, exposure: { tools: ["invoices_list", "invoice_*"] } } }),
];
const toolRows = (app: AppRow): ToolRow[] => (app.tools || []).map((n, i) => ({ id: app.id + i, app: app.name, app_id: app.id, name: n, description: "Does " + n }));

const banner = () => document.querySelector("[data-server-status]") as HTMLElement;
const mount = (id: string, tab?: string) => render(<TooltipProvider><ServerPage id={id} tab={tab} /></TooltipProvider>);
const opened = async (id: string, tab?: string) => {
  const page = mount(id, tab);
  await screen.findByRole("heading", { level: 1 });
  await waitFor(() => expect(banner()).not.toBeNull());
  return page;
};
const card = (name: string) => screen.getByRole("region", { name });
// facts reads a card's rows as label and text, in order.
const facts = (el: HTMLElement) => [...el.querySelectorAll("dt")].map((d) => [d.textContent, d.nextElementSibling?.textContent]);
const head = () => within(document.querySelector("[data-page-head]") as HTMLElement);

describe("the page of a REST API server", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(listApps).mockResolvedValue(APPS);
    vi.mocked(listTools).mockResolvedValue(APPS.flatMap(toolRows));
    vi.mocked(listBindings).mockResolvedValue([]);
    vi.mocked(listAudit).mockResolvedValue([]);
    vi.mocked(listChanges).mockResolvedValue({ changes: [] });
    vi.mocked(listSecrets).mockResolvedValue([{ id: "s1", scope: "app", role: "", fingerprint: "3f9a1c07", set_at: iso(900) }]);
    vi.mocked(listRoles).mockResolvedValue([]);
    vi.mocked(listUsers).mockResolvedValue({ items: [], next_cursor: "" });
    vi.mocked(catalogPreview).mockResolvedValue({ entries: [] });
    vi.mocked(getConfig).mockResolvedValue({ apps: { default_remote_rps: 20, upstream_timeout_seconds: 30 } });
    vi.mocked(adminAreas).mockReturnValue(null);
  });

  it("shows how Straza reaches the API: the long words, the base address with Copy, each fixed header and the version", async () => {
    await opened("app-r");
    const conn = card("Connection");
    expect(facts(conn)).toEqual([
      ["Transport", "A REST API Straza calls itself, with one request for each tool"],
      ["Base address", BASE + "Copy"],
      ["Fixed headers", "Accept-Version: 2024-10X-Tenant: [REDACTED]"],
      ["Version", "Not recorded."],
    ]);
    expect([...conn.querySelectorAll("[data-fixed-header]")].map((h) => h.textContent)).toEqual(["Accept-Version: 2024-10", "X-Tenant: [REDACTED]"]);
    expect(within(conn).getByRole("button", { name: "Copy the address" })).toBeTruthy();
  });

  it("says None. for a REST API server with no fixed header", async () => {
    await opened("app-bare");
    expect(facts(card("Connection"))).toContainEqual(["Fixed headers", "None."]);
  });

  // A REST API server's Connection card changes its base address, its
  // Server authentication card its credential and its Tools tab its tools.
  // Settings and the stored secret's doors stay.
  const DOORS: [string, string, string[], string[], boolean][] = [
    ["rest", "app-r", ["Change address and headers", "Change server authentication", "Change tools and limits"], ["Change", "Set it again", "Remove", "Add for a role"], true],
    ["remote", "app-n", ["Change connection", "Change server authentication", "Change tools and limits"], ["Change", "Set it again", "Remove", "Add for a role"], true],
    ["command", "app-c", ["Change connection", "Change server authentication", "Change tools and limits"], ["Change", "Set it again", "Remove"], true],
  ];
  const doorNames = () => screen.getAllByRole("button", { name: /^Change / }).map((b) => b.getAttribute("aria-label") || b.textContent);
  it.each(DOORS)("offers the Change doors a %s server may use", async (_, id, changes, secrets, tools) => {
    vi.mocked(listApps).mockResolvedValue(APPS.map((a) => ({ ...a, reached_by: ["readers"] })));
    const page = await opened(id);
    await waitFor(() => expect(card("Server authentication").textContent).toContain("3f9a1c07…"));
    expect(doorNames()).toEqual(changes);
    expect(within(card("Server authentication")).getAllByRole("button").filter((b) => !b.hasAttribute("data-help")).map((b) => b.textContent)).toEqual(secrets);
    expect(document.querySelector("[data-held-door]")).toBeNull();
    page.unmount();
    await opened(id, "tools");
    await waitFor(() => expect(document.querySelector("[data-server-tools] tbody tr")).not.toBeNull());
    expect(!!screen.queryByRole("button", { name: "Change tools" })).toBe(tools);
  });

  it.each<[string, string, ChangeSheetProps["which"]]>([
    ["Change address and headers", "overview", "connection"],
    ["Change server authentication", "overview", "credential"],
    ["Change tools", "tools", "tools"],
  ])("opens the sheet of a REST API server's %s", async (name, tab, which) => {
    await opened("app-r", tab);
    await userEvent.click(await screen.findByRole("button", { name }));
    await waitFor(() => expect(document.querySelector("[data-change-sheet]")?.getAttribute("data-change-sheet")).toBe(which));
  });

  // strazad refuses a change under straza.runtime.rest to a person who is
  // only the server's own admin, so the address and tools doors are not
  // offered to them, and their place says who changes them. A change of
  // straza.credential between none and one shared secret is theirs.
  const HELD = "Only a global admin changes the address, the fixed headers or the tools of a REST API server.";
  // ownAdmin seats the server's own admin, whose rows strazad marks as
  // ones they may change.
  const ownAdmin = () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listApps).mockResolvedValue(APPS.map((a) => ({ ...a, may_change: true })));
  };
  it("holds the address and tools doors of a REST API server for its own admin, and says who changes them", async () => {
    ownAdmin();
    const page = await opened("app-r");
    expect(doorNames()).toEqual(["Change server authentication", "Change tools and limits"]);
    expect(within(card("Connection")).getByText(HELD).getAttribute("data-held-door")).not.toBeNull();
    expect(within(card("Server authentication")).queryByText(HELD)).toBeNull();
    page.unmount();
    await opened("app-r", "tools");
    await waitFor(() => expect(document.querySelector("[data-server-tools] tbody tr")).not.toBeNull());
    expect(screen.queryByRole("button", { name: "Change tools" })).toBeNull();
    expect(screen.getAllByText(HELD)).toHaveLength(1);
    expect(within(document.querySelector("[data-tools-head]") as HTMLElement).getByText(HELD)).toBeTruthy();
  });

  it.each<[string, string]>([
    ["remote", "app-n"],
    ["command", "app-c"],
  ])("keeps the doors of a %s server for its own admin, with no REST line", async (_, id) => {
    ownAdmin();
    await opened(id);
    expect(doorNames()).toEqual(["Change connection", "Change server authentication", "Change tools and limits"]);
    expect(screen.queryByText(HELD)).toBeNull();
  });

  it("offers no door and no REST line for a REST API server without a stored manifest", async () => {
    vi.mocked(listApps).mockResolvedValue([server("app-x", "bare", "rest", undefined)]);
    vi.mocked(adminAreas).mockReturnValue({});
    await opened("app-x");
    expect(screen.queryAllByRole("button", { name: /^Change / })).toEqual([]);
    expect(screen.queryByText(HELD)).toBeNull();
  });

  // The Settings card of a REST API server names the rate it gets, and its
  // exposure only when its document narrows it, since strazad offers every
  // runtime's tools through straza.exposure.tools.
  const SETTINGS: [string, string, string[][]][] = [
    ["rest", "app-r", [["Description", "None."], ["Rate limit", "20 calls per second, per session, the default."], ["Per-call timeout", "30 s per call, the server-wide default."]]],
    ["narrowed rest", "app-rx", [["Description", "None."], ["Tools exposed", "Only invoices_list, invoice_*."], ["Rate limit", "20 calls per second, per session, the default."], ["Per-call timeout", "30 s per call, the server-wide default."]]],
    ["remote", "app-n", [["Description", "None."], ["Tools exposed", "All tools, including ones it adds later."], ["Rate limit", "20 calls per second, per session, the default."], ["Per-call timeout", "30 s per call, the server-wide default."]]],
    ["command", "app-c", [["Description", "None."], ["Tools exposed", "All tools, including ones it adds later."], ["Rate limit", "Not limited."], ["Per-call timeout", "30 s per call, the server-wide default."]]],
  ];
  it.each(SETTINGS)("shows the tools and limits of a %s server", async (_, id, rows) => {
    await opened(id);
    await waitFor(() => expect(facts(card("Tools and limits"))).toEqual(rows));
  });

  const UNREAD: [string, string, string][] = [
    ["rest", "app-r", "The default for a REST API server."],
    ["remote", "app-n", "The default for a remote server."],
  ];
  it.each(UNREAD)("names the rate of a %s server without a number when the config is not readable", async (_, id, words) => {
    vi.mocked(getConfig).mockRejectedValue(Object.assign(new Error("forbidden"), { status: 403 }));
    await opened(id);
    await waitFor(() => expect(Object.fromEntries(facts(card("Tools and limits")))["Rate limit"]).toBe(words));
  });

  // A REST API server's Manifest tab names its Tools tab and its Change
  // doors on Overview.
  const PATHS: [string, string, string | null][] = [
    ["rest", "app-r", "To change the tools, open the Tools tab. To change the address, the fixed headers or the credential, use the Change buttons on Overview."],
    ["remote", "app-n", "To change it, use the Change buttons on Overview. strazactl apps install -f notes.yaml does the same from a file you keep."],
  ];
  it.each(PATHS)("names the way to change a %s server under its manifest", async (_, id, line) => {
    await opened(id, "manifest");
    expect(screen.getByText("app.yaml")).toBeTruthy();
    expect(document.querySelector("[data-change-path]")?.textContent ?? null).toBe(line);
  });

  it("names no way under a REST API server without a stored manifest, whose Overview has no Change door", async () => {
    vi.mocked(listApps).mockResolvedValue([server("app-x", "bare", "rest", undefined)]);
    await opened("app-x", "manifest");
    expect(screen.getByText("app.yaml")).toBeTruthy();
    expect(document.querySelector("[data-change-path]")).toBeNull();
  });

  it("adds Access and Request from the document to a REST API server's tools, and no exposure line", async () => {
    await opened("app-r", "tools");
    const table = await waitFor(() => { const t = document.querySelector("[data-server-tools]") as HTMLElement; expect(t.querySelectorAll("tbody tr").length).toBe(3); return t; });
    expect([...table.querySelectorAll("th")].map((h) => h.textContent)).toEqual(["Tool", "What it does", "Access", "Request", "Reached by", "Policy"]);
    const row = (name: string) => [...table.querySelectorAll("tbody tr")].find((r) => r.querySelector("td")?.textContent === name) as HTMLElement;
    const cells = (name: string) => [...row(name).querySelectorAll("td")];
    expect(cells("invoice_send")[2].textContent).toBe("write");
    expect(cells("invoice_send")[2].querySelector("[data-access]")?.getAttribute("data-access")).toBe("write");
    expect(cells("invoice_delete")[2].textContent).toBe("destructive");
    expect(cells("invoices_list")[2].textContent).toBe("read");
    const request = cells("invoice_send")[3].querySelector("[data-request]") as HTMLElement;
    expect(request.textContent).toBe("POST /invoices/{invoiceId}/send");
    expect(request.className).toContain("font-mono");
    expect(cells("invoices_list")[3].textContent).toBe("GET /invoices");
    expect(document.body.textContent).not.toContain("is exposed");
    expect(document.querySelector("[data-tools-head]")?.textContent).toBe("Change tools");
  });

  it("shows under a tool's request that it sends a file, with the types and the limit of its document", async () => {
    const doc = restDoc();
    const body = { type: "string", "x-straza-file": { types: ["application/pdf", "text/csv"], maxBytes: 20_000_000 } };
    const tools = (doc.straza?.runtime?.rest?.tools || []).map((t) => (t.name === "invoice_send" ? { ...t, body } : t));
    vi.mocked(listApps).mockResolvedValue([server("app-f", "invoices", "rest", { ...doc, straza: { ...doc.straza, runtime: { kind: "rest", rest: { baseUrl: BASE, tools } } } })]);
    await opened("app-f", "tools");
    await waitFor(() => expect(document.querySelectorAll("[data-server-tools] tbody tr").length).toBe(3));
    const cell = document.querySelector("[data-file-pills]") as HTMLElement;
    expect(document.querySelectorAll("[data-file-pills]")).toHaveLength(1);
    expect(cell.closest("td")?.textContent).toBe("POST /invoices/{invoiceId}/sendsends a fileapplication/pdftext/csvat most 20 MB");
    expect(within(cell).getByRole("button", { name: "Help: sends a file" })).toBeTruthy();
  });

  it("shows the hosts as the request of a tool that sends a file to an address", async () => {
    const doc = restDoc();
    const request = { method: "PUT", encoding: "raw", address: { hosts: ["*.blobstore.apple.com", "uploads.example.com"], from: { invoices_list: "data.url" } } };
    const tools = (doc.straza?.runtime?.rest?.tools || []).map((t) => (t.name === "invoice_send" ? { ...t, request } : t));
    vi.mocked(listApps).mockResolvedValue([server("app-f", "invoices", "rest", { ...doc, straza: { ...doc.straza, runtime: { kind: "rest", rest: { baseUrl: BASE, tools } } } })]);
    await opened("app-f", "tools");
    await waitFor(() => expect([...document.querySelectorAll("[data-request]")].map((r) => r.textContent)).toEqual([
      "GET /invoices", "PUT an address at *.blobstore.apple.com, uploads.example.com", "DELETE /invoices/{invoiceId}",
    ]));
  });

  // A REST API server's tools are its document, so What it does comes from
  // the document's tool, also for its own admin, whom the tools list
  // refuses. A tool the document does not hold, and a tool of another kind,
  // takes the tools list's description.
  const refused = Object.assign(new Error("forbidden"), { status: 403 });
  const DOC_SAYS = { invoices_list: "Lists the invoices", invoice_send: "Sends one invoice", invoice_delete: "Deletes one invoice" };
  const LIST_SAYS = { invoices_list: "Does invoices_list", invoice_send: "Does invoice_send", invoice_delete: "Does invoice_delete" };
  const UNSAID = { invoices_list: "", invoice_send: "", invoice_delete: "" };
  const withVoid = server("app-rv", "invoices", "rest", restDoc(), { tools: [...NAMES, "invoice_void"], offered: [...NAMES, "invoice_void"] });
  const DESCRIBED: [string, AppRow, boolean, Record<string, string>][] = [
    ["a REST API server whose tools list was refused", APPS[0], false, DOC_SAYS],
    ["a REST API server whose tools list answered", APPS[0], true, DOC_SAYS],
    ["a REST API tool the document does not hold, from the tools list", withVoid, true, { ...DOC_SAYS, invoice_void: "Does invoice_void" }],
    ["a REST API tool the document does not hold, with the tools list refused", withVoid, false, { ...DOC_SAYS, invoice_void: "" }],
    ["a remote server, from the tools list", APPS[2], true, LIST_SAYS],
    ["a remote server whose tools list was refused", APPS[2], false, UNSAID],
  ];
  it.each(DESCRIBED)("says what each tool does on %s", async (_case, app, listed, want) => {
    vi.mocked(listApps).mockResolvedValue([app]);
    if (listed) vi.mocked(listTools).mockResolvedValue(toolRows(app));
    else {
      vi.mocked(listTools).mockRejectedValue(refused);
      vi.mocked(adminAreas).mockReturnValue({});
    }
    await opened(app.id, "tools");
    const table = await waitFor(() => { const t = document.querySelector("[data-server-tools]") as HTMLElement; expect(t.querySelectorAll("tbody tr").length).toBe(Object.keys(want).length); return t; });
    const said = Object.fromEntries([...table.querySelectorAll("tbody tr")].map((r) => [r.children[0].textContent, r.children[1].textContent]));
    expect(said).toEqual(want);
  });

  it("shows a REST API tool's description from the document as text only", async () => {
    const evil = "<img src=x onerror=alert(1)>";
    const doc = restDoc();
    const tools = (doc.straza?.runtime?.rest?.tools || []).map((t) => (t.name === "invoice_send" ? { ...t, description: evil } : t));
    const app = server("app-re", "invoices", "rest", { ...doc, straza: { ...doc.straza, runtime: { kind: "rest", rest: { baseUrl: BASE, tools } } } });
    vi.mocked(listApps).mockResolvedValue([app]);
    vi.mocked(listTools).mockRejectedValue(refused);
    vi.mocked(adminAreas).mockReturnValue({});
    await opened(app.id, "tools");
    const table = await waitFor(() => { const t = document.querySelector("[data-server-tools]") as HTMLElement; expect(t.querySelectorAll("tbody tr").length).toBe(3); return t; });
    const send = [...table.querySelectorAll("tbody tr")].find((r) => r.children[0].textContent === "invoice_send") as HTMLElement;
    expect(send.children[1].textContent).toBe(evil);
    expect(document.querySelector("img")).toBeNull();
  });

  it("keeps the four columns and the exposure line of a remote server's tools", async () => {
    await opened("app-n", "tools");
    const table = await waitFor(() => { const t = document.querySelector("[data-server-tools]") as HTMLElement; expect(t.querySelectorAll("tbody tr").length).toBe(3); return t; });
    expect([...table.querySelectorAll("th")].map((h) => h.textContent)).toEqual(["Tool", "What it does", "Reached by", "Policy"]);
    expect(table.querySelector("[data-access], [data-request]")).toBeNull();
    expect(screen.getByText("Every tool the server lists is exposed.")).toBeTruthy();
  });

  const EMPTY: [string, string, string, number][] = [
    ["rest", "app-r0", "No tools are loaded. The state on Overview says why.", 6],
    ["remote", "app-n0", "No tool is known yet, because the server is degraded, Straza could not reach http://flaky:3001/mcp (connection refused). Recheck once it answers.", 4],
  ];
  it.each(EMPTY)("says why a %s server's tools table is empty, across every column", async (_, id, words, span) => {
    vi.mocked(listTools).mockResolvedValue([]);
    await opened(id, "tools");
    const cell = await screen.findByText(words);
    expect(cell.getAttribute("colspan")).toBe(String(span));
  });

  const PAUSES: [string, string, string, string][] = [
    ["rest", "app-r", "invoices", "Its tools leave every session's list and new calls are denied until you enable it. Straza sends no new request to the API while it is paused."],
    ["remote", "app-n", "notes", "Its tools leave every session's list and calls are denied until you enable it. Straza stops its process. A remote server keeps running on its own host."],
    ["command", "app-c", "files", "Its tools leave every session's list and calls are denied until you enable it. Straza stops its process. A remote server keeps running on its own host."],
  ];
  it.each(PAUSES)("says what Pause does to a %s server", async (_, id, name, words) => {
    await opened(id);
    await userEvent.click(head().getByRole("button", { name: "Pause" }));
    const d = await screen.findByRole("alertdialog");
    expect(within(d).getByRole("heading").textContent).toBe("Pause " + name + "?");
    expect(d.querySelector("p")?.textContent).toBe(words);
    expect(disableApp).not.toHaveBeenCalled();
  });

  const ENABLES: [string, string, string][] = [
    ["rest", "app-rp", "ledger is enabled. Straza loads its tools now and sends no request to the API."],
    ["command", "app-cp", "sleeper is enabled. Straza starts it and checks it now."],
  ];
  it.each(ENABLES)("says what Enable does to a %s server", async (_, id, toast) => {
    vi.mocked(enableApp).mockResolvedValue({} as never);
    await opened(id);
    await userEvent.click(head().getByRole("button", { name: "Enable" }));
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith(toast));
  });
});
