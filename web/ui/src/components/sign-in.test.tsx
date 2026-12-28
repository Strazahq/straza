import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { SIGNIN_PATH, beginSignIn, logout } from "@/lib/session";
import type { SignedOutReason } from "@/lib/use-session";
import { SignIn } from "./sign-in";

type Call = { method: string; path: string; body?: string };
type Answer = { status: number; body: unknown } | "down";

const ok = (body: unknown): Answer => ({ status: 200, body });
const refuse = (status: number, error: string): Answer => ({ status, body: { error } });

// stubFetch answers by "METHOD path" and records every call. An unknown
// route answers 404, which keeps login discovery on the server's own page.
function stubFetch(routes: Record<string, (call: Call) => Answer>): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: Call = { method: init?.method || "GET", path: String(input), body: init?.body as string | undefined };
    calls.push(call);
    const route = routes[call.method + " " + call.path];
    const answer: Answer = route ? route(call) : refuse(404, "no route " + call.path);
    if (answer === "down") throw new TypeError("Failed to fetch");
    return { ok: answer.status < 400, status: answer.status, json: async () => answer.body } as Response;
  });
  return calls;
}

const good = { session_token: "tok-1", user: "alice", roles: ["straza-admin"], admin_grants: "full", expires_in: 300, session_id: "s1" };
const none = { kind: "none", detail: "" } as const;
const idTokenWith = (nonce: string) => "h." + btoa(JSON.stringify({ nonce })).replace(/=+$/, "") + ".sig";
const pending = () => JSON.parse(sessionStorage.getItem("straza.signin") || "null") as { state: string; nonce: string } | null;

// settle lets the fetch stubs and the state they set run to the end.
const settle = () => act(async () => { await vi.advanceTimersByTimeAsync(0); });

// jsdom will not let the real window.location be spied on, so the suite
// swaps the whole object and puts it back after each case.
const realLocation = Object.getOwnPropertyDescriptor(window, "location");
function stubLocation(pathname = "/console/policies", search = "") {
  const assign = vi.fn();
  const replace = vi.fn();
  Object.defineProperty(window, "location", { configurable: true, value: { assign, replace, origin: "https://straza.example.com", pathname, search } });
  return { assign, replace };
}

// answered starts a sign-in from back, then stands the tab at the answer
// the identity provider sends to the sign-in address.
async function answered(back: string, extra = "") {
  stubLocation(back);
  await beginSignIn({ back });
  return stubLocation(SIGNIN_PATH, "?code=c-1&state=" + pending()!.state + extra);
}

beforeEach(() => {
  vi.useFakeTimers();
  sessionStorage.clear();
  vi.unstubAllGlobals();
  logout();
});
afterEach(() => {
  vi.useRealTimers();
  if (realLocation) Object.defineProperty(window, "location", realLocation);
  window.history.replaceState(null, "", "/");
});

// cardSays is everything the page shows, the notice apart.
const cardSays = () => document.querySelector("[data-signed-out] > div")!.textContent;
const notice = () => document.querySelector("[data-notice]")?.textContent ?? null;
const EXTERNAL = { "GET /.well-known/straza/idp.json": () => ok({ issuer: "https://sso.example.com", client_id: "straza" }) };

describe("the sign-in card", () => {
  it.each<[SignedOutReason["kind"], string | null]>([
    ["none", null],
    ["signed-out", null],
    ["lost", null],
    ["unconfirmed", "Signed out here, but Straza did not confirm the revoke. The session expires within minutes. To end it now, sign in and revoke it under Sessions."],
    ["unreachable", "Straza did not answer. Sign in once it is back."],
  ])("is the logo and Sign in after %s, under what failed alone", async (kind, text) => {
    stubFetch({});
    stubLocation();
    render(<SignIn reason={{ kind, detail: "session is no longer active" }} onAuthed={vi.fn()} />);
    await settle();
    expect(cardSays()).toBe("StrazaSign in");
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Straza");
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual(["Sign in"]);
    expect(notice()).toBe(text);
  });

  it("adds the emergency sign-in alone where an identity provider signs people in", async () => {
    // The session module keeps what discovery said for the page's life, so
    // this page is a fresh one.
    vi.resetModules();
    const fresh = await import("./sign-in");
    stubFetch(EXTERNAL);
    stubLocation();
    render(<fresh.SignIn reason={none} onAuthed={vi.fn()} />);
    await settle();
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual(["Sign in", "Emergency sign-in"]);
    expect(document.body.textContent).toBe("StrazaSign inEmergency sign-in");
  });

  it("leaves this tab for the sign-in page on Sign in", async () => {
    stubFetch({});
    const { assign } = stubLocation();
    render(<SignIn reason={none} onAuthed={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await act(async () => { await vi.waitFor(() => expect(assign).toHaveBeenCalled()); });
    expect(String(assign.mock.calls[0][0])).toMatch(/^\/oidc\/authorize\?response_type=code&client_id=console&/);
    // The tab is on its way, so a second press starts nothing.
    expect((screen.getByRole("button", { name: "Sign in" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("comes back to the period in the address the person opened", async () => {
    stubFetch({});
    const { assign } = stubLocation("/console/overview", "?from=2026-12-03&to=2026-12-09");
    render(<SignIn reason={none} onAuthed={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await act(async () => { await vi.waitFor(() => expect(assign).toHaveBeenCalled()); });
    expect((JSON.parse(sessionStorage.getItem("straza.signin") || "null") as { back: string }).back).toBe("/console/overview?from=2026-12-03&to=2026-12-09");
  });

  it("finishes an admin's sign-in, returns to the page they started on and hands over the session", async () => {
    stubFetch({});
    const { replace } = await answered("/console/policies");
    const nonce = pending()!.nonce;
    stubFetch({ "POST /oidc/token": () => ok({ id_token: idTokenWith(nonce) }), "POST /v1/checkin": () => ok(good) });
    const replaceState = vi.spyOn(window.history, "replaceState");
    const onAuthed = vi.fn();
    render(<SignIn reason={none} onAuthed={onAuthed} />);
    // The answer is being finished, so the card offers no second sign-in.
    expect((screen.getByRole("button", { name: "Sign in" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("button", { name: "Emergency sign-in" })).toBeNull();
    await settle();
    expect(onAuthed).toHaveBeenCalledWith(good);
    expect(replaceState).toHaveBeenLastCalledWith(null, "", "/console/policies");
    expect(replace).not.toHaveBeenCalled();
  });

  // A start on an address that names no page lands an admin in the console
  // and everybody else on self-service Home. A deeper one is returned to.
  const area = good;
  const serverAdmin = { session_token: "tok-3", user: "carol", admin_servers: 1 };
  const person = { session_token: "tok-2", user: "joe" };
  it.each([
    { from: "/", who: "an admin", resp: area, to: "/console/" },
    { from: "/console/", who: "an admin", resp: area, to: "/console/" },
    { from: "/self-service/", who: "an admin", resp: area, to: "/console/" },
    { from: "/self-service/", who: "the admin of one server", resp: serverAdmin, to: "/console/" },
    { from: "/console/", who: "a person without admin standing", resp: person, to: "/self-service/" },
    { from: "/self-service/", who: "a person without admin standing", resp: person, to: "/self-service/" },
    { from: "/console/policies", who: "an admin", resp: area, to: "/console/policies" },
    { from: "/console/policies", who: "a person without admin standing", resp: person, to: "/self-service/" },
    { from: "/self-service/devices", who: "an admin", resp: area, to: "/self-service/devices" },
    { from: "/self-service/requests/apr_push", who: "an admin", resp: area, to: "/self-service/requests/apr_push" },
    { from: "/self-service/approvals/apr_push", who: "a person without admin standing", resp: person, to: "/self-service/approvals/apr_push" },
  ])("lands $who who started on $from at $to, signed in", async ({ from, resp, to }) => {
    const { replace } = await answered(from);
    const nonce = pending()!.nonce;
    stubFetch({ "POST /oidc/token": () => ok({ id_token: idTokenWith(nonce) }), "POST /v1/checkin": () => ok(resp) });
    const replaceState = vi.spyOn(window.history, "replaceState");
    const onAuthed = vi.fn();
    render(<SignIn reason={none} onAuthed={onAuthed} />);
    await settle();
    if (to.startsWith("/console/")) {
      // The address of the console is replaced in place, and the bare one
      // is the landing area's.
      expect(replaceState.mock.calls.map((c) => c[2])).toContain(to);
      expect(onAuthed).toHaveBeenCalledWith(resp);
      expect(replace).not.toHaveBeenCalled();
    } else {
      expect(replace.mock.calls).toEqual([[to]]);
      expect(onAuthed).not.toHaveBeenCalled();
    }
    expect(sessionStorage.getItem("straza.session")).toContain("tok-");
  });

  it("shows why an answer was not used and offers Sign in again", async () => {
    await answered("/console/policies", "&error=access_denied");
    stubFetch({});
    render(<SignIn reason={none} onAuthed={vi.fn()} />);
    await settle();
    expect(notice()).toBe("Your identity provider did not sign you in. Press Sign in to try again, or ask your administrator whether your account may use Straza.");
    expect((screen.getByRole("button", { name: "Sign in" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("hands a failure of a self-service sign-in back to that page", async () => {
    const { replace } = await answered("/self-service/devices", "&error=access_denied");
    stubFetch({});
    render(<SignIn reason={none} onAuthed={vi.fn()} />);
    await settle();
    expect(replace).toHaveBeenCalledWith("/self-service/devices");
    expect(sessionStorage.getItem("straza.signin.problem")).toContain("did not sign you in");
  });

  it("says what to register when a sign-in left and came back without an answer", async () => {
    stubFetch({});
    stubLocation();
    await beginSignIn();
    render(<SignIn reason={none} onAuthed={vi.fn()} />);
    expect(screen.getByText("The sign-in did not come back from your identity provider. If it showed an error about a redirect address, your administrator must add https://straza.example.com/console/signin to Straza's registration there. Press Sign in to try again.")).toBeTruthy();
  });

  it("the emergency sign-in goes to the server's own page with the console id", async () => {
    stubFetch(EXTERNAL);
    const { assign } = stubLocation();
    render(<SignIn reason={none} onAuthed={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "Emergency sign-in" }));
    await act(async () => { await vi.waitFor(() => expect(assign).toHaveBeenCalled()); });
    expect(String(assign.mock.calls[0][0])).toMatch(/^\/oidc\/authorize\?.*client_id=console/);
  });
});
