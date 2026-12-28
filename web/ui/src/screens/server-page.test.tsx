import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ServerPage } from "./server-page";
import type { ChangeSheetProps } from "@/components/server-change-sheet";
import type { DraftSaveOptions } from "@/components/use-draft-save";
import type { SaveItem } from "@/lib/draft-save";
import type { DraftPublished } from "@/lib/api";
import { OUTAGE_SAID, STORED_SAID, outageError, storedError } from "@/test/stored-fixture";
import { TooltipProvider } from "@/components/ui/tooltip";
import { appLogs, appObjects, catalogPreview, disableApp, draftAppObjects, enableApp, getConfig, listApps, listAudit, listBindings, listChanges, listRoles, listSecrets, listTools, listUsers, recheckApp, removeApp, removeSecret, setListingCredential, setSecret } from "@/lib/api";
import { publishDraft } from "@/lib/drafts-api";
import { navigate, pathFor } from "@/lib/router";
import { adminAreas } from "@/lib/session";
import { notify } from "@/lib/notify";
import { POLICY_NOT_READABLE, REACH_NOT_READABLE } from "@/lib/server-words";

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApps: vi.fn(), listTools: vi.fn(), listBindings: vi.fn(), listAudit: vi.fn(), listChanges: vi.fn(), listSecrets: vi.fn(), listRoles: vi.fn(), listUsers: vi.fn(),
  catalogPreview: vi.fn(), recheckApp: vi.fn(), enableApp: vi.fn(), disableApp: vi.fn(), removeApp: vi.fn(), setSecret: vi.fn(), removeSecret: vi.fn(), appLogs: vi.fn(),
  getConfig: vi.fn(), appObjects: vi.fn(), draftAppObjects: vi.fn(), setListingCredential: vi.fn(),
}));
vi.mock("@/lib/drafts-api", async (orig) => ({ ...(await orig<typeof import("@/lib/drafts-api")>()), publishDraft: vi.fn() }));
// The session's standing tells a server outside the list from one that
// does not exist: null is a full grant.
vi.mock("@/lib/session", () => {
  const adminAreas = vi.fn<() => Record<string, true> | null>();
  // An area these suites name is one the session may write too.
  const mayWrite = (area: string) => { const areas = adminAreas(); return areas === null || !!areas[area]; };
  return { adminAreas, mayWrite, mayChange: (row?: { may_change?: boolean }) => mayWrite("apps") || !!row?.may_change };
});
vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
// The Change sheet is its own lazy module; the page suite stands it in with
// the props it was handed, so it tests the opening, closing and reload alone.
vi.mock("@/components/server-change-sheet", () => ({
  ChangeSheet: ({ app, which, tools, upstreamTimeout, remoteRps, onClose, onSaved }: ChangeSheetProps) => (
    <div data-change-sheet={which}>
      {"Change " + which + " of " + app.name + ", tools " + tools.join(",") + ", timeout " + upstreamTimeout + ", rate " + remoteRps}
      <button type="button" onClick={onClose}>Close the sheet</button>
      <button type="button" onClick={() => onSaved()}>Save the sheet</button>
    </div>
  ),
}));

// The objects tab is its own lazy module with its own suite; here it stands
// in with the props it was handed, so this suite pins the tab wiring alone.
vi.mock("@/components/server-objects", () => ({
  ServerObjects: ({ app, roles }: { app: { name: string }; roles: { name: string }[] }) => <div data-objects-stub={app.name}>{roles.map((r) => r.name).join(",")}</div>,
}));

// The origin line reads the drafts list and has its own suite.
vi.mock("@/components/origin-line", () => ({ OriginLine: ({ object, file }: { object: string; file?: string }) => <div data-origin-stub={object} data-file={file || ""} /> }));
// Remove server runs the shared saves, whose own suite pins the flow; here
// they stand in so this suite pins the removal the page hands them.
const save = vi.hoisted(() => ({
  opts: null as DraftSaveOptions | null,
  draft: vi.fn<(items: SaveItem[]) => Promise<void>>(), publish: vi.fn<(items: SaveItem[]) => Promise<void>>(),
}));
vi.mock("@/components/use-draft-save", async (orig) => ({
  ...(await orig<typeof import("@/components/use-draft-save")>()),
  useDraftSave: (o: DraftSaveOptions) => { save.opts = o; return { busy: null, note: null, saveDraft: save.draft, saveAndPublish: save.publish, dialog: null }; },
}));

// jsdom has no pointer capture; the Radix Select trigger asks for it.
Element.prototype.hasPointerCapture ??= () => false;
Element.prototype.setPointerCapture ??= () => {};
Element.prototype.releasePointerCapture ??= () => {};

const NOW = Date.now();
const iso = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString();
const apiError = (status: number, message: string, unreachable = false) => Object.assign(new Error(message), { status, unreachable });

const manifestOf = (name: string, url: string, credential: unknown, description?: string) => ({
  apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name, ...(description ? { description } : {}) }, server: { name, version: "0" },
  straza: { runtime: { kind: "remote", remote: { url } }, ...(credential ? { credential } : {}), exposure: { tools: ["*"] } },
});
const callerApp = (id: string, name: string, credential: unknown) => ({
  id, name, runtime: "remote", version: "0", status: "running", detail: "", tools: ["a", "b"], reached_by: [], last_probe_at: iso(3), url: "https://" + name + ".example/mcp",
  manifest: manifestOf(name, "https://" + name + ".example/mcp", credential),
});

const scout = {
  id: "app-9", name: "scout-tools", runtime: "remote", version: "0", status: "running", detail: "", tools: ["echo", "get-sum", "get-env"], offered: ["echo", "get-sum", "get-env", "get-time"], reached_by: ["scout-role"],
  last_probe_at: iso(12), status_since: iso(3600), url: "http://demo-tools:3001/mcp",
  manifest: manifestOf("scout-tools", "http://demo-tools:3001/mcp", { kind: "static", inject: { as: "header", name: "X-Demo-Key", template: "{{secret}}" } }, "Docs walk copy of the demo MCP server, with a header credential"),
};
const apps = [
  scout,
  { id: "app-2", name: "legacy-app", runtime: "command", version: "1.0", status: "running", detail: "", tools: ["ping"], reached_by: [], last_probe_at: iso(3) },
  { id: "app-3", name: "flaky", runtime: "remote", status: "degraded", detail: "dial tcp: connection refused", tools: [], reached_by: ["dev"], last_probe_at: iso(20), status_since: iso(720), url: "http://flaky:3001/mcp" },
  { id: "app-4", name: "sleeper", runtime: "command", status: "stopped", detail: "", tools: ["a"], reached_by: [], paused: true, last_probe_at: iso(30), status_since: iso(3600 * 18) },
  callerApp("app-5", "github", { kind: "token", agents: "sponsor", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }),
  callerApp("app-6", "github-shared", { kind: "token", agents: "shared", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }),
  callerApp("app-7", "midpoint", { kind: "oauth", agents: "own", oauth: { provider: "keycloak" }, inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }),
  callerApp("app-8", "open-tools", { kind: "none" }),
  { ...callerApp("app-10", "midpoint-file", { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }), file: "/etc/straza/apps/midpoint-file.app.yaml" },
];
// pinning answers a server row whose manifest pins the objects block given.
const pinning = (objects: Record<string, unknown>) => {
  const row = callerApp("app-13", "ghapp", { kind: "none" });
  return { ...row, manifest: { ...row.manifest, straza: { ...row.manifest.straza, objects } } };
};
const tools = [
  { id: "t1", app: "scout-tools", app_id: "app-9", name: "echo", description: "Echoes back the input string" },
  { id: "t2", app: "scout-tools", app_id: "app-9", name: "get-sum", description: "Returns the sum of two numbers" },
  { id: "t3", app: "scout-tools", app_id: "app-9", name: "get-env", description: "Returns all environment variables" },
];
const bindings = [{ id: "b9", app: "scout-tools", role: "scout-role", tools: ["echo", "get-sum"] }, { id: "b3", app: "flaky", role: "dev" }];
const ce = (type: string, secondsAgo: number, data: Record<string, unknown>) => JSON.stringify({ specversion: "1.0", type, time: iso(secondsAgo), data });
// data.user is an id; the list row carries the username the server resolved.
const mcpRows = [
  { seq: 13, username: "sam", ce: ce("straza.audit.mcp", 30, { app: "", user: "u-0193-sam", toolName: "scout-tools-old__echo", effect: "deny" }) },
  { seq: 12, username: "sam", ce: ce("straza.audit.mcp", 60, { app: "scout-tools-old", user: "u-0193-sam", toolName: "echo", effect: "allow" }) },
  { seq: 11, username: "joe", ce: ce("straza.audit.mcp", 300, { app: "scout-tools", user: "u-0192-joe", toolName: "get-sum", effect: "allow" }) },
];
let secrets: Record<string, unknown[]>;

const head = () => within(document.querySelector("[data-page-head]") as HTMLElement);
const credCard = () => screen.getByRole("region", { name: "Server authentication" });
// credOf waits for the Credential card to read the stored rows, then
// returns it; dd reads one of its rows by label, buttons included.
const credOf = async (text: string) => waitFor(() => { const el = credCard(); expect(el.textContent).toContain(text); return el; });
const dd = (el: HTMLElement, label: string) => [...el.querySelectorAll("dt")].find((d) => d.textContent === label)?.nextElementSibling?.textContent || "";
const headButtons = () => head().getAllByRole("button").map((b) => b.textContent?.trim());
const banner = () => document.querySelector("[data-server-status]") as HTMLElement;
// policy reads the Policy cell of one Tools row: each chip as its tone and
// its word, and each muted line under a chip.
const policy = (row: HTMLElement) => {
  const cell = row.querySelectorAll("td")[3];
  return {
    chips: [...cell.querySelectorAll("[data-tone]")].map((c) => c.getAttribute("data-tone") + " " + c.textContent),
    lines: [...cell.querySelectorAll("[data-policy-sets]")].map((l) => [...l.children].map((c) => c.textContent).join(" ")),
  };
};
const dialog = async () => screen.findByRole("alertdialog");
// reaching answers the servers list with roles as the reached_by of id.
const reaching = (id: string, roles: string[]) => vi.mocked(listApps).mockImplementation(async () => apps.map((a) => (a.id === id ? { ...a, reached_by: roles } : a)) as never);
const mount = (id: string, tab?: string) => render(<TooltipProvider><ServerPage id={id} tab={tab} /></TooltipProvider>);
// opened waits for the page and for the audit read that fills Last call.
const opened = async (id: string, tab?: string) => {
  mount(id, tab);
  await screen.findByRole("heading", { level: 1 });
  await waitFor(() => expect(dd(banner(), "Last call")).not.toBe("Reading the audit trail."));
};

describe("the MCP server page", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    save.opts = null;
    save.draft.mockResolvedValue(undefined);
    save.publish.mockResolvedValue(undefined);
    secrets = {
      "app-9": [{ id: "c1", scope: "app", role: "", kind: "static", fingerprint: "a1c4", set_at: "2026-09-04T07:41:00Z" }],
      "app-6": [{ id: "c6", scope: "app", role: "", kind: "static", fingerprint: "7c1e", set_at: "2026-09-10T09:12:00Z" }],
    };
    vi.mocked(listApps).mockImplementation(async () => apps as never);
    vi.mocked(listTools).mockResolvedValue(tools);
    vi.mocked(listBindings).mockResolvedValue(bindings);
    vi.mocked(listAudit).mockImplementation(async () => mcpRows);
    vi.mocked(listChanges).mockResolvedValue({ changes: [] });
    vi.mocked(listSecrets).mockImplementation(async (id) => (secrets[id] || []) as never);
    vi.mocked(listRoles).mockResolvedValue([
      { id: "r9", name: "scout-role", kind: "application" }, { id: "r1", name: "dev-tools", kind: "application" }, { id: "r2", name: "dev", kind: "business" },
    ]);
    vi.mocked(catalogPreview).mockResolvedValue({ entries: [
      { app: "scout-tools", tool: "echo", status: "visible", reason: "" },
      { app: "scout-tools", tool: "get-sum", status: "approve_gated", setName: "scout-role-access", reason: "" },
      { app: "scout-tools", tool: "get-env", status: "matcher_miss", reason: "" },
    ] });
    vi.mocked(setSecret).mockResolvedValue({ id: "c2", scope: "app", role: "", fingerprint: "b7e2" });
    vi.mocked(removeSecret).mockResolvedValue({});
    vi.mocked(removeApp).mockResolvedValue({ id: "app-9", status: "deleted" });
    vi.mocked(getConfig).mockResolvedValue({ apps: { upstream_timeout_seconds: 45, default_remote_rps: 25 } });
    vi.mocked(listUsers).mockResolvedValue({ items: [], next_cursor: "" });
    vi.mocked(adminAreas).mockReturnValue(null);
    vi.mocked(appLogs).mockReset();
    vi.mocked(appObjects).mockResolvedValue({ app: "ghapp", type: "repo", objects: [], total: 10 });
  });

  it("opens with the name, one sentence and the actions in order, Recheck as the primary", async () => {
    await opened("app-9");
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("scout-tools");
    expect(head().getByText("Docs walk copy of the demo MCP server, with a header credential")).toBeTruthy();
    expect(headButtons()).toEqual(["Remove server", "Pause", "Test a call", "Download app.yaml", "Recheck"]);
    expect(head().getByRole("button", { name: "Recheck" }).getAttribute("data-variant")).toBe("default");
    expect(head().getByRole("button", { name: "Remove server" }).className).toContain("border-danger");
    expect(head().getByRole("button", { name: "Pause" }).getAttribute("data-variant")).toBe("outline");
  });

  it.each([
    { id: "app-8", why: "a manifest with no description" },
    { id: "app-2", why: "a row with no manifest" },
  ])("shows no lede for $why", async ({ id }) => {
    await opened(id);
    expect(document.querySelector("[data-page-head] p")).toBeNull();
  });

  it("opens on Overview, with the tabs in order and the tab in the address", async () => {
    await opened("app-9");
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual(["Overview", "Tools 3", "Server roles 0", "Activity", "Manifest"]);
    expect(screen.getByRole("tab", { name: "Overview" }).getAttribute("aria-selected")).toBe("true");
    expect(screen.queryByText("/servers/app-9/overview")).toBeNull();
    expect(Array.from(document.querySelectorAll("[data-card]")).map((r) => document.getElementById(r.getAttribute("aria-labelledby") || "")?.textContent)).toEqual(["Connection", "Server authentication", "Tools and limits", "Server administration"]);
    expect(navigate).not.toHaveBeenCalled();
  });

  it("lands an old Credential address on Overview with a replace", async () => {
    await opened("app-9", "credential");
    expect(navigate).toHaveBeenCalledWith("servers", ["app-9", "overview"], true);
    expect(screen.getByRole("tab", { name: "Overview" }).getAttribute("aria-selected")).toBe("true");
    expect(screen.queryByRole("tab", { name: "Server authentication" })).toBeNull();
    await credOf("a1c4…");
  });

  it("opens the Change sheet of the card clicked, closes it, and reloads after a save", async () => {
    await opened("app-9");
    await credOf("a1c4…");
    expect(document.querySelector("[data-change-sheet]")).toBeNull();
    await userEvent.click(within(credCard()).getByRole("button", { name: "Change server authentication" }));
    const sheet = await waitFor(() => { const el = document.querySelector("[data-change-sheet]") as HTMLElement; expect(el).not.toBeNull(); return el; });
    expect(sheet.getAttribute("data-change-sheet")).toBe("credential");
    expect(sheet.textContent).toContain("Change credential of scout-tools, tools echo,get-sum,get-env, timeout 45, rate 25");
    expect(dd(screen.getByRole("region", { name: "Tools and limits" }), "Rate limit")).toBe("25 calls per second, per session, the default.");
    await userEvent.click(screen.getByRole("button", { name: "Close the sheet" }));
    expect(document.querySelector("[data-change-sheet]")).toBeNull();
    expect(listApps).toHaveBeenCalledTimes(1);
    await userEvent.click(within(screen.getByRole("region", { name: "Tools and limits" })).getByRole("button", { name: "Change tools and limits" }));
    await userEvent.click(await screen.findByRole("button", { name: "Save the sheet" }));
    expect(document.querySelector("[data-change-sheet]")).toBeNull();
    await waitFor(() => expect(listApps).toHaveBeenCalledTimes(2));
  });

  it("hands the sheet no timeout and no rate and names none when the config cannot be read", async () => {
    vi.mocked(getConfig).mockRejectedValue(apiError(403, "requires the config area"));
    await opened("app-9");
    const settings = screen.getByRole("region", { name: "Tools and limits" });
    expect(dd(settings, "Per-call timeout")).toBe("The server-wide default.");
    expect(dd(settings, "Rate limit")).toBe("The default for a remote server.");
    await userEvent.click(within(settings).getByRole("button", { name: "Change tools and limits" }));
    expect((await screen.findByText(/^Change settings of scout-tools/)).textContent).toContain("timeout null, rate null");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("opens the Settings sheet from the Tools tab, a server a file names included", async () => {
    await opened("app-9", "tools");
    const head = document.querySelector("[data-tools-head]") as HTMLElement;
    expect(head.textContent).toContain("3 of the 4 tools the server lists are exposed.");
    const door = within(head).getByRole("button", { name: "Change tools" });
    expect(door.getAttribute("data-variant")).toBe("outline");
    await userEvent.click(door);
    const sheet = await waitFor(() => { const el = document.querySelector("[data-change-sheet]") as HTMLElement; expect(el).not.toBeNull(); return el; });
    expect(sheet.getAttribute("data-change-sheet")).toBe("settings");
    document.body.innerHTML = "";

    await opened("app-10", "tools");
    expect(screen.getByRole("button", { name: "Change tools" })).toBeTruthy();
  });

  it("renders no Change button for a row with no stored manifest, which a sheet could not edit", async () => {
    await opened("app-2");
    await credOf("not stored");
    expect(screen.queryByRole("button", { name: /^Change/ })).toBeNull();
  });

  it("gives a server a file names its origin line, Change on every card and Remove server, and keeps its secret doors", async () => {
    await opened("app-10");
    expect(document.querySelector("[data-origin-stub]")?.getAttribute("data-file")).toBe("/etc/straza/apps/midpoint-file.app.yaml");
    expect(document.querySelector("[data-file-strip]")).toBeNull();
    await credOf("not stored");
    for (const name of ["Change connection", "Change server authentication", "Change tools and limits"]) expect(screen.getByRole("button", { name })).toBeTruthy();
    expect(head().getByRole("button", { name: "Remove server" })).toBeTruthy();
    expect(within(credCard()).getByRole("button", { name: "Set one" })).toBeTruthy();
  });

  it("makes Enable the primary on a stopped server, drops Pause and shows the admin-paused chip", async () => {
    await opened("app-4");
    expect(headButtons()).toEqual(["Remove server", "Test a call", "Download app.yaml", "Recheck", "Enable"]);
    expect(head().getByRole("button", { name: "Enable" }).getAttribute("data-variant")).toBe("default");
    expect(head().getByRole("button", { name: "Recheck" }).getAttribute("data-variant")).toBe("outline");
    const b = banner().textContent || "";
    expect(b).toContain("stopped");
    expect(b).toMatch(/Status since20\d\d-\d\d-\d\d \d\d:\d\d:\d\d UTC/);
    expect(b).toContain("Paused by administrator");
    expect(b).toContain("Last callnone recorded.");
  });

  it("words the running banner: tools, up since, checked, reached by and the last call", async () => {
    await opened("app-9");
    const b = banner().textContent || "";
    expect(b).toContain("Tools3Last checked");
    expect(b).toMatch(/Last checked1\d s ago/);
    expect(b).toContain("Role accessscout-role");
    expect(b).toMatch(/Last calljoe called get-sum 5 m ago, allowed\./);
    expect(b).not.toContain("scout-tools-old");
  });

  // The record of how a call ended carries no effect, so it is no call of
  // its own. The deny record of a withheld reply is a refusal.
  const ended = (end: Record<string, unknown>) => ({ seq: 15, username: "joe", ce: ce("straza.audit.mcp", 10, { event: "tool.post", tool: "mcp.call", app: "scout-tools", user: "u-0192-joe", toolName: "get-sum", call: "ce-11", ...end }) });
  it.each([
    ["the end of an ok call", ended({ outcome: "ok", durationMs: 212 }), /Last calljoe called get-sum 5 m ago, allowed\./],
    ["the end of a call that timed out", ended({ outcome: "timeout", durationMs: 30000 }), /Last calljoe called get-sum 5 m ago, allowed\./],
    ["the end of a failed call", ended({ outcome: "error", durationMs: 48, errorClass: "busy" }), /Last calljoe called get-sum 5 m ago, allowed\./],
    ["a withheld reply of the old shape", ended({ call: undefined, effect: "deny", reason: "Straza: the reply was withheld." }), /Last calljoe called get-sum \d+ s ago, denied\./],
  ])("reads the last call past %s", async (_, row, want) => {
    vi.mocked(listAudit).mockImplementation(async () => [row, ...mcpRows]);
    await opened("app-9");
    expect(banner().textContent).toMatch(want);
  });

  it("leaves a removed server's last call off a server installed under its name", async () => {
    const removed = { seq: 14, username: "alice", ce: ce("straza.audit.admin", 120, { action: "apps.remove", app: "scout-tools", roles: [] }) };
    vi.mocked(listAudit).mockImplementation(async () => [removed, ...mcpRows]);
    await opened("app-9");
    const b = (document.querySelector("[data-server-status]") as HTMLElement).textContent || "";
    expect(b).toContain("Last callnone recorded.");
    expect(listAudit).toHaveBeenCalledWith("q=scout-tools&order=desc&limit=100");
  });

  // The audit read can take seconds on a large trail, so the page opens on
  // the four lists and Last call fills when the read answers. An answer of
  // a read that a later load's read overtook is dropped.
  const lastCall = () => dd(banner(), "Last call");
  const pendingAudit = () => {
    const answers: ((rows: Awaited<ReturnType<typeof listAudit>>) => void)[] = [];
    vi.mocked(listAudit).mockImplementation(() => new Promise((resolve) => { answers.push(resolve); }));
    return answers;
  };
  const kimRow = { seq: 21, username: "kim", ce: ce("straza.audit.mcp", 120, { app: "github-shared", user: "u-0194-kim", toolName: "a", effect: "allow" }) };

  it("opens before the audit trail answers, then fills the last call", async () => {
    const answers = pendingAudit();
    mount("app-9");
    await waitFor(() => expect(banner()).not.toBeNull());
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("scout-tools");
    expect(lastCall()).toBe("Reading the audit trail.");
    answers[0](mcpRows);
    await waitFor(() => expect(lastCall()).toBe("joe called get-sum 5 m ago, allowed."));
  });

  it("drops a late answer of the server shown before", async () => {
    const answers = pendingAudit();
    const { rerender } = mount("app-9");
    await waitFor(() => expect(lastCall()).toBe("Reading the audit trail."));
    rerender(<TooltipProvider><ServerPage id="app-6" /></TooltipProvider>);
    await waitFor(() => expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("github-shared"));
    expect(lastCall()).toBe("Reading the audit trail.");
    answers[0](mcpRows);
    await waitFor(() => expect(answers).toHaveLength(2));
    expect(lastCall()).toBe("Reading the audit trail.");
    answers[1]([kimRow]);
    await waitFor(() => expect(lastCall()).toBe("kim called a 2 m ago, allowed."));
  });

  it("keeps the last call shown through a reload, and drops the answer of the older load", async () => {
    const answers = pendingAudit();
    vi.mocked(disableApp).mockResolvedValue({ ...scout, status: "stopped", paused: true } as never);
    mount("app-9");
    await waitFor(() => expect(answers).toHaveLength(1));
    answers[0]([mcpRows[2]]);
    await waitFor(() => expect(lastCall()).toBe("joe called get-sum 5 m ago, allowed."));
    const pause = async () => {
      await userEvent.click(head().getByRole("button", { name: "Pause" }));
      await userEvent.click(within(await dialog()).getByRole("button", { name: "Pause server" }));
    };
    await pause();
    await waitFor(() => expect(answers).toHaveLength(2));
    expect(lastCall()).toBe("joe called get-sum 5 m ago, allowed.");
    await pause();
    await waitFor(() => expect(answers).toHaveLength(3));
    answers[2]([]);
    await waitFor(() => expect(lastCall()).toBe("none recorded."));
    answers[1]([mcpRows[2]]);
    await new Promise((r) => setTimeout(r, 20));
    expect(lastCall()).toBe("none recorded.");
  });

  // A reload whose lists fail starts no audit read, so the read of the load
  // before it still fills Last call.
  it("fills the last call from the earlier read when a reload's lists fail", async () => {
    const answers = pendingAudit();
    vi.mocked(disableApp).mockResolvedValue({ ...scout, status: "stopped", paused: true } as never);
    mount("app-9");
    await waitFor(() => expect(answers).toHaveLength(1));
    expect(lastCall()).toBe("Reading the audit trail.");
    vi.mocked(listApps).mockRejectedValue(apiError(500, "the apps list failed"));
    await userEvent.click(head().getByRole("button", { name: "Pause" }));
    await userEvent.click(within(await dialog()).getByRole("button", { name: "Pause server" }));
    await waitFor(() => expect(document.body.textContent).toContain("the apps list failed"));
    expect(lastCall()).toBe("Reading the audit trail.");
    answers[0](mcpRows);
    await waitFor(() => expect(lastCall()).toBe("joe called get-sum 5 m ago, allowed."));
    expect(answers).toHaveLength(1);
  });

  // strazad omits an empty tool list, and answers a server with no live
  // instance from its stored row, which carries no tools and no status time.
  it.each([
    ["a running server that exposes no tools", { id: "app-11", name: "quiet", runtime: "remote", status: "running", detail: "", reached_by: [], last_probe_at: iso(5), status_since: iso(600) }, "0", /^20\d\d-/],
    ["a stopped server read from its row", { id: "app-12", name: "idle", runtime: "command", status: "stopped", reached_by: [], paused: true }, "Not listed while stopped", /^Not recorded while stopped$/],
  ])("reads the omitted tool list of %s from its status", async (_, row, tools, since) => {
    vi.mocked(listApps).mockResolvedValue([...apps, row] as never);
    await opened(row.id);
    expect(dd(banner(), "Tools")).toBe(tools);
    expect(dd(banner(), row.status === "running" ? "Running since" : "Status since")).toMatch(since);
    expect(dd(banner(), "Role access")).toBe("No role has access yet");
    expect(banner().textContent).not.toContain("Unavailable");
  });

  it("names the scope that reads role access when the account may not read it", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listBindings).mockRejectedValue(apiError(403, "session lacks grant apps:read"));
    vi.mocked(listApps).mockResolvedValue(apps.map((a) => (a.id === "app-9" ? { ...a, reached_by: [] } : a)) as never);
    await opened("app-9");
    expect(dd(banner(), "Role access")).toBe("The roles with access are not shown, because your role does not include MCP servers.");
  });

  it("words the degraded banner with the reason, for how long and since when", async () => {
    await opened("app-3");
    const b = banner().textContent || "";
    expect(b).toContain("Straza could not reach http://flaky:3001/mcp (connection refused).");
    expect(b).toMatch(/Last checked2\d s ago/);
    expect(b).toContain("Role accessdev");
    expect(b).toContain("Last callnone recorded.");
  });

  it("answers who can call each tool and how it runs", async () => {
    await opened("app-9", "tools");
    const table = document.querySelector("[data-server-tools]") as HTMLElement;
    expect(within(table).getAllByRole("columnheader").map((h) => h.textContent?.trim())).toEqual(["Tool", "What it does", "Reached by", "Policy"]);
    const row = (tool: string) => within(table).getAllByRole("row").find((r) => r.querySelector("td")?.textContent?.trim() === tool) as HTMLElement;
    await waitFor(() => expect(row("echo").querySelectorAll("td")[3].textContent).toBe("allowed"));
    expect(row("echo").textContent).toContain("Echoes back the input string");
    expect(row("echo").textContent).toContain("scout-role");
    expect(policy(row("echo"))).toEqual({ chips: ["ok allowed"], lines: [] });
    expect(policy(row("get-sum"))).toEqual({ chips: ["warn needs approval"], lines: ["scout-role-access"] });
    expect(row("get-sum").querySelector('[data-policy-sets] svg')?.getAttribute("class")).toContain("lucide-file-check");
    expect(row("echo").querySelectorAll("td")[2].querySelector("svg")?.getAttribute("class")).toContain("lucide-id-card");
    expect(row("get-env").textContent).toContain("no role");
    expect(row("get-env").querySelectorAll("td")[3].textContent).toBe("no access");
    expect(policy(row("get-env")).chips).toEqual(["plain no access"]);
    expect(catalogPreview).toHaveBeenCalledWith("scout-role", "scout-tools");
    expect(document.querySelector("[data-reach-note]")).toBeNull();
    expect(screen.queryByText("/servers/app-9/tools")).toBeNull();
  });

  // Each case is one tool three roles reach, the catalog status each role's
  // preview answers for it with the set that decides it, and the Policy cell:
  // one chip per outcome in its trust tone, with the muted line under it. A
  // null status is a role whose preview could not be read.
  const folds: [string, Record<string, [string, string?] | null>, string[], string[]][] = [
    ["one outcome and no set", { a: ["visible"], b: ["visible"], c: ["visible"] }, ["ok allowed"], []],
    ["one outcome and one set, named once", { a: ["approve_gated", "holds"], b: ["approve_gated", "holds"], c: ["approve_gated", "holds"] }, ["warn needs approval"], ["holds"]],
    ["one outcome and a set per role", { a: ["approve_gated", "a-access"], b: ["approve_gated", "b-access"], c: ["approve_gated", "a-access"] }, ["warn needs approval"], ["a-access b-access"]],
    ["a denial", { a: ["hidden_policy", "baseline"], b: ["hidden_policy", "baseline"], c: ["hidden_policy", "baseline"] }, ["danger denied"], ["baseline"]],
    ["outcomes that differ by role, each naming its roles", { a: ["visible"], b: ["hidden_policy", "baseline"], c: ["visible"] }, ["ok allowed", "danger denied"], ["for a, c", "baseline for b"]],
    ["a preview that could not be read", { a: ["visible"], b: null, c: ["visible"] }, ["ok allowed", "unknown unknown"], ["for a, c", "for b"]],
    ["a server that is not running, which is no trust state", { a: ["not_running"], b: ["not_running"], c: ["not_running"] }, ["plain not running"], []],
    ["an allow that names a set, which the line leaves out", { a: ["visible", "a-access"], b: ["visible"], c: ["visible"] }, ["ok allowed"], []],
  ];
  it.each(folds)("folds the reaching roles' outcomes into chips for %s", async (_case, by, chips, lines) => {
    vi.mocked(listBindings).mockResolvedValue(["a", "b", "c"].map((role) => ({ id: "b-" + role, app: "scout-tools", role, tools: ["echo"] })));
    vi.mocked(catalogPreview).mockImplementation(async (role) => {
      const e = by[role];
      if (!e) throw apiError(500, "preview failed");
      return { entries: [{ app: "scout-tools", tool: "echo", status: e[0], setName: e[1], reason: "" }] };
    });
    await opened("app-9", "tools");
    const echo = within(document.querySelector("[data-server-tools]") as HTMLElement).getAllByRole("row")[1];
    await waitFor(() => expect(policy(echo)).toEqual({ chips, lines }));
  });

  it("says when no tool is known yet and a tab click changes the address in place", async () => {
    await opened("app-3", "tools");
    expect(screen.getByText("No tool is known yet, because the server is degraded, Straza could not reach http://flaky:3001/mcp (connection refused). Recheck once it answers.")).toBeTruthy();
    await userEvent.click(screen.getByRole("tab", { name: "Activity" }));
    expect(navigate).toHaveBeenCalledWith("servers", ["app-3", "activity"], true);
  });

  it("reads the credential of a static server as labeled rows with the stored fingerprint and its two doors", async () => {
    await opened("app-9");
    const cred = await credOf("a1c4…");
    expect(dd(cred, "Type")).toBe("One shared secretone identity");
    expect(within(cred).getByRole("button", { name: "Help: Type" })).toBeTruthy();
    expect(dd(cred, "Sent as")).toBe("X-Demo-Key: <secret>");
    expect(dd(cred, "Secret")).toContain("stored2026-09-04 07:41:00 UTCa1c4…");
    expect(within(cred).getByRole("button", { name: "Set it again" })).toBeTruthy();
    expect(within(cred).getByRole("button", { name: "Remove" })).toBeTruthy();
    expect(cred.querySelector("[data-role-secrets] tbody")?.textContent).toBe("None");
    expect(within(cred).getByRole("button", { name: "Help: Per-role secrets" })).toBeTruthy();
    expect(within(cred).getByRole("button", { name: "Add for a role" })).toBeTruthy();
    expect(cred.textContent).not.toContain("strazactl apps install");
  });

  it("offers no shared-secret door on a token server with agents sponsor", async () => {
    await opened("app-5");
    const cred = await credOf("kept per person");
    expect(dd(cred, "Type")).toBe("Each person's own tokeneach person");
    expect(dd(cred, "Sent as")).toBe("Authorization: Bearer <the person's token>");
    expect(dd(cred, "Secret for agents")).toBe("kept per person");
    expect(dd(cred, "Agents with nothing of their own")).toBe("Run on their sponsor's token once the sponsor allowed it.");
    expect(cred.querySelector("[data-role-secrets]")?.textContent).toBe("Per-role secretsnot used here");
    expect(within(cred).queryByRole("button", { name: /Set one|Set it again|Add for a role/ })).toBeNull();
  });

  it("opens the doors on a token server with agents shared", async () => {
    reaching("app-6", ["github-shared-agents"]);
    await opened("app-6");
    const cred = await credOf("7c1e");
    expect(cred.textContent).toContain("Use this server's shared secret.");
    expect(dd(cred, "Secret for agents")).toContain("stored2026-09-10 09:12:00 UTC7c1e…");
    expect(within(cred).getByRole("button", { name: "Set it again" })).toBeTruthy();
    expect(within(cred).getByRole("button", { name: "Add for a role" })).toBeTruthy();
    await userEvent.click(within(cred).getByRole("button", { name: "Help: Per-role secrets" }));
    expect((await screen.findByRole("tooltip")).textContent).toBe("A role's own secret replaces the shared one for that role's agents.");
  });

  it("reads a sign-in server and a server with no credential", async () => {
    await opened("app-7");
    let cred = await credOf("kept per person");
    expect(dd(cred, "Type")).toBe("Each person's own sign-ineach person");
    expect(dd(cred, "Provider and scopes")).toBe("keycloak, no scopes named");
    expect(dd(cred, "Secret for agents")).toBe("kept per person");
    expect(dd(cred, "Agents with nothing of their own")).toBe("Refused, because an agent cannot sign in through a browser.");
    expect(cred.querySelector("[data-role-secrets]")?.textContent).toBe("Per-role secretsnot used here");
    expect(within(cred).queryByRole("button", { name: "Set one" })).toBeNull();
    document.body.innerHTML = "";
    await opened("app-8");
    cred = await credOf("no credential");
    expect(dd(cred, "Type")).toBe("Noneno credential");
    expect(dd(cred, "Secret")).toBe("none");
    expect(dd(cred, "Sent as")).toBe("");
    expect(cred.querySelector("[data-role-secrets]")).toBeNull();
  });

  it("stores the shared secret again without ever showing the value, and asks for one when the box is empty", async () => {
    await opened("app-9");
    await userEvent.click(await screen.findByRole("button", { name: "Set it again" }));
    const input = screen.getByLabelText("secret") as HTMLInputElement;
    expect(input.type).toBe("password");
    await userEvent.click(screen.getByRole("button", { name: "Store it" }));
    expect(setSecret).not.toHaveBeenCalled();
    expect(screen.getByRole("alert").textContent).toBe("Type the secret the server expects.");
    expect(document.activeElement).toBe(input);
    await userEvent.type(input, "new-value");
    await userEvent.click(screen.getByRole("button", { name: "Store it" }));
    await waitFor(() => expect(setSecret).toHaveBeenCalledWith("app-9", "new-value", ""));
    expect(notify.ok).toHaveBeenCalledWith("The shared secret for scout-tools is stored.");
    await waitFor(() => expect(listSecrets).toHaveBeenCalledTimes(2));
    expect(document.body.textContent).not.toContain("new-value");
    expect(screen.queryByLabelText("secret")).toBeNull();
  });

  it.each([
    ["Straza's sentence alone when the secret is stored but not loaded", storedError(), "[data-stored-note]", STORED_SAID, "warn", STORED_SAID],
    ["a refusal when another 503 stored nothing", outageError(), "[data-refused-error]", "Secret refused. " + OUTAGE_SAID + ".", "failed", "Secret refused: " + OUTAGE_SAID + "."],
  ])("shows %s", async (_case, err, block, said, tone, toast) => {
    vi.mocked(setSecret).mockRejectedValue(err);
    await opened("app-9");
    await userEvent.click(await screen.findByRole("button", { name: "Set it again" }));
    await userEvent.type(screen.getByLabelText("secret"), "new-value");
    await userEvent.click(screen.getByRole("button", { name: "Store it" }));
    await waitFor(() => expect(document.querySelector(block)?.textContent).toBe(said));
    expect(document.querySelectorAll("[data-stored-note], [data-refused-error]").length).toBe(1);
    expect(notify[tone as "warn" | "failed"]).toHaveBeenCalledWith(toast);
    expect(notify.ok).not.toHaveBeenCalled();
  });

  // The picker offers the roles that hold an access row on this server, in
  // the order the server row lists them, and reads no roles itself.
  it("stores a per-role secret for a role that reaches this server only", async () => {
    reaching("app-9", ["dev-tools", "scout-role"]);
    await opened("app-9");
    await userEvent.click(await screen.findByRole("button", { name: "Add for a role" }));
    await userEvent.click(screen.getByRole("button", { name: "Store it" }));
    expect(screen.getByRole("alert").textContent).toBe("Pick the application role this secret is for.");
    const trigger = screen.getByRole("combobox", { name: "role for the secret" });
    await userEvent.click(trigger);
    const options = await screen.findAllByRole("option");
    expect(options.map((o) => o.textContent)).toEqual(["dev-tools", "scout-role"]);
    await userEvent.click(screen.getByRole("option", { name: "dev-tools" }));
    await userEvent.type(await screen.findByLabelText("secret for dev-tools"), "role-value");
    await userEvent.click(screen.getByRole("button", { name: "Store it" }));
    await waitFor(() => expect(setSecret).toHaveBeenCalledWith("app-9", "role-value", "dev-tools"));
    expect(notify.ok).toHaveBeenCalledWith("The secret for dev-tools on scout-tools is stored.");
    expect(listRoles).toHaveBeenCalledTimes(1);
  });

  it("removes a role's secret and the shared secret through their confirms", async () => {
    reaching("app-9", ["dev-tools", "scout-role"]);
    secrets["app-9"].push({ id: "c2", scope: "role", role: "dev-tools", kind: "static", fingerprint: "b7e2", set_at: "2026-09-04T08:00:00Z" });
    await opened("app-9");
    const roles = await waitFor(() => { const el = document.querySelector("[data-role-secrets]") as HTMLElement; expect(el.textContent).toContain("b7e2"); return el; });
    expect([...roles.querySelectorAll("tbody td")].map((td) => td.textContent)).toEqual(["dev-tools", "b7e2…", "", "Remove"]);
    await userEvent.click(within(roles).getByRole("button", { name: "Remove" }));
    let d = await dialog();
    expect(d.textContent).toContain("Remove the secret for dev-tools?");
    expect(d.textContent).toContain("Calls by dev-tools fall back to the shared secret.");
    await userEvent.click(within(d).getByRole("button", { name: "Remove secret" }));
    await waitFor(() => expect(removeSecret).toHaveBeenCalledWith("app-9", "dev-tools"));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    const shared = within(credCard()).getAllByRole("button", { name: "Remove" })[0];
    await userEvent.click(shared);
    d = await dialog();
    expect(d.textContent).toContain("Remove the shared secret?");
    expect(d.textContent).toContain("Calls are refused until a secret is set again. Roles with their own secret keep working.");
    await userEvent.click(within(d).getByRole("button", { name: "Remove secret" }));
    await waitFor(() => expect(removeSecret).toHaveBeenCalledWith("app-9", ""));
  });

  it("publishes a removal after a confirm that names the blast radius, then goes back to the list", async () => {
    await opened("app-9");
    await userEvent.click(head().getByRole("button", { name: "Remove server" }));
    const d = await dialog();
    expect(d.textContent).toContain("Remove scout-tools?");
    expect(d.textContent).toContain("Its access rows for scout-role, its secrets, its own roles and its admin role are deleted.");
    expect(d.textContent).toContain("Policy rules that name it stay and apply again if a server with this name is added.");
    expect(within(d).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Save draft", "Remove server…"]);
    expect(save.publish).not.toHaveBeenCalled();
    await userEvent.click(within(d).getByRole("button", { name: "Remove server…" }));
    await waitFor(() => expect(save.publish).toHaveBeenCalledWith([{ kind: "App", name: "scout-tools", op: "remove", doc: "" }]));
    expect(removeApp).not.toHaveBeenCalled();
    expect([save.opts?.name, save.opts?.title, save.opts?.toast]).toEqual(["scout-tools", "Remove scout-tools?", "scout-tools was removed."]);
    expect(navigate).not.toHaveBeenCalledWith("servers");
    save.opts?.onPublished({} as DraftPublished);
    expect(navigate).toHaveBeenCalledWith("servers");
  });

  it("saves the removal to the working draft from the same confirm", async () => {
    await opened("app-9");
    await userEvent.click(head().getByRole("button", { name: "Remove server" }));
    await userEvent.click(within(await dialog()).getByRole("button", { name: "Save draft" }));
    await waitFor(() => expect(save.draft).toHaveBeenCalledWith([{ kind: "App", name: "scout-tools", op: "remove", doc: "" }]));
    expect(save.publish).not.toHaveBeenCalled();
  });

  it("pauses only after the confirm, then shows the stopped row with the admin-paused chip", async () => {
    await opened("app-9");
    await userEvent.click(head().getByRole("button", { name: "Pause" }));
    const d = await dialog();
    expect(d.textContent).toContain("Pause scout-tools?");
    expect(d.textContent).toContain("Its tools leave every session's list and calls are denied until you enable it. Straza stops its process. A remote server keeps running on its own host.");
    expect(disableApp).not.toHaveBeenCalled();
    vi.mocked(disableApp).mockImplementation(async () => {
      vi.mocked(listApps).mockResolvedValue(apps.map((a) => (a.id === "app-9" ? { ...a, status: "stopped", paused: true } : a)) as never);
      return { ...scout, status: "stopped", paused: true } as never;
    });
    await userEvent.click(within(d).getByRole("button", { name: "Pause server" }));
    await waitFor(() => expect(disableApp).toHaveBeenCalledWith("app-9"));
    await waitFor(() => expect(banner().getAttribute("data-server-status")).toBe("stopped"));
    expect(banner().textContent).toContain("Paused by administrator");
    expect(headButtons()).toEqual(["Remove server", "Test a call", "Download app.yaml", "Recheck", "Enable"]);
    expect(notify.ok).toHaveBeenCalledWith("scout-tools is paused. Its tools left every session's list.");
  });

  it("enables at once, without a confirm", async () => {
    vi.mocked(enableApp).mockResolvedValue({ ...apps[3], status: "starting", paused: false } as never);
    await opened("app-4");
    await userEvent.click(head().getByRole("button", { name: "Enable" }));
    await waitFor(() => expect(enableApp).toHaveBeenCalledWith("app-4"));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(notify.ok).toHaveBeenCalledWith("sleeper is enabled. Straza starts it and checks it now.");
    await waitFor(() => expect(listApps).toHaveBeenCalledTimes(2));
  });

  it("renders a 404 on enable in the refused voice and keeps the row as it was", async () => {
    vi.mocked(enableApp).mockRejectedValue(apiError(404, "no such app"));
    await opened("app-4");
    await userEvent.click(head().getByRole("button", { name: "Enable" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe("Enable refused. Straza no longer knows this MCP server. Reload the list.");
    expect(notify.failed).toHaveBeenCalledWith("Enable refused: Straza no longer knows this MCP server. Reload the list.");
    expect(banner().getAttribute("data-server-status")).toBe("stopped");
    expect(listApps).toHaveBeenCalledTimes(1);
  });

  it("renders a 403 on pause with the server's own sentence, and an unreachable write as state unknown", async () => {
    vi.mocked(disableApp).mockRejectedValue(apiError(403, "requires role straza-admin"));
    await opened("app-9");
    await userEvent.click(head().getByRole("button", { name: "Pause" }));
    await userEvent.click(within(await dialog()).getByRole("button", { name: "Pause server" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe("Pause refused. Requires role straza-admin.");
    expect(notify.failed).toHaveBeenCalledWith("Pause refused: requires role straza-admin.");
    expect(banner().getAttribute("data-server-status")).toBe("running");
    vi.mocked(recheckApp).mockRejectedValue(apiError(0, "unreachable", true));
    await userEvent.click(head().getByRole("button", { name: "Recheck" }));
    const status = await screen.findByRole("status");
    expect(status.textContent).toBe("Recheck did not run. Straza did not answer. Check the connection, then try again.");
    expect(notify.failed).toHaveBeenCalledWith("Recheck did not run. Straza did not answer. Check the connection, then try again.");
  });

  it("merges a recheck into the row and keeps the role chips", async () => {
    vi.mocked(recheckApp).mockResolvedValue({ id: "app-9", name: "scout-tools", runtime: "remote", status: "degraded", detail: "timeout", tools: ["echo"], reached_by: [], url: "http://demo-tools:3001/mcp" });
    await opened("app-9");
    await userEvent.click(head().getByRole("button", { name: "Recheck" }));
    await waitFor(() => expect(banner().getAttribute("data-server-status")).toBe("degraded"));
    expect(banner().textContent).toContain("Straza could not reach http://demo-tools:3001/mcp (no answer in time).");
    expect(banner().textContent).toContain("Role accessscout-role");
    expect(notify.warn).toHaveBeenCalledWith("scout-tools is degraded. Straza could not reach http://demo-tools:3001/mcp (no answer in time).");
  });

  it("shows the manifest as published, and says so when an older row carries none", async () => {
    await opened("app-9", "manifest");
    const pre = document.querySelector("pre") as HTMLElement;
    for (const want of ["name: scout-tools", "url: http://demo-tools:3001/mcp", "kind: static", "name: X-Demo-Key", 'tools:\n      - "*"']) expect(pre.textContent).toContain(want);
    document.body.innerHTML = "";
    await opened("app-2", "manifest");
    expect(screen.getByText("No stored manifest. It is in the file you published it from or in the apps directory.")).toBeTruthy();
  });

  // Download app.yaml sits in the head on every tab, beside Test a call,
  // and the Manifest tab no longer carries it.
  it.each([
    ["app-9", "overview", null],
    ["app-9", "manifest", null],
    ["app-2", "overview", "There is no stored manifest to download."],
  ])("carries Download app.yaml in the head of %s on %s", async (id, tab, title) => {
    await opened(id, tab);
    const b = head().getByRole("button", { name: "Download app.yaml" });
    expect(b.getAttribute("title")).toBe(title);
    expect(b.getAttribute("aria-disabled")).toBe(title ? "true" : null);
    expect(within(screen.getByRole("tabpanel")).queryByRole("button", { name: "Download app.yaml" })).toBeNull();
  });

  it.each([
    { id: "app-9", why: "a server added through the API", line: "To change it, use the Change buttons on Overview. strazactl apps install -f scout-tools.yaml does the same from a file you keep.", code: "strazactl apps install -f scout-tools.yaml" },
    { id: "app-10", why: "a server a file names", line: "Change it on Overview. An edit of midpoint-file.app.yaml in /etc/straza/apps proposes a draft.", code: null },
    { id: "app-2", why: "a row with no stored manifest", line: "To change it, edit its file and run strazactl apps install -f legacy-app.yaml.", code: "strazactl apps install -f legacy-app.yaml" },
  ])("names the way to change $why under the manifest", async ({ id, line, code }) => {
    await opened(id, "manifest");
    const p = document.querySelector("[data-change-path]") as HTMLElement;
    expect(p.textContent).toBe(line);
    expect(p.querySelector("code")?.textContent ?? null).toBe(code);
  });

  it("says when no server has the id and offers the list", async () => {
    mount("app-0");
    expect((await screen.findByText("No server has this id.")).textContent).toBe("No server has this id.");
    expect(screen.getByText("It was removed or the link is old.")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Back to MCP servers" }).hasAttribute("data-back-link")).toBe(true);
    await userEvent.click(screen.getByRole("button", { name: "Open MCP servers" }));
    expect(navigate).toHaveBeenCalledWith("servers");
  });

  it("shows the locked panel with the server's own sentence for a server the account does not administer", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listApps).mockResolvedValue([]);
    vi.mocked(appLogs).mockRejectedValue(apiError(403, "this server's admin role is mcp-admin-demo-tools, which you do not hold. Ask your identity manager for mcp-admin-demo-tools, or a holder of straza-global-mcp-admin to make the change."));
    mount("demo-tools");
    await screen.findByText("demo-tools is not available to this account.");
    expect(screen.getByText("This server's admin role is mcp-admin-demo-tools, which you do not hold. Ask your identity manager for mcp-admin-demo-tools, or a holder of straza-global-mcp-admin to make the change.")).toBeTruthy();
    expect(document.querySelector("[data-page-head] p")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Open MCP servers" }));
    expect(navigate).toHaveBeenCalledWith("servers");
    expect(appLogs).toHaveBeenCalledWith("demo-tools");
  });

  it("keeps Not found for an id strazad does not know, and never asks the logs route under a full grant", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listApps).mockResolvedValue([]);
    vi.mocked(appLogs).mockRejectedValue(apiError(404, "unknown app"));
    mount("nosuch");
    await screen.findByText("No server has this id.");
    vi.mocked(adminAreas).mockReturnValue(null);
    mount("nosuch-2");
    await screen.findAllByText("No server has this id.");
    expect(appLogs).toHaveBeenCalledTimes(1);
  });

  it("offers no Test a call door to a session whose standing lacks the policy area", async () => {
    vi.mocked(adminAreas).mockReturnValue({ apps: true });
    await opened("app-9");
    expect(headButtons()).not.toContain("Test a call");
    expect(head().getByRole("button", { name: "Remove server" })).toBeTruthy();
  });

  it("keeps the Test a call door for a full session", async () => {
    await opened("app-9");
    expect(headButtons()).toContain("Test a call");
  });
  it("stands on the row alone for a server admin whose tools and bindings reads are refused", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listTools).mockRejectedValue(apiError(403, "session lacks grant apps:read"));
    vi.mocked(listBindings).mockRejectedValue(apiError(403, "session lacks grant apps:read"));
    await opened("app-9", "tools");
    expect(screen.queryByText(/could not be read/)).toBeNull();
    const table = screen.getByRole("table");
    expect(within(table).getAllByRole("row").map((r) => r.querySelector("td")?.textContent?.trim()).filter(Boolean)).toEqual(["echo", "get-sum", "get-env"]);
    // Reached by and Policy say the same words, and Policy claims no outcome, so it carries no chip.
    expect(within(table).getAllByText("not readable").length).toBe(6);
    expect(table.querySelector("[data-tone]")).toBeNull();
    expect(document.querySelector("[data-reach-note]")!.textContent).toBe(REACH_NOT_READABLE);
    expect(REACH_NOT_READABLE).toBe("Which roles reach each tool is not shown, because your role does not include MCP servers as a whole.");
    expect(banner()!.textContent).toContain("scout-role");
    expect(banner()!.textContent).not.toContain("no role yet");
  });

  it("shows a server admin the roles that reach each tool from the access rows it reads, and says why the Policy column is not readable", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listTools).mockRejectedValue(apiError(403, "session lacks scope apps:read"));
    await opened("app-9", "tools");
    const table = screen.getByRole("table");
    const reached = (tool: string) => {
      const row = within(table).getAllByRole("row").find((r) => r.querySelector("td")?.textContent?.trim() === tool) as HTMLElement;
      return (row.querySelectorAll("td")[2] as HTMLElement).textContent;
    };
    expect(reached("echo")).toBe("scout-role");
    expect(reached("get-sum")).toBe("scout-role");
    expect(reached("get-env")).toBe("no role");
    // The preview is an apps-area read, so the Policy column asks nothing and claims no outcome.
    expect(within(table).getAllByText("not readable").length).toBe(3);
    expect(table.querySelector("[data-tone]")).toBeNull();
    expect(vi.mocked(catalogPreview)).not.toHaveBeenCalled();
    expect(document.querySelector("[data-reach-note]")!.textContent).toBe(POLICY_NOT_READABLE);
    expect(POLICY_NOT_READABLE).toBe("The Policy column is not shown, because your role does not include MCP servers as a whole.");
    expect(dd(banner(), "Role access")).toBe("scout-role");
  });

  it("says the last call is not readable when the audit area refuses it", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listAudit).mockRejectedValue(apiError(403, "session lacks grant audit:read"));
    await opened("app-9");
    expect(banner()!.textContent).toContain("Last callnot shown, because your role does not include Audit.");
  });

  it("keeps the reach columns for a full session, with no line under the table", async () => {
    await opened("app-9", "tools");
    expect(screen.queryByText(/access rows belong to the apps area/)).toBeNull();
    expect(screen.queryByText(/This table answers/)).toBeNull();
    expect(document.querySelector("[data-reach-note]")).toBeNull();
  });

  it("heads the page with MCP servers as a link above the server's own name and the server's tile", async () => {
    await opened("app-9");
    const crumbs = head().getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getAllByRole("link").map((a) => a.textContent)).toEqual(["Straza", "MCP servers"]);
    expect(within(crumbs).getByRole("link", { name: "MCP servers" }).getAttribute("href")).toBe(pathFor("servers"));
    expect((crumbs.querySelector('[aria-current="page"]') as HTMLElement).textContent).toBe("scout-tools");
    const tile = (document.querySelector("[data-page-head]") as HTMLElement).querySelector('[data-kind-icon="server"]') as Element;
    expect(tile.closest("span")?.className).toContain("size-10");
  });

  it("names the roles that reach the server in the banner as tags with their kind's icon", async () => {
    await opened("app-9");
    const tag = banner().querySelector('[data-role-kind-tag="scout-role"]') as HTMLElement;
    expect(tag.querySelector("svg")?.getAttribute("class")).toContain("lucide-id-card");
  });
  it("offers Pause but never Remove server to a server admin, since removal deletes the office", async () => {
    vi.mocked(adminAreas).mockReturnValue({});
    vi.mocked(listApps).mockResolvedValue(apps.map((a) => ({ ...a, may_change: true })) as never);
    await opened("app-9");
    expect(headButtons()).not.toContain("Remove server");
    expect(headButtons()).toContain("Pause");
  });

  // Each case is a server's pinned block, or none, and the exact tab labels:
  // the tab of a pinned type sits after Tools, named by the plural or the
  // type plus s, with the count of the list the API holds.
  it.each([
    ["a server that pins no type", null, ["Overview", "Tools 2", "Server roles 0", "Activity", "Manifest"]],
    ["a server that pins a type and its plural", { type: "repo", plural: "repositories", list: { tool: "repo_list" } }, ["Overview", "Tools 2", "Repositories 10", "Server roles 0", "Activity", "Manifest"]],
    ["a server that pins a type alone", { type: "repo", list: { tool: "repo_list" } }, ["Overview", "Tools 2", "Repos 10", "Server roles 0", "Activity", "Manifest"]],
  ])("labels the tabs exactly for %s", async (_case, objects, labels) => {
    const row = objects ? pinning(objects) : callerApp("app-13", "ghapp", { kind: "none" });
    vi.mocked(listApps).mockResolvedValue([...apps, row] as never);
    await opened("app-13");
    await waitFor(() => expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual(labels));
    expect(appObjects).toHaveBeenCalledWith("app-13", "limit=1");
    expect(appObjects).toHaveBeenCalledTimes(1);
  });

  it("reads no objects answer for a row with no stored manifest", async () => {
    await opened("app-2");
    expect(appObjects).not.toHaveBeenCalled();
  });

  it("names the tab without a count when the list cannot be read", async () => {
    vi.mocked(appObjects).mockRejectedValue(apiError(403, "requires the server's admin role"));
    vi.mocked(listApps).mockResolvedValue([...apps, pinning({ type: "repo", list: { tool: "repo_list" } })] as never);
    await opened("app-13");
    await waitFor(() => expect(appObjects).toHaveBeenCalled());
    expect(screen.getByRole("tab", { name: "Repos" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("opens the tab at its address with the roles the page read, and moves to it on a click", async () => {
    vi.mocked(listApps).mockResolvedValue([...apps, pinning({ type: "repo", list: { tool: "repo_list" } })] as never);
    await opened("app-13", "objects");
    expect(screen.getByRole("tab", { name: /^Repos/ }).getAttribute("aria-selected")).toBe("true");
    const stub = await waitFor(() => { const el = document.querySelector("[data-objects-stub]") as HTMLElement; expect(el).not.toBeNull(); return el; });
    expect(stub.getAttribute("data-objects-stub")).toBe("ghapp");
    expect(stub.textContent).toBe("scout-role,dev-tools,dev");
    document.body.innerHTML = "";
    await opened("app-13");
    await userEvent.click(screen.getByRole("tab", { name: /^Repos/ }));
    expect(navigate).toHaveBeenCalledWith("servers", ["app-13", "objects"], true);
  });

  // Each case is how the bindings read answers, and what the Roles tab of a
  // server pinning an invented type then shows for its role's covers line.
  it.each([
    ["the role's own row from the list the page read", null, "TCK-1TCK-2"],
    ["not readable when strazad refused the list", apiError(403, "session lacks grant apps:read"), "not readable"],
  ])("hands the Roles tab %s", async (_case, err, cell) => {
    vi.mocked(listApps).mockResolvedValue([...apps, pinning({ type: "ticket", list: { tool: "ticket_list" } })] as never);
    vi.mocked(listRoles).mockResolvedValue([{ id: "r5", name: "ghapp-desk", kind: "application", server: "ghapp", tools: ["a"] }]);
    if (err) vi.mocked(listBindings).mockRejectedValue(err);
    else vi.mocked(listBindings).mockResolvedValue([...bindings, { id: "b5", app: "ghapp", role: "ghapp-desk", tools: ["a"], covers: { objects: [{ value: "TCK-2", id: "2" }, { value: "TCK-1", id: "1" }] } }]);
    await opened("app-13", "roles");
    expect(document.querySelector('[data-owned-role="ghapp-desk"] [data-covers-cell]')?.textContent).toBe(cell);
  });

  // The ghapp of the eval stack: a remote server with a static credential,
  // 16 of whose 17 tools name a repo in their repo argument.
  const marks = { type: "repo", list: { tool: "repo_list" }, tools: Object.fromEntries(Array.from({ length: 16 }, (_, i) => ["tool_" + i, { argument: "repo" }])) };
  const ghapp = (objects?: Record<string, unknown>) => {
    const row = callerApp("app-14", "ghapp", { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } });
    const tools17 = Array.from({ length: 17 }, (_, i) => "t" + i);
    return { ...row, tools: tools17, manifest: { ...row.manifest, straza: { ...row.manifest.straza, ...(objects ? { objects } : {}) } } };
  };
  const listingOf = (credential: string) => ({ tool: "repo_list", credential, outcome: "never", version: 0, count: 0 });
  const setupCard = () => document.querySelector("[data-setup-card]") as HTMLElement | null;
  const listingRow = () => document.querySelector("[data-listing-row]") as HTMLElement | null;

  it("opens Overview with the setup card and the listing row before the pin, and pins from the dialog", async () => {
    vi.mocked(listApps).mockResolvedValue([...apps, ghapp()] as never);
    vi.mocked(appObjects).mockResolvedValue({ app: "ghapp", type: "", declared: marks, declaredFaults: [], objects: [], total: 0 });
    await opened("app-14");
    const card = await waitFor(() => { const el = setupCard(); expect(el).not.toBeNull(); return el as HTMLElement; });
    expect(card.querySelector("p")?.textContent).toBe("ghapp's tools work on repos. Pin them so roles can pick repos and Straza can list them.");
    const row = await waitFor(() => { const el = listingRow(); expect(el).not.toBeNull(); return el as HTMLElement; });
    expect(credCard().contains(row)).toBe(true);
    expect(row.textContent).toBe("Pin repos first.");
    vi.mocked(draftAppObjects).mockResolvedValue({ draft: { id: "318", revision: 1, state: "open", door: "api", authors: [], items: [], title: "Change server ghapp" }, verdict: { draft: "318", revision: 1, snapshot: "", checked_at: "", refused: [], risks: [], warnings: [], unchecked: [], passed: [], info: [], gains: [], risk_digest: "d1" } } as never);
    vi.mocked(publishDraft).mockResolvedValue({} as never);
    await userEvent.click(within(card).getByRole("button", { name: "Pin repos" }));
    const d = await dialog();
    expect(within(d).getByRole("heading").textContent).toBe("Pin repos on ghapp?");
    expect(d.textContent).toContain("the repo argument, on 16 of 17 tools");
    await userEvent.click(within(d).getByRole("button", { name: "Pin and publish" }));
    await waitFor(() => expect(publishDraft).toHaveBeenCalledWith("318", { revision: 1, risk_digest: "d1", ticked: [], typed: {} }));
    expect(notify.ok).toHaveBeenCalledWith("Repos are pinned on ghapp.");
    await waitFor(() => expect(listApps).toHaveBeenCalledTimes(2));
  });

  it("opens the listing field from step 2, stores a pasted value, and reads the objects again", async () => {
    vi.mocked(listApps).mockResolvedValue([...apps, ghapp(marks)] as never);
    let credential = "missing";
    vi.mocked(appObjects).mockImplementation(async () => ({ app: "ghapp", type: "repo", plural: "repos", pinned: marks, declared: marks, listing: listingOf(credential), objects: [], total: 0 }) as never);
    vi.mocked(setListingCredential).mockImplementation(async () => { credential = "set"; return { app: "ghapp", fingerprint: "4be1", setAt: "2026-11-05T10:00:00Z" }; });
    await opened("app-14");
    const card = await waitFor(() => { const el = setupCard(); expect(el).not.toBeNull(); return el as HTMLElement; });
    expect(screen.getByRole("tab", { name: /^Repos/ }).textContent).toBe("Repos 0");
    await userEvent.click(within(card).getByRole("button", { name: "Set it" }));
    const field = await waitFor(() => { const el = document.querySelector("[data-listing-field]") as HTMLElement; expect(el).not.toBeNull(); return el; });
    expect(credCard().contains(field)).toBe(true);
    await userEvent.type(within(field).getByLabelText("listing credential value"), "pasted-value");
    await userEvent.click(within(field).getByRole("button", { name: "Store" }));
    await waitFor(() => expect(setListingCredential).toHaveBeenCalledWith("app-14", "pasted-value"));
    expect(notify.ok).toHaveBeenCalledWith("The listing credential for ghapp is stored. Straza is listing its repos now.");
    await waitFor(() => expect(setupCard()).toBeNull());
    expect(appObjects).toHaveBeenCalledTimes(2);
    expect((listingRow() as HTMLElement).textContent).toBe("Stored 4be1… Set it againRemove");
    expect(document.body.textContent).not.toContain("pasted-value");
  });

  it("lands the address of the tab on Overview for a server that pins no type", async () => {
    await opened("app-9", "objects");
    expect(screen.getByRole("tab", { name: "Overview" }).getAttribute("aria-selected")).toBe("true");
    expect(document.querySelector("[data-objects-stub]")).toBeNull();
  });
});
