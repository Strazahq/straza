import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import App from "./App";
import { BASE, navigate } from "@/lib/router";

// loads counts how often the shell asked for each of the two files it needs
// without a click. The suite is a file of its own, because a module loads
// once in a file.
const stub = vi.hoisted(() => ({
  areas: { audit: true } as Record<string, true> | null,
  loads: { api: 0, save: 0 },
  waitingLabel: vi.fn(async () => "2"),
  yourDraft: vi.fn(async () => null),
}));

vi.mock("@/lib/use-session", () => ({
  useSession: () => ({ state: { kind: "signed-in", user: "carol", grants: "", expiresAt: Date.now() + 300000 }, signedIn: vi.fn(), signOut: vi.fn() }),
}));
vi.mock("@/lib/session", () => ({
  adminAreas: () => stub.areas,
  adminServers: () => 0,
  mayWrite: () => false,
  onAuthLost: () => () => {},
}));
vi.mock("@/lib/api", () => ({
  listApps: vi.fn(async () => []),
  listApprovals: vi.fn(async () => ({ approvals: [] })),
  query: () => "",
}));
vi.mock("@/lib/drafts-api", () => { stub.loads.api++; return { waitingLabel: stub.waitingLabel }; });
vi.mock("@/lib/draft-save", () => { stub.loads.save++; return { yourDraft: stub.yourDraft }; });
vi.mock("@/screens/audit", () => ({ Audit: () => <h1 tabIndex={-1}>Audit</h1> }));
vi.mock("@/screens/overview", () => ({ Overview: () => <h1 tabIndex={-1}>Overview</h1> }));

describe("the files the shell loads without a click", () => {
  beforeEach(() => {
    vi.stubGlobal("fetch", async () => new Response("{}", { status: 404 }));
  });

  it("load when the shell first draws, for a session that may not see Drafts too", async () => {
    window.history.replaceState(null, "", BASE + "audit");
    const { rerender } = render(<App />);
    await screen.findByRole("heading", { level: 1, name: "Audit" });
    await waitFor(() => expect(stub.loads).toEqual({ api: 1, save: 1 }));
    expect(stub.waitingLabel).not.toHaveBeenCalled();

    // The standing grows at a refresh of the session, and the counts are read
    // from the files the page holds already.
    stub.areas = null;
    rerender(<App />);
    await waitFor(() => expect(document.querySelector("[data-drafts-badge]")?.textContent).toBe("2"));
    act(() => navigate("overview"));
    await screen.findByRole("heading", { level: 1, name: "Overview" });
    expect(stub.yourDraft).toHaveBeenCalled();
    expect(stub.loads).toEqual({ api: 1, save: 1 });
  });

  it("are not asked for again after a load that failed", async () => {
    vi.resetModules();
    stub.areas = null;
    const asked = vi.fn();
    vi.doMock("@/lib/drafts-api", () => { asked(); throw new TypeError("Failed to fetch dynamically imported module"); });
    window.history.replaceState(null, "", BASE + "audit");
    const { default: Again } = await import("./App");
    const router = await import("@/lib/router");
    render(<Again />);
    await screen.findByRole("heading", { level: 1, name: "Audit" });
    await waitFor(() => expect(asked).toHaveBeenCalledTimes(1));
    act(() => router.navigate("overview"));
    await screen.findByRole("heading", { level: 1, name: "Overview" });
    expect(asked).toHaveBeenCalledTimes(1);
  });
});
