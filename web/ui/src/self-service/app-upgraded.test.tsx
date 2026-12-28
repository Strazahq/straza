import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SelfServiceApp } from "./app";
import { readSelf, selfDevices, selfRequests, selfServers } from "@/lib/api";
import { UPGRADED } from "@/lib/upgraded";
import * as W from "./words";

// A dialog of the page fails the way its file does when strazad runs another
// version, and the page around it must stay.
vi.mock("@/lib/use-session", () => ({
  useSession: () => ({ state: { kind: "signed-in", user: "alice", grants: "", servers: 0, expiresAt: Date.now() + 300000 }, signedIn: vi.fn(), signOut: vi.fn() }),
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
vi.mock("./setup-dialog", () => ({ SetupDialog: () => { throw new Error(UPGRADED); } }));
vi.mock("@/components/approver-enroll-sheet", () => ({ EnrollSheet: () => { throw new Error(UPGRADED); } }));

describe("a dialog of another version of Straza", () => {
  it.each([
    ["Use this browser", "/self-service/", () => screen.findByRole("button", { name: "Use this browser" })],
    ["Add a phone", "/self-service/devices", () => screen.findByRole("button", { name: W.ADD_PHONE })],
  ])("says so in the page after a press of %s", async (_, at, button) => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    vi.mocked(readSelf).mockResolvedValue({ username: "alice", user_kind: "human", admin_grants: "", enroll_channels: ["browser", "mobile"], sponsored: [] });
    vi.mocked(selfServers).mockResolvedValue([]);
    vi.mocked(selfRequests).mockResolvedValue({ requests: [] });
    vi.mocked(selfDevices).mockResolvedValue({ devices: [] });
    window.history.replaceState(null, "", at);
    render(<SelfServiceApp />);
    await userEvent.click(await button());
    expect((await screen.findByText(UPGRADED)).closest("[data-screen-error]")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Reload" })).toBeTruthy();
    expect(screen.getByRole("heading", { level: 1 })).toBeTruthy();
    expect(screen.getByRole("navigation")).toBeTruthy();
  });
});
