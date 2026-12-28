import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, type SelfDevice, readSelf, selfDevices, selfRequests, selfServers } from "@/lib/api";
import { SelfServiceApp } from "./app";
import type { ApproverRow } from "./rows";
import { rememberTour, tourSeen, tourStepsOf } from "./tour-steps";

// The tour over the real shell with a signed-in session and a mocked API:
// when it offers itself, what each step points at, and every way it ends.

const session = vi.hoisted(() => ({ grants: "full" }));
vi.mock("@/lib/use-session", () => ({
  useSession: () => ({ state: { kind: "signed-in", user: "alice", grants: session.grants, servers: 0, expiresAt: Date.now() + 300000 }, signedIn: vi.fn(), signOut: vi.fn(async () => undefined) }),
}));
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  readSelf: vi.fn(),
  selfServers: vi.fn(),
  selfRequests: vi.fn(),
  selfDevices: vi.fn(),
}));
vi.mock("./store", async (orig) => ({
  ...(await orig<typeof import("./store")>()),
  storageAvailable: () => true,
  storageOutlook: async () => "unknown",
  loadEnrollment: async () => null,
}));

const KEY = "straza.self-service.tour";
const laptop: SelfDevice = { id: "apd_laptop", name: "Chrome on macOS", platform: "browser", key_security_level: "software", created_at: new Date().toISOString(), notifies: false };
const held = (id: string): ApproverRow => ({
  id, created_at: new Date(Date.now() - 30000).toISOString(), expires_at: new Date(Date.now() + 100000).toISOString(),
  requester: { username: "altair", kind: "nhi" }, origin: {}, rule_id: "push-needs-yes", set_name: "agent-guardrails",
  summary: { tool: "shell.exec" }, args_preview: "git push origin main", approver_users: ["alice"],
});
// waiting is what the next read of the requests answers.
let waiting: ApproverRow[] = [];
const account = (...enroll_channels: string[]) => vi.mocked(readSelf).mockResolvedValue({ username: "alice", user_kind: "human", admin_grants: "", enroll_channels, sponsored: [] });

const offer = () => document.querySelector("[data-tour-offer]") as HTMLElement | null;
const step = () => document.querySelector("[data-tour-step]") as HTMLElement | null;
const press = (name: string) => userEvent.click(within((step() || offer())!).getByRole("button", { name }));
const offered = () => waitFor(() => expect(offer()).not.toBeNull(), { timeout: 5000 });
// quiet waits until Home has read all it reads.
const quiet = async () => {
  await waitFor(() => expect(vi.mocked(selfRequests).mock.calls.length).toBeGreaterThanOrEqual(1), { timeout: 5000 });
  await new Promise((r) => setTimeout(r, 120));
};
const arrive = async (rows: ApproverRow[]) => {
  waiting = rows;
  // Coming back to the window reads the requests again once a read is some
  // seconds old, and the queue's own timer does too.
  await act(async () => { await vi.advanceTimersByTimeAsync(10000); });
};
const narrow = () => vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
  matches: query === "(max-width: 719.98px)", media: query, onchange: null,
  addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
}) as MediaQueryList);

beforeEach(() => {
  vi.clearAllMocks();
  session.grants = "full";
  waiting = [];
  localStorage.clear();
  sessionStorage.clear();
  account("browser", "mobile");
  vi.mocked(selfServers).mockResolvedValue([]);
  vi.mocked(selfDevices).mockResolvedValue({ devices: [laptop] });
  vi.mocked(selfRequests).mockImplementation((async (scope: string) => ({ requests: scope === "decidable" ? waiting : [] })) as typeof selfRequests);
  Element.prototype.scrollIntoView = vi.fn();
  window.history.replaceState(null, "", "/self-service/");
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  localStorage.clear();
  window.history.replaceState(null, "", "/self-service/");
});

describe("the steps of the tour", () => {
  const may = (browser: boolean, mobile: boolean) => ({ kind: "read", browser, mobile }) as const;
  it.each([
    ["an admin who may approve from a browser or a phone", may(true, true), true, "approvals servers devices console"],
    ["a person who may approve from a browser", may(true, false), false, "approvals servers devices"],
    ["a person who may approve from a phone", may(false, true), false, "approvals servers devices"],
    ["an admin who may not approve", may(false, false), true, "servers console"],
    ["a person who may not approve, since one entry needs no tour", may(false, false), false, ""],
    ["an account that is not read yet", { kind: "reading" } as const, true, ""],
    ["an account that could not be read", { kind: "error" } as const, true, ""],
  ])("for %s", (_who, standing, console, keys) => {
    expect(tourStepsOf(standing, console).map((s) => s.key).join(" ")).toBe(keys);
  });

  it("says one sentence under the name of each entry", () => {
    expect(tourStepsOf(may(true, true), true).map((s) => [s.title, s.text])).toEqual([
      ["Approvals", "Calls that wait for your yes or no."],
      ["MCP servers", "The servers you and your agents call, and the account used there."],
      ["Devices", "The browsers and phones you approve from."],
      ["Console", "Users, roles, servers and policy."],
    ]);
  });

  it("remembers without a name, and goes on without storage", () => {
    expect(tourSeen()).toBe(false);
    rememberTour();
    expect(tourSeen()).toBe(true);
    expect(JSON.stringify({ ...localStorage })).not.toContain("alice");
    const broken = { getItem: () => { throw new Error("no storage"); }, setItem: () => { throw new Error("no storage"); }, clear: () => undefined };
    vi.stubGlobal("localStorage", broken);
    expect(tourSeen()).toBe(false);
    expect(() => rememberTour()).not.toThrow();
    vi.unstubAllGlobals();
  });
});

describe("the offer", () => {
  it("asks once in the corner of Home, and starts nothing by itself", async () => {
    render(<SelfServiceApp />);
    await offered();
    expect(offer()!.textContent).toBe("Take a tour?4 stepsSkipStart");
    expect(step()).toBeNull();
    expect(offer()!.contains(document.activeElement)).toBe(false);
  });

  it("counts the steps that the person gets", async () => {
    session.grants = "";
    render(<SelfServiceApp />);
    await offered();
    expect(offer()!.textContent).toContain("3 steps");
  });

  it.each<[string, () => void]>([
    ["an approval waits", () => { waiting = [held("apr_1")]; }],
    ["the approvals could not be read", () => { vi.mocked(selfRequests).mockRejectedValue(new ApiError("unreachable", 0, true)); }],
    ["the account could not be read", () => { vi.mocked(readSelf).mockRejectedValue(new ApiError("unreachable", 0, true)); }],
    ["there would be one step", () => { session.grants = ""; account(); }],
    ["this browser's reader has seen it", () => { localStorage.setItem(KEY, "seen"); }],
    ["the address is a page under Home", () => { window.history.replaceState(null, "", "/self-service/devices"); }],
    ["the address names a request", () => { window.history.replaceState(null, "", "/self-service/requests/apr_1"); }],
  ])("stays away while %s", async (_what, arrange) => {
    arrange();
    render(<SelfServiceApp />);
    await (window.location.pathname === "/self-service/devices" ? new Promise((r) => setTimeout(r, 200)) : quiet());
    expect(offer()).toBeNull();
    expect(step()).toBeNull();
  });

  it("is gone for good after Skip", async () => {
    const { unmount } = render(<SelfServiceApp />);
    await offered();
    await press("Skip");
    expect(offer()).toBeNull();
    expect(localStorage.getItem(KEY)).not.toBeNull();
    unmount();
    render(<SelfServiceApp />);
    await quiet();
    expect(offer()).toBeNull();
  });
});

describe("the steps on the page", () => {
  const start = async () => {
    render(<SelfServiceApp />);
    await offered();
    await press("Start");
    await waitFor(() => expect(step()).not.toBeNull());
  };
  const names = () => within(step()!).getAllByRole("button").map((b) => b.textContent);

  it("walks from entry to entry, points at each and says where it is, and Done ends it", async () => {
    await start();
    const seen: string[][] = [];
    for (;;) {
      expect(document.querySelector("[data-tour-spot]")!.getAttribute("data-tour-spot")).toBe(step()!.getAttribute("data-tour-step"));
      expect(document.querySelector('[data-nav="' + step()!.getAttribute("data-tour-step") + '"]')).not.toBeNull();
      seen.push([step()!.textContent!, ...names().map(String)]);
      // The focus is on what goes on.
      expect(document.activeElement?.textContent).toMatch(/^(Next|Done)$/);
      if (names().includes("Done")) break;
      await press("Next");
    }
    expect(seen.map(([, ...buttons]) => buttons)).toEqual([["Skip", "Next"], ["Skip", "Back", "Next"], ["Skip", "Back", "Next"], ["Back", "Done"]]);
    expect(seen[0][0]).toContain("Calls that wait for your yes or no.1 of 4");
    expect(seen[3][0]).toContain("4 of 4");
    await press("Done");
    await waitFor(() => expect(step()).toBeNull());
    expect(localStorage.getItem(KEY)).not.toBeNull();
    expect(offer()).toBeNull();
    // What started it is gone, so the page's head has the focus.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { level: 1 })));
  });

  it("goes back a step", async () => {
    await start();
    await press("Next");
    await press("Back");
    expect(step()!.getAttribute("data-tour-step")).toBe("approvals");
    expect(document.activeElement?.textContent).toBe("Next");
  });

  it("is a dialog that is named and said, and keeps the focus inside", async () => {
    await start();
    const dialog = screen.getByRole("dialog", { name: "Approvals", description: "Calls that wait for your yes or no." });
    expect(dialog.querySelector("[aria-live=polite][aria-atomic=true]")?.textContent).toBe("ApprovalsCalls that wait for your yes or no.");
    for (let i = 0; i < 5; i++) {
      await userEvent.tab();
      expect(dialog.contains(document.activeElement)).toBe(true);
    }
    // A press beside it does not take it away.
    await userEvent.click(document.body, { pointerEventsCheck: 0 });
    expect(step()).not.toBeNull();
  });

  it.each([["Escape", () => userEvent.keyboard("{Escape}")], ["Skip", () => press("Skip")]])("ends with %s, and is not offered again", async (_how, end) => {
    await start();
    await end();
    await waitFor(() => expect(step()).toBeNull());
    expect(offer()).toBeNull();
    expect(localStorage.getItem(KEY)).not.toBeNull();
  });

  it("ends when an approval arrives, does not count as seen, and is offered again once nothing waits", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    await start();
    await arrive([held("apr_new")]);
    await waitFor(() => expect(step()).toBeNull());
    expect(offer()).toBeNull();
    expect(localStorage.getItem(KEY)).toBeNull();
    await arrive([]);
    await offered();
  });

  it.each<[string, () => void]>([
    ["had not been read", () => undefined],
    ["could not be read", () => { vi.mocked(selfRequests).mockRejectedValueOnce(new ApiError("unreachable", 0, true)); }],
  ])("ends when a read finds an approval after a start at which the approvals %s", async (_what, arrange) => {
    rememberTour();
    waiting = [held("apr_1")];
    let go = () => {};
    const gate = new Promise<void>((r) => { go = r; });
    vi.mocked(selfRequests).mockImplementation((async (scope: string) => { await gate; return { requests: scope === "decidable" ? waiting : [] }; }) as typeof selfRequests);
    arrange();
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    await waitFor(() => expect(document.querySelector("[data-device]")).not.toBeNull(), { timeout: 5000 });
    await waitFor(() => expect(vi.mocked(selfRequests)).toHaveBeenCalled(), { timeout: 5000 });
    await userEvent.click(document.querySelector("[data-signed-in]") as HTMLElement);
    await userEvent.click(await screen.findByRole("menuitem", { name: "Tour" }));
    await waitFor(() => expect(step()).not.toBeNull(), { timeout: 5000 });
    await act(async () => { go(); });
    await waitFor(() => expect(document.querySelector('[data-request="apr_1"]')).not.toBeNull(), { timeout: 5000 });
    await waitFor(() => expect(step()).toBeNull());
  });

  it("starts from the person's menu on any page, over an approval that waits, and gives the focus back to the menu", async () => {
    localStorage.setItem(KEY, "seen");
    waiting = [held("apr_1")];
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    const menu = document.querySelector("[data-signed-in]") as HTMLElement;
    await waitFor(() => expect(document.querySelector("[data-device]")).not.toBeNull(), { timeout: 5000 });
    // The menu counts the approval, so the page has read it.
    await waitFor(() => expect(document.querySelector('[data-nav="approvals"]')?.textContent).toBe("Approvals 1"));
    await userEvent.click(menu);
    await userEvent.click(await screen.findByRole("menuitem", { name: "Tour" }));
    await waitFor(() => expect(step()?.getAttribute("data-tour-step")).toBe("approvals"));
    expect(window.location.pathname).toBe("/self-service/");
    // The approval that waited before is no news.
    await waitFor(() => expect(document.querySelector('[data-request="apr_1"]')).not.toBeNull(), { timeout: 5000 });
    expect(step()).not.toBeNull();
    await waitFor(() => expect(step()!.contains(document.activeElement)).toBe(true));
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(document.activeElement).toBe(menu));
  });

  it("offers no Tour in the menu of a person with one step", async () => {
    session.grants = "";
    account();
    render(<SelfServiceApp />);
    await quiet();
    await userEvent.click(document.querySelector("[data-signed-in]") as HTMLElement);
    expect((await screen.findAllByRole("menuitem")).map((i) => i.textContent)).toEqual(["Sign out"]);
  });

  it("has no step for the console in a window under 720 px, whose menu has no such entry", async () => {
    narrow();
    render(<SelfServiceApp />);
    await offered();
    expect(offer()!.textContent).toContain("3 steps");
  });
});
