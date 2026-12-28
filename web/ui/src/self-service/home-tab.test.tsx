import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { ApprovalRow, SelfAnswer, SelfDevice } from "@/lib/api";
import vectors from "../../../../pkg/api/testdata/approver-device-v1.json";
import { WAITING_TO_BE_ALLOWED } from "@/lib/approval-words";
import { SelfContext, type SelfState } from "./context";
import type { CredentialRow } from "./credential-rows";
import { HomeTab } from "./home-tab";
import { exportPublicKeyB64 } from "./sign";
import type { Enrollment } from "./store";
import * as W from "./words";

// Home's reads are the shell's, handed in through the shared state. The
// approvals have their own suite, so here a head stands in for them.
vi.mock("./sign", async (orig) => ({
  ...(await orig<typeof import("./sign")>()),
  exportPublicKeyB64: vi.fn(),
}));
vi.mock("./requests-tab", () => ({
  RequestsTab: ({ home }: { home?: boolean }) => <section data-section="approvals"><h2>{home ? "Approvals" : "the page"}</h2></section>,
}));

const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();

const enrollment = {
  deviceId: "apd_here", deviceToken: "dt-live", tokenExpiresAt: Date.now() + 86400000,
  project: null, user: { id: "u-alice", username: "alice" },
  webpush: { vapid_public_key: "BFxc" }, keys: {} as CryptoKeyPair,
  deviceName: "Firefox on Windows", enrolledAt: at(-86400),
} as Enrollment;

const account = (...enroll_channels: string[]): SelfAnswer => ({ username: "alice", user_kind: "human", enroll_channels, sponsored: [] });
const push = { id: "apr_push", state: "pending" } as ApprovalRow;
const AGENT = "build-agent";
const server = (app: string, fields: Partial<CredentialRow>): CredentialRow => ({ app, runtime: "remote", kind: "token", agents: "own", reached: true, connected: false, who: "", ...fields });
const past = { connected: true, expires_at: at(-3600) };

const iphone: SelfDevice = { id: "apd_iphone", name: "iPhone", platform: "ios", key_security_level: "hardware", attestation: "apple_app_attest", created_at: at(-864000), notifies: true, can_confirm: true, state: "allowed" };
const waits = { state: "pending", pending_until: at(12 * 60) } as const;

const key = vectors.keys.find((k) => k.name.startsWith("a new browser"))!;

const setSheet = vi.fn();
const refreshSelf = vi.fn(async () => undefined);
const readServers = vi.fn();
const reread = vi.fn();
const devices = (list: SelfDevice[] | null, failed = false) => ({ list, failed, reread });

function shared(over: Partial<SelfState> = {}): SelfState {
  return {
    session: { user: "alice", grants: "", servers: 0 },
    self: account("browser"),
    refreshSelf,
    enrollment,
    pendingHere: null,
    othersHere: null,
    takeStored: async () => false,
    setEnrollment: vi.fn(),
    storage: { usable: true, outlook: "durable" },
    signedIn: vi.fn(),
    notice: null,
    setNotice: () => undefined,
    sheets: { enable: false, phone: false },
    setSheet,
    devices: devices([]),
    waiting: [],
    setWaiting: () => undefined,
    servers: [],
    readServers,
    setServers: () => undefined,
    ...over,
  };
}

const mount = (over: Partial<SelfState> = {}) => render(
  <TooltipProvider>
    <SelfContext.Provider value={shared(over)}><HomeTab /></SelfContext.Provider>
  </TooltipProvider>,
);

const heads = () => screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent!.trim());
const section = (name: string) => document.querySelector('[data-section="' + name + '"]') as HTMLElement | null;
const calm = () => document.querySelector("[data-calm]")?.textContent ?? null;
const buttonsOf = (el: HTMLElement) => within(el).queryAllByRole("button").map((b) => b.textContent);
const problem = (app: string) => document.querySelector('[data-problem="' + app + '"]') as HTMLElement;

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(exportPublicKeyB64).mockResolvedValue(key.public_key);
  window.history.replaceState(null, "", "/self-service/");
});

describe("Home", () => {
  it("draws the parts that have work, in one order, and leaves out the rest", () => {
    const { unmount } = mount({ waiting: [push], servers: [server("jira", {})], enrollment: null });
    expect(heads()).toEqual(["Approvals", "MCP servers 1", "Devices"]);
    expect(calm()).toBe(null);
    unmount();
    mount({ waiting: [push] });
    expect(heads()).toEqual(["Approvals"]);
    expect(calm()).toBe(null);
  });

  it.each<[string, Partial<SelfState>, string | null]>([
    ["nothing waits and this browser approves", {}, "Nothing to do"],
    ["nothing waits and a phone approves", { enrollment: null, devices: devices([iphone]) }, "Nothing to do"],
    ["nothing waits for an account that may not approve", { enrollment: null, self: account() }, "Nothing to do"],
    ["what an agent cannot do is nothing the person can change", { servers: [server("midpoint", { kind: "oauth", who: AGENT })] }, "Nothing to do"],
    ["the approvals are not read yet", { waiting: null }, null],
    ["the approvals could not be read", { waiting: "error" }, null],
    ["the servers are not read yet", { servers: null }, null],
    ["the servers could not be read", { servers: "error" }, null],
    ["the account is not read yet", { enrollment: null, self: null }, null],
    ["the account could not be read", { enrollment: null, self: "error" }, null],
    ["the devices are not read yet", { enrollment: null, devices: devices(null) }, null],
    ["the devices could not be read", { enrollment: null, devices: devices(null, true) }, null],
    ["this browser waits to be allowed", { enrollment: null, pendingHere: { ...enrollment, pendingUntil: at(600) } as Enrollment }, null],
  ])("says whether there is nothing to do when %s", (_what, over, line) => {
    mount(over);
    expect(calm()).toBe(line);
  });

  describe("the MCP servers", () => {
    it.each<[string, CredentialRow[], string, string]>([
      ["the person has set no token", [server("github", {})], "You cannot call it.", "No token"],
      ["the person is not signed in", [server("github", { kind: "oauth" })], "You cannot call it.", "Not signed in"],
      ["the person's token has expired", [server("github", past)], "You cannot call it.", "Expired"],
      ["an agent has no token", [server("github", { connected: true }), server("github", { who: AGENT })], "build-agent cannot call it.", "No token"],
      ["an agent's token has expired", [server("github", { who: AGENT, ...past })], "build-agent cannot call it.", "Expired"],
      ["both have none, and the person's chip stands for them", [server("github", { who: AGENT, ...past }), server("github", {})], "You and build-agent cannot call it.", "No token"],
      ["the person's sign-in is missing and the agent runs on it", [server("github", { kind: "oauth", agents: "sponsor" }), server("github", { kind: "oauth", agents: "sponsor", who: AGENT })], "You and build-agent cannot call it.", "Not signed in"],
      ["the person and two agents have none", [server("github", {}), server("github", { who: AGENT }), server("github", { who: "ops-agent" })], "You and 2 agents cannot call it.", "No token"],
      ["two agents have none", [server("github", { connected: true }), server("github", { who: AGENT }), server("github", { who: "ops-agent" })], "2 agents cannot call it.", "No token"],
    ])("says who cannot call a server when %s", (_what, servers, who, chip) => {
      mount({ servers });
      const row = problem("github");
      expect((row.querySelector("[data-cannot-call]") as HTMLElement).textContent).toBe(who);
      const said = row.querySelector("[data-account]") as HTMLElement;
      expect([said.textContent, said.getAttribute("data-tone")]).toEqual([chip, "warn"]);
      expect(buttonsOf(row)).toEqual(["Open"]);
    });

    it("draws one row for each server that waits, counts servers and not accounts, and opens the page", async () => {
      mount({ servers: [server("jira", {}), server("github", {}), server("github", { who: AGENT }), server("sentry", { kind: "static" })] });
      expect(heads()).toContain("MCP servers 2");
      expect([...document.querySelectorAll("[data-problem]")].map((r) => r.getAttribute("data-problem"))).toEqual(["github", "jira"]);
      await userEvent.click(screen.getByRole("button", { name: "Open jira" }));
      expect(window.location.pathname).toBe("/self-service/servers");
    });

    it("says that they could not be read, with Try again", async () => {
      mount({ servers: "error" });
      expect(screen.getByRole("alert").textContent).toContain("Your MCP servers could not be read.");
      await userEvent.click(screen.getByRole("button", { name: W.TRY_AGAIN }));
      expect(readServers).toHaveBeenCalledTimes(1);
    });
  });

  describe("the devices", () => {
    it.each<[string, Partial<SelfState>, string[] | null]>([
      ["who may use this browser or a phone", { self: account("browser", "mobile") }, ["Use this browser", "Add a phone"]],
      ["who may use this browser", {}, ["Use this browser"]],
      ["who may use a phone", { self: account("mobile") }, ["Add a phone"]],
      ["whose only phone waits to be allowed", { devices: devices([{ ...iphone, ...waits }]) }, ["Use this browser"]],
      ["who may not approve", { self: account() }, null],
      ["who approves from a phone", { devices: devices([iphone]) }, null],
    ])("asks a person to set one up %s", async (_what, over, buttons) => {
      mount({ enrollment: null, ...over });
      const part = section("devices");
      if (!buttons) {
        expect(part).toBe(null);
        return;
      }
      expect(within(part!).getByText("No device to approve with")).toBeTruthy();
      expect(buttonsOf(part!)).toEqual(buttons);
      for (const name of buttons) await userEvent.click(within(part!).getByRole("button", { name }));
      expect(setSheet.mock.calls).toEqual(buttons.map((b) => [b === "Add a phone" ? "phone" : "enable", true]));
    });

    it("shows this browser while it waits, with its code, the phone that allows it and the time left", async () => {
      mount({ enrollment: null, pendingHere: { ...enrollment, pendingUntil: at(12 * 60) } as Enrollment, devices: devices([iphone, { ...iphone, id: "apd_here", can_confirm: false, ...waits }]) });
      const row = section("devices")!.querySelector("[data-waiting-here]") as HTMLElement;
      expect(within(row).getByText("Firefox on Windows")).toBeTruthy();
      expect(within(row).getByText(WAITING_TO_BE_ALLOWED).getAttribute("data-tone")).toBe("warn");
      expect(within(row).getByText("12 min left")).toBeTruthy();
      expect(within(row).getByText("Allow this browser in the Straza app on iPhone.")).toBeTruthy();
      await waitFor(() => expect(row.querySelector("[data-device-code]")?.textContent).toBe(key.shown));
      expect(within(row).queryByRole("button")).toBeNull();
    });

    it.each<[string, Partial<SelfState>, string, () => ReturnType<typeof vi.fn>]>([
      ["account", { self: "error" }, W.ELIGIBILITY_UNREAD, () => refreshSelf],
      ["devices", { devices: devices(null, true) }, W.DEVICES_UNREAD, () => reread],
    ])("says that the %s could not be read, with Try again", async (_what, over, line, again) => {
      mount({ enrollment: null, ...over });
      expect(screen.getByRole("alert").textContent).toContain(line);
      await userEvent.click(screen.getByRole("button", { name: W.TRY_AGAIN }));
      expect(again()).toHaveBeenCalledTimes(1);
    });
  });
});
