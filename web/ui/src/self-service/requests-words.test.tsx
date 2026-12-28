import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type SelfAnswer, type SelfDevice, selfRequests } from "@/lib/api";
import { CLOSE, USE_BROWSER } from "@/lib/approval-words";
import { ApproverError, history, pending } from "./approver-api";
import { SelfContext, type SelfState } from "./context";
import { RequestsTab } from "./requests-tab";
import type { ApproverRow } from "./rows";
import type { Enrollment } from "./store";
import * as W from "./words";

// What the window of a request says before this browser is set up, by what
// the person's device list says and what the account may set up, and what the
// page says when a read of the requests fails. The lanes are mocked at the
// same seams as the page's main suite.
vi.mock("./approver-api", async (orig) => ({
  ...(await orig<typeof import("./approver-api")>()),
  pending: vi.fn(),
  history: vi.fn(),
  decide: vi.fn(),
  boundDevice: vi.fn(),
}));
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  selfRequests: vi.fn(),
}));
vi.mock("@/lib/session", async (orig) => ({
  ...(await orig<typeof import("@/lib/session")>()),
  token: () => "",
  lose: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();

// sum is a call of the agent alice sponsors, which she may decide, read
// with the sign-in session and so without a challenge.
const sum: ApproverRow = {
  id: "apr_sum", created_at: at(-30), expires_at: at(90),
  requester: { username: "joe-java-developer-agent", kind: "nhi" },
  origin: { actor: "agent_session" }, session_id: "0199c1a2-7e3f-7000-8000-000000000001",
  rule_id: "dev-mcp-sum-approval-showcase", set_name: "dev-guardrails",
  summary: { tool: "mcp.call", app: "demo-tools", tool_name: "get-sum" },
  justification: "", approver_users: ["alice"], args_preview: '{"a":2,"b":40}',
};

const iphone: SelfDevice = { id: "apd_iphone", name: "iPhone", platform: "ios", key_security_level: "hardware", created_at: at(-864000), notifies: true, can_confirm: true };

const enrollment = {
  deviceId: "apd_browser", deviceToken: "dt-live", tokenExpiresAt: Date.now() + 86400000,
  project: null, user: { id: "u-alice", username: "alice" },
  webpush: null, keys: {} as CryptoKeyPair, deviceName: "Firefox on Windows", enrolledAt: at(-86400),
} as Enrollment;

const BROWSER: SelfAnswer = { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: ["joe-java-developer-agent"] };
const PHONE_ONLY: SelfAnswer = { ...BROWSER, enroll_channels: ["mobile"] };
const SERVER_SENTENCE = "Straza could not read the waiting requests, so it cannot list them. Try again, and tell your administrator if it keeps failing.";

const setWaiting = vi.fn();
const devices = (list: SelfDevice[] | null, failed = false): SelfState["devices"] => ({ list, failed, reread: () => undefined });

function shared(over: Partial<SelfState> = {}): SelfState {
  return {
    session: { user: "alice", grants: "", servers: 0 },
    self: BROWSER,
    refreshSelf: async () => undefined,
    enrollment: null,
    pendingHere: null,
    othersHere: null,
    takeStored: async () => false,
    setEnrollment: vi.fn(),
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
    devices: devices([iphone]),
    ...over,
  };
}

const mount = (over: Partial<SelfState> = {}, home = false) => render(
  <TooltipProvider>
    <SelfContext.Provider value={shared(over)}><RequestsTab home={home} /></SelfContext.Provider>
  </TooltipProvider>,
);

const signIn = (decidable: ApproverRow[], mine: ApproverRow[]) =>
  vi.mocked(selfRequests).mockImplementation(((scope: string) => Promise.resolve({ requests: scope === "mine" ? mine : decidable })) as typeof selfRequests);
const row = () => waitFor(() => {
  const el = document.querySelector('[data-request="apr_sum"]') as HTMLElement | null;
  if (!el) throw new Error("the request is not drawn yet");
  return el;
});
// windowOf opens the request and reads the line and the buttons in the place
// of the answer.
const windowOf = async () => {
  await userEvent.click(within(await row()).getByRole("button", { name: /^Review / }));
  const dialog = await screen.findByRole("dialog");
  const foot = dialog.querySelector("[data-slot=dialog-footer]") as HTMLElement;
  return [(dialog.querySelector("[data-needs-device]") as HTMLElement).textContent, ...within(foot).getAllByRole("button").map((b) => b.textContent).filter(Boolean)];
};

beforeEach(() => {
  vi.clearAllMocks();
  signIn([sum], []);
  vi.mocked(history).mockResolvedValue({ items: [], next_cursor: "" } as never);
});

describe("the window of a request before this browser is set up", () => {
  const BOTH: SelfAnswer = { ...BROWSER, enroll_channels: ["browser", "mobile"] };
  const NO_ROLE: SelfAnswer = { ...BROWSER, enroll_channels: [] };
  const laptop: SelfDevice = { ...iphone, id: "apd_laptop", name: "Chrome on macOS", platform: "browser", can_confirm: false };
  const waits = { state: "pending", pending_until: at(600) } as const;
  const other: Partial<SelfState> = { othersHere: enrollment };
  const noKey: Partial<SelfState> = { storage: { usable: false, outlook: "unknown" } };

  it.each<[string, SelfDevice[], Partial<SelfState>, string, string]>([
    ["a phone and a browser: the phone", [laptop, iphone], {}, "Answer on iPhone", USE_BROWSER],
    ["another browser", [laptop], {}, "Answer on Chrome on macOS", USE_BROWSER],
    ["a phone, for an account that may set up no browser", [iphone], { self: PHONE_ONLY }, "Answer on iPhone", CLOSE],
    ["a phone, in a browser of another person", [iphone], other, "Answer on iPhone", CLOSE],
    ["a phone, in a browser that keeps no key", [iphone], noKey, "Answer on iPhone", CLOSE],
  ])("names the device that can answer: %s", async (_what, list, over, line, button) => {
    mount({ devices: devices(list), ...over });
    expect(await windowOf()).toEqual([line, button]);
  });

  it.each<[string, SelfState["devices"], Partial<SelfState>, string, string]>([
    ["whose account may set up a browser", devices([]), {}, W.ANSWER_NEEDS_BROWSER, USE_BROWSER],
    ["whose account may set up either", devices([]), { self: BOTH }, W.ANSWER_NEEDS_DEVICE, USE_BROWSER],
    ["whose account is not read yet", devices([]), { self: null }, W.ANSWER_NEEDS_DEVICE, USE_BROWSER],
    ["whose account may set up a phone only", devices([]), { self: PHONE_ONLY }, W.ANSWER_NEEDS_PHONE, CLOSE],
    ["whose account may set up nothing", devices([]), { self: NO_ROLE }, W.NO_ROLE_HELP, CLOSE],
    ["at a browser of another person", devices([]), other, W.SET_UP_FOR_OTHER, CLOSE],
    ["at a browser that keeps no key", devices([]), noKey, W.NO_STORAGE, CLOSE],
    ["whose only phone waits to be allowed", devices([{ ...iphone, ...waits }]), {}, W.ANSWER_NEEDS_BROWSER, USE_BROWSER],
    ["whose devices are not read yet", devices(null), {}, W.ANSWER_NEEDS_BROWSER, USE_BROWSER],
    ["whose devices could not be read", devices(null, true), {}, W.ANSWER_NEEDS_BROWSER, USE_BROWSER],
  ])("says what to set up to a person with no such device, %s", async (_what, list, over, line, button) => {
    mount({ devices: list, ...over });
    expect(await windowOf()).toEqual([line, button]);
  });

  it("says the same on Home", async () => {
    mount({}, true);
    expect(await windowOf()).toEqual(["Answer on iPhone", USE_BROWSER]);
  });

  it("reads with the sign-in session while this browser waits to be allowed", async () => {
    mount({ pendingHere: { ...enrollment, pendingUntil: at(12 * 60) } as Enrollment });
    await row();
    // The device lane refuses a browser that waits, so it is not asked.
    expect(vi.mocked(pending)).not.toHaveBeenCalled();
  });
});

describe("a failed read of the requests", () => {
  afterEach(() => window.history.replaceState(null, "", "/"));

  it.each([
    ["before setup, a whole sentence of the server", () => vi.mocked(selfRequests).mockRejectedValue(new ApiError(SERVER_SENTENCE, 500)), {}, SERVER_SENTENCE],
    ["set up, a whole sentence of the server", () => vi.mocked(pending).mockRejectedValue(new ApproverError(SERVER_SENTENCE, { status: 500 })), { enrollment }, SERVER_SENTENCE],
    ["a message that does not open with a capital letter", () => vi.mocked(pending).mockRejectedValue(new ApproverError("the approval store is unavailable.", { status: 500 })), { enrollment }, W.readProblem("the approval store is unavailable")],
    ["a message that does not end in a full stop", () => vi.mocked(pending).mockRejectedValue(new ApproverError("Service Unavailable", { status: 503 })), { enrollment }, W.readProblem("Service Unavailable")],
  ] as [string, () => void, Partial<SelfState>, string][])("shows %s as it is, and wraps any other", async (_what, arrange, over, sentence) => {
    arrange();
    mount(over);
    expect((await screen.findByRole("alert")).textContent).toBe(sentence);
  });

  it("tells the shell the read failed, so no count is shown", async () => {
    vi.mocked(selfRequests).mockRejectedValue(new ApiError("unreachable", 0, true));
    mount();
    await screen.findByRole("alert");
    expect(setWaiting).toHaveBeenLastCalledWith("error");
  });

  it.each([
    ["the sign-in session ended", () => vi.mocked(selfRequests).mockRejectedValue(new ApiError("session expired", 401)), {}],
    ["an administrator removed this browser", () => vi.mocked(pending).mockRejectedValue(new ApproverError("revoked", { status: 401, revoked: true })), { enrollment }],
  ] as [string, () => void, Partial<SelfState>][])("tells the shell nothing failed when %s, which another part of the page says", async (_what, arrange, over) => {
    arrange();
    mount(over);
    await waitFor(() => expect(setWaiting).toHaveBeenCalled());
    expect(setWaiting).toHaveBeenLastCalledWith(null);
    expect(screen.queryByRole("alert")).toBe(null);
  });
});
