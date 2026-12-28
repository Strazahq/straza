import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, renderHook, screen } from "@testing-library/react";
import { ApiError, get } from "./api";
import { NO_ANSWER, NO_STORAGE, PLAIN_HTTP, SIGNIN_PATH, adminAreas, adminServers, beginSignIn, checkin, finishSignIn, logout, mayChange, mayWrite, onAuthLost, refresh, resume, snapshot, stashProblem, takeSignInProblem, token } from "./session";
import { useSession } from "./use-session";

type Call = { method: string; path: string; headers: Record<string, string>; body?: string; keepalive?: boolean };
type Answer = { status: number; body: unknown } | "down";

const ok = (body: unknown): Answer => ({ status: 200, body });
const refuse = (status: number, error: string): Answer => ({ status, body: { error } });

// stubFetch answers by "METHOD path" and records every call. A route that
// answers "down" makes fetch throw, the way an unreachable server does; an
// unknown route answers 404, which also keeps login discovery on the
// same-origin flow.
function stubFetch(routes: Record<string, (call: Call) => Answer>): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: Call = { method: init?.method || "GET", path: String(input), headers: (init?.headers as Record<string, string>) || {}, body: init?.body as string | undefined, keepalive: init?.keepalive };
    calls.push(call);
    const route = routes[call.method + " " + call.path];
    const answer: Answer = route ? route(call) : refuse(404, "no route " + call.path);
    if (answer === "down") throw new TypeError("Failed to fetch");
    return { ok: answer.status < 400, status: answer.status, json: async () => answer.body } as Response;
  });
  return calls;
}

// hold keeps the answers of path back until the returned call lets one of
// them through, the oldest first.
function hold(path: string): () => Promise<void> {
  const real = globalThis.fetch;
  const held: (() => void)[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const answer = await real(input, init);
    if (String(input) === path) await new Promise<void>((go) => held.push(go));
    return answer;
  });
  return () => act(async () => { held.shift()!(); await vi.advanceTimersByTimeAsync(0); });
}

const KEY = "straza.session";
const storedRaw = () => sessionStorage.getItem(KEY);
// mirrored is the record that a check-in of this moment leaves, in the field
// order both pages write.
const mirrored = (user = "alice", admin_grants = "full", admin_servers?: number, session_id = "s1") =>
  JSON.stringify({ token: "tok-1", user, admin_grants, admin_servers, expires_at: Date.now() + 300000, session_id });
const store = (tok = "tok-0") => sessionStorage.setItem(KEY, JSON.stringify({ token: tok, user: "alice", admin_grants: "full" }));
const good = { session_token: "tok-1", user: "alice", roles: ["straza-admin"], admin_grants: "full", expires_in: 300, session_id: "s1" };
const checkins = (calls: Call[]) => calls.filter((c) => c.path === "/v1/checkin").length;

// settle lets the fetch stubs, the timers due within ms and the state they
// set run to the end under fake timers.
const settle = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });

// jsdom will not let the real window.location be spied on, so the suite
// swaps the whole object and puts it back after each case.
const realLocation = Object.getOwnPropertyDescriptor(window, "location");
function stubLocation() {
  const replace = vi.fn();
  Object.defineProperty(window, "location", { configurable: true, value: { replace } });
  return replace;
}

beforeEach(() => {
  vi.useFakeTimers();
  sessionStorage.clear();
  vi.unstubAllGlobals();
  logout();
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  if (realLocation) Object.defineProperty(window, "location", realLocation);
  // A finished sign-in cleans the real address to the sign-in path.
  window.history.replaceState(null, "", "/");
});

describe("request", () => {
  it("sends the bearer from the module and a 401 drops the token before the error reaches the caller", async () => {
    const calls = stubFetch({
      "POST /v1/checkin": () => ok(good),
      "GET /v1/admin/apps": () => refuse(401, "session is no longer active"),
    });
    await checkin("id-token");
    expect(token()).toBe("tok-1");
    expect(storedRaw()).toBe(mirrored());
    const lost: { reason: string; token: string | null; stored: string | null }[] = [];
    const off = onAuthLost((reason) => lost.push({ reason, token: token(), stored: storedRaw() }));
    let caught: unknown = null;
    let atCatch: { token: string | null; stored: string | null } | null = null;
    try {
      await get("/v1/admin/apps");
    } catch (e) {
      caught = e;
      atCatch = { token: token(), stored: storedRaw() };
    }
    off();
    expect(calls[1].headers.Authorization).toBe("Bearer tok-1");
    expect(caught).toBeInstanceOf(ApiError);
    expect((caught as ApiError).status).toBe(401);
    expect((caught as ApiError).message).toBe("session is no longer active");
    expect(atCatch).toEqual({ token: null, stored: null });
    expect(lost).toEqual([{ reason: "session is no longer active", token: null, stored: null }]);
  });

  it("keeps the session the tab stores when a call without a token is refused", async () => {
    store("tok-next");
    const calls = stubFetch({ "GET /v1/admin/apps": () => refuse(401, "missing bearer token") });
    await expect(get("/v1/admin/apps")).rejects.toMatchObject({ status: 401 });
    expect(calls[0].headers.Authorization).toBeUndefined();
    expect(JSON.parse(storedRaw()!).token).toBe("tok-next");
  });

  it("keeps the session the tab stores when a renewal without a token is refused", async () => {
    store("tok-next");
    stubFetch({ "POST /v1/checkin": () => refuse(401, "session token rejected") });
    await expect(refresh()).rejects.toMatchObject({ status: 401 });
    expect(JSON.parse(storedRaw()!).token).toBe("tok-next");
  });

  it("does not fire onAuthLost for a 401 when the tab had no session", async () => {
    stubFetch({ "GET /v1/admin/apps": () => refuse(401, "missing bearer") });
    const lost: string[] = [];
    const off = onAuthLost((reason) => lost.push(reason));
    await expect(get("/v1/admin/apps")).rejects.toMatchObject({ status: 401 });
    off();
    expect(lost).toEqual([]);
  });
});

describe("what a session may write", () => {
  it.each<[string, string | undefined, string[]]>([
    ["full", "full", ["apps", "policy", "identity"]],
    ["a read of one area", "apps:read", []],
    ["a read and a write of it", "apps:read,apps:write", ["apps"]],
    ["a write alone", "apps:write", ["apps"]],
    ["reads of several areas and a write of another", "apps:read,audit:read,policy:read,policy:write", ["policy"]],
    ["an area whose name another starts with", "apps-other:write", []],
    ["no grant, as a server's own admin holds", undefined, []],
  ])("reads %s", async (_name, admin_grants, want) => {
    stubFetch({ "POST /v1/checkin": () => ok({ ...good, admin_grants, admin_servers: 1 }) });
    await checkin("id-token");
    expect(["apps", "policy", "identity"].filter(mayWrite)).toEqual(want);
  });

  it.each<[string, string | undefined, { may_change?: boolean } | undefined, boolean]>([
    ["a grant that writes servers, whatever the row says", "apps:write", { may_change: false }, true],
    ["a server's own admin, by the row", undefined, { may_change: true }, true],
    ["a reader of servers", "apps:read", { may_change: false }, false],
    ["a reader who is the server's own admin", "apps:read", { may_change: true }, true],
    ["a writer of another area", "identity:write,policy:write", { may_change: false }, false],
    ["a row of an older strazad", "apps:read", {}, false],
    ["no row, with the grant", "full", undefined, true],
    ["no row, without it", "apps:read", undefined, false],
  ])("changes a server: %s", async (_name, admin_grants, row, want) => {
    stubFetch({ "POST /v1/checkin": () => ok({ ...good, admin_grants, admin_servers: 1 }) });
    await checkin("id-token");
    expect(mayChange(row)).toBe(want);
  });

  it("writes nothing once signed out", async () => {
    stubFetch({ "POST /v1/checkin": () => ok(good) });
    await checkin("id-token");
    logout();
    expect(mayWrite("apps")).toBe(false);
  });
});

describe("resume", () => {
  const cases: { name: string; answer: Answer; resolves: string | null | "rejects"; stored: string | null | (() => string) }[] = [
    { name: "a good token stores the pinned shape in field order", answer: ok(good), resolves: "tok-1", stored: mirrored },
    { name: "a refusal clears storage and resolves null", answer: refuse(401, "session token rejected"), resolves: null, stored: null },
    { name: "an unreachable server keeps the stored token and rejects", answer: "down", resolves: "rejects", stored: '{"token":"tok-0","user":"alice","admin_grants":"full"}' },
  ];
  it.each(cases)("$name", async (c) => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": () => c.answer });
    if (c.resolves === "rejects") {
      await expect(resume()).rejects.toMatchObject({ unreachable: true });
    } else {
      const r = await resume();
      expect(r ? r.session_token : null).toBe(c.resolves);
    }
    expect(calls[0].headers.Authorization).toBeUndefined();
    expect(JSON.parse(calls[0].body as string)).toEqual({ session_token: "tok-0", harness: { name: "console", version: "1" }, attestation: { managed: false, hashes: {} } });
    expect(storedRaw()).toBe(typeof c.stored === "function" ? c.stored() : c.stored);
  });

  it("resolves null without a request when nothing is stored", async () => {
    const calls = stubFetch({});
    expect(await resume()).toBeNull();
    expect(calls).toEqual([]);
  });
});

// A server admin's check-in: no admin_grants at all, and a count
// of the MCP servers whose admin role the session holds.
const erin = { session_token: "tok-1", user: "erin", roles: ["mcp-admin-finance-jira"], admin_servers: 1, expires_in: 300, session_id: "s2" };

describe("a session that administers MCP servers", () => {
  it("keeps the count beside the grants and opens no console area of its own", async () => {
    stubFetch({ "POST /v1/checkin": () => ok(erin) });
    await checkin("id-token");
    expect(adminServers()).toBe(1);
    expect(adminAreas()).toEqual({});
    expect(storedRaw()).toBe(mirrored("erin", "", 1, "s2"));
    logout();
    expect(adminServers()).toBe(0);
  });

  it("leaves the count out of the mirror when the session administers none", async () => {
    stubFetch({ "POST /v1/checkin": () => ok(good) });
    await checkin("id-token");
    expect(adminServers()).toBe(0);
    expect(storedRaw()).toBe(mirrored());
  });

  it("stays in the console on resume instead of hopping to the self-service page", async () => {
    const replace = stubLocation();
    store();
    stubFetch({ "POST /v1/checkin": () => ok(erin) });
    const { result } = renderHook(() => useSession());
    await settle();
    expect(replace).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "erin", grants: "" });
  });
});

// signInLocation stands in for the address bar of a tab on the console:
// assign is the departure to the identity provider.
function signInLocation(pathname = "/console/policies", search = "") {
  const assign = vi.fn();
  const replace = vi.fn();
  Object.defineProperty(window, "location", { configurable: true, value: { assign, replace, origin: "https://straza.example.com", pathname, search } });
  return { assign, replace };
}

const PENDING = "straza.signin";
const pendingOf = () => JSON.parse(sessionStorage.getItem(PENDING) || "null") as { state: string; verifier: string; nonce: string; back: string; started: number } | null;
const b64 = (o: unknown) => btoa(JSON.stringify(o)).replace(/=+$/, "");
const idTokenWith = (nonce: string) => "h." + b64({ nonce, sub: "alice" }) + ".sig";

// leaveAndAnswer starts a sign-in, then stands the tab at the answer the
// identity provider would send back, with params over the pending state.
async function leaveAndAnswer(params: Record<string, string> = {}, opts: { back?: string } = {}) {
  await beginSignIn({ back: opts.back || "/console/policies" });
  const p = pendingOf()!;
  const q = new URLSearchParams({ code: "c-1", state: p.state, ...params });
  signInLocation(SIGNIN_PATH, "?" + q.toString());
  return p;
}

describe("the browser sign-in", () => {
  it("leaves for the server's own page with PKCE S256, the console id and the one return address when idp.json is absent", async () => {
    stubFetch({});
    const { assign } = signInLocation();
    await beginSignIn({ back: "/console/policies" });
    const to = new URL(assign.mock.calls[0][0], "https://straza.example.com");
    const p = pendingOf()!;
    expect(to.pathname).toBe("/oidc/authorize");
    const q = to.searchParams;
    expect([q.get("response_type"), q.get("client_id"), q.get("redirect_uri"), q.get("scope"), q.get("code_challenge_method")]).toEqual(["code", "console", "https://straza.example.com/console/signin", "openid profile", "S256"]);
    expect([q.get("state"), q.get("nonce"), q.get("prompt")]).toEqual([p.state, p.nonce, null]);
    const sum = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(p.verifier)));
    expect(q.get("code_challenge")).toBe(btoa(String.fromCharCode(...sum)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, ""));
    expect(p.back).toBe("/console/policies");
  });

  it("leaves for the provider the server names, with the server's client id", async () => {
    vi.resetModules(); // the discovered flow is cached per page load
    const fresh = await import("./session");
    stubFetch({
      "GET /.well-known/straza/idp.json": () => ok({ issuer: "https://sso.example.com/realms/straza", client_id: "straza" }),
      "GET https://sso.example.com/realms/straza/.well-known/openid-configuration": () => ok({ authorization_endpoint: "https://sso.example.com/auth", token_endpoint: "https://sso.example.com/token" }),
    });
    const { assign } = signInLocation();
    expect(await fresh.signInHost()).toBe("sso.example.com");
    await fresh.beginSignIn();
    const to = new URL(assign.mock.calls[0][0]);
    expect(to.origin + to.pathname).toBe("https://sso.example.com/auth");
    expect(to.searchParams.get("client_id")).toBe("straza");
  });

  it("the emergency sign-in goes to the server's own page and never reads idp.json", async () => {
    const calls = stubFetch({ "GET /.well-known/straza/idp.json": () => ok({ issuer: "https://sso.example.com", client_id: "straza" }) });
    const { assign } = signInLocation();
    await beginSignIn({ emergency: true });
    expect(calls).toEqual([]);
    expect(String(assign.mock.calls[0][0])).toMatch(/^\/oidc\/authorize\?.*client_id=console/);
  });

  it("names the identity provider when this browser cannot reach its discovery document", async () => {
    vi.resetModules();
    const fresh = await import("./session");
    stubFetch({
      "GET /.well-known/straza/idp.json": () => ok({ issuer: "http://localhost:8480/realms/straza", client_id: "straza" }),
      "GET http://localhost:8480/realms/straza/.well-known/openid-configuration": () => "down",
    });
    signInLocation();
    await expect(fresh.beginSignIn()).rejects.toThrow("This browser cannot reach your identity provider at http://localhost:8480/realms/straza. Open that address in this browser to check that it answers, then press Sign in again.");
  });

  it("refuses to leave from a page without Web Crypto, as plain HTTP from a network address is", async () => {
    vi.stubGlobal("crypto", { getRandomValues: (a: Uint8Array) => a });
    const { assign } = signInLocation();
    await expect(beginSignIn()).rejects.toThrow(PLAIN_HTTP);
    expect(assign).not.toHaveBeenCalled();
  });

  it("does not leave when the tab cannot keep the sign-in record", async () => {
    stubFetch({});
    const { assign } = signInLocation();
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
    await expect(beginSignIn()).rejects.toThrow(NO_STORAGE);
    expect(assign).not.toHaveBeenCalled();
  });

  it("gives a second call with the cleaned address the first call's outcome, and checks in once", async () => {
    let p = { nonce: "" };
    const calls = stubFetch({ "POST /oidc/token": () => ok({ id_token: idTokenWith(p.nonce) }), "POST /v1/checkin": () => ok(good) });
    signInLocation();
    p = await leaveAndAnswer();
    const first = finishSignIn(window.location.search);
    const second = finishSignIn("");
    expect(await second).toEqual(await first);
    expect(checkins(calls)).toBe(1);
  });

  it("finishes: cleans the address, redeems the code with the verifier, checks the nonce and checks in", async () => {
    let p = { nonce: "" };
    const calls = stubFetch({
      "POST /oidc/token": () => ok({ id_token: idTokenWith(p.nonce) }),
      "POST /v1/checkin": () => ok(good),
    });
    signInLocation();
    const replaceState = vi.spyOn(window.history, "replaceState");
    p = await leaveAndAnswer();
    const done = await finishSignIn(window.location.search);
    expect(done).toEqual({ resp: good, back: "/console/policies" });
    expect(replaceState).toHaveBeenCalledWith(null, "", SIGNIN_PATH);
    expect(pendingOf()).toBeNull();
    const redeem = new URLSearchParams(calls.find((c) => c.path === "/oidc/token")!.body);
    expect(Object.fromEntries(redeem)).toEqual({ grant_type: "authorization_code", code: "c-1", redirect_uri: "https://straza.example.com/console/signin", client_id: "console", code_verifier: (p as { verifier?: string }).verifier });
    expect(JSON.parse(calls.find((c) => c.path === "/v1/checkin")!.body!).id_token).toBe(idTokenWith(p.nonce));
    expect(token()).toBe("tok-1");
  });

  const refusals: { name: string; params?: Record<string, string>; token?: Answer; age?: number; nonce?: string; want: string }[] = [
    { name: "an answer to another tab's sign-in", params: { state: "someone-else" }, want: "This sign-in answer was not started in this tab, or it is more than 10 minutes old, so Straza did not use it. Press Sign in to start again." },
    { name: "an answer more than ten minutes late", age: 10 * 60 * 1000 + 1, want: "This sign-in answer was not started in this tab" },
    { name: "a token for another nonce", nonce: "another", want: "This sign-in answer was not started in this tab" },
    { name: "the provider's refusal", params: { error: "access_denied", error_description: "The user cancelled the sign-in" }, want: "Your identity provider did not sign you in. It said: The user cancelled the sign-in. Press Sign in to try again, or ask your administrator whether your account may use Straza." },
    { name: "a spent code", token: { status: 400, body: { error: "invalid_grant", error_description: "the code is unknown" } }, want: "Your identity provider says the sign-in answer expired or was already used. Press Sign in to start again." },
    { name: "an unreachable strazad", token: "down", want: "Straza did not answer. Check that it is running, then press Sign in again." },
  ];
  it.each(refusals)("refuses $name with its sentence and checks in nothing", async ({ params, token: tokenAnswer, age, nonce, want }) => {
    let p = { nonce: "" };
    const calls = stubFetch({ "POST /oidc/token": () => tokenAnswer || ok({ id_token: idTokenWith(nonce || p.nonce) }), "POST /v1/checkin": () => ok(good) });
    signInLocation();
    p = await leaveAndAnswer(params);
    if (age) vi.setSystemTime(Date.now() + age);
    const done = await finishSignIn(window.location.search);
    expect("problem" in done && done.problem).toContain(want);
    expect(checkins(calls)).toBe(0);
    expect(pendingOf()).toBeNull();
  });

  it("says the provider must allow this origin when its token endpoint will not answer this page", async () => {
    vi.resetModules();
    const fresh = await import("./session");
    stubFetch({
      "GET /.well-known/straza/idp.json": () => ok({ issuer: "https://sso.example.com", client_id: "straza" }),
      "GET https://sso.example.com/.well-known/openid-configuration": () => ok({ authorization_endpoint: "https://sso.example.com/auth", token_endpoint: "https://sso.example.com/token" }),
      "POST https://sso.example.com/token": () => "down",
    });
    signInLocation();
    await fresh.beginSignIn();
    const p = pendingOf()!;
    signInLocation(SIGNIN_PATH, "?code=c-1&state=" + p.state);
    const done = await fresh.finishSignIn(window.location.search);
    expect("problem" in done && done.problem).toBe("Your identity provider at sso.example.com did not let this page finish the sign-in. Straza's registration there must allow sign-ins from https://straza.example.com: a single-page application address on Entra, a web origin on Keycloak, a trusted origin on Okta. Ask your administrator, then press Sign in.");
  });

  const awayAtCheckin = "Straza cannot check this sign-in right now, because its connection to the identity provider https://sso.example.com is not working. Try again in a minute. If it keeps failing, ask your Straza administrator. The strazad log names the address and the cause.";
  const outage = "Straza is not available right now. Your sign-in worked. Press Sign in again in a moment.";
  const words: { name: string; answer: Answer; want: string }[] = [
    { name: "a 403", answer: refuse(403, "user is disabled. Contact your administrator"), want: "You signed in at your identity provider, but Straza refused the session: user is disabled. Contact your administrator." },
    { name: "a 503 about the identity provider", answer: { status: 503, body: { error: awayAtCheckin, correlation_id: "c-9" } }, want: awayAtCheckin },
    { name: "a 503 whose sentence has no full stop", answer: refuse(503, "Straza is temporarily unavailable. Try again in a moment"), want: "Straza is temporarily unavailable. Try again in a moment." },
    { name: "a 503 without a JSON body", answer: { status: 503, body: null }, want: outage },
    { name: "a 503 whose body has no error", answer: { status: 503, body: { status: "unavailable" } }, want: outage },
    { name: "a 503 whose error is empty", answer: refuse(503, " "), want: outage },
    { name: "a 503 whose error is no text", answer: { status: 503, body: { error: { code: 14 } } }, want: outage },
    { name: "a 500 with an error", answer: refuse(500, "session create failed"), want: outage },
    { name: "a 502 of a proxy", answer: { status: 502, body: null }, want: outage },
    { name: "no answer at all", answer: "down", want: outage },
  ];
  it.each(words)("words a check-in that got $name, for both pages", async ({ answer, want }) => {
    for (const back of ["/console/policies", "/self-service/"]) {
      let p = { nonce: "" };
      stubFetch({ "POST /oidc/token": () => ok({ id_token: idTokenWith(p.nonce) }), "POST /v1/checkin": () => answer });
      signInLocation();
      p = await leaveAndAnswer({}, { back });
      expect(await finishSignIn(window.location.search)).toEqual({ problem: want, back });
    }
  });

  it("returns only to this server's two pages, whatever the stored address says", async () => {
    stubFetch({});
    signInLocation();
    await beginSignIn({ back: "//evil.example/x" });
    expect(pendingOf()!.back).toBe("/console/");
  });

  it("says once that a sign-in left and never came back, and a stashed failure comes first", async () => {
    stubFetch({});
    signInLocation();
    await beginSignIn();
    stashProblem("the stashed one");
    expect(takeSignInProblem()).toBe("the stashed one");
    expect(takeSignInProblem()).toBe(NO_ANSWER + "https://straza.example.com/console/signin to Straza's registration there. Press Sign in to try again.");
    expect(takeSignInProblem()).toBeNull();
  });
});

describe("useSession", () => {
  const boots: { name: string; store: boolean; answer: Answer; state: object; stored: string | null | (() => string) }[] = [
    { name: "a stored token with admin grants signs in", store: true, answer: ok(good), state: { kind: "signed-in", user: "alice", grants: "full" }, stored: mirrored },
    { name: "an empty tab gives a fresh sign-in", store: false, answer: ok(good), state: { kind: "signed-out", reason: { kind: "none", detail: "" } }, stored: null },
    { name: "a refusal gives a fresh sign-in", store: true, answer: refuse(401, "session token rejected"), state: { kind: "signed-out", reason: { kind: "none", detail: "" } }, stored: null },
    { name: "an unreachable server says so and keeps the stored token", store: true, answer: "down", state: { kind: "signed-out", reason: { kind: "unreachable", detail: "" } }, stored: '{"token":"tok-0","user":"alice","admin_grants":"full"}' },
  ];
  it.each(boots)("$name", async (c) => {
    if (c.store) store();
    stubFetch({ "POST /v1/checkin": () => c.answer });
    const { result } = renderHook(() => useSession());
    expect(result.current.state).toEqual({ kind: "booting" });
    await settle();
    expect(result.current.state).toMatchObject(c.state);
    expect(storedRaw()).toBe(typeof c.stored === "function" ? c.stored() : c.stored);
  });

  it("routes a session without admin grants to the self-service page and stays booting", async () => {
    const replace = stubLocation();
    store();
    stubFetch({ "POST /v1/checkin": () => ok({ ...good, admin_grants: "" }) });
    const { result } = renderHook(() => useSession());
    await settle();
    expect(replace).toHaveBeenCalledWith("/self-service/");
    expect(result.current.state).toEqual({ kind: "booting" });
    expect(storedRaw()).toBe(mirrored("alice", ""));
  });

  it("turns a lost session into signed-out with the server's sentence", async () => {
    store();
    stubFetch({
      "POST /v1/checkin": () => ok(good),
      "GET /v1/admin/apps": () => refuse(401, "session is no longer active"),
    });
    const { result } = renderHook(() => useSession());
    await settle();
    expect(result.current.state.kind).toBe("signed-in");
    await act(async () => { await get("/v1/admin/apps").catch(() => undefined); });
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "lost", detail: "session is no longer active" } });
    expect(token()).toBeNull();
  });

  it("refreshes under sixty seconds and sends no checkin after signOut", async () => {
    store();
    const calls = stubFetch({
      "POST /v1/checkin": () => ok({ ...good, expires_in: 30 }),
      "POST /v1/session/revoke": () => ok({ session_id: "s1" }),
    });
    const { result } = renderHook(() => useSession());
    await settle();
    expect(result.current.state.kind).toBe("signed-in");
    expect(checkins(calls)).toBe(1);
    await settle(5000);
    expect(checkins(calls)).toBe(2);
    await act(async () => { await result.current.signOut(); });
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "signed-out", detail: "" } });
    const revoke = calls.find((c) => c.path === "/v1/session/revoke")!;
    expect(revoke.headers.Authorization).toBe("Bearer tok-1");
    expect(token()).toBeNull();
    expect(storedRaw()).toBeNull();
    await settle(20000);
    expect(checkins(calls)).toBe(2);
  });

  it("re-learns the standing at a refresh, so a role granted after the sign-in shows up", async () => {
    store();
    let n = 0;
    const calls = stubFetch({
      "POST /v1/checkin": () => ok(n++ === 0 ? { ...good, expires_in: 30 } : { ...good, admin_grants: "", admin_servers: 1, expires_in: 300 }),
    });
    const { result } = renderHook(() => useSession({ adminOnly: false }));
    await settle();
    expect(result.current.state).toMatchObject({ kind: "signed-in", grants: "full", servers: 0 });
    await settle(5000);
    expect(checkins(calls)).toBe(2);
    expect(result.current.state).toMatchObject({ kind: "signed-in", grants: "", servers: 1 });
  });

  it("leaves the token alone while more than sixty seconds remain", async () => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": () => ok(good) });
    renderHook(() => useSession());
    await settle();
    await settle(15000);
    expect(checkins(calls)).toBe(1);
  });

  const signOuts: { name: string; revoke: Answer; kind: string }[] = [
    { name: "a delivered revoke", revoke: ok({ session_id: "s1" }), kind: "signed-out" },
    { name: "a revoke the server answered 401", revoke: refuse(401, "session is no longer active"), kind: "signed-out" },
    { name: "a revoke that was not delivered", revoke: "down", kind: "unconfirmed" },
  ];
  it.each(signOuts)("$name signs out as $kind", async (c) => {
    store();
    stubFetch({ "POST /v1/checkin": () => ok(good), "POST /v1/session/revoke": () => c.revoke });
    const { result } = renderHook(() => useSession());
    await settle();
    await act(async () => { await result.current.signOut(); });
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: c.kind, detail: "" } });
    expect(token()).toBeNull();
    expect(storedRaw()).toBeNull();
  });

  it("signs out before the revoke is answered, sends it with the token the tab held, and words the answer after", async () => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": () => ok(good), "POST /v1/session/revoke": () => refuse(500, "no") });
    const answerRevoke = hold("/v1/session/revoke");
    const { result } = renderHook(() => useSession());
    await settle();
    act(() => { void result.current.signOut(); });
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "none", detail: "" } });
    expect([token(), storedRaw()]).toEqual([null, null]);
    await settle(1000);
    const revoke = calls.find((c) => c.path === "/v1/session/revoke")!;
    expect([revoke.headers.Authorization, revoke.keepalive]).toEqual(["Bearer tok-1", true]);
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "none", detail: "" } });
    await answerRevoke();
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "unconfirmed", detail: "" } });
  });

  // A check-in on its way while the session ends brings nothing back.
  it.each<[string, Answer]>([["an answer", ok({ ...good, session_token: "tok-2" })], ["a refusal", refuse(401, "session is no longer active")]])(
    "%s of a refresh that arrives after Sign out changes nothing", async (_name, late) => {
      store();
      let checked = 0;
      stubFetch({ "POST /v1/checkin": () => (checked++ === 0 ? ok({ ...good, expires_in: 30 }) : late), "POST /v1/session/revoke": () => ok({ session_id: "s1" }) });
      const { result } = renderHook(() => useSession());
      await settle();
      const answerCheckin = hold("/v1/checkin");
      await settle(5000);
      expect(checked).toBe(2);
      await act(async () => { await result.current.signOut(); });
      await answerCheckin();
      expect([token(), storedRaw()]).toEqual([null, null]);
      expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "signed-out", detail: "" } });
    });

  it("signedIn takes the card's checkin response", async () => {
    stubFetch({});
    const { result } = renderHook(() => useSession());
    await settle();
    act(() => result.current.signedIn({ ...good, expires_in: 120 }));
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "alice", grants: "full", expiresAt: Date.now() + 120000 });
  });
});

// The back-forward cache keeps a page as it was, its memory included, while
// the tab goes on to another page. The tab's storage is what tells the
// restored page that its session is not the tab's session any more.
describe("a page restored from the back-forward cache", () => {
  const restore = (persisted = true) => act(async () => {
    const e = new Event("pageshow") as Event & { persisted: boolean };
    Object.defineProperty(e, "persisted", { value: persisted });
    window.dispatchEvent(e);
  });
  const bob = JSON.stringify({ token: "tok-bob", user: "bob", admin_grants: "full" });
  const bobs = { ...good, session_token: "tok-bob-1", user: "bob", session_id: "s-bob" };
  // strazad knows each stored token's person.
  const known = (c: Call) => {
    const sent = JSON.parse(c.body as string).session_token as string;
    return sent.startsWith("tok-bob") ? ok(bobs) : ok(good);
  };
  const signedInPage = async (adminOnly = true) => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": known });
    const { result } = renderHook(() => useSession({ adminOnly }));
    await settle();
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "alice" });
    return { result, calls };
  };

  it.each([true, false])("signs out at once when the tab's session is gone, with the console's gate %s", async (adminOnly) => {
    const { result, calls } = await signedInPage(adminOnly);
    sessionStorage.removeItem(KEY);
    await restore();
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "none", detail: "" } });
    expect(token()).toBeNull();
    expect(checkins(calls)).toBe(1);
  });

  it("drops its own session for another one the tab stored, leaves that one stored, and resumes it", async () => {
    const { result } = await signedInPage();
    sessionStorage.setItem(KEY, bob);
    const answerCheckin = hold("/v1/checkin");
    await restore();
    expect(result.current.state).toEqual({ kind: "booting" });
    expect([token(), storedRaw()]).toEqual([null, bob]);
    await answerCheckin();
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "bob" });
    expect(token()).toBe("tok-bob-1");
  });

  // Every check-in mints a new token, so the tab's other page always leaves
  // another one behind, also for the same person.
  const alices = (over: object = {}) => sessionStorage.setItem(KEY, JSON.stringify({ token: "tok-next", user: "alice", admin_grants: "full", expires_at: Date.now() + 200000, session_id: "s1", ...over }));

  it.each([true, false])("keeps the page and what was typed for the same person's newer token, with the console's gate %s", async (adminOnly) => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": () => ok(good) });
    function Page() {
      const { state } = useSession({ adminOnly });
      return state.kind === "signed-in" ? <input aria-label="reason" /> : <p>card</p>;
    }
    render(<Page />);
    await settle();
    const field = screen.getByLabelText("reason") as HTMLInputElement;
    field.value = "release 4";
    alices();
    const left = storedRaw();
    await restore();
    expect(screen.getByLabelText("reason")).toBe(field);
    expect(field.value).toBe("release 4");
    expect([token(), storedRaw(), checkins(calls)]).toEqual(["tok-next", left, 1]);
  });

  it("goes on with what the newer check-in said: its life, its grants and its session", async () => {
    const { result, calls } = await signedInPage();
    alices({ admin_grants: "apps:read", admin_servers: 2, session_id: "s-later" });
    await restore();
    expect(result.current.state).toEqual({ kind: "signed-in", user: "alice", grants: "apps:read", servers: 2, expiresAt: Date.now() + 200000 });
    expect([mayWrite("policy"), adminServers(), snapshot()?.sessionID]).toEqual([false, 2, "s-later"]);
    await settle(135000);
    expect(checkins(calls)).toBe(1);
    await settle(5000);
    expect(checkins(calls)).toBe(2);
    expect(JSON.parse(calls.filter((c) => c.path === "/v1/checkin")[1].body!).session_token).toBe("tok-next");
    expect(token()).toBe("tok-1");
  });

  it.each<[string, unknown, number]>([["has expired", 1, 1], ["names no expiry", undefined, 0], ["names an expiry that is no time", "soon", 0]])(
    "renews the same person's stored session at the next tick when it %s", async (_name, expires_at, expiresAt) => {
      const { result, calls } = await signedInPage();
      alices({ expires_at });
      await restore();
      expect(result.current.state).toMatchObject({ kind: "signed-in", user: "alice", expiresAt });
      expect(checkins(calls)).toBe(1);
      stubFetch({ "POST /v1/checkin": () => refuse(401, "session token rejected") });
      await settle(5000);
      expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "lost", detail: "session token rejected" } });
      expect([token(), storedRaw()]).toEqual([null, null]);
    });

  it("keeps the page when the same person signed out and in again in between", async () => {
    const { result } = await signedInPage();
    sessionStorage.removeItem(KEY);
    alices({ token: "tok-signed-in-again", session_id: "s-2" });
    await restore();
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "alice" });
    expect([token(), snapshot()?.sessionID]).toEqual(["tok-signed-in-again", "s-2"]);
  });

  it.each<[string, string]>([["names nobody", JSON.stringify({ token: "tok-next" })], ["holds no token", JSON.stringify({ user: "alice" })], ["is no record", "{"], ["is empty", "null"]])(
    "signs out when the stored session %s", async (_name, raw) => {
      const { result } = await signedInPage();
      sessionStorage.setItem(KEY, raw);
      const answerCheckin = hold("/v1/checkin");
      await restore();
      expect(result.current.state.kind).not.toBe("signed-in");
      expect(token()).toBeNull();
      if (raw.includes("tok-next")) await answerCheckin();
    });

  it("does not lose the newer token to a 401 of the one before", async () => {
    const { result } = await signedInPage();
    stubFetch({ "GET /v1/admin/apps": () => refuse(401, "session is no longer active") });
    const answerOld = hold("/v1/admin/apps");
    const old = get("/v1/admin/apps").catch(() => undefined);
    await settle();
    alices();
    await restore();
    await answerOld();
    await old;
    expect(token()).toBe("tok-next");
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "alice" });
  });

  it("keeps the other session stored while Straza does not answer", async () => {
    const { result } = await signedInPage();
    sessionStorage.setItem(KEY, bob);
    stubFetch({ "POST /v1/checkin": () => "down" });
    await restore();
    await settle();
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "unreachable", detail: "" } });
    expect([token(), storedRaw()]).toEqual([null, bob]);
  });

  it("signs out when the tab's storage cannot be read", async () => {
    const { result } = await signedInPage();
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
    await restore();
    expect(result.current.state).toEqual({ kind: "signed-out", reason: { kind: "none", detail: "" } });
    expect(token()).toBeNull();
  });

  it.each([["the same token is stored", true, false], ["the page was loaded and not restored", false, true]])("goes on when %s", async (_name, persisted, gone) => {
    const { result, calls } = await signedInPage();
    if (gone) sessionStorage.removeItem(KEY);
    await restore(persisted);
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "alice" });
    expect(token()).toBe("tok-1");
    expect(checkins(calls)).toBe(1);
  });

  // What the page asked for with the session it lost says nothing about the
  // one it holds now.
  it.each<[string, string, () => Promise<unknown>, Record<string, (c: Call) => Answer>]>([
    ["a 401 of a read", "/v1/admin/apps", () => get("/v1/admin/apps"), { "GET /v1/admin/apps": () => refuse(401, "session is no longer active") }],
    ["a refused refresh", "/v1/checkin", () => refresh(), { "POST /v1/checkin": () => refuse(401, "session is no longer active") }],
    ["the answer of a refresh", "/v1/checkin", () => refresh(), { "POST /v1/checkin": () => ok({ ...good, session_token: "tok-2" }) }],
  ])("does not lose the other session to %s sent before", async (_name, path, call, routes) => {
    const { result } = await signedInPage();
    stubFetch(routes);
    const answerOld = hold(path);
    const old = call().catch(() => undefined);
    await settle();
    sessionStorage.setItem(KEY, bob);
    stubFetch({ "POST /v1/checkin": known });
    await restore();
    await settle();
    expect(token()).toBe("tok-bob-1");
    await answerOld();
    await old;
    expect(token()).toBe("tok-bob-1");
    expect(JSON.parse(storedRaw()!)).toMatchObject({ token: "tok-bob-1", user: "bob" });
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "bob" });
  });

  it("goes on renewing the session it resumed, after a refresh of the old one was still out", async () => {
    store();
    const short = (body: typeof good) => ok({ ...body, expires_in: 30 });
    const asked: string[] = [];
    stubFetch({ "POST /v1/checkin": (c) => {
      const sent = JSON.parse(c.body as string).session_token as string;
      asked.push(sent);
      return short(sent.startsWith("tok-bob") ? bobs : good);
    } });
    const { result } = renderHook(() => useSession());
    await settle();
    const answerCheckin = hold("/v1/checkin");
    await settle(5000);
    expect(asked).toEqual(["tok-0", "tok-1"]);
    sessionStorage.setItem(KEY, bob);
    await restore();
    await answerCheckin(); // the old session's refresh
    await answerCheckin(); // the resume of the stored one
    expect(result.current.state).toMatchObject({ kind: "signed-in", user: "bob" });
    await settle(5000);
    expect(asked).toEqual(["tok-0", "tok-1", "tok-bob", "tok-bob-1"]);
  });
});

describe("resumes that run together", () => {
  it.each<[string, Answer]>([["an answer", ok(good)], ["a refusal", refuse(401, "session token rejected")], ["no answer", "down"]])("share one check-in and its outcome, with %s", async (_name, answer) => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": () => answer });
    const [first, second] = await Promise.allSettled([resume(), resume()]);
    expect(second).toEqual(first);
    expect(checkins(calls)).toBe(1);
    expect(token()).toBe(answer === "down" || answer.status !== 200 ? null : "tok-1");
  });

  it("ask again once the first has ended, as a page that found Straza away does", async () => {
    store();
    stubFetch({ "POST /v1/checkin": () => "down" });
    await expect(resume()).rejects.toMatchObject({ unreachable: true });
    const calls = stubFetch({ "POST /v1/checkin": () => ok(good) });
    expect((await resume())?.session_token).toBe("tok-1");
    expect(checkins(calls)).toBe(1);
  });

  it("do not share one between two stored sessions", async () => {
    store();
    const calls = stubFetch({ "POST /v1/checkin": (c) => ok({ ...good, session_token: JSON.parse(c.body!).session_token + "-next" }) });
    const old = resume();
    store("tok-newer");
    const next = resume();
    expect(await old).toBeNull();
    expect((await next)?.session_token).toBe("tok-newer-next");
    expect(checkins(calls)).toBe(2);
    expect(JSON.parse(storedRaw()!).token).toBe("tok-newer-next");
  });
});

describe("a resume whose stored session was replaced meanwhile", () => {
  it.each<[string, Answer]>([["an answer", ok(good)], ["a refusal", refuse(401, "session token rejected")]])("%s leaves the newer one stored", async (_name, answer) => {
    store();
    stubFetch({ "POST /v1/checkin": () => answer });
    const answerCheckin = hold("/v1/checkin");
    const resumed = resume();
    await settle();
    store("tok-newer");
    await answerCheckin();
    expect(await resumed).toBeNull();
    expect(token()).toBeNull();
    expect(JSON.parse(storedRaw()!).token).toBe("tok-newer");
  });
});
