import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ApprovalRow } from "@/lib/api";
import { absTime } from "@/lib/words";
import { ApprovalRows } from "./approval-rows";
import type { SelfRow } from "./rows";

const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();
const base = (): SelfRow => ({
  id: "apr_hold", state: "pending", createdAt: at(-28), expiresAt: at(92), decidedAt: null, user: "build-agent", username: "build-agent", requesterKind: "nhi",
  session: "0199c1a2-7e3f-7000-8000-000000000001", rule: "merge-needs-yes", set: "dev", lane: "gateway", summary: "mcp.call github:pr_merge",
  justification: "Release branch is green.", approverRoles: [], approverUsers: ["dana"], selfApproval: false, mode: "approve", decidedBy: "", decidedByName: "",
});
const decided = (patch: Partial<ApprovalRow>): SelfRow => ({ ...base(), createdAt: at(-7400), expiresAt: at(-7280), decidedAt: at(-7200), decidedBy: "dana", ...patch });

const open = vi.fn();
const mount = (...rows: ApprovalRow[]) => render(<ApprovalRows rows={rows} isMine={() => true} onOpen={open} />);
const items = () => screen.getAllByRole("listitem");
const part = (name: string, row = items()[0]) => row.querySelector("[data-row-" + name + "]") as HTMLElement;

describe("the approval rows of the self-service page", () => {
  beforeEach(() => { open.mockClear(); });
  afterEach(() => { vi.useRealTimers(); });

  it.each<[string, Partial<SelfRow>, string, string, string, RegExp]>([
    ["a call the agent waits for", {}, "lucide-hourglass", "warn", "text-warn", /^1 m 3\d s left$/],
    ["a call the agent does not wait for", { class: "ticket", expiresAt: at(84960) }, "lucide-inbox", "plain", "text-muted-foreground", /^23 h 3\d min left$/],
  ])("draws %s with its icon, the call over the reason, who asks, the time left and Review", async (_what, patch, icon, tone, clock, left) => {
    const r = { ...base(), ...patch };
    mount(r);
    expect(items()[0].querySelector("[data-tile]")!.getAttribute("data-tile")).toBe(tone);
    expect(items()[0].querySelector("[data-tile] svg")!.getAttribute("class")).toContain(icon);
    expect(part("call").textContent).toBe("github · pr_merge");
    expect(part("reason").textContent).toBe("Release branch is green.");
    expect(items()[0].querySelector("[data-requester=agent]")!.textContent).toBe("build-agent");
    expect(part("left").textContent).toMatch(left);
    expect(part("left").className).toContain(clock);
    const buttons = within(items()[0]).getAllByRole("button");
    expect(buttons.map((b) => [b.textContent, b.getAttribute("aria-label")])).toEqual([["Review", "Review pr_merge for build-agent"]]);
    await userEvent.click(buttons[0]);
    expect(open.mock.calls).toEqual([[r]]);
  });

  it.each<[string, string, string]>([
    ["a command by its text", "shell.exec: git push origin main", "git push origin main"],
    ["a file write, which it tells from a read", "file.write: /w/b.txt", "file.write: /w/b.txt"],
    ["a command with a hidden character", "shell.exec: echo a\u200Bb", "echo a\\u200Bb"],
  ])("names %s, whole on hover", (_what, summary, name) => {
    mount({ ...base(), summary });
    expect(part("call").textContent).toBe(name);
    expect(part("call").title).toBe(name);
  });

  it("leaves the reason out where the agent gave none", () => {
    mount({ ...base(), justification: "" });
    expect(part("reason")).toBe(null);
  });

  it.each<[string, Partial<ApprovalRow>, string, string, string, string]>([
    ["an approved hold", { state: "approved" }, "Approved", "ok", "lucide-circle-check", "2 h ago"],
    ["an approved ticket that was never used", { state: "approved", class: "ticket", grantExpiresAt: at(-60) }, "Approved", "ok", "lucide-circle-check", "2 h ago"],
    ["a denied request", { state: "denied" }, "Denied", "danger", "lucide-circle-x", "2 h ago"],
    ["a request whose time ran out", { state: "expired", decidedAt: at(-7230) }, "Time ran out", "danger", "lucide-circle-x", "2 h ago"],
    ["one with no time of its end on the record", { state: "expired", decidedAt: null }, "Time ran out", "danger", "lucide-circle-x", "2 h ago"],
    ["a request that closed before its time", { state: "expired", decidedAt: at(-7390) }, "Denied", "danger", "lucide-circle-x", "2 h ago"],
  ])("draws %s with what came of it and when, and no Review", async (_what, patch, word, tone, icon, when) => {
    const r = decided(patch);
    mount(r);
    const chip = items()[0].querySelector("[data-tone]")!;
    expect([chip.textContent, chip.getAttribute("data-tone")]).toEqual([word, tone]);
    expect(items()[0].querySelector("[data-tile] svg")!.getAttribute("class")).toContain(icon);
    expect(part("when").textContent).toBe(when);
    expect(part("when").title).toBe(absTime(r.decidedAt || r.expiresAt));
    expect(part("reason")).toBe(null);
    expect(part("left")).toBe(null);
    // The call opens the record, so a decided request can still be read.
    const buttons = within(items()[0]).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["github · pr_merge"]);
    await userEvent.click(buttons[0]);
    expect(open.mock.calls).toEqual([[r]]);
  });

  // A person sees a request of their own that somebody else decides. It has
  // no Review, says who decides, and still opens.
  it.each<[string, Partial<SelfRow>, string]>([
    ["a role", { approverUsers: undefined, approverRoles: ["sec-approvers"] }, "sec-approvers decides"],
    ["another person", { approverUsers: ["tomas"] }, "tomas decides"],
  ])("says who decides a request that waits for %s", async (_what, patch, said) => {
    const r = { ...base(), ...patch };
    render(<ApprovalRows rows={[r]} isMine={() => false} onOpen={open} />);
    expect(part("decides").textContent).toBe(said);
    const buttons = within(items()[0]).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["github · pr_merge"]);
    await userEvent.click(buttons[0]);
    expect(open.mock.calls).toEqual([[r]]);
  });

  // Only the server says that a request ended, and its row then does.
  it("counts down on its own and keeps Review at zero, until the row says that the time ran out", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    const r = base();
    const view = mount(r);
    expect(part("left").textContent).toBe("1 m 32 s left");
    await act(async () => { await vi.advanceTimersByTimeAsync(60000); });
    expect(part("left").textContent).toBe("32 s left");
    await act(async () => { await vi.advanceTimersByTimeAsync(120000); });
    expect(part("left").textContent).toBe("0 s left");
    expect(within(items()[0]).getByRole("button").textContent).toBe("Review");
    view.rerender(<ApprovalRows rows={[{ ...r, state: "expired", decidedAt: at(0) }]} isMine={() => true} onOpen={open} />);
    expect(part("left")).toBe(null);
    expect(items()[0].querySelector("[data-tone]")!.textContent).toBe("Time ran out");
    expect(screen.queryByRole("button", { name: /^Review/ })).toBe(null);
  });

  it("keeps the order it was given and says neither hold nor ticket", () => {
    mount({ ...base(), class: "ticket", expiresAt: at(80000), summary: "mcp.call googleads:campaign_update" }, base(), decided({ state: "denied" }));
    expect(items().map((li) => part("call", li).textContent)).toEqual(["googleads · campaign_update", "github · pr_merge", "github · pr_merge"]);
    expect(document.body.textContent).not.toMatch(/\b(hold|ticket)\b/i);
  });
});
