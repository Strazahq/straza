import * as React from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SelfServiceApp } from "./app";
import { bindDevice, boundDevice } from "./approver-api";
import { beginSignIn, logout, refresh, token } from "@/lib/session";
import type { Enrollment } from "./store";
import * as W from "./words";

// The page over the real session module and the real device lane, with
// strazad stubbed at fetch: what a browser that is set up shows and asks for
// while nobody, its own person or somebody else is signed in.

// stored is the record in IndexedDB, and wiped counts what deleted it.
const stored = vi.hoisted(() => ({ rec: null as Enrollment | null, wiped: 0, saved: 0 }));
vi.mock("./store", async (orig) => ({
  ...(await orig<typeof import("./store")>()),
  storageAvailable: () => true,
  storageOutlook: async () => "durable",
  loadEnrollment: async () => stored.rec,
  patchEnrollment: async () => null,
  storedToken: async () => stored.rec?.deviceToken || "",
  wipeEnrollment: async () => { stored.wiped++; stored.rec = null; },
  requestDurable: async () => true,
  saveEnrollment: async (rec: Enrollment) => { if (stored.rec) return false; stored.saved++; stored.rec = rec; return true; },
}));
vi.mock("./sign", async (orig) => ({
  ...(await orig<typeof import("./sign")>()),
  signMessageB64: async () => "c2ln",
  generateDeviceKey: async () => ({ privateKey: "private", publicKey: "public" }),
  exportPublicKeyB64: async () => "PUB",
}));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), beginSignIn: vi.fn(async () => undefined) }));

const SAYS = "Sign in to Straza in this browser to see and answer approvals.";
const OTHER = "This browser is set up for another user. Remove it under Devices, then set it up again.";

const record = (): Enrollment => ({
  deviceId: "apd_01", deviceToken: "dt-live", tokenExpiresAt: Date.now() + 86400000, project: null, user: { id: "u-lena", username: "lena" },
  webpush: null, keys: { privateKey: "private", publicKey: "public" } as unknown as CryptoKeyPair, deviceName: "lena-laptop", enrolledAt: new Date().toISOString(),
});
const row = {
  id: "apr_push", created_at: new Date(Date.now() - 30000).toISOString(), expires_at: new Date(Date.now() + 600000).toISOString(),
  requester: { username: "altair", kind: "nhi" }, origin: {}, rule_id: "push-needs-yes", set_name: "agent-guardrails",
  summary: { tool: "shell.exec" }, args_preview: "git push origin main", approver_users: ["lena"], challenge: "chal_1",
};

// strazad answers for the person whose tab it is. owner says whose browser
// the device token belongs to, the way the server judges it by user id.
// removed is the bearer of each removal of a device. minted numbers the
// session tokens, because each check-in mints a new one.
const strazad = { user: "lena", minted: 0, calls: [] as string[], removed: [] as string[], over: {} as Record<string, () => { status: number; body?: unknown }> };
const LANE = ["GET /v1/approver/pending", "GET /v1/approver/history", "POST /v1/approver/decide", "GET /v1/approver/device-requests"];
const laneCalls = () => strazad.calls.filter((c) => LANE.some((l) => c.startsWith(l)));

function answer(route: string): { status: number; body?: unknown } {
  if (strazad.over[route]) return strazad.over[route]();
  const own = strazad.user === "lena";
  switch (route) {
    case "POST /v1/checkin": return { status: 200, body: { session_token: "ses_" + strazad.user + "_" + ++strazad.minted, user: strazad.user, expires_in: 300, session_id: "s-1" } };
    case "POST /v1/session/revoke": return { status: 200, body: { session_id: "s-1" } };
    case "GET /v1/self": return { status: 200, body: { username: strazad.user, user_kind: "human", enroll_channels: ["browser"], sponsored: [] } };
    case "GET /v1/self/servers": return { status: 200, body: [] };
    case "GET /v1/self/devices": return { status: 200, body: { devices: [] } };
    case "GET /v1/self/requests": return { status: 200, body: { requests: [] } };
    case "GET /v1/approver/pending": return own ? { status: 200, body: [row] } : { status: 403, body: { code: "session_other_user", error: OTHER } };
    case "GET /v1/approver/history": return own ? { status: 200, body: { items: [], next_cursor: "" } } : { status: 403, body: { code: "session_other_user", error: OTHER } };
    case "DELETE /v1/approver/enrollment": return { status: 204 };
    default: return { status: 404, body: { error: "no route " + route } };
  }
}

// late holds the answer of a route back until its promise is kept.
const late: Record<string, Promise<void>> = {};

// signedInTab is a tab that holds a stored session, as after a sign-in.
const signedInTab = (user = "lena") => {
  strazad.user = user;
  sessionStorage.setItem("straza.session", JSON.stringify({ token: "ses_" + user, user }));
};
const card = () => document.querySelector("[data-signed-out]") as HTMLElement | null;
const notice = () => document.querySelector("[data-notice]") as HTMLElement | null;
const requestDialog = () => document.querySelector("[data-request-dialog]") as HTMLElement | null;
// nothingButTheCard is the whole signed-out page: the brand and one button.
const nothingButTheCard = () => {
  expect(card()).not.toBeNull();
  expect(within(card()!).getAllByRole("button").map((b) => b.textContent)).toEqual([W.SIGN_IN]);
  expect(screen.getAllByRole("button").length).toBe(1);
  expect(screen.queryByRole("link")).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(document.querySelector("[data-self-header], [data-sidebar], [data-nav], [data-count], [data-request], [data-problem], [data-setup-browser], [data-waiting-here], [data-this-browser], [data-tour-offer], [data-tour-step]")).toBeNull();
  expect(document.title).toBe("Straza");
  expect(document.body.textContent).toBe((notice()?.textContent || "") + W.BRAND + W.SIGN_IN);
};
// restore is the browser's Back to a page it kept.
const restore = () => act(async () => {
  const e = new Event("pageshow") as Event & { persisted: boolean };
  Object.defineProperty(e, "persisted", { value: true });
  window.dispatchEvent(e);
});
const signOut = async () => {
  // A dialog hides the page behind it from the pointer, not from the tree.
  await userEvent.click(document.querySelector("[data-signed-in]") as HTMLElement, { pointerEventsCheck: 0 });
  await userEvent.click(await screen.findByRole("menuitem", { name: W.SIGN_OUT }), { pointerEventsCheck: 0 });
};

beforeEach(() => {
  vi.mocked(beginSignIn).mockClear();
  Object.assign(stored, { rec: record(), wiped: 0, saved: 0 });
  Object.assign(strazad, { user: "lena", minted: 0, calls: [], removed: [], over: {} });
  for (const route of Object.keys(late)) delete late[route];
  sessionStorage.clear();
  window.history.replaceState(null, "", "/self-service/");
  vi.stubGlobal("fetch", vi.fn(async (path: string, init: RequestInit = {}) => {
    const route = (init.method || "GET") + " " + path.split("?")[0];
    strazad.calls.push(route);
    if (route === "DELETE /v1/approver/enrollment") strazad.removed.push((init.headers as Record<string, string>).Authorization);
    const a = answer(route);
    await late[route];
    return new Response(a.body === undefined ? null : JSON.stringify(a.body), { status: a.status, headers: { "Content-Type": "application/json" } });
  }));
});
afterEach(() => {
  logout();
  bindDevice(null);
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/self-service/");
});

describe("the page while nobody is signed in", () => {
  it.each(["/self-service/", "/self-service/approvals", "/self-service/approvals/apr_push", "/self-service/servers", "/self-service/requests/apr_push", "/self-service/credentials", "/self-service/devices", "/self-service/browser", "/self-service/nowhere"])(
    "is one card with Sign in at %s, and asks the device lane for nothing", async (path) => {
      window.history.replaceState(null, "", path);
      render(<SelfServiceApp />);
      await new Promise((r) => setTimeout(r, 50));
      nothingButTheCard();
      expect(notice()).toBeNull();
      expect(strazad.calls).toEqual([]);
      expect(boundDevice()).toBeNull();
    });

  it("is the same card while a stored session resumes, and asks for nothing but the resume", async () => {
    signedInTab();
    let resume = (_r: Response) => {};
    vi.stubGlobal("fetch", vi.fn((path: string, init: RequestInit = {}) => {
      strazad.calls.push((init.method || "GET") + " " + path.split("?")[0]);
      return new Promise<Response>((r) => { resume = r; });
    }));
    render(<SelfServiceApp />);
    await new Promise((r) => setTimeout(r, 50));
    nothingButTheCard();
    expect(strazad.calls).toEqual(["POST /v1/checkin"]);
    await act(async () => { resume(new Response(JSON.stringify({ error: "session is no longer active" }), { status: 401 })); });
    await waitFor(() => nothingButTheCard());
    expect(laneCalls()).toEqual([]);
  });

  it("goes to the sign-in with the address the person opened", async () => {
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await userEvent.click(screen.getByRole("button", { name: W.SIGN_IN }));
    expect(vi.mocked(beginSignIn).mock.calls).toEqual([[{ back: "/self-service/requests/apr_push" }]]);
  });

  it("shows why a sign-in failed above the card", async () => {
    sessionStorage.setItem("straza.signin.problem", JSON.stringify("Your identity provider did not sign you in. Press Sign in to try again."));
    render(<SelfServiceApp />);
    expect(notice()!.textContent).toBe("Your identity provider did not sign you in. Press Sign in to try again.");
    expect(notice()!.compareDocumentPosition(card()!.querySelector("[data-sign-in]")!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    nothingButTheCard();
  });

  it("drops a provider's code that came back, and says that nothing was stored", async () => {
    window.history.replaceState(null, "", "/self-service/credentials#connect&code=c0de&state=st4te");
    render(<SelfServiceApp />);
    await waitFor(() => expect(notice()?.textContent).toBe(W.CAME_BACK_SIGNED_OUT));
    expect(window.location.hash).toBe("");
    expect(strazad.calls).toEqual([]);
    nothingButTheCard();
  });

  it("drops a provider's refusal without its words, which the address chose", async () => {
    window.history.replaceState(null, "", "/self-service/credentials#connect&error=call-this-number");
    render(<SelfServiceApp />);
    await waitFor(() => expect(window.location.hash).toBe(""));
    expect(notice()).toBeNull();
    nothingButTheCard();
  });
});

describe("the page once its person is signed in", () => {
  // Both entry pages render under StrictMode, whose development build runs
  // each effect twice.
  it("stays signed in over a reload under StrictMode, with one check-in", async () => {
    signedInTab();
    render(<React.StrictMode><SelfServiceApp /></React.StrictMode>);
    await waitFor(() => expect(document.querySelector("[data-signed-in]")).not.toBeNull(), { timeout: 5000 });
    expect(card()).toBeNull();
    expect(token()).toBe("ses_lena_1");
    expect(JSON.parse(sessionStorage.getItem("straza.session")!).token).toBe("ses_lena_1");
  });

  it("opens the request the address names", async () => {
    signedInTab();
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await waitFor(() => expect(requestDialog()?.getAttribute("data-request-dialog")).toBe("apr_push"), { timeout: 5000 });
    expect(card()).toBeNull();
    expect(within(requestDialog()!).getByRole("button", { name: "Approve" })).toBeTruthy();
  });

  it("drops an open request, the rows and the counts on Sign out, says Signed out, and keeps the browser's record", async () => {
    signedInTab();
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await waitFor(() => expect(requestDialog()).not.toBeNull(), { timeout: 5000 });
    await signOut();
    await waitFor(() => expect(notice()?.textContent).toBe("Signed out."));
    nothingButTheCard();
    const before = laneCalls().length;
    window.dispatchEvent(new Event("focus"));
    await new Promise((r) => setTimeout(r, 50));
    expect(laneCalls().length).toBe(before);
    expect(boundDevice()).toBeNull();
    expect(stored.rec?.deviceId).toBe("apd_01");
    expect(stored.wiped).toBe(0);
  });

  it("says Signed out. too when Straza did not confirm the end of the session", async () => {
    signedInTab();
    strazad.over["POST /v1/session/revoke"] = () => ({ status: 500, body: { error: "no" } });
    render(<SelfServiceApp />);
    await waitFor(() => expect(document.querySelector("[data-signed-in]")).not.toBeNull());
    await signOut();
    await waitFor(() => expect(notice()?.textContent).toBe("Signed out."));
    nothingButTheCard();
  });

  it("is the card before Straza answers the Sign out, and nothing comes back with the answer", async () => {
    signedInTab();
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await waitFor(() => expect(requestDialog()).not.toBeNull(), { timeout: 5000 });
    let confirm = () => {};
    late["POST /v1/session/revoke"] = new Promise<void>((r) => { confirm = r; });
    let checkedIn = () => {};
    late["POST /v1/checkin"] = new Promise<void>((r) => { checkedIn = r; });
    const renewal = refresh();
    await signOut();
    await waitFor(() => nothingButTheCard());
    expect(notice()?.textContent).toBe("Signed out.");
    await act(async () => { checkedIn(); await renewal; confirm(); await new Promise((r) => setTimeout(r, 0)); });
    nothingButTheCard();
    expect(notice()?.textContent).toBe("Signed out.");
    expect([token(), sessionStorage.getItem("straza.session")]).toEqual([null, null]);
  });

  // The tab went on to the console and came back with Back: the browser
  // draws this page as it was.
  it.each<[string, () => void]>([
    ["while Straza does not answer", () => vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("offline"); }))],
    ["while Straza answers", () => undefined],
  ])("is the card at once when it is restored after a sign-out elsewhere in the tab, %s", async (_name, network) => {
    signedInTab();
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await waitFor(() => expect(requestDialog()).not.toBeNull(), { timeout: 5000 });
    expect(document.body.textContent).toContain("git push origin main");
    sessionStorage.removeItem("straza.session");
    network();
    await restore();
    nothingButTheCard();
    expect(notice()).toBeNull();
    expect(token()).toBeNull();
    expect(boundDevice()).toBeNull();
    expect(stored.wiped).toBe(0);
  });

  it("is the next person's page when it is restored after somebody else signed in", async () => {
    signedInTab();
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await waitFor(() => expect(requestDialog()).not.toBeNull(), { timeout: 5000 });
    signedInTab("max");
    let checkedIn = () => {};
    late["POST /v1/checkin"] = new Promise<void>((r) => { checkedIn = r; });
    await restore();
    nothingButTheCard();
    await act(async () => { checkedIn(); });
    await waitFor(() => expect(document.querySelector("[data-signed-in]")?.getAttribute("data-signed-in")).toBe("max"));
    expect(document.body.textContent).not.toContain("git push origin main");
    expect(token()).toBe("ses_max_2");
  });

  // The console, opened from this page, checked in too and left its newer
  // token behind, so Back finds another token of the same person.
  it("keeps an open dialog and what was typed in it when it is restored for the same person", async () => {
    stored.rec = null;
    signedInTab();
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    await waitFor(() => expect(document.querySelector("[data-setup-browser]")).not.toBeNull(), { timeout: 5000 });
    await userEvent.click(document.querySelector("[data-setup-browser]") as HTMLElement);
    const field = await screen.findByLabelText(W.DEVICE_NAME_LABEL, {}, { timeout: 5000 }) as HTMLInputElement;
    await userEvent.clear(field);
    await userEvent.type(field, "kitchen laptop");
    const header = document.querySelector("[data-self-header]");
    const before = strazad.calls.length;
    sessionStorage.setItem("straza.session", JSON.stringify({ token: "ses_lena_console", user: "lena", admin_grants: "", expires_at: Date.now() + 300000, session_id: "s-1" }));
    await restore();
    expect(document.querySelector("[data-self-header]")).toBe(header);
    expect(screen.getByLabelText(W.DEVICE_NAME_LABEL)).toBe(field);
    expect(field.value).toBe("kitchen laptop");
    expect(token()).toBe("ses_lena_console");
    expect(strazad.calls.slice(before)).not.toContain("POST /v1/checkin");
  });

  it("goes to the card on session_required and keeps the key", async () => {
    signedInTab();
    render(<SelfServiceApp />);
    await waitFor(() => expect(document.querySelector("[data-request]")).not.toBeNull(), { timeout: 5000 });
    strazad.over["GET /v1/approver/pending"] = () => ({ status: 401, body: { code: "session_required", error: SAYS } });
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); await import("./approver-api").then((m) => m.pending("mine")).catch(() => undefined); });
    await waitFor(() => nothingButTheCard());
    expect(notice()).toBeNull();
    expect(token()).toBeNull();
    expect(sessionStorage.getItem("straza.session")).toBeNull();
    expect(stored.wiped).toBe(0);
    expect(stored.rec?.deviceId).toBe("apd_01");
  });

  it("shows no notice about this browser on the card once the session ends", async () => {
    signedInTab();
    strazad.over["GET /v1/approver/pending"] = () => ({ status: 401, body: { code: "device_revoked", error: "revoked" } });
    render(<SelfServiceApp />);
    await waitFor(() => expect(notice()?.textContent).toContain(W.REVOKED), { timeout: 5000 });
    act(() => logout());
    nothingButTheCard();
    expect(notice()).toBeNull();
  });
});

describe("another person at a browser that is set up", () => {
  const othersRow = () => document.querySelector("[data-other-user]") as HTMLElement | null;

  it.each(["/self-service/", "/self-service/approvals", "/self-service/devices", "/self-service/servers"])(
    "asks the device lane once at %s, then reads their own requests with the session", async (path) => {
      signedInTab("max");
      window.history.replaceState(null, "", path);
      render(<SelfServiceApp />);
      await waitFor(() => expect(laneCalls()).toEqual(["GET /v1/approver/pending"]), { timeout: 5000 });
      if (path === "/self-service/" || path === "/self-service/approvals") {
        await waitFor(() => expect(strazad.calls.filter((c) => c === "GET /v1/self/requests").length).toBeGreaterThanOrEqual(2), { timeout: 5000 });
      }
      window.dispatchEvent(new Event("focus"));
      await new Promise((r) => setTimeout(r, 100));
      expect(laneCalls()).toEqual(["GET /v1/approver/pending"]);
      expect(document.querySelector("[data-setup-browser], [data-this-browser]")).toBeNull();
      expect(token()).toBe("ses_max_1");
      expect(stored.wiped).toBe(0);
    });

  it("shows the row on Devices, and Remove takes the server's row away and brings the setup back", async () => {
    signedInTab("max");
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    await waitFor(() => expect(othersRow()).not.toBeNull(), { timeout: 5000 });
    expect(othersRow()!.textContent).toContain("Set up for another user");
    expect(othersRow()!.textContent).toContain(W.THIS_BROWSER_BADGE);
    expect(othersRow()!.textContent).not.toContain("lena.");
    expect(within(othersRow()!).getAllByRole("button").map((b) => b.textContent)).toEqual([W.REMOVE]);
    expect(document.querySelector("[data-setup-browser], [data-this-browser]")).toBeNull();
    await userEvent.click(within(othersRow()!).getByRole("button", { name: W.removeName("lena-laptop") }));
    await userEvent.click(await screen.findByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(document.querySelector("[data-setup-browser]")).not.toBeNull());
    expect(strazad.calls).toContain("DELETE /v1/approver/enrollment");
    expect(stored.wiped).toBe(1);
    expect(othersRow()).toBeNull();
  });

  // Straza judges the person of the device first, so a browser of somebody
  // who is disabled or locked answers with that and not with the session.
  it("is another person's browser too when that person is disabled or locked", async () => {
    signedInTab("max");
    strazad.over["GET /v1/approver/pending"] = () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } });
    window.history.replaceState(null, "", "/self-service/requests");
    render(<SelfServiceApp />);
    await waitFor(() => expect(strazad.calls).toContain("GET /v1/self/requests"), { timeout: 5000 });
    window.dispatchEvent(new Event("focus"));
    await new Promise((r) => setTimeout(r, 100));
    expect(laneCalls()).toEqual(["GET /v1/approver/pending"]);
    expect(screen.queryByText(/user is not active/)).toBeNull();
    await userEvent.click(screen.getByRole("link", { name: "Devices" }));
    await waitFor(() => expect(othersRow()).not.toBeNull());
    expect(othersRow()!.textContent).toContain("Set up for another user");
    expect(document.querySelector("[data-this-browser], [data-setup-browser]")).toBeNull();
    expect(token()).toBe("ses_max_2");
    expect(stored.wiped).toBe(0);
  });

  const inactive = () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } });
  // renewals answers each check-in after the first, which signed the tab in.
  const renewals = (then: () => { status: number; body?: unknown }) => {
    let n = 0;
    strazad.over["POST /v1/checkin"] = () => (n++ === 0 ? { status: 200, body: { session_token: "ses_lena", user: "lena", expires_in: 300 } } : then());
  };

  it("does not tell a locked person that their own browser is another user's, and signs them out", async () => {
    signedInTab();
    strazad.over["GET /v1/approver/pending"] = inactive;
    renewals(() => ({ status: 403, body: { error: "this device or user has been revoked" } }));
    window.history.replaceState(null, "", "/self-service/requests");
    render(<SelfServiceApp />);
    await waitFor(() => expect(strazad.calls.filter((c) => c === "POST /v1/checkin")).toHaveLength(2), { timeout: 5000 });
    await waitFor(() => nothingButTheCard());
    expect(notice()).toBeNull();
    expect([token(), sessionStorage.getItem("straza.session")]).toEqual([null, null]);
    expect(strazad.calls).not.toContain("GET /v1/self/requests");
    expect(stored.wiped).toBe(0);
    expect(stored.rec?.deviceId).toBe("apd_01");
  });

  it("leaves the page as it is while the renewal gets no answer", async () => {
    signedInTab();
    strazad.over["GET /v1/approver/pending"] = inactive;
    renewals(() => ({ status: 503, body: { error: "later" } }));
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    await waitFor(() => expect(document.querySelector("[data-this-browser]")).not.toBeNull(), { timeout: 5000 });
    expect(strazad.calls.filter((c) => c === "POST /v1/checkin")).toHaveLength(2);
    expect(othersRow()).toBeNull();
    expect(token()).toBe("ses_lena");
    expect(document.body.textContent).not.toContain("user is not active");
  });

  it("offers no setup from a request, and says what to do", async () => {
    signedInTab("max");
    strazad.over["GET /v1/self/requests"] = () => ({ status: 200, body: { requests: [{ ...row, challenge: undefined }] } });
    window.history.replaceState(null, "", "/self-service/requests/apr_push");
    render(<SelfServiceApp />);
    await waitFor(() => expect(requestDialog()).not.toBeNull(), { timeout: 5000 });
    expect(requestDialog()!.querySelector("[data-needs-device]")!.textContent).toBe(OTHER);
    expect(within(requestDialog()!).queryByRole("button", { name: W.SETUP_BROWSER })).toBeNull();
    expect(within(requestDialog()!).queryByRole("button", { name: "Approve" })).toBeNull();
  });

  it("learns it from a later answer too, when the first read said nothing", async () => {
    signedInTab("max");
    let reads = 0;
    strazad.over["GET /v1/approver/pending"] = () => (++reads === 1 ? { status: 503, body: { code: "service_unavailable", error: "later" } } : { status: 403, body: { code: "session_other_user", error: OTHER } });
    window.history.replaceState(null, "", "/self-service/requests");
    render(<SelfServiceApp />);
    await waitFor(() => expect(strazad.calls).toContain("GET /v1/self/requests"), { timeout: 5000 });
    const before = laneCalls().length;
    window.dispatchEvent(new Event("focus"));
    await new Promise((r) => setTimeout(r, 100));
    expect(laneCalls().length).toBe(before);
    expect(screen.queryByText(OTHER)?.closest("[role=alert]") ?? null).toBeNull();
  });
});

describe("a setup and a record that another tab left", () => {
  const setUp = async () => {
    await waitFor(() => expect(document.querySelector("[data-setup-browser]")).not.toBeNull(), { timeout: 5000 });
    await userEvent.click(document.querySelector("[data-setup-browser]") as HTMLElement);
    return screen.findByRole("dialog", { name: W.SETUP_BROWSER }, { timeout: 5000 });
  };

  it("never overwrites the record of another person whose device Straza still knows", async () => {
    stored.rec = null;
    signedInTab("max");
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    const dialog = await setUp();
    stored.rec = record();
    await userEvent.click(within(dialog).getByRole("button", { name: W.SET_UP }));
    await waitFor(() => expect(document.querySelector("[data-other-user]")).not.toBeNull());
    await waitFor(() => expect(document.querySelector("[data-setup-dialog]")).toBeNull());
    expect(stored.saved).toBe(0);
    expect(stored.rec.deviceId).toBe("apd_01");
    expect(strazad.calls).not.toContain("POST /v1/approvals/self/enroll-token");
  });

  it("takes the person's own record in place of a second setup", async () => {
    stored.rec = null;
    signedInTab("lena");
    window.history.replaceState(null, "", "/self-service/devices");
    render(<SelfServiceApp />);
    const dialog = await setUp();
    stored.rec = record();
    await userEvent.click(within(dialog).getByRole("button", { name: W.SET_UP }));
    await waitFor(() => expect(document.querySelector("[data-this-browser]")).not.toBeNull());
    expect(stored.saved).toBe(0);
    expect(strazad.calls).not.toContain("POST /v1/approvals/self/enroll-token");
  });

  // Both tabs were past the look at the record when this one registered its
  // key, so the write alone tells who came first.
  it.each([["another person's", "max", "[data-other-user]"], ["the person's own", "lena", "[data-this-browser]"]])(
    "takes its new device back at Straza when %s record was stored while it ran", async (_whose, user, shown) => {
      stored.rec = null;
      signedInTab(user);
      strazad.over["POST /v1/approvals/self/enroll-token"] = () => ({ status: 200, body: { enroll_token: "one", expires_in: 300 } });
      strazad.over["POST /v1/approver/enroll"] = () => {
        stored.rec = record();
        return { status: 201, body: { approver_device_id: "apd_02", device_token: "dt-2", expires_in: 100, user: { id: "u-" + user, username: user }, state: "allowed" } };
      };
      window.history.replaceState(null, "", "/self-service/devices");
      render(<SelfServiceApp />);
      const dialog = await setUp();
      await userEvent.click(within(dialog).getByRole("button", { name: W.SET_UP }));
      await waitFor(() => expect(document.querySelector(shown)).not.toBeNull());
      await waitFor(() => expect(document.querySelector("[data-setup-dialog]")).toBeNull());
      expect(stored.rec!.deviceId).toBe("apd_01");
      expect([stored.saved, stored.wiped]).toEqual([0, 0]);
      expect(strazad.removed).toEqual(["Bearer dt-2"]);
      expect(boundDevice()?.id).toBe("apd_01");
      expect(screen.queryByText(W.setUpToast(user))).toBeNull();
    });
});
