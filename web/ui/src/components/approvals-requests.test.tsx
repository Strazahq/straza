import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { BeforeSetup } from "./approval-dialog";
import { RequestsTab, adminSource } from "./approvals-requests";
import { TooltipProvider } from "@/components/ui/tooltip";
import * as SW from "@/self-service/words";
import { ApiError, type ApprovalRow, type RoleRow, decideApproval, getApproval, listApprovals, listRoles, pageApprovals } from "@/lib/api";
import { type Seat, mine, own } from "@/lib/approval-model";
import {
  APPROVE,
  DENY,
  EMPTY_DECIDED_TITLE,
  EMPTY_SEARCH,
  EMPTY_WAITING_TITLE,
  NOBODY_CAN,
  NOBODY_HOLDS,
  NOT_LISTED,
  OPEN_SELF_SERVICE,
  OWN_REQUEST,
  OWN_REQUEST_WHERE,
  PHASE_WORD,
  REASON_LABEL,
  SUBJECT_REQUESTS,
  USE_BROWSER,
  WAITING_LINE,
  YOURS,
  YOU_SPONSOR,
  atZero,
  decidedCount,
  decidesWord,
  requestsCount,
  requestTitle,
  reviewAction,
  sponsoredWords,
  stateLine,
  waitingCount,
} from "@/lib/approval-words";
import { phaseOf, timeLeft } from "@/lib/approval-model";

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApprovals: vi.fn(),
  listRoles: vi.fn(),
  pageApprovals: vi.fn(),
  decideApproval: vi.fn(),
  getApproval: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();

const base: ApprovalRow = {
  id: "", state: "pending", createdAt: "", expiresAt: "", decidedAt: null,
  user: "u-joe", username: "joe-java-developer-agent", session: "0199c1a2-7e3f-7000-8000-000000000001",
  rule: "dev-mcp-sum-approval-showcase", set: "dev-guardrails", lane: "gateway",
  summary: "mcp.call demo-tools:get-sum", justification: "", approverRoles: [], approverUsers: ["alice"],
  selfApproval: false, mode: "approve", decidedBy: "", decidedByName: "",
};

// The four waiting rows and the four decided ones of the fixture: two
// of alice's own, one routed to a role nobody holds, one of bob's, and the
// decided shapes the State cell has to read.
let hold: ApprovalRow;
let ticket: ApprovalRow;
let held: ApprovalRow;
let foreign: ApprovalRow;
let denied: ApprovalRow;
let granted: ApprovalRow;
let used: ApprovalRow;
let lapsedRole: ApprovalRow;

function build() {
  hold = { ...base, id: "apr_hold", createdAt: at(-28), expiresAt: at(92), justification: "Adding the two build durations the user asked about." };
  ticket = { ...base, id: "apr_ticket", class: "ticket", createdAt: at(-7200), expiresAt: at(79200), rule: "dev-mcp-env-ticket", summary: "mcp.call demo-tools:get-env" };
  held = { ...base, id: "apr_held", createdAt: at(-75), expiresAt: at(45), lane: "hook", summary: "shell.exec: printf lf-q4-x", rule: "hold-printf", set: "lf-q4-hold", approverUsers: undefined, approverRoles: ["sec-approvers"] };
  foreign = { ...base, id: "apr_foreign", class: "ticket", user: "u-sam", username: "sam-sre-agent", createdAt: at(-3600), expiresAt: at(82800), rule: "dev-mcp-env-ticket", summary: "mcp.call demo-tools:get-env", approverUsers: ["bob"] };
  denied = { ...base, id: "apr_denied", state: "denied", createdAt: at(-3720), expiresAt: at(-3600), decidedAt: at(-120), decidedBy: "u-alice", decidedByName: "alice", channel: "console", decidedReason: "walk cleanup" };
  granted = { ...base, id: "apr_granted", class: "ticket", state: "approved", createdAt: at(-5400), expiresAt: at(80000), decidedAt: at(-120), grantExpiresAt: at(3480), decidedBy: "u-alice", decidedByName: "alice", channel: "console", summary: "mcp.call demo-tools:get-env" };
  used = { ...base, id: "apr_used", class: "ticket", state: "approved", createdAt: at(-9000), expiresAt: at(-5400), decidedAt: at(-8000), grantExpiresAt: at(-4000), consumedAt: at(-7900), consumedBy: "01998f22-c0de-7000-8000-000000000002", decidedBy: "u-alice", decidedByName: "alice", channel: "phone", summary: "mcp.call demo-tools:get-time" };
  lapsedRole = { ...base, id: "apr_expired", state: "expired", createdAt: at(-7320), expiresAt: at(-7200), lane: "hook", summary: "shell.exec: printf lf-q4-y", rule: "hold-printf", set: "lf-q4-hold", approverUsers: undefined, approverRoles: ["sec-approvers"] };
}

const waitingRows = () => [hold, ticket, held, foreign];
const decidedRows = () => [denied, granted, used, lapsedRole];

const roles: RoleRow[] = [
  { id: "r1", name: "sec-approvers", kind: "approver", holder_count: 0 },
  { id: "r2", name: "straza-admin", kind: "access", holder_count: 2 },
];

const seat: Seat = { user: "alice", roles: ["straza-admin"] };
const changed = vi.fn();
const mount = (openID?: string) => render(
  <TooltipProvider>
    <RequestsTab seat={seat} isMine={(r) => mine(r, seat)} openID={openID} onChanged={changed} />
  </TooltipProvider>,
);

const closedQueue = vi.fn();
// drawn mounts the queue as a page does that draws the requests itself, here
// as the ids of each part. setup is that page before any device of the reader
// is set up.
const setUp = vi.fn();
const SETUP: BeforeSetup = { onSetUp: setUp, line: SW.ANSWER_NEEDS_DEVICE, canSetUp: true };
const drawn = ({ openID, setup }: { openID?: string; setup?: BeforeSetup } = {}) => render(
  <TooltipProvider>
    <RequestsTab
      seat={seat}
      isMine={(r) => mine(r, seat)}
      openID={openID}
      onClose={closedQueue}
      beforeSetup={setup}
      onChanged={changed}
      draw={(d) => (
        <div data-drawn data-searching={d.searching}>
          {d.bar}
          <p data-part="waiting">{d.waiting ? d.waiting.map((r) => r.id).join(" ") : "hidden"}</p>
          <p data-part="decided">{d.decided ? d.decided.map((r) => r.id).join(" ") : "hidden"}</p>
          {d.more}
          <button type="button" onClick={() => d.open(hold)}>open it</button>
        </div>
      )}
    />
  </TooltipProvider>,
);
const parts = () => ["waiting", "decided"].map((p) => document.querySelector("[data-part=" + p + "]")?.textContent);

const row = (name: string) => screen.getByRole("button", { name: "Open " + name });
const counted = () => (document.querySelector("[data-row-count]") as HTMLElement).textContent;
const seg = (label: string) => screen.getByRole("button", { name: label });

describe("the requests queue", () => {
  beforeEach(() => {
    build();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [...waitingRows(), ...decidedRows()], next_cursor: "" });
    vi.mocked(listRoles).mockResolvedValue(roles);
    vi.mocked(decideApproval).mockResolvedValue({ approval: { ...hold, state: "denied" } });
    vi.mocked(getApproval).mockReset();
    changed.mockClear();
    setUp.mockClear();
    closedQueue.mockClear();
  });
  afterEach(() => { vi.useRealTimers(); });

  // A record stored before the server escaped every hidden character can
  // hold one raw in its summary, and the row shows it as its escape.
  it("shows a raw line separator in a stored command as its escape on the row", async () => {
    held.summary = "shell.exec: echo a rm -rf ~/src";
    mount();
    const line = await screen.findByRole("button", { name: "Open echo a\\u2028rm -rf ~/src for joe-java-developer-agent" });
    expect(line.textContent).toContain("echo a\\u2028rm -rf ~/src");
    expect(line.textContent).not.toContain(" ");
  });

  it("counts every waiting request once, whether it is held in place or a standing approval", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect(container.querySelectorAll("[data-request]").length).toBe(4);
    expect(counted()).toBe(waitingCount(4, 2));
  });

  it("offers one Review on the rows that are yours and says who decides the others", async () => {
    mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    const ownRow = row("get-sum for joe-java-developer-agent");
    const buttons = within(ownRow).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["Review"]);
    expect(buttons[0].getAttribute("aria-label")).toBe("Review get-sum for joe-java-developer-agent");
    expect(buttons[0].getAttribute("data-variant")).toBe("default");
    expect(within(ownRow).getByText(YOURS)).toBeTruthy();

    const bobs = row("get-env for sam-sre-agent");
    expect(within(bobs).queryByRole("button")).toBe(null);
    expect(within(bobs).getByText(decidesWord("bob"))).toBeTruthy();

    const nobodys = row("printf lf-q4-x for joe-java-developer-agent");
    await waitFor(() => expect(within(nobodys).getByText(NOBODY_HOLDS)).toBeTruthy());
    expect(within(nobodys).getByText(NOBODY_CAN)).toBeTruthy();

    await userEvent.click(seg("Decided"));
    const past = await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect(within(past).queryByRole("button")).toBe(null);
  });

  // The roles list needs the identity area, which an approver may not have,
  // and a server's own admin reads a part of it.
  it.each<[string, string[], () => Promise<RoleRow[]>]>([
    ["is refused", ["sec-approvers"], () => Promise.reject(new ApiError("forbidden", 403))],
    ["is still out", ["sec-approvers"], () => new Promise<RoleRow[]>(() => undefined)],
    ["leaves the role out", ["sec-approvers"], () => Promise.resolve([roles[1]])],
    ["counts one of two roles and leaves the other out", ["sec-approvers", "release-approvers"], () => Promise.resolve(roles)],
  ])("never says that nobody holds the role when the roles read %s", async (_, named, read) => {
    held.approverRoles = named;
    vi.mocked(listRoles).mockImplementation(read);
    vi.mocked(getApproval).mockResolvedValue({ approval: held });
    const holder: Seat = { user: "alice", roles: ["sec-approvers"] };
    render(
      <TooltipProvider>
        <RequestsTab seat={holder} isMine={(r) => mine(r, holder)} openID="apr_held" onChanged={changed} />
      </TooltipProvider>,
    );
    const who = await waitFor(() => {
      const el = document.querySelector("[data-who]");
      if (!el) throw new Error("the request is not open yet");
      return el;
    });
    await waitFor(() => expect(listRoles).toHaveBeenCalled());
    await act(async () => { await Promise.resolve(); });
    expect(who.textContent).toMatch(/^You, as a holder of /);
    expect(document.querySelector("[data-stuck]")).toBe(null);
    expect(screen.queryByText(NOBODY_CAN)).toBe(null);
  });

  it("gives the seat's own request a sentence and the door to the page that signs where the lane cannot sign, and Review where it may decide", async () => {
    const mineOwn: ApprovalRow = { ...base, id: "apr_own", user: "u-alice", username: "alice", mode: "confirm", approverUsers: undefined, createdAt: at(-10), expiresAt: at(110) };
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [mineOwn] });
    const strict = render(
      <TooltipProvider>
        <RequestsTab seat={seat} isMine={(r) => mine(r, seat)} needsDevice={(r) => own(r, seat)} onChanged={changed} />
      </TooltipProvider>,
    );
    const ownRow = await screen.findByRole("button", { name: "Open get-sum for alice" });
    expect(within(ownRow).getByText(YOURS)).toBeTruthy();
    expect(within(ownRow).queryByRole("button")).toBe(null);
    const cell = ownRow.querySelector("[data-own-request]") as HTMLElement;
    expect(cell.textContent).toBe(OWN_REQUEST + " " + OPEN_SELF_SERVICE);
    // The table's cells do not wrap by default, and a cell that does not wrap clips the link out of the 152 px column.
    expect(cell.className).toContain("whitespace-normal");
    expect(within(cell).getByRole("link", { name: OPEN_SELF_SERVICE }).getAttribute("href")).toBe("/self-service/approvals");

    await userEvent.click(ownRow);
    const dialog = await screen.findByRole("dialog");
    expect((dialog.querySelector("[data-who]") as HTMLElement).textContent).toBe("You, as the requester. Only you can confirm it, on a device that signs.");
    expect((dialog.querySelector("[data-own-request]") as HTMLElement).textContent).toBe(OWN_REQUEST + " " + OWN_REQUEST_WHERE + " " + OPEN_SELF_SERVICE);
    expect(within(dialog).queryByRole("button", { name: APPROVE })).toBe(null);
    strict.unmount();

    render(
      <TooltipProvider>
        <RequestsTab seat={seat} isMine={(r) => mine(r, seat)} needsDevice={() => false} onChanged={changed} />
      </TooltipProvider>,
    );
    const relaxed = await screen.findByRole("button", { name: "Open get-sum for alice" });
    expect(relaxed.querySelector("[data-own-request]")).toBe(null);
    expect(within(relaxed).getByRole("button", { name: reviewAction(mineOwn) })).toBeTruthy();
  });

  it("counts a held call down in seconds and a standing approval in hours", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    build();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    vi.mocked(pageApprovals).mockResolvedValue({ items: waitingRows(), next_cursor: "" });
    const { container } = mount();
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    const clock = (id: string) => (container.querySelector('[data-request="' + id + '"] [data-left]') as HTMLElement).textContent;
    expect(clock("get-sum for joe-java-developer-agent")).toBe("1 m 32 s left");
    expect(clock("get-env for joe-java-developer-agent")).toBe("22 h 00 min left");
    await act(async () => { await vi.advanceTimersByTimeAsync(60000); });
    expect(clock("get-sum for joe-java-developer-agent")).toBe("32 s left");
  });

  it.each([
    ["a held call", "get-sum for joe-java-developer-agent", "hold", "Agent blocked", "text-warn", "text-warn", "runs once, after a yes"],
    ["a standing approval", "get-env for joe-java-developer-agent", "ticket", "Agent carries on", "text-foreground", "text-foreground", "runs later, after a yes"],
  ])("leads %s with what the agent does as a chip, the time left at body size and when the call runs beneath", async (_what, name, kind, word, chipTone, clockTone, does) => {
    mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    const head = row(name).querySelector("[data-phase]") as HTMLElement;
    expect(head.getAttribute("data-phase")).toBe("waiting");
    const chip = head.firstElementChild as HTMLElement;
    expect(chip.getAttribute("data-kind")).toBe(kind);
    expect(chip.textContent).toBe(word);
    expect(chip.className).toContain(chipTone);
    const clock = head.querySelector("[data-left]") as HTMLElement;
    expect(clock.className).toContain("text-body");
    expect(clock.className).toContain(clockTone);
    expect((row(name).querySelector("[data-state-line]") as HTMLElement).textContent).toBe(does);
    expect(WAITING_LINE[kind as "hold" | "ticket"]).toBe(does);
  });

  // The chip's tooltip says where the call runs: an MCP call where its lane
  // says, any other call on the agent's machine.
  it.each([
    ["an MCP call through the gateway", "get-sum for joe-java-developer-agent", "Runs through the MCP gateway."],
    ["a command the hook held", "printf lf-q4-x for joe-java-developer-agent", "Runs on the agent's machine."],
    ["a command an approval_request ticket asked for through the gateway", "make release for joe-java-developer-agent", "Runs on the agent's machine."],
  ])("says on the chip where %s runs", async (_what, name, runs) => {
    const cmdTicket: ApprovalRow = { ...ticket, id: "apr_cmd", summary: "shell.exec: make release" };
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [...waitingRows(), cmdTicket] });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [...waitingRows(), cmdTicket, ...decidedRows()], next_cursor: "" });
    mount();
    await screen.findByRole("button", { name: "Open " + name });
    const chip = row(name).querySelector("[data-where]") as HTMLElement;
    await userEvent.hover(chip);
    await waitFor(() => {
      const id = chip.getAttribute("aria-describedby");
      expect(id).toBeTruthy();
      expect(document.getElementById(id as string)?.textContent).toBe(runs);
    });
  });

  it.each([
    ["a hold on the gateway", "get-sum for joe-java-developer-agent", "runs once, after a yes"],
    ["a hold the hook raised", "printf lf-q4-x for joe-java-developer-agent", "runs on the agent's retry, after a yes"],
  ])("says under %s what the agent does, by the lane", async (_what, name, does) => {
    mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect((row(name).querySelector("[data-state-line]") as HTMLElement).textContent).toBe(does);
  });

  it("drains a hold's bar with the clock, hides it from assistive technology and draws none for a standing approval", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    build();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    vi.mocked(pageApprovals).mockResolvedValue({ items: waitingRows(), next_cursor: "" });
    const { container } = mount();
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    const bar = (id: string) => container.querySelector('[data-request="' + id + '"] [data-drain]') as HTMLElement | null;
    const share = (id: string) => (bar(id)!.firstElementChild as HTMLElement).style.width;
    // The hold asked 28 s ago and runs out in 92 s, so 92 of 120 seconds are left.
    expect(share("get-sum for joe-java-developer-agent")).toBe("77%");
    expect(bar("get-sum for joe-java-developer-agent")!.getAttribute("aria-hidden")).toBe("true");
    expect(bar("get-env for joe-java-developer-agent")).toBe(null);
    await act(async () => { await vi.advanceTimersByTimeAsync(60000); });
    expect(share("get-sum for joe-java-developer-agent")).toBe("27%");
    await act(async () => { await vi.advanceTimersByTimeAsync(40000); });
    expect(share("get-sum for joe-java-developer-agent")).toBe("0%");
  });

  it("gives every column but Call a width, which leave Call room on a 1280 px page, and never cuts a name", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    const widths = [...container.querySelectorAll("colgroup col")].map((c) => parseInt((c as HTMLElement).style.width, 10));
    expect(widths.length).toBe(6);
    expect(widths.filter((w) => Number.isNaN(w)).length).toBe(1);
    // A 1280 px page less the 220 px sidebar, the two 24 px gutters and the table's border leaves 1010 px,
    // and the Call column needs 145 px of it for a server chip beside a tool name.
    expect(widths.filter((w) => w > 0).reduce((a, b) => a + b, 0)).toBeLessThanOrEqual(1010 - 145);
    const who = within(row("get-sum for joe-java-developer-agent")).getByText("joe-java-developer-agent");
    expect(who.className).not.toContain("truncate");
    expect(who.className).toContain("whitespace-normal");
  });

  it("reads a decided row with the phase word, who decided from where and their reason", async () => {
    mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    await userEvent.click(seg("Decided"));
    const line = (name: string) => (row(name).querySelector("[data-state-line]") as HTMLElement).textContent || "";
    const phase = (name: string) => (row(name).querySelector("[data-phase]") as HTMLElement);

    expect(phase("get-sum for joe-java-developer-agent").textContent).toBe("denied");
    expect(line("get-sum for joe-java-developer-agent")).toContain("by alice from the console");
    expect(line("get-sum for joe-java-developer-agent")).toContain("“walk cleanup”");
    expect(line("get-env for joe-java-developer-agent")).toContain("58 min left for the same call");
    expect(line("get-time for joe-java-developer-agent")).toContain("by session 01998f22-c0de…");
    expect(phase("get-time for joe-java-developer-agent").textContent).toBe("used");
    // A decided row keeps its phase word and carries no kind chip, clock or bar.
    expect(document.querySelector("[data-request] [data-kind], [data-request] [data-left], [data-request] [data-drain]")).toBe(null);
  });

  it("moves the rows and the count words with the filter segment", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect(counted()).toBe(waitingCount(4, 2));

    await userEvent.click(seg("Decided"));
    await waitFor(() => expect(counted()).toBe(decidedCount(4)));
    expect(container.querySelectorAll("[data-request]").length).toBe(4);
    expect(screen.queryByRole("button", { name: "Open printf lf-q4-x for joe-java-developer-agent" })).toBe(null);

    await userEvent.click(seg("All"));
    await waitFor(() => expect(counted()).toBe(requestsCount(8)));
    const names = [...container.querySelectorAll("[data-request]")].map((el) => el.getAttribute("data-request"));
    expect(names[0]).toBe("printf lf-q4-x for joe-java-developer-agent");
    expect(names.slice(0, 4)).toEqual([
      "printf lf-q4-x for joe-java-developer-agent",
      "get-sum for joe-java-developer-agent",
      "get-env for joe-java-developer-agent",
      "get-env for sam-sre-agent",
    ]);
  });

  it("finds a row by its rule id and by its call, and says so when nothing matches", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    const box = screen.getByLabelText("Search requests");

    await userEvent.type(box, "hold-printf");
    await waitFor(() => expect(container.querySelectorAll("[data-request]").length).toBe(1));
    expect(container.querySelector("[data-request]")?.getAttribute("data-request")).toBe("printf lf-q4-x for joe-java-developer-agent");

    await userEvent.clear(box);
    await userEvent.type(box, "get-env");
    await waitFor(() => expect(container.querySelectorAll("[data-request]").length).toBe(2));

    await userEvent.clear(box);
    await userEvent.type(box, "nothing-matches-this");
    expect(await screen.findByText(EMPTY_SEARCH)).toBeTruthy();
  });

  it("says what would be here when nothing waits and when nothing was decided", async () => {
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [] });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [], next_cursor: "" });
    mount();
    expect(await screen.findByText(EMPTY_WAITING_TITLE)).toBeTruthy();
    await userEvent.click(seg("Decided"));
    expect(await screen.findByText(EMPTY_DECIDED_TITLE)).toBeTruthy();
  });

  it("keeps the rows on screen when a later read fails, and stands alone when the first one does", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    build();
    vi.mocked(listApprovals)
      .mockResolvedValueOnce({ approvals: waitingRows() })
      .mockRejectedValue(new ApiError("unreachable", 0, true));
    vi.mocked(pageApprovals).mockResolvedValue({ items: waitingRows(), next_cursor: "" });
    const view = mount();
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByRole("button", { name: "Open get-sum for joe-java-developer-agent" })).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    const block = screen.getByRole("status");
    expect(block.textContent).toContain(SUBJECT_REQUESTS + " could not be read because Straza did not answer.");
    expect(screen.getByRole("button", { name: "Open get-sum for joe-java-developer-agent" })).toBeTruthy();
    view.unmount();

    vi.mocked(listApprovals).mockRejectedValue(new ApiError("unreachable", 0, true));
    mount();
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByRole("status").textContent).toContain(SUBJECT_REQUESTS);
    expect(screen.queryByRole("button", { name: /^Open / })).toBe(null);
  });

  it("opens a row's dialog on a click, and opens the request named in the address on its own", async () => {
    mount();
    await userEvent.click(await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" }));
    const sheet = await screen.findByRole("dialog");
    expect(sheet.getAttribute("data-request-dialog")).toBe("apr_hold");

    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    const deep = mount("apr_ticket");
    await waitFor(() => {
      const sheets = [...document.querySelectorAll("[data-request-dialog]")].map((el) => el.getAttribute("data-request-dialog"));
      expect(sheets).toContain("apr_ticket");
    });
    deep.unmount();
  });

  it("opens the request dialog from a row's Review and decides nothing", async () => {
    mount();
    await userEvent.click(await screen.findByRole("button", { name: reviewAction(hold) }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.getAttribute("data-request-dialog")).toBe("apr_hold");
    expect(within(dialog).getByRole("heading").firstChild!.textContent).toBe(requestTitle(hold));
    expect(within(dialog).getByLabelText(REASON_LABEL)).toBeTruthy();
    // No second question opens, and nothing is sent until the dialog's own button.
    expect(screen.queryByRole("alertdialog")).toBe(null);
    expect(vi.mocked(decideApproval)).not.toHaveBeenCalled();
  });

  it("reads a request that somebody answered elsewhere while its dialog is open as decided", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    build();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    vi.mocked(pageApprovals).mockResolvedValue({ items: waitingRows(), next_cursor: "" });
    mount("apr_hold");
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("button", { name: APPROVE })).toBeTruthy();
    const yes: ApprovalRow = { ...hold, state: "approved", decidedAt: at(0), decidedBy: "u-bob", decidedByName: "bob", channel: "phone" };
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [] });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [yes], next_cursor: "" });
    await act(async () => { await vi.advanceTimersByTimeAsync(100000); });
    expect(dialog.querySelector("[data-decided-line]")!.textContent).toMatch(/^Approved by bob from the phone/);
    expect(dialog.querySelector("[data-ended]")).toBe(null);
    expect((dialog.querySelector("[data-strip] [data-phase]") as HTMLElement).textContent).toBe("approved");
    expect(within(dialog).queryByRole("button", { name: APPROVE })).toBe(null);
  });

  const ended = (): ApprovalRow => ({ ...hold, state: "expired", decidedAt: hold.expiresAt });
  const open = async (source = adminSource) => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    build();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    vi.mocked(pageApprovals).mockResolvedValue({ items: waitingRows(), next_cursor: "" });
    vi.mocked(getApproval).mockResolvedValue({ approval: hold });
    const view = render(<TooltipProvider><RequestsTab seat={seat} source={source} isMine={(r) => mine(r, seat)} openID="apr_hold" onChanged={changed} /></TooltipProvider>);
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    return view;
  };
  const dialogNow = () => screen.getByRole("dialog");
  // forward goes in short steps, since the page draws between two of them and not inside one.
  const forward = async (ms: number) => { for (let t = 0; t < ms; t += 100) await act(async () => { await vi.advanceTimersByTimeAsync(100); }); };

  // The polls come every 5 s, so the read at the end of the 92 s falls
  // between the ones at 90 s and at 95 s.
  it("reads the open request on its own at the end of its time and ends it before the next poll", async () => {
    await open();
    await forward(90500);
    expect(vi.mocked(getApproval)).not.toHaveBeenCalled();
    vi.mocked(getApproval).mockResolvedValue({ approval: ended() });
    await forward(2600);
    expect(vi.mocked(getApproval).mock.calls).toEqual([["apr_hold"]]);
    expect(dialogNow().querySelector("[data-ended]")).not.toBe(null);
    expect((dialogNow().querySelector("[data-strip] [data-phase]") as HTMLElement).textContent).toBe("Time ran out");
  });

  it("reads its lists at the end of the time where a page reads no request on its own", async () => {
    await open({ ...adminSource, get: null });
    await forward(90500);
    const reads = vi.mocked(listApprovals).mock.calls.length;
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [] });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [ended()], next_cursor: "" });
    await forward(2600);
    expect(vi.mocked(listApprovals).mock.calls.length).toBe(reads + 1);
    expect(dialogNow().querySelector("[data-ended]")).not.toBe(null);
  });

  it("keeps the buttons of a request and Review on its row at zero for as long as the server says that it waits", async () => {
    const { container } = await open();
    await forward(100000);
    expect((dialogNow().querySelector("[data-time-left]") as HTMLElement).textContent).toBe("0 s left");
    expect(within(dialogNow()).getByRole("button", { name: APPROVE })).toBeTruthy();
    const line = container.querySelector('[data-request="get-sum for joe-java-developer-agent"]') as HTMLElement;
    expect((line.querySelector("[data-left]") as HTMLElement).textContent).toBe("0 s left");
    expect((line.querySelector("[data-phase]") as HTMLElement).getAttribute("data-phase")).toBe("waiting");
    expect(line.querySelector("button")!.textContent).toBe("Review");
  });

  it("ends the open request with its record when it left the waiting list, though the browser's clock counts on", async () => {
    const { container } = await open();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [ticket] });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [ticket], next_cursor: "" });
    vi.mocked(getApproval).mockResolvedValue({ approval: ended() });
    await forward(5000);
    expect(dialogNow().querySelector("[data-ended]")).not.toBe(null);
    expect(within(dialogNow()).queryByRole("button", { name: APPROVE })).toBe(null);
    expect(container.querySelector('[data-request="get-sum for joe-java-developer-agent"]')).toBe(null);
    // The record is known, so no poll reads it again.
    await forward(20000);
    expect(vi.mocked(getApproval)).toHaveBeenCalledTimes(1);
  });

  it("decides from the dialog through the admin lane, then closes it and reads the lists again", async () => {
    mount();
    await userEvent.click(await screen.findByRole("button", { name: reviewAction(hold) }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText(REASON_LABEL), "walk cleanup");
    const reads = vi.mocked(listApprovals).mock.calls.length;
    await userEvent.click(within(within(dialog).getByRole("button", { name: DENY }).parentElement!).getByRole("button", { name: DENY }));
    await waitFor(() => expect(vi.mocked(decideApproval)).toHaveBeenCalledWith("apr_hold", "deny", "walk cleanup"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    expect(changed).toHaveBeenCalled();
    await waitFor(() => expect(vi.mocked(listApprovals).mock.calls.length).toBeGreaterThan(reads));
  });

  it("keeps the dialog open on the final answer when the request was decided elsewhere first", async () => {
    const elsewhere: ApprovalRow = { ...hold, state: "denied", decidedAt: at(-3), decidedBy: "u-bob", decidedByName: "bob", channel: "phone" };
    vi.mocked(decideApproval).mockRejectedValue(new ApiError("already decided", 409));
    vi.mocked(getApproval).mockResolvedValue({ approval: elsewhere });
    mount();
    await userEvent.click(await screen.findByRole("button", { name: reviewAction(hold) }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: APPROVE }));
    await waitFor(() => expect(dialog.querySelector("[data-final]")).not.toBe(null));
    // The fresh record stands in for the stored one, so the dialog reads it as decided.
    expect((dialog.querySelector("[data-strip] [data-phase]") as HTMLElement).textContent).toBe("denied");
    expect(within(dialog).getAllByRole("button").filter((b) => b.textContent === APPROVE)).toHaveLength(0);
    expect(screen.getByRole("dialog")).toBe(dialog);
  });

  it("hands both parts to a page that draws the requests itself, as the filter and the search leave them", async () => {
    vi.mocked(pageApprovals).mockResolvedValue({ items: [...waitingRows(), ...decidedRows()], next_cursor: "c1" });
    drawn();
    const waits = "apr_held apr_hold apr_ticket apr_foreign";
    const done = "apr_denied apr_granted apr_used apr_expired";
    await waitFor(() => expect(parts()).toEqual([waits, done]));
    expect(document.querySelector("[data-slot=table], [data-card], [data-row-count], [data-loaded]")).toBe(null);
    expect(screen.getByRole("button", { name: "Load more" })).toBeTruthy();
    await userEvent.click(seg("Waiting"));
    expect(parts()).toEqual([waits, "hidden"]);
    // Older requests are decided ones, so a list without them loads none.
    expect(screen.queryByRole("button", { name: "Load more" })).toBe(null);
    await userEvent.click(seg("Decided"));
    expect(parts()).toEqual(["hidden", done]);
    await userEvent.click(seg("All"));
    await userEvent.type(screen.getByLabelText("Search requests"), "hold-printf");
    expect(parts()).toEqual(["apr_held", "apr_expired"]);
    expect(document.querySelector("[data-drawn]")!.getAttribute("data-searching")).toBe("true");
    await userEvent.click(screen.getByRole("button", { name: "open it" }));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_hold");
  });

  it.each([
    ["with no request named", undefined],
    ["with a request named in the address", "apr_ticket"],
  ])("offers no filter before setup and hands over the waiting requests only, %s", async (_what, openID) => {
    const { container } = drawn({ openID, setup: SETUP });
    await waitFor(() => expect(parts()).toEqual(["apr_held apr_hold apr_ticket apr_foreign", "hidden"]));
    expect(container.querySelector("[role=group]")).toBe(null);
    expect(container.querySelector("#requests-search")).not.toBe(null);
  });

  it("offers the setup in the dialog of a request the reader may decide before setup", async () => {
    drawn({ setup: SETUP });
    await userEvent.click(await screen.findByRole("button", { name: "open it" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.querySelector("[data-reason-field]")).toBe(null);
    await userEvent.click(within(dialog).getByRole("button", { name: USE_BROWSER }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    expect(setUp).toHaveBeenCalledTimes(1);
    expect(closedQueue).toHaveBeenCalledTimes(1);
  });

  it("opens a request the address names after the queue has mounted, once for each name, and says when the dialog closes", async () => {
    const tab = (openID?: string) => (
      <TooltipProvider>
        <RequestsTab seat={seat} isMine={(r) => mine(r, seat)} openID={openID} onClose={closedQueue} onChanged={changed} />
      </TooltipProvider>
    );
    const view = render(tab());
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect(screen.queryByRole("dialog")).toBe(null);

    view.rerender(tab("apr_ticket"));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_ticket");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    expect(closedQueue).toHaveBeenCalledTimes(1);

    // The same name again opens nothing, and the next poll does not either.
    view.rerender(tab("apr_ticket"));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole("dialog")).toBe(null);

    view.rerender(tab("apr_hold"));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_hold");
  });

  // The lists hold the waiting requests and the newest 100 of the rest, so
  // an older request that the address names is read on its own.
  it("opens a request the address names that is in no list, read on its own once", async () => {
    vi.mocked(getApproval).mockResolvedValue({ approval: { ...denied, id: "apr_old" } });
    mount("apr_old");
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_old");
    expect(vi.mocked(getApproval).mock.calls).toEqual([["apr_old"]]);
    expect(document.querySelector("[data-not-listed]")).toBe(null);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    expect(vi.mocked(getApproval)).toHaveBeenCalledTimes(1);
  });

  it("keeps the row a person opened while the request the address names was read", async () => {
    let answer: (v: { approval: ApprovalRow }) => void = () => undefined;
    vi.mocked(getApproval).mockReturnValue(new Promise((r) => { answer = r; }));
    mount("apr_old");
    await waitFor(() => expect(vi.mocked(getApproval)).toHaveBeenCalled());
    await userEvent.click(screen.getByRole("button", { name: reviewAction(hold) }));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_hold");
    await act(async () => { answer({ approval: { ...denied, id: "apr_old" } }); });
    expect(screen.getByRole("dialog").getAttribute("data-request-dialog")).toBe("apr_hold");
  });

  it("reads no request on its own while a list holds the one the address names", async () => {
    mount("apr_ticket");
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_ticket");
    expect(vi.mocked(getApproval)).not.toHaveBeenCalled();
  });

  it("says that a request the address names is not in the list when Straza does not have it, until the address names another one", async () => {
    vi.mocked(getApproval).mockRejectedValue(new ApiError("no such approval", 404));
    const tab = (openID?: string) => (
      <TooltipProvider>
        <RequestsTab seat={seat} isMine={(r) => mine(r, seat)} openID={openID} onClose={closedQueue} onChanged={changed} />
      </TooltipProvider>
    );
    const view = render(tab("apr_gone"));
    expect((await screen.findByText(NOT_LISTED)).getAttribute("role")).toBe("status");
    expect(screen.queryByRole("dialog")).toBe(null);
    // The list stays under the sentence.
    expect(document.querySelectorAll("[data-request]").length).toBeGreaterThan(0);
    view.rerender(tab("apr_ticket"));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_ticket");
    expect(screen.queryByText(NOT_LISTED)).toBe(null);
    expect(vi.mocked(getApproval)).toHaveBeenCalledTimes(1);
  });

  it("says why when the request the address names cannot be read, and not that it is gone", async () => {
    vi.mocked(getApproval).mockRejectedValue(new ApiError("get approval failed", 500));
    mount("apr_old");
    await waitFor(() => expect(document.querySelector("[data-fetch-error]")?.textContent).toBe("The request could not be read: get approval failed. Reload to try again."));
    expect(screen.queryByText(NOT_LISTED)).toBe(null);
    expect(document.querySelectorAll("[data-request]").length).toBeGreaterThan(0);
  });

  it("says that the request is not in the list where a page reads no request on its own, and with an empty list", async () => {
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [] });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [], next_cursor: "" });
    render(
      <TooltipProvider>
        <RequestsTab seat={seat} source={{ ...adminSource, get: null }} isMine={(r) => mine(r, seat)} openID="apr_gone" onChanged={changed} />
      </TooltipProvider>,
    );
    expect(await screen.findByText(NOT_LISTED)).toBeTruthy();
    expect(vi.mocked(getApproval)).not.toHaveBeenCalled();
  });

  it("does not say that a request is not in the list when the second read of the lists fails", async () => {
    vi.mocked(listApprovals).mockResolvedValueOnce({ approvals: [] }).mockRejectedValue(new ApiError("list approvals failed", 500));
    vi.mocked(pageApprovals).mockResolvedValue({ items: [], next_cursor: "" });
    render(
      <TooltipProvider>
        <RequestsTab seat={seat} source={{ ...adminSource, get: null }} isMine={(r) => mine(r, seat)} openID="apr_gone" onChanged={changed} />
      </TooltipProvider>,
    );
    await waitFor(() => expect(document.querySelector("[data-fetch-error]")?.textContent).toContain("list approvals failed"));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByText(NOT_LISTED)).toBe(null);
  });

  // A notification can open an address before the page's next poll. The
  // lists are read again first, so the new request opens and no sentence
  // says that it is gone.
  it("reads the lists again before it says so, and opens a request that came in meanwhile", async () => {
    vi.mocked(listApprovals).mockResolvedValueOnce({ approvals: [] });
    const said: boolean[] = [];
    const seen = new MutationObserver(() => said.push(!!document.querySelector("[data-not-listed]")));
    seen.observe(document.body, { childList: true, subtree: true });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [], next_cursor: "" });
    render(
      <TooltipProvider>
        <RequestsTab seat={seat} source={{ ...adminSource, get: null }} isMine={(r) => mine(r, seat)} openID="apr_hold" onChanged={changed} />
      </TooltipProvider>,
    );
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_hold");
    seen.disconnect();
    expect(said.length).toBeGreaterThan(0);
    expect(said).not.toContain(true);
  });

  it("keeps the console's five columns and their headers, with the table's floor", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    const heads = [...container.querySelectorAll("thead th")].map((th) => th.textContent);
    expect(heads).toEqual(["Asked", "Who asked", "Call", "Who decides", "State", ""]);
    expect((container.querySelector("[data-slot=table]") as HTMLElement).style.minWidth).toBe("992px");
    expect(container.querySelector("[data-card]")).toBe(null);
  });
});

describe("the requests queue below the sm breakpoint", () => {
  beforeEach(() => {
    build();
    vi.mocked(listApprovals).mockResolvedValue({ approvals: waitingRows() });
    vi.mocked(pageApprovals).mockResolvedValue({ items: [...waitingRows(), ...decidedRows()], next_cursor: "" });
    vi.mocked(listRoles).mockResolvedValue(roles);
    vi.mocked(decideApproval).mockResolvedValue({ approval: { ...hold, state: "denied" } });
    // Only the query under the sm breakpoint matches, the way a phone answers it.
    vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: query === "(max-width: 39.98rem)", media: query, onchange: null,
      addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
    }) as MediaQueryList);
  });
  afterEach(() => { vi.mocked(window.matchMedia).mockRestore(); });

  const cardOf = (name: string) => screen.getByRole("button", { name: "Open " + name });

  it("shows a raw line separator in a stored command as its escape on the card", async () => {
    held.summary = "shell.exec: echo a rm -rf ~/src";
    mount();
    const card = await screen.findByRole("button", { name: "Open echo a\\u2028rm -rf ~/src for joe-java-developer-agent" });
    const callLine = card.querySelector("[data-card-call]") as HTMLElement;
    expect(callLine.textContent).toBe("echo a\\u2028rm -rf ~/src");
    expect(callLine.getAttribute("title")).toBe("echo a\\u2028rm -rf ~/src");
  });

  it("draws each request as a card, not a table row, and keeps the filter and the count", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect(container.querySelector("[data-slot=table]")).toBe(null);
    expect(container.querySelectorAll("[data-card]").length).toBe(4);
    expect(counted()).toBe(waitingCount(4, 2));
    expect(seg("Decided")).toBeTruthy();
  });

  it("reads a waiting card top to bottom: who asked, what it wants to run and where, the time left, then Review", async () => {
    mount();
    const card = await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    const one = (s: string) => card.querySelector(s) as HTMLElement;
    expect(one("[data-card-meta]").textContent).toMatch(new RegExp("^" + YOU_SPONSOR + " · [23]\\d s ago$"));
    expect(one("[data-card-ask]").textContent).toBe("wants to call");
    const callLine = one("[data-card-call]");
    expect(callLine.textContent).toBe("get-sum");
    expect(callLine.getAttribute("title")).toBe("get-sum");
    for (const cls of ["font-mono", "text-section", "line-clamp-3"]) expect(callLine.className).toContain(cls);
    expect(one("[data-card-where]").textContent).toBe("on demo-tools");
    const time = one("[data-card-time]");
    expect(time.className).toContain("border-warn");
    expect(time.textContent).toMatch(/^1 m [23]\d s left, then the call is denied$/);
    expect(time.textContent!.endsWith(", " + atZero(hold))).toBe(true);
    expect(timeLeft(hold)).toMatch(/ left$/);
    expect(one("[data-drain]").getAttribute("aria-hidden")).toBe("true");
    const buttons = within(card).getAllByRole("button");
    expect(buttons.map((b) => b.getAttribute("aria-label"))).toEqual([reviewAction(hold)]);
    for (const cls of ["h-11", "w-full"]) expect(buttons[0].className).toContain(cls);
  });

  it.each([
    ["someone else's sponsor", "get-env for sam-sre-agent", sponsoredWords("bob") + " · 1 h ago"],
    ["a request routed to a role", "printf lf-q4-x for joe-java-developer-agent", "1 m ago"],
  ])("names %s in the card's muted line", async (_what, name, meta) => {
    mount();
    await screen.findByRole("button", { name: "Open " + name });
    expect((cardOf(name).querySelector("[data-card-meta]") as HTMLElement).textContent).toBe(meta);
  });

  it("puts who decides, or that nobody can, in place of Review on a card the reader may not decide", async () => {
    mount();
    await screen.findByRole("button", { name: "Open get-env for sam-sre-agent" });
    expect(within(cardOf("get-env for sam-sre-agent")).queryByRole("button")).toBe(null);
    expect(within(cardOf("get-env for sam-sre-agent")).getByText(decidesWord("bob"))).toBeTruthy();
    await waitFor(() => expect(within(cardOf("printf lf-q4-x for joe-java-developer-agent")).getByText(NOBODY_CAN)).toBeTruthy());
  });

  it("puts the door to the page that signs on the reader's own request where the lane cannot sign", async () => {
    const mineOwn: ApprovalRow = { ...base, id: "apr_own", user: "u-alice", username: "alice", mode: "confirm", approverUsers: undefined, createdAt: at(-10), expiresAt: at(110) };
    vi.mocked(listApprovals).mockResolvedValue({ approvals: [mineOwn] });
    render(
      <TooltipProvider>
        <RequestsTab seat={seat} isMine={(r) => mine(r, seat)} needsDevice={(r) => own(r, seat)} onChanged={changed} />
      </TooltipProvider>,
    );
    const card = await screen.findByRole("button", { name: "Open get-sum for alice" });
    expect(within(card).queryByRole("button")).toBe(null);
    expect((card.querySelector("[data-own-request]") as HTMLElement).textContent).toBe(OWN_REQUEST + " " + OPEN_SELF_SERVICE);
    expect(within(card).getByRole("link", { name: OPEN_SELF_SERVICE }).getAttribute("href")).toBe("/self-service/approvals");
  });

  it("opens the request dialog from the card and from its Review, and decides nothing", async () => {
    mount();
    const card = await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    await userEvent.click(within(card).getByRole("button", { name: reviewAction(hold) }));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_hold");
    expect(vi.mocked(decideApproval)).not.toHaveBeenCalled();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    cardOf("get-env for sam-sre-agent").focus();
    await userEvent.keyboard("{Enter}");
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_foreign");
  });

  it("reads a decided card as who asked, the call and the outcome as the console's row shows it", async () => {
    mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    await userEvent.click(seg("Decided"));
    const card = await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    expect((card.querySelector("[data-card-call]") as HTMLElement).textContent).toBe("get-sum");
    expect((card.querySelector("[data-phase]") as HTMLElement).textContent).toBe(PHASE_WORD.denied);
    expect((card.querySelector("[data-state-line]") as HTMLElement).textContent).toBe(stateLine(denied, phaseOf(denied)));
    expect(card.querySelector("[data-card-time]")).toBe(null);
    expect(within(card).queryByRole("button")).toBe(null);
  });

  it("finds a card by its rule id, and says so when nothing matches", async () => {
    const { container } = mount();
    await screen.findByRole("button", { name: "Open get-sum for joe-java-developer-agent" });
    await userEvent.type(screen.getByLabelText("Search requests"), "hold-printf");
    await waitFor(() => expect(container.querySelectorAll("[data-card]").length).toBe(1));
    await userEvent.type(screen.getByLabelText("Search requests"), "-nothing");
    expect(await screen.findByText(EMPTY_SEARCH)).toBeTruthy();
  });
});
