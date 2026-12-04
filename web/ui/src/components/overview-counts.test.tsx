import { describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApprovalRequests, CallsByServer } from "./overview-counts";
import type { Shown } from "./overview-decisions";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { AppRow, DecisionsBlock } from "@/lib/api";
import { type DecisionWindow, seatLine } from "@/lib/config-words";
import { navigate, pathFor } from "@/lib/router";

vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));

const BLOCK: DecisionsBlock = {
  since: "2026-11-22T21:00:00Z",
  buckets: [],
  stopped: [],
  approvals: { approved: 33, denied: 43, expired: 6 },
  servers: [
    { app: "", calls: 961, denied: 99, failed: 0 },
    { app: "notes", calls: 136, denied: 4, failed: 19 },
    { app: "lab-echo", calls: 13, denied: 6, failed: 0 },
  ],
};

const APPS: AppRow[] = [{ id: "a-notes", name: "notes", runtime: "remote", status: "running", reached_by: [] }];

const ready = (win: DecisionWindow, block: DecisionsBlock): Shown => ({ win, block, why: "" });
const approvals = (shown: Shown) => render(<TooltipProvider><ApprovalRequests shown={shown} /></TooltipProvider>);
const servers = (shown: Shown, apps: AppRow[] | null = APPS) => render(<TooltipProvider><CallsByServer shown={shown} apps={apps} /></TooltipProvider>);
const panel = (name: string) => document.querySelector('[data-panel="' + name + '"]') as HTMLElement;

describe("the approval requests panel", () => {
  it("counts the requests that ended in the window, by how they ended", () => {
    approvals(ready("7d", BLOCK));
    expect(Array.from(panel("approvals").querySelectorAll("[data-approval]")).map((r) => r.textContent)).toEqual(["33Approved", "43Denied", "6Expired"]);
    expect(panel("approvals").querySelector("[data-window-pill]")?.textContent).toBe("7 days");
    expect(within(panel("approvals")).getByRole("link", { name: "Approvals" }).getAttribute("href")).toBe(pathFor("approvals"));
  });

  it("shows the count of the period before under each count when the server sends it", () => {
    approvals(ready("7d", { ...BLOCK, before: { allowed: 1, approval: 0, denied: 0 }, approvalsBefore: { approved: 40, denied: 43, expired: 0 } }));
    const pill = (k: string) => panel("approvals").querySelector('[data-approval="' + k + '"] [data-before]');
    expect([pill("approved")?.textContent, pill("denied")?.textContent, pill("expired")?.textContent]).toEqual(["40 the 7 days before", "43 the 7 days before", "0 the 7 days before"]);
    expect([pill("approved")?.getAttribute("data-trend"), pill("denied")?.getAttribute("data-trend"), pill("expired")?.getAttribute("data-trend")]).toEqual(["down", "same", "up"]);
  });

  it("shows no pill of the period before when the server sends none", () => {
    approvals(ready("day", BLOCK));
    expect(panel("approvals").querySelector("[data-before]")).toBeNull();
  });

  it("says in its help what it counts in the window", async () => {
    approvals(ready("30d", BLOCK));
    await userEvent.pointer({ keys: "[MouseLeft]", target: screen.getByRole("button", { name: "Help: Approval requests" }) });
    expect(screen.getByRole("tooltip").textContent).toBe("Approval requests that ended in the last 30 days, by how they ended. An expired request got no answer in time.");
  });

  it.each<[string, Shown, string]>([
    ["no request ended in the hour", ready("hour", { ...BLOCK, approvals: { approved: 0, denied: 0, expired: 0 } }), "No approval request ended in the last hour."],
    ["no request ended in the 24 hours", ready("day", { ...BLOCK, approvals: { approved: 0, denied: 0, expired: 0 } }), "No approval request ended in the last 24 hours."],
    ["the role lacks Overview and Settings", { win: "day", block: null, why: "denied" }, seatLine("Approval requests", "config")],
  ])("says why it has no counts when %s", (_name, shown, sentence) => {
    approvals(shown);
    expect(within(panel("approvals")).getByText(sentence)).toBeTruthy();
    expect(panel("approvals").querySelectorAll("[data-approval]")).toHaveLength(0);
  });

  it("claims no count while the window has not answered", () => {
    approvals({ win: "7d", block: null, why: "reading" });
    expect(panel("approvals").querySelector("[data-panel-note]")).toBeNull();
    expect(panel("approvals").querySelectorAll("[data-approval]")).toHaveLength(0);
  });
});

describe("the calls by server panel", () => {
  const rows = () => Array.from(panel("servers").querySelectorAll("tbody tr[data-server]")).map((r) => Array.from(r.querySelectorAll("td")).map((td) => td.textContent));

  it("lists the servers with the most calls, the harness tools as their own row with no failed count", () => {
    servers(ready("7d", BLOCK));
    expect(rows()).toEqual([["Harness tools", "961", "99", ""], ["notes", "136", "4", "19"], ["lab-echo", "13", "6", "0"]]);
    expect(Array.from(panel("servers").querySelectorAll("thead th")).map((th) => th.textContent)).toEqual(["Server", "Calls", "Denied", "Failed"]);
    expect(panel("servers").querySelectorAll("col")).toHaveLength(4);
    expect(panel("servers").querySelector("[data-window-pill]")?.textContent).toBe("7 days");
  });

  it("opens the page of a server this session can see, and names the others", async () => {
    servers(ready("day", BLOCK));
    const link = within(panel("servers")).getByRole("link", { name: "notes" });
    expect(link.getAttribute("href")).toBe(pathFor("servers", ["a-notes"]));
    await userEvent.click(link);
    expect(vi.mocked(navigate)).toHaveBeenCalledWith("servers", ["a-notes"]);
    expect(within(panel("servers")).queryByRole("link", { name: "lab-echo" })).toBeNull();
    expect(within(panel("servers")).getByText("lab-echo")).toBeTruthy();
  });

  it("says in its help what failed counts", async () => {
    servers(ready("hour", BLOCK));
    await userEvent.pointer({ keys: "[MouseLeft]", target: screen.getByRole("button", { name: "Help: Calls by server" }) });
    expect(screen.getByRole("tooltip").textContent).toBe("The MCP servers with the most tool calls in the last hour. Failed counts calls that ran and ended in an error or a timeout.");
  });

  it.each<[string, Shown, string]>([
    ["no tool call was recorded in the 7 days", ready("7d", { ...BLOCK, servers: [] }), "No tool call recorded in the last 7 days."],
    ["the role lacks Overview and Settings", { win: "30d", block: null, why: "denied" }, seatLine("Calls by server", "config")],
  ])("keeps its column heads and says why it has no rows when %s", (_name, shown, sentence) => {
    servers(shown);
    expect(panel("servers").querySelectorAll("thead th")).toHaveLength(4);
    expect(within(panel("servers")).getByText(sentence)).toBeTruthy();
    expect(rows()).toEqual([]);
  });

  it("keeps its heads and says nothing while the window has not answered", () => {
    servers({ win: "30d", block: null, why: "reading" });
    expect(panel("servers").querySelectorAll("thead th")).toHaveLength(4);
    expect(panel("servers").querySelector("[data-panel-note]")).toBeNull();
  });

  it("says when an hour in the window had more names than were counted", () => {
    const view = servers(ready("30d", { ...BLOCK, namesCut: true }));
    expect(panel("servers").querySelector("[data-names-cut]")?.textContent).toBe("500 names an hour counted");
    view.unmount();
    servers(ready("30d", BLOCK));
    expect(document.querySelector("[data-names-cut]")).toBeNull();
  });
});
