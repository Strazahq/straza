import type * as React from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import { ConnectionFields } from "@/components/server-change-connection";
import { CredentialFields } from "@/components/server-change-credential";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { ManifestDoc } from "@/lib/api";
import { readConnection, readCredential } from "@/lib/manifest-edit";
import { ONLY_GLOBAL_REST, ONLY_GLOBAL_SETS_TOKEN } from "@/lib/runtime-words";
import { REGISTER_NEEDS_GLOBAL, RUNTIME_NEEDS_GLOBAL } from "@/lib/server-words";
import { TOOLS_TAB_LINE } from "@/lib/server-roles-words";
import { checkin, logout } from "@/lib/session";
import { RUNTIMES } from "@/lib/words";
import { AddServer } from "@/screens/add-server";
import { RolePage } from "@/screens/role-page";
import { ServerPage } from "@/screens/server-page";
import { Servers } from "@/screens/servers";

// What each seat is offered on a server and on a role that reaches it, over
// the real session module: the global admin, a person whose areas read
// servers and write none, such as an auditor, a server's own admin, that
// admin who also reads every server, and a person who reads servers and
// writes roles or policy. strazad refuses the auditor every change, so no
// button to one may show, and what the pages say stays.

vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("@/components/origin-line", () => ({ OriginLine: () => null }));
// The Access tab is the real one, beside the flag it is handed, which opens
// a server's own role to every later tool.
vi.mock("@/components/role-access", async (orig) => {
  const real = await orig<typeof import("@/components/role-access")>();
  return { ...real, RoleAccess: (p: React.ComponentProps<typeof real.RoleAccess>) => <div data-global-admin={String(p.globalAdmin)}><real.RoleAccess {...p} /></div> };
});

const REMOTE: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "tickets" }, server: { name: "tickets", version: "0" },
  straza: { runtime: { kind: "remote", remote: { url: "https://tickets.example/mcp" } }, credential: { kind: "none" }, exposure: { tools: ["*"] } },
};
const REST: ManifestDoc = {
  ...REMOTE, straza: { ...REMOTE.straza, runtime: { kind: "rest", rest: { baseUrl: "https://api.tickets.example", tools: [{ name: "list", access: "read", description: "Lists.", request: { method: "GET", path: "/t" } }] } } },
};
const role = { id: "r-1", name: "tickets-readers", kind: "application", description: "", server: "tickets", tools: ["list"], holder_count: 0, assigned_count: 0 };

// Seat is one signed-in person: the grants and administered servers of the
// check-in, may_change as strazad answers it on the row, whether the seat
// writes every server, whether it changes this one, whether it makes and
// deletes this server's roles, and whether it changes what a role with
// access reaches or what its calls do.
type Seat = { name: string; grants: string; servers?: number; may_change: boolean; global: boolean; changes: boolean; roles: boolean; access: boolean; reads: boolean };
const SEATS: Seat[] = [
  { name: "a full grant", grants: "full", may_change: true, global: true, changes: true, roles: true, access: true, reads: true },
  { name: "apps:read and apps:write", grants: "apps:read,apps:write", may_change: true, global: true, changes: true, roles: true, access: true, reads: true },
  { name: "an auditor with apps:read", grants: "apps:read,audit:read,identity:read", may_change: false, global: false, changes: false, roles: false, access: false, reads: true },
  { name: "apps:read with identity:write", grants: "apps:read,identity:read,identity:write", may_change: false, global: false, changes: false, roles: true, access: false, reads: true },
  { name: "apps:read with policy:write", grants: "apps:read,policy:read,policy:write", may_change: false, global: false, changes: false, roles: false, access: true, reads: true },
  { name: "a server's own admin", grants: "", servers: 1, may_change: true, global: false, changes: true, roles: true, access: true, reads: false },
  { name: "a server's own admin with apps:read", grants: "apps:read", servers: 1, may_change: true, global: false, changes: true, roles: true, access: true, reads: true },
];

const KEYED: ManifestDoc = { ...REMOTE, straza: { ...REMOTE.straza, credential: { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } } } };
const REPOS = { type: "repo", plural: "repos", list: { tool: "list" }, tools: { list: { argument: "repo" } } };
const NO_OBJECTS = { app: "tickets", type: "", objects: [], total: 0 };
const pinned = (credential: string) => ({ ...NO_OBJECTS, type: "repo", plural: "repos", pinned: REPOS, declared: REPOS, listing: { tool: "list", credential, outcome: "never", version: 0, count: 0 } });
const SECRETS = [
  { id: "s-1", scope: "app", role: "", kind: "static", fingerprint: "4be1", set_at: "2026-12-01T10:00:00Z" },
  { id: "s-2", scope: "role", role: "tickets-readers", kind: "static", fingerprint: "77a0", set_at: "2026-12-01T10:00:00Z" },
];

let manifest = REMOTE;
let seat = SEATS[0];
// live is what the stand-in answers beside the manifest.
let live: { status: string; roles: object[]; bound: boolean; secrets: object[]; objects: object };
async function sit(next: Seat) {
  seat = next;
  await checkin("id-token");
}

beforeEach(() => {
  manifest = REMOTE;
  live = { status: "running", roles: [role], bound: true, secrets: [], objects: NO_OBJECTS };
  sessionStorage.clear();
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = String(input).split("?")[0];
    const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    if (path === "/v1/checkin") return json({ session_token: "tok", user: "dana", admin_grants: seat.grants, admin_servers: seat.servers });
    if (path === "/v1/admin/apps") return json([{ id: "a-1", name: "tickets", runtime: manifest.straza?.runtime?.kind, status: live.status, tools: ["list"], offered: ["list"], reached_by: ["tickets-readers"], admin_role: "mcp-admin-tickets", may_change: seat.may_change, manifest }]);
    if (path === "/v1/admin/roles") return json(live.roles);
    if (path === "/v1/admin/apps/a-1/secrets") return json(live.secrets);
    if (path === "/v1/admin/apps/a-1/objects") return json(live.objects);
    if (path === "/v1/admin/bindings") return json(!live.bound ? [] : [{ id: "b-1", app: "tickets", role: "tickets-readers", tools: ["list"] }]);
    if (path === "/v1/admin/users" || path === "/v1/admin/policies" || path === "/v1/admin/drafts") return json({ items: [], next_cursor: "" });
    if (path.startsWith("/v1/admin/catalog")) return json({ entries: [] });
    if (path === "/v1/admin/config" || path === "/version" || path === "/v1/admin/entra") return json({});
    return json([]);
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  logout();
});

const show = (node: React.ReactNode) => render(<TooltipProvider>{node}</TooltipProvider>);
const names = () => screen.getAllByRole("button").map((b) => b.getAttribute("aria-label") || (b.textContent || "").trim());
const changeDoors = () => names().filter((n) => n.startsWith("Change "));

describe("the doors a seat is offered on a server", () => {
  it.each(SEATS)("the server's page for $name", async (s) => {
    await sit(s);
    const page = show(<ServerPage id="a-1" tab="overview" />);
    await screen.findByRole("heading", { level: 1, name: "tickets" });
    expect(names().includes("Remove server")).toBe(s.global);
    expect(changeDoors()).toEqual(s.changes ? ["Change connection", "Change server authentication", "Change tools and limits"] : []);
    page.unmount();
    const tools = show(<ServerPage id="a-1" tab="tools" />);
    await waitFor(() => expect(document.querySelector("[data-server-tools] tbody tr")).not.toBeNull());
    expect(changeDoors()).toEqual(s.changes ? ["Change tools"] : []);
    // The line that sends a person to their own server's roles is for the
    // server's own admin alone.
    expect(!!screen.queryByText(TOOLS_TAB_LINE)).toBe(s.changes && !s.global);
    tools.unmount();
    show(<ServerPage id="a-1" tab="manifest" />);
    await screen.findByText(/^apiVersion: straza\.dev/);
    expect(!!document.querySelector("[data-change-path]")).toBe(s.changes);
  });

  it.each(SEATS)("the page of a REST API server for $name", async (s) => {
    manifest = REST;
    await sit(s);
    const page = show(<ServerPage id="a-1" tab="overview" />);
    await screen.findByRole("heading", { level: 1, name: "tickets" });
    const own = ["Change server authentication", "Change tools and limits"];
    expect(changeDoors()).toEqual(s.global ? ["Change address and headers", ...own] : s.changes ? own : []);
    expect(!!screen.queryByText(ONLY_GLOBAL_REST)).toBe(s.changes && !s.global);
    page.unmount();
    show(<ServerPage id="a-1" tab="tools" />);
    await waitFor(() => expect(document.querySelector("[data-server-tools] tbody tr")).not.toBeNull());
    expect(changeDoors()).toEqual(s.global ? ["Change tools"] : []);
    expect(!!screen.queryByText(ONLY_GLOBAL_REST)).toBe(s.changes && !s.global);
  });

  it.each(SEATS)("the servers list for $name", async (s) => {
    await sit(s);
    show(<Servers />);
    await screen.findByText("tickets");
    expect(names().includes("Add MCP server")).toBe(s.global);
    // The line counts the servers a person administers, so a person who
    // reads the whole list has none.
    expect(!!document.querySelector("[data-admin-line]")).toBe(!s.reads);
  });

  it.each(SEATS)("the Add MCP server wizard for $name", async (s) => {
    await sit(s);
    show(<AddServer />);
    await waitFor(() => expect(!!screen.queryByText(REGISTER_NEEDS_GLOBAL)).toBe(!s.global));
    expect(!!document.querySelector("[data-wizard-foot]")).toBe(s.global);
  });

  it.each(SEATS)("a role's page for $name", async (s) => {
    await sit(s);
    show(<RolePage id="r-1" />);
    await waitFor(() => expect(document.querySelector("[data-global-admin]")?.getAttribute("data-global-admin")).toBe(String(s.global)));
  });

  it.each(SEATS)("the runtimes and the server's own token in the sheets for $name", async (s) => {
    await sit(s);
    const conn = show(<ConnectionFields name="tickets" base={REMOTE} c={readConnection(REMOTE)} set={vi.fn()} misses={[]} runtimes={["remote", "command", "oci"]} />);
    const command = screen.getByRole("radio", { name: (RUNTIMES.find((r) => r.key === "command") as { name: string }).name });
    expect(command.getAttribute("aria-disabled") === "true" || (command as HTMLButtonElement).disabled).toBe(!s.global);
    expect(within(conn.container).queryAllByText(RUNTIME_NEEDS_GLOBAL).length > 0).toBe(!s.global);
    conn.unmount();
    show(<CredentialFields base={REST} c={readCredential(REST)} set={vi.fn()} misses={[]} providers={[]} />);
    expect(!!screen.queryByText(ONLY_GLOBAL_SETS_TOKEN)).toBe(!s.global);
  });

  // buttons and facts read one part of the page: its buttons but for the
  // help icons, and its words without them.
  const buttons = (sel: string) => [...document.querySelectorAll(sel + " button")].map((b) => b.getAttribute("aria-label") || (b.textContent || "").trim()).filter((n) => !n.startsWith("Help: "));
  const facts = (sel: string) => {
    const el = (document.querySelector(sel) as HTMLElement).cloneNode(true) as HTMLElement;
    el.querySelectorAll("button").forEach((b) => b.remove());
    return (el.textContent || "").trim();
  };
  const serverPage = async (tab: string) => {
    const page = show(<ServerPage id="a-1" tab={tab} />);
    await screen.findByRole("heading", { level: 1, name: "tickets" });
    return page;
  };

  it.each(SEATS)("Pause, Recheck and Enable for $name", async (s) => {
    await sit(s);
    const lifecycle = () => names().filter((n) => ["Pause", "Recheck", "Enable"].includes(n));
    const running = await serverPage("overview");
    expect(lifecycle()).toEqual(s.changes ? ["Pause", "Recheck"] : []);
    expect(names()).toContain("Download app.yaml");
    running.unmount();
    live.status = "stopped";
    await serverPage("overview");
    expect(lifecycle()).toEqual(s.changes ? ["Recheck", "Enable"] : []);
  });

  it.each(SEATS)("the pin and the listing credential for $name", async (s) => {
    manifest = KEYED;
    live.objects = { ...NO_OBJECTS, declared: REPOS };
    await sit(s);
    const before = await serverPage("overview");
    await waitFor(() => expect(document.querySelector("[data-setup-card]")).not.toBeNull());
    expect(buttons("[data-setup-card]")).toEqual(s.changes ? ["Pin repos"] : []);
    expect(facts("[data-step='1']")).toBe("1Pin repos.");
    expect(facts("[data-listing-row]")).toBe("Pin repos first.");
    before.unmount();

    live.objects = pinned("missing");
    const missing = await serverPage("overview");
    await waitFor(() => expect(document.querySelector("[data-listing-state=missing]")).not.toBeNull());
    expect(buttons("[data-setup-card]")).toEqual(s.changes ? ["Set it"] : []);
    expect(facts("[data-step='1']")).toBe("Repos are pinned.");
    expect(buttons("[data-listing-row]")).toEqual(s.changes ? ["Set one"] : []);
    expect(facts("[data-listing-row]")).toBe("Not set.");
    missing.unmount();

    live.objects = pinned("set");
    await serverPage("overview");
    await waitFor(() => expect(document.querySelector("[data-listing-state=set]")).not.toBeNull());
    expect(buttons("[data-listing-row]")).toEqual(s.changes ? ["Set it again", "Remove"] : []);
    expect(facts("[data-listing-row]")).toMatch(/\S/);
  });

  it.each(SEATS)("the stored secrets for $name", async (s) => {
    manifest = KEYED;
    await sit(s);
    const doors = () => names().filter((n) => ["Set one", "Set it again", "Remove", "Add for a role"].includes(n));
    const none = await serverPage("overview");
    await screen.findByText("not stored");
    expect(doors()).toEqual(s.changes ? ["Set one", "Add for a role"] : []);
    none.unmount();
    live.secrets = SECRETS;
    await serverPage("overview");
    // The fingerprints and the role stay for every reader.
    await screen.findByText("4be1…");
    expect(within(document.querySelector("[data-role-secrets]") as HTMLElement).getByText("77a0…")).toBeTruthy();
    expect(facts("[data-role-secrets]")).toContain("tickets-readers");
    expect(doors()).toEqual(s.changes ? ["Set it again", "Remove", "Add for a role", "Remove"] : []);
  });

  it.each(SEATS)("the server's Roles tab for $name", async (s) => {
    await sit(s);
    const full = await serverPage("roles");
    await waitFor(() => expect(document.querySelector("[data-owned-role]")).not.toBeNull());
    expect(buttons("[data-server-roles]")).toEqual([...(s.roles ? ["Add role"] : []), ...(s.access ? ["Edit access"] : []), ...(s.roles ? ["Delete"] : [])]);
    expect(facts("[data-owned-role]")).toContain("tickets-readers");
    full.unmount();
    // A role with no access row offers its first row alone, which only a
    // change of the server gives.
    live.roles = [{ ...role, tools: [] }];
    live.bound = false;
    const bare = await serverPage("roles");
    await waitFor(() => expect(document.querySelector("[data-owned-role]")).not.toBeNull());
    expect(buttons("[data-owned-role]")).toEqual([...(s.changes ? ["Edit access"] : []), ...(s.roles ? ["Delete"] : [])]);
    bare.unmount();
    live.roles = [];
    await serverPage("roles");
    await waitFor(() => expect(document.querySelector("[data-server-roles]")).not.toBeNull());
    expect(buttons("[data-server-roles]")).toEqual(s.roles ? ["Add role"] : []);
    expect(facts("[data-server-roles]")).toMatch(/\S/);
  });

  it.each(SEATS)("the access of a role on its page for $name", async (s) => {
    await sit(s);
    const held = show(<RolePage id="r-1" />);
    await waitFor(() => expect(document.querySelector("[data-access=tickets]")).not.toBeNull());
    expect(buttons("[data-role-access]")).toEqual(["tickets", ...(s.access ? ["Edit access"] : []), ...(s.changes ? ["Remove access"] : [])]);
    // The row's button and the page's primary.
    expect(names().filter((n) => n === "Edit access")).toHaveLength(s.access ? 2 : 0);
    held.unmount();
    live.bound = false;
    show(<RolePage id="r-1" />);
    await waitFor(() => expect(document.querySelector("[data-no-access]")).not.toBeNull());
    expect(names().filter((n) => n === "Edit access")).toHaveLength(s.changes ? 1 : 0);
  });

  it.each(SEATS)("the description and the delete of a role on its page for $name", async (s) => {
    await sit(s);
    const doors = () => names().filter((n) => ["Change the description", "Delete role"].includes(n)).sort();
    const owned = show(<RolePage id="r-1" />);
    await waitFor(() => expect(document.querySelector("[data-access=tickets]")).not.toBeNull());
    expect(doors()).toEqual(s.roles ? ["Change the description", "Delete role"] : []);
    owned.unmount();
    // A role of no server is the identity area's alone.
    live.roles = [{ ...role, server: "", kind: "business", tools: [] }];
    live.bound = false;
    show(<RolePage id="r-1" />);
    await screen.findByRole("heading", { level: 1, name: "tickets-readers" });
    const identity = s.grants === "full" || s.grants.includes("identity:write");
    expect(doors()).toEqual(identity ? ["Change the description", "Delete role"] : []);
  });

  it.each(SEATS)("List again on the objects tab for $name", async (s) => {
    manifest = { ...KEYED, straza: { ...KEYED.straza, objects: REPOS } } as ManifestDoc;
    const failed = pinned("set");
    live.objects = { ...failed, listing: { ...failed.listing, outcome: "failed" } };
    await sit(s);
    await serverPage("objects");
    await waitFor(() => expect(document.querySelector("[data-objects-tab]")).not.toBeNull());
    expect(names().includes("List again")).toBe(s.changes);
  });
});
