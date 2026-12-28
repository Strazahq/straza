import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SelfServiceApp } from "./app";
import { ApiError, type SelfDevice, type ServerRow, connectToken, readSelf, selfDevices, selfEnrollToken, selfRequests, selfServers } from "@/lib/api";
import { CANCEL, CLOSE, USE_BROWSER } from "@/lib/approval-words";
import { notify } from "@/lib/notify";
import { ApproverError, boundDevice, enrollDevice, pending, selfUnenroll } from "./approver-api";
import type { ApproverRow } from "./rows";
import { type Enrollment, patchEnrollment } from "./store";
import { PASTE, SAVE_TOKEN, TOKEN_LABEL, actionName } from "./credential-words";
import * as W from "./words";

// The shell with a signed-in session and no enrolment, driven to each page
// through the address. The pages are the real ones over a mocked API, so a
// shell that hands a page an unstable door shows up here as the boundary's
// error text instead of the page.

// sessionStub is the hook's answer, mutable per test so the header can be
// read in each session state and for each standing.
const sessionStub = vi.hoisted(() => ({
  state: { kind: "signed-in", user: "alice", grants: "full", servers: 0, expiresAt: Date.now() + 300000 } as Record<string, unknown>,
}));
// stored is the record this browser holds when the page opens.
const stored = vi.hoisted(() => ({ rec: null as null | object as never }));
vi.mock("@/lib/use-session", () => ({
  useSession: () => ({ state: sessionStub.state, signedIn: vi.fn(), signOut: vi.fn(async () => undefined) }),
}));
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  readSelf: vi.fn(),
  selfServers: vi.fn(),
  selfRequests: vi.fn(),
  selfDevices: vi.fn(),
  selfEnrollToken: vi.fn(),
  connectToken: vi.fn(),
}));
vi.mock("./store", async (orig) => ({
  ...(await orig<typeof import("./store")>()),
  storageAvailable: () => true,
  storageOutlook: async () => "unknown",
  loadEnrollment: async () => stored.rec,
  patchEnrollment: vi.fn(async () => null),
  storedToken: async () => "",
  wipeEnrollment: async () => null,
  requestDurable: async () => true,
  saveEnrollment: async () => true,
}));
// A setup that lands registers a key and then reads the device lane, which
// answers nothing here.
vi.mock("./approver-api", async (orig) => ({
  ...(await orig<typeof import("./approver-api")>()),
  enrollDevice: vi.fn(),
  selfUnenroll: vi.fn(),
  pending: vi.fn(async () => []),
  history: vi.fn(async () => ({ items: [], next_cursor: "" })),
}));
vi.mock("./sign", async (orig) => ({
  ...(await orig<typeof import("./sign")>()),
  generateDeviceKey: vi.fn(async () => ({ privateKey: "private", publicKey: "public" })),
  exportPublicKeyB64: vi.fn(async () => "PUB"),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("./push", () => ({ teardown: vi.fn(), retireOldWorker: vi.fn(), support: () => ({ available: false, why: "" }), sync: vi.fn(), enable: vi.fn(), disable: vi.fn() }));

const SIGNED_IN = { kind: "signed-in", user: "alice", grants: "full", servers: 0, expiresAt: Date.now() + 300000 };
const midpoint: ServerRow = { app: "midpoint", runtime: "remote", kind: "oauth", provider: "keycloak", agents: "own", reached: true, connected: false };
const none: ServerRow = { app: "demo-tools", runtime: "remote", kind: "none", reached: true };
const github: ServerRow = { app: "github", runtime: "remote", kind: "token", reached: true, connected: false };

const held: ApproverRow = {
  id: "apr_push", created_at: new Date(Date.now() - 30000).toISOString(), expires_at: new Date(Date.now() + 100000).toISOString(),
  requester: { username: "altair", kind: "nhi" }, origin: {}, rule_id: "push-needs-yes", set_name: "agent-guardrails",
  summary: { tool: "shell.exec" }, args_preview: "git push origin main", approver_users: ["alice"],
};

const laptop: SelfDevice = { id: "apd_laptop", name: "Chrome on macOS", platform: "browser", key_security_level: "software", created_at: new Date().toISOString(), notifies: false };

const countOf = (tab: string) => (document.querySelector('[data-count="' + tab + '"]') as HTMLElement | null)?.textContent ?? null;
const notice = () => document.querySelector("[data-notice]") as HTMLElement | null;
const tabHead = () => screen.getByRole("heading", { level: 1 });
const entry = (page: string) => document.querySelector('[data-nav="' + page + '"]') as HTMLElement | null;
// noDevice waits for the row of a person with nothing to approve with, which
// a lazy page draws; a loaded machine takes more than the default second to
// load one.
const noDevice = () => screen.findByText("No device to approve with", undefined, { timeout: 5000 });
// narrow makes the window one under 720 px.
const narrow = () => vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
  matches: query === "(max-width: 719.98px)", media: query, onchange: null,
  addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
}) as MediaQueryList);

beforeEach(() => {
  vi.clearAllMocks();
  stored.rec = null as never;
  vi.mocked(pending).mockReset().mockResolvedValue([]);
  sessionStub.state = { ...SIGNED_IN };
  sessionStorage.clear();
  // The tour has a suite of its own, so its offer stays away here.
  localStorage.setItem("straza.self-service.tour", "seen");
  vi.mocked(readSelf).mockResolvedValue({ username: "alice", user_kind: "human", admin_grants: "full", enroll_channels: ["browser", "mobile"], sponsored: ["joe-java-developer-agent", "sam-sre-agent"] });
  vi.mocked(selfServers).mockImplementation(async (user = "") => (user ? [none, midpoint] : []));
  vi.mocked(selfRequests).mockResolvedValue({ requests: [] });
  vi.mocked(selfDevices).mockResolvedValue({ devices: [] });
  window.history.replaceState(null, "", "/self-service/");
});
afterEach(() => {
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/self-service/");
});

describe("the self-service shell", () => {
  it("opens on Home with its head and what waits there", async () => {
    render(<SelfServiceApp />);
    expect(await noDevice()).toBeTruthy();
    expect(tabHead().textContent).toBe("Home");
    // The head is the title alone, with no sentence under it.
    expect(document.querySelector("[data-tab-head=home] p")).toBeNull();
    expect(screen.queryByText(/This screen hit an error/)).toBeNull();
  });

  it("draws a left menu with the four pages and the console's door, and the person's menu at the top right", async () => {
    render(<SelfServiceApp />);
    const menu = document.querySelector("[data-sidebar]") as HTMLElement;
    expect(within(menu).getByText("STRAZA")).toBeTruthy();
    const nav = within(menu).getByRole("navigation", { name: "Self-service" });
    expect(within(nav).getAllByRole("link").map((a) => [a.textContent, a.getAttribute("href"), a.getAttribute("aria-current")])).toEqual([
      ["Home", "/self-service/", "page"],
      ["Approvals", "/self-service/approvals", null],
      ["MCP servers", "/self-service/servers", null],
      ["Devices", "/self-service/devices", null],
    ]);
    const header = document.querySelector("[data-self-header]") as HTMLElement;
    const me = header.querySelector("[data-signed-in]") as HTMLElement;
    expect([me.getAttribute("data-signed-in"), me.textContent]).toEqual(["alice", "alice"]);
    await waitFor(() => expect(vi.mocked(readSelf)).toHaveBeenCalled());
    await noDevice();
    await userEvent.click(me);
    expect((await screen.findAllByRole("menuitem")).map((i) => i.textContent)).toEqual(["Tour", "Sign out"]);
  });

  it.each([
    ["a global admin", "full", 0, true],
    ["an area admin", "policy:read", 0, true],
    ["a person who administers an MCP server", "", 1, true],
    ["everybody else", "", 0, false],
  ])("offers the console to %s: %s, %i", async (_who, grants, servers, door) => {
    sessionStub.state = { ...SIGNED_IN, user: "grace", grants, servers };
    const { unmount } = render(<SelfServiceApp />);
    const aside = () => document.querySelector("[data-sidebar] [data-nav=console]");
    expect([aside()?.textContent ?? null, aside()?.getAttribute("href") ?? null]).toEqual(door ? ["Console", "/console/"] : [null, null]);
    unmount();
    narrow();
    render(<SelfServiceApp />);
    expect(document.querySelector("[data-sidebar]")).toBeNull();
    expect(!!document.querySelector("[data-self-header] [data-nav=console]")).toBe(door);
  });

  it("puts the pages in a row of tabs under the header in a window under 720 px", async () => {
    narrow();
    render(<SelfServiceApp />);
    const header = document.querySelector("[data-self-header]") as HTMLElement;
    expect(within(header).getByText("STRAZA")).toBeTruthy();
    const nav = screen.getByRole("navigation", { name: "Self-service" });
    expect(header.contains(nav)).toBe(false);
    expect(within(nav).getAllByRole("link").map((a) => a.textContent)).toEqual(["Home", "Approvals", "MCP servers", "Devices"]);
    await userEvent.click(entry("devices")!);
    await waitFor(() => expect(tabHead().textContent).toBe("Devices"));
  });

  it("leaves a press with a modifier key to the browser", async () => {
    render(<SelfServiceApp />);
    await noDevice();
    const press = new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true });
    // jsdom navigates nowhere, so what counts is that the page did not take it.
    document.addEventListener("click", (e) => { expect(e.defaultPrevented).toBe(false); e.preventDefault(); }, { once: true });
    entry("devices")!.dispatchEvent(press);
    expect(window.location.pathname).toBe("/self-service/");
    expect(tabHead().textContent).toBe("Home");
  });

  it("counts in the menu what waits for the person, and draws no zero", async () => {
    vi.mocked(selfServers).mockImplementation(async (user = "") => (user ? [none] : [github]));
    vi.mocked(selfRequests).mockImplementation((async (scope: string) => ({ requests: scope === "decidable" ? [held] : [] })) as typeof selfRequests);
    render(<SelfServiceApp />);
    await waitFor(() => expect(countOf("approvals")).toBe("1"), { timeout: 5000 });
    await waitFor(() => expect(countOf("servers")).toBe("1"));
    // Home shows all three: the request, the server and the missing device.
    await waitFor(() => expect(countOf("home")).toBe("3"));
    expect(countOf("devices")).toBeNull();
  });

  it.each(["/self-service/servers", "/self-service/devices"])("counts the approvals that wait at %s too, read with the sign-in session", async (path) => {
    vi.mocked(selfRequests).mockImplementation((async (scope: string) => ({ requests: scope === "decidable" ? [held, { ...held, id: "apr_done", state: "denied" }] : [] })) as typeof selfRequests);
    window.history.replaceState(null, "", path);
    const { unmount } = render(<SelfServiceApp />);
    await waitFor(() => expect(countOf("approvals")).toBe("1"), { timeout: 5000 });
    expect(vi.mocked(selfRequests).mock.calls).toEqual([["decidable"]]);
    expect(vi.mocked(pending)).not.toHaveBeenCalled();
    unmount();
    vi.mocked(selfRequests).mockClear().mockRejectedValue(new ApiError("unreachable", 0, true));
    render(<SelfServiceApp />);
    await waitFor(() => expect(vi.mocked(selfRequests)).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 50));
    expect(countOf("approvals")).toBeNull();
  });

  it("draws no count when nothing waits", async () => {
    vi.mocked(selfDevices).mockResolvedValue({ devices: [laptop] });
    render(<SelfServiceApp />);
    expect(await screen.findByText("Nothing to do", undefined, { timeout: 5000 })).toBeTruthy();
    expect(document.querySelector("[data-count]")).toBeNull();
  });

  it("draws no count, and does not say that there is nothing to do, when the requests could not be read", async () => {
    vi.mocked(selfDevices).mockResolvedValue({ devices: [laptop] });
    vi.mocked(selfRequests).mockRejectedValue(new ApiError("unreachable", 0, true));
    render(<SelfServiceApp />);
    expect((await screen.findByRole("alert", undefined, { timeout: 5000 })).textContent).toBe(W.NO_ANSWER);
    expect(countOf("approvals")).toBeNull();
    expect(screen.queryByText("Nothing to do")).toBeNull();
  });

  it("reads the servers' accounts once after sign-in, the person's and each sponsored agent's", async () => {
    render(<SelfServiceApp />);
    await waitFor(() => expect(vi.mocked(selfServers)).toHaveBeenCalledTimes(3));
    expect(vi.mocked(selfServers).mock.calls.map((c) => c[0])).toEqual(["", "joe-java-developer-agent", "sam-sre-agent"]);
    await new Promise((r) => setTimeout(r, 50));
    expect(vi.mocked(selfServers)).toHaveBeenCalledTimes(3);
  });

  it("renders MCP servers with the agents' rows, which keeps its own reads, without an update loop", async () => {
    window.history.replaceState(null, "", "/self-service/servers");
    render(<SelfServiceApp />);
    await waitFor(() => expect(document.querySelectorAll('[data-server=midpoint] [data-caller]').length).toBe(2), { timeout: 5000 });
    expect(screen.queryByText(/This screen hit an error/)).toBeNull();
    // The shell's read and the page's own, three calls each.
    await waitFor(() => expect(vi.mocked(selfServers)).toHaveBeenCalledTimes(6));
    await new Promise((r) => setTimeout(r, 50));
    expect(vi.mocked(selfServers)).toHaveBeenCalledTimes(6);
  });

  it("follows on Home what was done on MCP servers", async () => {
    vi.mocked(selfServers).mockImplementation(async (user = "") => (user ? [] : [github]));
    vi.mocked(connectToken).mockResolvedValue({ fingerprint: "1a2b", set_by: "alice", allow_agents: false } as never);
    render(<SelfServiceApp />);
    await userEvent.click(await screen.findByRole("button", { name: "Open github" }, { timeout: 5000 }));
    await userEvent.click(await screen.findByRole("button", { name: actionName(PASTE, "github") }, { timeout: 5000 }));
    await userEvent.type(await screen.findByLabelText(TOKEN_LABEL), "ghp_1");
    await userEvent.click(screen.getByRole("button", { name: SAVE_TOKEN }));
    await waitFor(() => expect(countOf("servers")).toBeNull());
    await userEvent.click(entry("home")!);
    await noDevice();
    expect(document.querySelector("[data-problem]")).toBeNull();
  });

  it.each([
    ["approvals", "Approvals", "/self-service/approvals"],
    ["servers", "MCP servers", "/self-service/servers"],
    ["devices", "Devices", "/self-service/devices"],
  ] as const)("opens %s under its own head and title, and moves focus to the head", async (page, name, path) => {
    render(<SelfServiceApp />);
    expect(document.title).toBe("Straza \u00b7 Home");
    await noDevice();
    await userEvent.click(entry(page)!);
    await waitFor(() => expect(tabHead().textContent).toBe(name));
    expect(document.title).toBe("Straza \u00b7 " + name);
    expect(entry(page)!.getAttribute("aria-current")).toBe("page");
    await waitFor(() => expect(document.activeElement).toBe(tabHead()));
    expect(window.location.pathname).toBe(path);
    // The move is one the browser's Back undoes.
    act(() => window.history.back());
    await waitFor(() => expect(tabHead().textContent).toBe("Home"));
  });

  it("does not move focus when the page first opens", async () => {
    render(<SelfServiceApp />);
    await noDevice();
    expect(document.activeElement).not.toBe(tabHead());
  });

  it.each<[string, SelfDevice[], boolean]>([
    ["at the head of Devices beside a device that is there", [laptop], true],
    ["in the one row of a person with none", [], false],
  ])("offers Add a phone %s", async (_what, devices, atHead) => {
    vi.mocked(selfDevices).mockResolvedValue({ devices });
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    const add = await screen.findByRole("button", { name: "Add a phone" }, { timeout: 5000 });
    await waitFor(() => expect(document.querySelectorAll("[data-devices] > li").length).toBeGreaterThan(0), { timeout: 5000 });
    expect(document.querySelector("[data-tab-head=devices]")!.contains(add)).toBe(atHead);
    expect(screen.getAllByRole("button", { name: "Add a phone" })).toHaveLength(1);
  });

  it("opens the request an old address names on Approvals before setup, and closing it takes the name out of the address", async () => {
    vi.mocked(selfRequests).mockImplementation((async (scope: string) => ({ requests: scope === "decidable" ? [held] : [] })) as typeof selfRequests);
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    const dialog = await screen.findByRole("dialog", undefined, { timeout: 5000 });
    expect(dialog.getAttribute("data-request-dialog")).toBe("apr_push");
    expect(document.querySelector("[data-tab-head=approvals]")).not.toBeNull();
    expect(window.location.pathname).toBe("/self-service/approvals/apr_push");
    await userEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(document.querySelector("[data-request-dialog]")).toBeNull());
    expect(window.location.pathname).toBe("/self-service/approvals");
  });

  it("lands the old address on Devices and replaces it in the address bar", async () => {
    window.history.replaceState(null, "", "/self-service/browser");
    render(<SelfServiceApp />);
    await waitFor(() => expect(tabHead().textContent).toBe("Devices"));
    expect(window.location.pathname).toBe("/self-service/devices");
  });

  it("shows a sign-in that failed as the notice, which Dismiss takes away", async () => {
    sessionStorage.setItem("straza.signin.problem", JSON.stringify("Your identity provider did not sign you in. Press Sign in to try again."));
    render(<SelfServiceApp />);
    expect(notice()!.textContent).toBe("Your identity provider did not sign you in. Press Sign in to try again.");
    // The notice sits above the page's head.
    expect(notice()!.compareDocumentPosition(tabHead()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: W.DISMISS }));
    expect(notice()).toBeNull();
  });

  it("says Straza did not answer in place of the session module's sentence for a server it could not reach", async () => {
    sessionStorage.setItem("straza.signin.problem", JSON.stringify("Straza did not answer. Check that it is running, then press Sign in again."));
    render(<SelfServiceApp />);
    expect(notice()!.textContent).toBe(W.NO_ANSWER);
  });
});

describe("the focus after the setup dialog", () => {
  // ways are the three ways a person closes the setup dialog without
  // setting anything up.
  const ways: [string, (dialog: HTMLElement) => Promise<void>][] = [
    ["Escape", async () => { await userEvent.keyboard("{Escape}"); }],
    ["Cancel", async (dialog) => { await userEvent.click(within(dialog).getByRole("button", { name: CANCEL })); }],
    ["its close button", async (dialog) => { await userEvent.click(within(dialog).getByRole("button", { name: "Close" })); }],
  ];
  const setupDialog = () => screen.findByRole("dialog", { name: W.SETUP_BROWSER }, { timeout: 5000 });
  const title = () => document.querySelector("[data-tab-head] h1") as HTMLElement;
  const gone = () => waitFor(() => expect(document.querySelector("[data-setup-dialog]")).toBeNull());
  // opener waits for the button that opens the setup on the open page.
  const opener = () => waitFor(() => {
    const el = document.querySelector("[data-setup-browser]") as HTMLElement | null;
    if (!el) throw new Error("no Set up this browser yet");
    return el;
  }, { timeout: 5000 });

  it.each(ways)("goes back to Use this browser on Home after %s", async (_way, close) => {
    render(<SelfServiceApp />);
    const button = await opener();
    await userEvent.click(button);
    await close(await setupDialog());
    await gone();
    await waitFor(() => expect(document.activeElement).toBe(button));
  });

  it.each(ways)("goes back to Use this browser on Devices after %s", async (_way, close) => {
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    const button = await opener();
    expect(document.querySelector("[data-tab-head=devices]")).not.toBeNull();
    await userEvent.click(button);
    await close(await setupDialog());
    await gone();
    await waitFor(() => expect(document.activeElement).toBe(button));
  });

  it.each(ways)("goes to the page's title after %s when a request opened it, since the request's dialog closed", async (_way, close) => {
    vi.mocked(selfRequests).mockImplementation((async (scope: string) => ({ requests: scope === "decidable" ? [held] : [] })) as typeof selfRequests);
    render(<SelfServiceApp />);
    await userEvent.click(await screen.findByRole("button", { name: /^Review / }, { timeout: 5000 }));
    const request = await screen.findByRole("dialog");
    expect(request.querySelector("[data-needs-device]")!.textContent).toBe(W.ANSWER_NEEDS_DEVICE);
    await userEvent.click(within(request).getByRole("button", { name: USE_BROWSER }));
    await close(await setupDialog());
    await gone();
    expect(document.querySelector("[data-request-dialog]")).toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(title()));
  });

  it("goes to the page's title after a setup that landed, since the row is gone", async () => {
    vi.mocked(selfEnrollToken).mockResolvedValue({ enroll_token: "etk-1", expires_in: 120, project: { id: "prj_01", name: "acme-prod" }, user: { id: "u-alice", username: "alice" } } as never);
    vi.mocked(enrollDevice).mockResolvedValue({ approver_device_id: "apd_01", device_token: "dt-live", expires_in: 2592000, user: { id: "u-alice", username: "alice" } } as never);
    render(<SelfServiceApp />);
    await userEvent.click(await opener());
    const dialog = await setupDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: W.SET_UP }));
    await gone();
    expect(document.querySelector("[data-setup-browser]")).toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(title()));
  });
});

describe("a browser that waits to be allowed", () => {
  const until = (ms: number) => new Date(Date.now() + ms).toISOString();
  const waits = new ApproverError("This device cannot approve yet, because it waits to be allowed.", { status: 403, code: "device_pending" });
  const rec = {
    deviceId: "apd_01", deviceToken: "dt-live", tokenExpiresAt: Date.now() + 86400000, project: null, user: { id: "u-alice", username: "alice" },
    webpush: null, keys: { privateKey: "private", publicKey: "public" }, deviceName: "Chrome on macOS", enrolledAt: until(0), pendingUntil: until(10 * 60000),
  } as unknown as Enrollment;
  // revoked is what the approver lane does on 401 device_revoked: it tells
  // the bound device, then throws.
  const revoked = async () => { await boundDevice()!.onRevoked(); throw new ApproverError("revoked", { status: 401, code: "device_revoked", revoked: true }); };
  const banner = () => waitFor(() => {
    const el = document.querySelector("[data-waiting-here]") as HTMLElement | null;
    if (!el) throw new Error("no banner yet");
    return el;
  }, { timeout: 5000 });
  const poll = () => act(async () => { await vi.advanceTimersByTimeAsync(3000); });
  const dialogStep = () => document.querySelector("[data-setup-dialog]")?.getAttribute("data-setup-dialog");

  beforeEach(() => { vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] }); });
  afterEach(() => vi.useRealTimers());

  const setUp = async () => {
    vi.mocked(selfEnrollToken).mockResolvedValue({ enroll_token: "etk-1", expires_in: 120, user: { id: "u-alice", username: "alice" } } as never);
    vi.mocked(enrollDevice).mockResolvedValue({ approver_device_id: "apd_01", device_token: "dt-live", expires_in: 604800, user: { id: "u-alice", username: "alice" }, state: "pending", pending_until: until(10 * 60000) } as never);
    render(<SelfServiceApp />);
    await noDevice();
    await userEvent.click(document.querySelector("[data-setup-browser]") as HTMLElement);
    const dialog = await screen.findByRole("dialog", { name: W.SETUP_BROWSER }, { timeout: 5000 });
    await userEvent.click(within(dialog).getByRole("button", { name: W.SET_UP }));
    await waitFor(() => expect(dialogStep()).toBe("waiting"));
  };

  it("asks until the phone allowed it, then closes the dialog and says that this browser approves", async () => {
    vi.mocked(pending).mockRejectedValue(waits);
    await setUp();
    await poll();
    expect(dialogStep()).toBe("waiting");
    expect(vi.mocked(notify.ok)).not.toHaveBeenCalled();

    vi.mocked(pending).mockResolvedValue([]);
    await poll();
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.setUpToast("alice")));
    expect(vi.mocked(notify.ok)).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(document.querySelector("[data-setup-dialog]")).toBeNull());
    expect(document.querySelector("[data-waiting-here]")).toBeNull();
    expect(document.querySelector("[data-setup-browser]")).toBeNull();
    expect(vi.mocked(patchEnrollment)).toHaveBeenCalledWith({ pendingUntil: undefined });
  });

  it("says in the open dialog that it was denied, and posts no second notice", async () => {
    vi.mocked(pending).mockRejectedValue(waits);
    await setUp();
    vi.mocked(pending).mockImplementation(revoked);
    await poll();
    await waitFor(() => expect(dialogStep()).toBe("denied"));
    expect(notice()).toBeNull();
  });

  it("keeps waiting after the dialog closed, shows the row, and then says in a notice that it was removed", async () => {
    vi.mocked(pending).mockRejectedValue(waits);
    await setUp();
    const foot = document.querySelector("[data-setup-dialog] [data-slot=dialog-footer]") as HTMLElement;
    await userEvent.click(within(foot).getByRole("button", { name: CLOSE }));
    await waitFor(() => expect(document.querySelector("[data-setup-dialog]")).toBeNull());
    expect(await banner()).toBeTruthy();

    vi.mocked(pending).mockImplementation(revoked);
    await poll();
    await waitFor(() => expect(notice()?.textContent).toContain(W.REVOKED));
    expect(document.querySelector("[data-waiting-here]")).toBeNull();
    expect(await noDevice()).toBeTruthy();
  });

  it("posts no notice when the person removed this browser and a read of the wait answers late", async () => {
    stored.rec = rec as never;
    let late = () => {};
    // The first read says that the browser waits, and the next one hangs.
    vi.mocked(pending).mockRejectedValueOnce(waits).mockImplementation(async () => {
      const dev = boundDevice()!;
      await new Promise<void>((r) => { late = r; });
      await dev.onRevoked();
      throw new ApproverError("revoked", { status: 401, code: "device_revoked", revoked: true });
    });
    vi.mocked(selfUnenroll).mockResolvedValue(true);
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    await userEvent.click(within(await banner()).getByRole("button", { name: W.removeName("Chrome on macOS") }));
    await userEvent.click(await screen.findByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.REMOVED_TOAST));
    await act(async () => { late(); });
    expect(notice()).toBeNull();
    expect(document.querySelector("[data-waiting-here]")).toBeNull();
  });

  it("goes on waiting after a reload, through answers that say nothing about the wait", async () => {
    stored.rec = rec as never;
    vi.mocked(pending).mockRejectedValue(waits);
    render(<SelfServiceApp />);
    await banner();
    vi.mocked(pending).mockRejectedValue(new ApproverError("Straza did not answer", { unreachable: true }));
    await poll();
    vi.mocked(pending).mockRejectedValue(new ApproverError("too many requests", { status: 429 }));
    await poll();
    expect(await banner()).toBeTruthy();
    expect(notice()).toBeNull();

    vi.mocked(pending).mockResolvedValue([]);
    await poll();
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.setUpToast("alice")));
    expect(vi.mocked(notify.ok)).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(document.querySelector("[data-waiting-here]")).toBeNull());
  });

  it("takes a browser that was allowed while the page was closed as set up, whatever its clock says", async () => {
    stored.rec = { ...rec, pendingUntil: until(-60 * 60000) } as never;
    render(<SelfServiceApp />);
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.setUpToast("alice")));
    expect(vi.mocked(notify.ok)).toHaveBeenCalledTimes(1);
    expect(document.querySelector("[data-waiting-here]")).toBeNull();
  });

  it("opens the setup dialog on the code when a request asks to set up this browser", async () => {
    stored.rec = rec as never;
    vi.mocked(pending).mockRejectedValue(waits);
    vi.mocked(selfRequests).mockImplementation((async (scope: string) => ({ requests: scope === "decidable" ? [held] : [] })) as typeof selfRequests);
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    const request = await screen.findByRole("dialog", undefined, { timeout: 5000 });
    await userEvent.click(within(request).getByRole("button", { name: USE_BROWSER }));
    await waitFor(() => expect(dialogStep()).toBe("waiting"), { timeout: 5000 });
    expect(selfEnrollToken).not.toHaveBeenCalled();
  });
});
