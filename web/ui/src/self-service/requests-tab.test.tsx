import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { webcrypto } from "node:crypto";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type ApprovalRow, selfRequests } from "@/lib/api";
import {
  APPROVE,
  CLOSE,
  DENY,
  ENDED,
  EMPTY_DECIDED_TITLE,
  EMPTY_SEARCH,
  FILTER_LABEL,
  OPEN_SESSION,
  REASON_LABEL,
  USE_BROWSER,
  notYours,
} from "@/lib/approval-words";
import { ApproverError, boundDevice, decide, history, pending } from "./approver-api";
import { SelfContext, type SelfState } from "./context";
import { RequestsTab } from "./requests-tab";
import { navigate } from "./router";
import type { ApproverRow } from "./rows";
import { decideMessageWithReason } from "./sign";
import type { Enrollment } from "./store";
import * as W from "./words";

// The approver lane is the page's whole server, so the four calls it makes
// are the seam every case drives. Everything else in the module, the error
// class among it, stays real.
vi.mock("./approver-api", async (orig) => ({
  ...(await orig<typeof import("./approver-api")>()),
  pending: vi.fn(),
  history: vi.fn(),
  decide: vi.fn(),
  boundDevice: vi.fn(),
}));
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  selfRequests: vi.fn(), selfDevices: vi.fn(async () => ({ devices: [] })),
}));
vi.mock("@/lib/session", async (orig) => ({
  ...(await orig<typeof import("@/lib/session")>()),
  token: () => "",
  lose: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

// jsdom's crypto has no subtle, and a reason is signed as its sha256.
if (!globalThis.crypto || !globalThis.crypto.subtle) {
  Object.defineProperty(globalThis, "crypto", { value: webcrypto, configurable: true });
}

const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();

// CURSOR is the opaque keyset cursor's shape, base64url of "1\x00<id>".
const CURSOR = "MQBhcHJfMDFK";

// The fixture: a call of the agent alice sponsors, held in place
// with a challenge; a standing approval of another agent she sponsors, also
// with a challenge; the shell call alice raised herself, routed to a role
// and carrying no challenge; and one decided row in the history feed.
let sum: ApproverRow;
let env: ApproverRow;
let own: ApproverRow;
let done: ApproverRow;

function build() {
  sum = {
    id: "apr_sum", created_at: at(-30), expires_at: at(90),
    requester: { username: "joe-java-developer-agent", kind: "nhi" },
    origin: { actor: "agent_session" }, session_id: "0199c1a2-7e3f-7000-8000-000000000001",
    rule_id: "dev-mcp-sum-approval-showcase", set_name: "dev-guardrails",
    summary: { tool: "mcp.call", app: "demo-tools", tool_name: "get-sum" },
    justification: "Adding the two build durations the user asked about.",
    challenge: "chal-sum", approver_users: ["alice"], args_preview: '{"a":2,"b":40}',
  };
  env = {
    ...sum, id: "apr_env", class: "ticket", created_at: at(-3600), expires_at: at(79200),
    requester: { username: "sam-sre-agent", kind: "nhi" },
    rule_id: "dev-mcp-env-ticket", summary: { tool: "mcp.call", app: "demo-tools", tool_name: "get-env" },
    challenge: "chal-env",
  };
  own = {
    ...sum, id: "apr_own", created_at: at(-75), expires_at: at(45),
    requester: { username: "alice", kind: "human" },
    rule_id: "hold-printf", set_name: "lf-q4-hold", summary: { tool: "shell.exec" },
    args_preview: "printf lf-q4-x", justification: "",
    challenge: undefined, approver_users: undefined, approver_roles: ["sec-approvers"],
  };
  done = {
    ...sum, id: "apr_done", created_at: at(-7200), expires_at: at(-7080), challenge: undefined,
    state: "denied", decided_by: "alice", decided_at: at(-7100),
    decided_via: { surface: "browser", device_id: "apd_browser" }, decided_reason: "walk cleanup",
  };
}

const device = {
  id: "apd_browser",
  token: "dt-live",
  sign: vi.fn(async (m: string) => "sig:" + m),
  stored: vi.fn(async () => "dt-live"),
  onToken: vi.fn(async () => undefined),
  onRevoked: vi.fn(async () => undefined),
  onOtherUser: vi.fn(),
};

const enrollment = {
  deviceId: "apd_browser", deviceToken: "dt-live", tokenExpiresAt: Date.now() + 86400000,
  project: { id: "prj_01", name: "acme-prod" }, user: { id: "u-alice", username: "alice" },
  webpush: null, keys: {} as CryptoKeyPair, deviceName: "Firefox on Windows", enrolledAt: at(-86400),
} as Enrollment;

const setWaiting = vi.fn();
const setEnrollment = vi.fn();

function shared(over: Partial<SelfState> = {}): SelfState {
  return {
    session: { user: "alice", grants: "", servers: 0 },
    self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: ["joe-java-developer-agent"] },
    refreshSelf: async () => undefined,
    enrollment,
    pendingHere: null,
    othersHere: null,
    takeStored: async () => false,
    setEnrollment,
    storage: { usable: true, outlook: "durable" },
    signedIn: vi.fn(),
    notice: null,
    setNotice: () => undefined,
    sheets: { enable: false, phone: false },
    setSheet: vi.fn(),
    waiting: null,
    setWaiting,
    servers: null,
    readServers: () => undefined,
    setServers: () => undefined,
    devices: { list: [], failed: false, reread: () => undefined },
    ...over,
  };
}

const mount = (over: Partial<SelfState> = {}, home = false) => render(
  <TooltipProvider>
    <SelfContext.Provider value={shared(over)}><RequestsTab home={home} /></SelfContext.Provider>
  </TooltipProvider>,
);

// scopes answers the two pending reads, decidable first, the way the server
// does: only a decidable row carries a challenge.
function scopes(decidable: ApproverRow[], mine: ApproverRow[]) {
  vi.mocked(pending).mockImplementation(((scope: string) => Promise.resolve(scope === "mine" ? mine : decidable)) as typeof pending);
}

const feed = (items: ApproverRow[], next = "") =>
  vi.mocked(history).mockImplementation((() => Promise.resolve({ items, next_cursor: next })) as typeof history);

const SUM_CALL = "get-sum for joe-java-developer-agent";
const row = (id: string) => document.querySelector('[data-request="' + id + '"]') as HTMLElement | null;
// drawn waits for the row of one request and answers it.
const drawn = (id: string) => waitFor(() => {
  const el = row(id);
  if (!el) throw new Error(id + " is not drawn yet");
  return el;
});
const section = (name: string) => document.querySelector('[data-section="' + name + '"]') as HTMLElement | null;
// listed is the ids of the requests under a head, in their order.
const listed = (name: string) => [...(section(name)?.querySelectorAll("[data-request]") || [])].map((el) => el.getAttribute("data-request"));
const review = (id: string) => within(row(id)!).queryByRole("button", { name: /^Review / });
const scopeCalls = () => vi.mocked(pending).mock.calls.map((c) => c[0]);
const seg = (label: string) => screen.getByRole("button", { name: label });
// worker stands in for the service worker the page listens to; jsdom has
// none, and the relayed push is the lane that makes a notification a row.
const worker = { fn: null as ((ev: MessageEvent) => void) | null };
const relay = () => worker.fn!({ data: { type: "straza-approvals", kind: "decide" } } as MessageEvent);

// ask opens the request dialog from a row's Review and answers the dialog,
// since a row decides nothing on its own.
async function ask(id = "apr_sum") {
  await drawn(id);
  await userEvent.click(review(id)!);
  return screen.findByRole("dialog");
}
const press = (dialog: HTMLElement, verdict: "approve" | "deny") =>
  userEvent.click(within(dialog.querySelector("[data-slot=dialog-footer]") as HTMLElement).getByRole("button", { name: verdict === "approve" ? APPROVE : DENY }));

describe("the Approvals page", () => {
  beforeEach(() => {
    build();
    vi.clearAllMocks();
    vi.mocked(boundDevice).mockReturnValue(device);
    vi.mocked(decide).mockResolvedValue({ state: "approved" } as never);
    scopes([sum, env], [own]);
    feed([done]);
    worker.fn = null;
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: {
        addEventListener: (_type: string, fn: (ev: MessageEvent) => void) => { worker.fn = fn; },
        removeEventListener: () => { worker.fn = null; },
      },
    });
  });

  it("lists what waits and what was decided under a head each, with the count of what waits", async () => {
    mount();
    await drawn("apr_done");
    expect([...document.querySelectorAll("h2")].map((h) => h.textContent)).toEqual(["Waiting 3", "Decided "]);
    expect(listed("waiting")).toEqual(["apr_own", "apr_sum", "apr_env"]);
    expect(listed("decided")).toEqual(["apr_done"]);
    expect(document.querySelector("table, [data-row-count], [data-loaded]")).toBe(null);
    // The menu counts the rows that are the reader's to decide.
    expect(setWaiting.mock.lastCall![0].map((r: ApprovalRow) => r.id)).toEqual(["apr_sum", "apr_env"]);
    expect(scopeCalls().slice(0, 2)).toEqual(["decidable", "mine"]);
  });

  it("offers Review on the challenged rows, and says who decides the others", async () => {
    mount();
    await drawn("apr_own");
    expect(review("apr_sum")!.getAttribute("aria-label")).toBe("Review " + SUM_CALL);
    expect(review("apr_env")).not.toBe(null);
    expect(review("apr_own")).toBe(null);
    expect(within(row("apr_own")!).getByText("sec-approvers decides")).toBeTruthy();
    await userEvent.click(within(row("apr_own")!).getByRole("button"));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_own");
  });

  it("opens the record of a decided request from its call", async () => {
    mount();
    await userEvent.click(within(await drawn("apr_done")).getByRole("button"));
    expect((await screen.findByRole("dialog")).getAttribute("data-request-dialog")).toBe("apr_done");
  });

  it("keeps the filter and the search over both parts", async () => {
    mount();
    await drawn("apr_done");
    const parts = () => ["waiting", "decided"].map((n) => (section(n) ? listed(n).join(" ") : "-"));
    expect(within(screen.getByRole("group", { name: FILTER_LABEL })).getAllByRole("button").map((b) => [b.textContent, b.getAttribute("aria-pressed")])).toEqual([["Waiting", "false"], ["Decided", "false"], ["All", "true"]]);
    await userEvent.click(seg("Waiting"));
    expect(parts()).toEqual(["apr_own apr_sum apr_env", "-"]);
    await userEvent.click(seg("Decided"));
    expect(parts()).toEqual(["-", "apr_done"]);
    await userEvent.click(seg("All"));
    const search = screen.getByLabelText("Search requests");
    expect(search.getAttribute("placeholder")).toBe("Search requests");
    await userEvent.type(search, "get-sum");
    expect(parts()).toEqual(["apr_sum", "apr_done"]);
    await userEvent.type(search, "-nowhere");
    expect(parts()).toEqual(["-", "-"]);
    expect(screen.getByText(EMPTY_SEARCH)).toBeTruthy();
  });

  it("says that nothing waits, and leaves an empty Decided out until it is asked for", async () => {
    scopes([], []);
    feed([]);
    mount();
    expect((await screen.findByText("No approvals waiting")).hasAttribute("data-calm")).toBe(true);
    await waitFor(() => expect(vi.mocked(history)).toHaveBeenCalled());
    expect(section("decided")).toBe(null);
    await userEvent.click(seg("Decided"));
    expect(screen.queryByText("No approvals waiting")).toBe(null);
    expect(within(section("decided")!).getByText(EMPTY_DECIDED_TITLE)).toBeTruthy();
  });

  it("tells the person the decision is theirs and leaves out every console door", async () => {
    mount();
    const dialog = await ask();
    expect((dialog.querySelector("[data-who]") as HTMLElement).textContent)
      .toBe("You, as joe-java-developer-agent's sponsor. Nobody else.");
    expect(within(dialog).queryByRole("button", { name: OPEN_SESSION })).toBe(null);
    expect(within(dialog).queryByRole("button", { name: "dev-guardrails" })).toBe(null);
    expect(within(dialog).getByText("dev-guardrails")).toBeTruthy();
  });

  it("tells a person who decides as a holder of the role who the sponsor is, though the page's seat carries no roles", async () => {
    scopes([{ ...sum, approver_users: ["tomas"], approver_roles: ["sec-approvers"] }, env], [own]);
    mount();
    const dialog = await ask();
    expect((dialog.querySelector("[data-who]") as HTMLElement).textContent)
      .toBe("You, as a holder of sec-approvers, or tomas, the sponsor. The first to answer decides.");
  });

  it("opens the console areas for a person who may read them", async () => {
    mount({ session: { user: "alice", grants: "full", servers: 0 } });
    const dialog = await ask();
    expect(within(dialog).getByRole("button", { name: OPEN_SESSION })).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "dev-guardrails" })).toBeTruthy();
  });

  // An MCP call can come from the hook too, so the lane the server names
  // decides the words, and a row from an older server keeps the guess from
  // the call.
  it.each([
    ["a hook hold on an MCP call says it runs on the agent's retry", { lane: "hook" }, "The call runs once, when the agent retries it soon after your yes."],
    ["a gateway hold says it runs now or on the agent's retry", { lane: "gateway" }, "The call runs once: now if the agent still waits, else when the agent sends it again."],
    ["an MCP row from an older server keeps the gateway words", {}, "The call runs once: now if the agent still waits, else when the agent sends it again."],
  ])("words the decision by the row's lane: %s", async (_what, patch, sentence) => {
    scopes([{ ...sum, ...patch }, env], [own]);
    mount();
    const dialog = await ask();
    expect((dialog.querySelector("[data-if=approve] p") as HTMLElement).textContent).toBe(sentence);
  });

  it.each([
    ["an MCP hold the server names as the hook's", { lane: "hook" }, "The agent was told to retry the call after your answer."],
    ["an MCP hold the server names as the gateway's", { lane: "gateway" }, "The agent waits for your answer or was told to send the call again."],
    ["a ticket an approval_request asked for a command", { lane: "gateway", class: "ticket", summary: { tool: "shell.exec" }, args_preview: "make release" }, "The agent moved on. It runs this only after a yes."],
  ])("says what the agent does for %s", async (_what, patch, says) => {
    scopes([{ ...sum, ...patch } as ApproverRow, env], [own]);
    mount();
    expect(((await ask()).querySelector("[data-kind]") as HTMLElement).title).toBe(says);
  });

  it("opens the dialog from a row's Review and posts nothing until the dialog's own Approve, then exactly one decision signed over the row's id, its challenge and the reason", async () => {
    mount();
    const dialog = await ask();
    expect(dialog.getAttribute("data-request-dialog")).toBe("apr_sum");
    expect(screen.queryByRole("alertdialog")).toBe(null);
    await userEvent.type(within(dialog).getByLabelText(REASON_LABEL), "the freeze is over");
    expect(vi.mocked(decide)).not.toHaveBeenCalled();

    await press(dialog, "approve");
    await waitFor(() => expect(vi.mocked(decide)).toHaveBeenCalledTimes(1));
    const body = vi.mocked(decide).mock.calls[0][0];
    expect(body.request_id).toBe("apr_sum");
    expect(body.verdict).toBe("approve");
    expect(body.challenge).toBe("chal-sum");
    expect(body.reason).toBe("the freeze is over");
    expect(Math.abs(body.ts - Math.floor(Date.now() / 1000))).toBeLessThan(60);
    expect(body.signature).toBe("sig:" + await decideMessageWithReason("apr_sum", "approve", "chal-sum", body.ts, "the freeze is over"));
    // The decision closes the dialog and reloads the queue it came from.
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    await waitFor(() => expect(scopeCalls().filter((s) => s === "decidable").length).toBeGreaterThan(1));
  });

  it("refuses a reason the server would refuse for its length, before anything is signed", async () => {
    mount();
    const dialog = await ask();
    // 260 diacritics are 260 characters, which the box allows, and 520
    // bytes, which the server does not.
    await userEvent.click(within(dialog).getByLabelText(REASON_LABEL));
    await userEvent.paste("č".repeat(260));
    await press(dialog, "deny");
    expect((await within(dialog).findByRole("alert")).textContent).toContain(W.REASON_TOO_LONG);
    expect(vi.mocked(decide)).not.toHaveBeenCalled();
    expect(device.sign).not.toHaveBeenCalled();
  });

  it("retries a refused challenge exactly once, with the fresh nonce and never with the key in doubt", async () => {
    vi.mocked(decide)
      .mockRejectedValueOnce(new ApproverError("the challenge was rejected", { status: 401, code: "challenge_rejected" }))
      .mockResolvedValue({ state: "denied" } as never);
    mount();
    await drawn("apr_sum");
    scopes([{ ...sum, challenge: "chal-sum-2" }, env], [own]);

    const dialog = await ask();
    await press(dialog, "deny");

    await waitFor(() => expect(vi.mocked(decide)).toHaveBeenCalledTimes(2));
    expect(vi.mocked(decide).mock.calls[0][0].challenge).toBe("chal-sum");
    expect(vi.mocked(decide).mock.calls[1][0].challenge).toBe("chal-sum-2");
    expect(device.onRevoked).not.toHaveBeenCalled();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
  });

  // Each refusal of a decision speaks to the person in a sentence of its
  // own. A refusal leaves the buttons, a settled answer ends the decision.
  it.each([
    ["Straza did not answer", () => new ApproverError("the server is unreachable", { unreachable: true }), "Approve request not confirmed. " + W.DECIDE_UNCONFIRMED, false],
    ["the key is no longer accepted", () => new ApproverError("HTTP 401", { status: 401 }), "Approve request refused. " + W.CREDENTIAL_REFUSED, false],
    ["the signature fails twice", () => new ApproverError("the challenge was rejected", { status: 401, code: "challenge_rejected" }), "Approve request refused. " + W.SIGNATURE_REFUSED, false],
    ["any other refusal", () => new ApproverError("the approval store is unavailable.", { status: 500 }), "Approve request refused: the approval store is unavailable. Try again, and tell your administrator if it keeps happening.", false],
    ["the request is gone", () => new ApproverError("HTTP 404", { status: 404 }), W.REQUEST_GONE, true],
    ["the browser was revoked", () => new ApproverError("revoked", { status: 401, revoked: true }), W.NOT_ENROLLED_NOW, true],
    ["it was settled first", () => new ApproverError("HTTP 409", { status: 409, data: { state: "approved" } }), W.alreadySettled("approved"), true],
    ["the window closed", () => new ApproverError("the approval window closed", { status: 410 }), ENDED, true],
    ["it is no longer the person's", () => new ApproverError("you are not an approver for this request.", { status: 403 }), notYours("you are not an approver for this request"), true],
  ])("says so when %s", async (_what, err, words, settled) => {
    vi.mocked(decide).mockRejectedValue(err());
    mount();
    const dialog = await ask();
    await press(dialog, "approve");
    const foot = () => within(dialog.querySelector("[data-slot=dialog-footer]") as HTMLElement);
    if (settled) {
      await waitFor(() => expect((dialog.querySelector("[data-final]") as HTMLElement).textContent).toBe(words));
      expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
      return;
    }
    expect((await within(dialog).findByRole("alert")).textContent).toBe(words);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual(["", DENY, APPROVE]);
  });

  it("says this browser is no longer set up when no key is bound, before anything is sent", async () => {
    vi.mocked(boundDevice).mockReturnValue(null);
    mount();
    const dialog = await ask();
    await press(dialog, "approve");
    await waitFor(() => expect((dialog.querySelector("[data-final]") as HTMLElement).textContent).toBe(W.NOT_ENROLLED_NOW));
    expect(vi.mocked(decide)).not.toHaveBeenCalled();
  });

  // A failed read is one plain banner with the lane's sentence and nothing
  // of the console's heading.
  it.each([
    ["Straza did not answer", () => new ApproverError("the server is unreachable, so the state of your approvals cannot be known", { unreachable: true }), W.NO_ANSWER],
    ["the key is no longer known", () => new ApproverError("the device token is not known here", { status: 401, code: "token_invalid" }), W.keyRejected("the device token is not known here")],
    ["the answer is only an HTTP status", () => new ApproverError("HTTP 502", { status: 502 }), W.NO_ANSWER],
    ["the server says why", () => new ApproverError("the approval store is unavailable.", { status: 500 }), W.readProblem("the approval store is unavailable")],
  ])("shows a plain banner when the first read fails because %s", async (_what, err, sentence) => {
    vi.mocked(pending).mockRejectedValue(err());
    mount();
    const block = await screen.findByRole("alert");
    expect(block.textContent).toBe(sentence);
    expect(block.textContent).not.toContain("unreachable, state unknown");
    expect(document.querySelector("[data-fetch-error]")).toBe(null);
    await waitFor(() => expect(setWaiting).toHaveBeenCalledWith("error"));
    // A rejected key is not a revoked one: nothing local is dropped.
    expect(setEnrollment).not.toHaveBeenCalled();
  });

  it("keeps the rows under the banner when a later read fails, with the time of the last read that worked", async () => {
    mount();
    await drawn("apr_sum");
    vi.mocked(pending).mockRejectedValue(new ApproverError("unreachable", { unreachable: true }));
    relay();
    const block = await screen.findByRole("alert");
    expect(block.textContent).toMatch(new RegExp("^" + W.NO_ANSWER.replace(/\./g, "\\.") + " Last read at \\d{1,2}:\\d{2}:\\d{2}\\.$"));
    expect(row("apr_sum")).toBeTruthy();
  });

  it("words a failed read of the decided rows in the person's sentence, never inside the console's", async () => {
    vi.mocked(history).mockRejectedValue(new ApproverError("the history is unavailable", { status: 500 }));
    mount();
    const block = await screen.findByRole("alert");
    expect(block.textContent).toMatch(new RegExp("^" + W.readProblem("the history is unavailable").replace(/\./g, "\\.") + " Last read at "));
    expect(block.textContent).not.toContain("could not be read:  ");
    expect(block.textContent).not.toContain("The request list");
  });

  it("re-reads the queue when the worker relays a push", async () => {
    mount();
    await drawn("apr_sum");
    await waitFor(() => expect(scopeCalls()).toEqual(["decidable", "mine"]));
    expect(worker.fn).toBeTruthy();

    // Coming back to the window right after a read is throttled, so
    // switching windows is never a fetch storm.
    window.dispatchEvent(new Event("focus"));
    await new Promise((r) => setTimeout(r, 20));
    expect(scopeCalls()).toEqual(["decidable", "mine"]);

    relay();
    await waitFor(() => expect(scopeCalls().filter((s) => s === "decidable").length).toBe(2));
    expect(scopeCalls().filter((s) => s === "mine").length).toBe(2);

    worker.fn!({ data: { type: "something-else" } } as MessageEvent);
    await new Promise((r) => setTimeout(r, 20));
    expect(scopeCalls().filter((s) => s === "decidable").length).toBe(2);
  });

  it("reads the decided rows from the history feed, the first page with no cursor", async () => {
    mount();
    await drawn("apr_done");
    expect(vi.mocked(history).mock.calls.map((c) => c[0])).toEqual([""]);
  });

  it("asks for the older page with the server's own cursor and appends it", async () => {
    const older = { ...done, id: "apr_old", summary: { tool: "mcp.call", app: "demo-tools", tool_name: "get-time" } };
    vi.mocked(history).mockImplementation(((cursor: string) =>
      Promise.resolve(cursor ? { items: [older], next_cursor: "" } : { items: [done], next_cursor: CURSOR })) as typeof history);
    mount();
    await userEvent.click(await screen.findByRole("button", { name: "Load more" }));

    await waitFor(() => expect(listed("decided")).toEqual(["apr_done", "apr_old"]));
    expect(vi.mocked(history).mock.calls.map((c) => c[0])).toEqual(["", CURSOR]);
    expect(screen.queryByRole("button", { name: "Load more" })).toBe(null);
  });
});

describe("the Approvals part of Home", () => {
  beforeEach(() => {
    build();
    vi.clearAllMocks();
    vi.mocked(boundDevice).mockReturnValue(device);
    scopes([sum, env], [own]);
    feed([done]);
    worker.fn = null;
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: {
        addEventListener: (_type: string, fn: (ev: MessageEvent) => void) => { worker.fn = fn; },
        removeEventListener: () => { worker.fn = null; },
      },
    });
    window.history.replaceState(null, "", "/self-service/");
  });
  afterEach(() => window.history.replaceState(null, "", "/"));

  it("lists only what waits for the person, with no filter, no search and nothing decided", async () => {
    mount({}, true);
    await drawn("apr_sum");
    expect([...document.querySelectorAll("h2")].map((h) => h.textContent)).toEqual(["Approvals 2"]);
    expect(listed("approvals")).toEqual(["apr_sum", "apr_env"]);
    expect(review("apr_sum")).not.toBe(null);
    await waitFor(() => expect(vi.mocked(history)).toHaveBeenCalled());
    expect(row("apr_done")).toBe(null);
    expect(screen.queryByRole("group", { name: FILTER_LABEL })).toBe(null);
    expect(screen.queryByLabelText("Search requests")).toBe(null);
    expect(screen.queryByRole("button", { name: "Load more" })).toBe(null);
  });

  it("draws nothing at all when nothing waits for the person", async () => {
    scopes([], [own]);
    const { container } = mount({}, true);
    await waitFor(() => expect(setWaiting).toHaveBeenLastCalledWith([]));
    expect(container.textContent).toBe("");
  });

  it("opens the same dialog and shows the same failed-read banner as the page", async () => {
    mount({}, true);
    expect((await ask()).getAttribute("data-request-dialog")).toBe("apr_sum");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    vi.mocked(pending).mockRejectedValue(new ApproverError("HTTP 503", { status: 503 }));
    relay();
    const block = await screen.findByRole("alert");
    expect(block.textContent!.startsWith(W.NO_ANSWER + " Last read at ")).toBe(true);
    // The rows that were read stay under the banner.
    expect(listed("approvals")).toEqual(["apr_sum", "apr_env"]);
  });
});

describe("the requests before this browser is set up", () => {
  // The sign-in lane answers the device lane's rows without a challenge.
  const bare = (r: ApproverRow): ApproverRow => ({ ...r, challenge: undefined });
  const signIn = (decidable: ApproverRow[], mine: ApproverRow[]) =>
    vi.mocked(selfRequests).mockImplementation(((scope: string) => Promise.resolve({ requests: scope === "mine" ? mine : decidable })) as typeof selfRequests);
  const signInCalls = () => vi.mocked(selfRequests).mock.calls.map((c) => c[0]);

  beforeEach(() => {
    build();
    vi.clearAllMocks();
    signIn([bare(sum), bare(env)], [own]);
    feed([done]);
  });

  it("reads the two scopes with the sign-in session, never the device lane, and reads no decided request", async () => {
    mount({ enrollment: null });
    await drawn("apr_sum");
    expect(signInCalls().slice(0, 2)).toEqual(["decidable", "mine"]);
    expect(vi.mocked(pending)).not.toHaveBeenCalled();
    expect(vi.mocked(history)).not.toHaveBeenCalled();
  });

  it("hands the shell the rows the decidable scope named, for the counts in the menu", async () => {
    mount({ enrollment: null });
    await drawn("apr_sum");
    await waitFor(() => expect(setWaiting).toHaveBeenCalled());
    expect(setWaiting.mock.lastCall![0].map((r: ApprovalRow) => r.id)).toEqual(["apr_sum", "apr_env"]);
  });

  it("lists the waiting requests only and draws no filter, since no decided request is read", async () => {
    mount({ enrollment: null });
    await drawn("apr_sum");
    expect(screen.queryByRole("group", { name: FILTER_LABEL })).toBe(null);
    expect(listed("waiting")).toEqual(["apr_own", "apr_sum", "apr_env"]);
    expect(section("decided")).toBe(null);
    expect(vi.mocked(history)).not.toHaveBeenCalled();
  });

  it("opens a request the reader may decide with the setup in place of the answer", async () => {
    const setSheet = vi.fn();
    mount({ enrollment: null, setSheet });
    const dialog = await ask();
    expect((dialog.querySelector("[data-who]") as HTMLElement).textContent).toBe("You, as joe-java-developer-agent's sponsor. Nobody else.");
    expect((dialog.querySelector("[data-needs-device]") as HTMLElement).textContent).toBe(W.ANSWER_NEEDS_BROWSER);
    expect(dialog.querySelector("[data-reason-field]")).toBe(null);
    const foot = dialog.querySelector("[data-slot=dialog-footer]") as HTMLElement;
    expect(within(foot).getAllByRole("button").map((b) => b.textContent)).toEqual(["", USE_BROWSER]);
    await userEvent.click(within(foot).getByRole("button", { name: USE_BROWSER }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
    expect(setSheet).toHaveBeenCalledWith("enable", true);
  });

  it("offers no setup on a request that somebody else decides", async () => {
    mount({ enrollment: null });
    expect(within(await drawn("apr_own")).getByText("sec-approvers decides")).toBeTruthy();
    await userEvent.click(within(row("apr_own")!).getByRole("button"));
    expect((await screen.findByRole("dialog")).querySelector("[data-needs-device]")).toBe(null);
  });

  it.each([
    ["nothing waits", () => signIn([], [])],
    ["an older server has no such read", () => vi.mocked(selfRequests).mockRejectedValue(new ApiError("HTTP 404", 404))],
  ])("says no approvals wait when %s, with no banner", async (_what, arrange) => {
    arrange();
    mount({ enrollment: null });
    expect(await screen.findByText("No approvals waiting")).toBeTruthy();
    expect(setWaiting).toHaveBeenLastCalledWith([]);
    expect(screen.queryByRole("alert")).toBe(null);
  });

  it("says Straza did not answer when the read fails", async () => {
    vi.mocked(selfRequests).mockRejectedValue(new ApiError("unreachable", 0, true));
    mount({ enrollment: null });
    expect((await screen.findByRole("alert")).textContent).toBe(W.NO_ANSWER);
    expect(setWaiting).toHaveBeenLastCalledWith("error");
  });
});

describe("a request named in the address", () => {
  beforeEach(() => {
    build();
    vi.clearAllMocks();
    vi.mocked(boundDevice).mockReturnValue(device);
    scopes([sum, env], [own]);
    feed([done]);
  });
  afterEach(() => window.history.replaceState(null, "", "/"));

  const dialogID = () => screen.findByRole("dialog").then((d) => d.getAttribute("data-request-dialog"));
  const close = async () => {
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: CLOSE }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBe(null));
  };

  it("opens on the Approvals page, again after a reload, and leaves the address when the dialog closes", async () => {
    window.history.replaceState(null, "", "/self-service/approvals/apr_env");
    const first = mount();
    expect(await dialogID()).toBe("apr_env");
    first.unmount();

    mount();
    expect(await dialogID()).toBe("apr_env");
    await close();
    expect(window.location.pathname).toBe("/self-service/approvals");
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole("dialog")).toBe(null);
  });

  it("opens a request the address names once the page is open, once", async () => {
    window.history.replaceState(null, "", "/self-service/approvals");
    mount();
    await drawn("apr_sum");
    expect(screen.queryByRole("dialog")).toBe(null);
    act(() => navigate("approvals", true, "apr_sum"));
    expect(await dialogID()).toBe("apr_sum");
    await close();
    expect(window.location.pathname).toBe("/self-service/approvals");
    act(() => navigate("approvals", true, "apr_env"));
    expect(await dialogID()).toBe("apr_env");
  });

  it("opens before setup too, with the setup in place of the answer", async () => {
    vi.mocked(selfRequests).mockImplementation(((scope: string) => Promise.resolve({ requests: scope === "mine" ? [own] : [{ ...sum, challenge: undefined }] })) as typeof selfRequests);
    window.history.replaceState(null, "", "/self-service/approvals/apr_sum");
    mount({ enrollment: null });
    expect(await dialogID()).toBe("apr_sum");
    expect(screen.getByRole("dialog").querySelector("[data-needs-device]")).not.toBe(null);
  });

  it("opens nothing and says nothing for a request that is not among the rows", async () => {
    window.history.replaceState(null, "", "/self-service/approvals/apr_gone");
    mount();
    await drawn("apr_done");
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole("dialog")).toBe(null);
    expect(screen.queryByRole("alert")).toBe(null);
    expect(window.location.pathname).toBe("/self-service/approvals/apr_gone");
  });

  it("does not open the named request in the home view", async () => {
    window.history.replaceState(null, "", "/self-service/approvals/apr_sum");
    mount({}, true);
    await drawn("apr_sum");
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole("dialog")).toBe(null);
  });
});
