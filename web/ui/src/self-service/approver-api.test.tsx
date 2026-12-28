import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api";
import * as session from "@/lib/session";
import { ApproverError, bindDevice, decide, dropDevice, history, pending, pushRegister, pushRemove, selfUnenroll } from "./approver-api";
import { type Enrollment, storedToken } from "./store";

// The person's session token in this tab, and what the lane does to it.
const signedIn = vi.hoisted(() => ({ token: "ses_1" as string | null }));
vi.mock("@/lib/session", () => ({ token: () => signedIn.token, lose: vi.fn(() => { signedIn.token = null; }), refresh: vi.fn() }));

// The stored record storedToken reads, set per case.
const idb = vi.hoisted(() => ({ record: undefined as Partial<Enrollment> | undefined }));
vi.mock("./idb", async (orig) => ({ ...(await orig<typeof import("./idb")>()), readRecord: async () => idb.record }));

type Call = { method: string; path: string; bearer: string; session?: string; body: unknown };

// A strazad stub that answers by path and records every call with its
// bearer, so the suite pins which token each call carried.
function server(answers: Record<string, (c: Call) => { status: number; body?: unknown }>) {
  const calls: Call[] = [];
  const fetchMock = vi.fn(async (path: string, init: RequestInit) => {
    const headers = (init.headers || {}) as Record<string, string>;
    const c: Call = { method: init.method || "GET", path, bearer: (headers.Authorization || "").replace("Bearer ", ""), session: headers["Straza-Session"], body: init.body ? JSON.parse(String(init.body)) : undefined };
    calls.push(c);
    const a = answers[c.method + " " + path.split("?")[0]];
    if (!a) return new Response(JSON.stringify({ error: "no route " + c.method + " " + path }), { status: 404 });
    const r = a(c);
    return new Response(r.body === undefined ? null : JSON.stringify(r.body), { status: r.status, headers: { "Content-Type": "application/json" } });
  });
  vi.stubGlobal("fetch", fetchMock);
  return calls;
}

function device(overrides: Partial<{ stored: () => Promise<string>; onToken: (t: string, e: number) => Promise<void>; onRevoked: () => Promise<void> }> = {}) {
  const d = {
    id: "dev_1",
    token: "tok_old",
    sign: vi.fn(async (m: string) => "sig(" + m + ")"),
    stored: vi.fn(async (): Promise<string> => d.token),
    onToken: vi.fn(async () => undefined),
    onRevoked: vi.fn(async () => undefined),
    onOtherUser: vi.fn(),
    ...overrides,
  };
  bindDevice(d);
  return d;
}

beforeEach(() => {
  bindDevice(null);
  idb.record = undefined;
  signedIn.token = "ses_1";
  vi.mocked(session.lose).mockClear();
  vi.mocked(session.refresh).mockReset().mockResolvedValue({ session_token: "ses_2", user: "max" });
});
afterEach(() => vi.unstubAllGlobals());

describe("the device-token lane", () => {
  it("refuses to call without an enrolment", async () => {
    server({});
    await expect(pending("decidable")).rejects.toMatchObject({ notEnrolled: true });
  });

  it("carries the device token and answers the rows", async () => {
    const calls = server({ "GET /v1/approver/pending": () => ({ status: 200, body: [{ id: "apr_1" }] }) });
    device();
    const rows = await pending("decidable");
    expect(rows).toEqual([{ id: "apr_1" }]);
    expect(calls[0].bearer).toBe("tok_old");
    expect(calls[0].path).toContain("scope=decidable");
  });

  it("refreshes an expired token by signing the challenge, keeps the key and retries once", async () => {
    let expired = true;
    const calls = server({
      "GET /v1/approver/pending": (c) => (expired && c.bearer === "tok_old" ? { status: 401, body: { code: "token_expired", error: "expired" } } : { status: 200, body: [] }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": (c) => { expired = false; expect(c.body).toEqual({ approver_device_id: "dev_1", challenge: "chal_r", signature: "sig(refresh\ndev_1\nchal_r)" }); return { status: 200, body: { device_token: "tok_new", expires_in: 60 } }; },
    });
    const d = device();
    await pending("mine");
    expect(d.sign).toHaveBeenCalledWith("refresh\ndev_1\nchal_r");
    expect(d.onToken).toHaveBeenCalledWith("tok_new", 60);
    expect(d.onRevoked).not.toHaveBeenCalled();
    expect(calls.map((c) => c.method + " " + c.path.split("?")[0] + " " + c.bearer)).toEqual([
      "GET /v1/approver/pending tok_old",
      "POST /v1/approver/refresh/challenge ",
      "POST /v1/approver/refresh ",
      "GET /v1/approver/pending tok_new",
    ]);
  });

  it("proves an unverifiable token with the key: a device the server no longer knows is wiped and offered again", async () => {
    const calls = server({
      "GET /v1/approver/pending": () => ({ status: 401, body: { code: "token_invalid", error: "approver token rejected" } }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 404, body: { error: "no such approver device" } }),
    });
    const d = device();
    await expect(pending("decidable")).rejects.toMatchObject({ revoked: true, status: 404 });
    expect(d.onRevoked).toHaveBeenCalledTimes(1);
    expect(calls.map((c) => c.method + " " + c.path.split("?")[0])).toEqual(["GET /v1/approver/pending", "POST /v1/approver/refresh/challenge"]);
  });

  it("proves an unverifiable token with the key: a known device gets a fresh token and the call runs", async () => {
    const calls = server({
      "GET /v1/approver/pending": (c) => (c.bearer === "tok_old" ? { status: 401, body: { code: "token_invalid", error: "approver token rejected" } } : { status: 200, body: [] }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => ({ status: 200, body: { device_token: "tok_new", expires_in: 60 } }),
    });
    const d = device();
    await pending("mine");
    expect(d.onToken).toHaveBeenCalledWith("tok_new", 60);
    expect(d.onRevoked).not.toHaveBeenCalled();
    expect(calls[calls.length - 1].bearer).toBe("tok_new");
  });

  it("wipes the credential on device_revoked and says so", async () => {
    server({ "POST /v1/approver/decide": () => ({ status: 401, body: { code: "device_revoked", error: "revoked" } }) });
    const d = device();
    await expect(decide({ request_id: "apr_1", verdict: "approve", challenge: "c", signature: "s", ts: 1 })).rejects.toMatchObject({ revoked: true, code: "device_revoked" });
    expect(d.onRevoked).toHaveBeenCalledTimes(1);
  });

  it("hands every other refusal to the caller with its status and code", async () => {
    server({ "POST /v1/approver/decide": () => ({ status: 409, body: { error: "already decided", code: "decided", state: "approved" } }) });
    device();
    const err = await decide({ request_id: "apr_1", verdict: "approve", challenge: "c", signature: "s", ts: 1 }).catch((e) => e as ApproverError);
    expect(err).toBeInstanceOf(ApproverError);
    expect((err as ApproverError).status).toBe(409);
    expect((err as ApproverError).code).toBe("decided");
    expect((err as ApproverError).message).toBe("already decided");
  });

  it("reads an unreachable server as unknown, never as an empty list", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("network"); }));
    device();
    await expect(pending("decidable")).rejects.toMatchObject({ unreachable: true });
  });

  it("retires its own row best effort: 204 is gone, a dead token is gone, a failure is not", async () => {
    server({ "DELETE /v1/approver/enrollment": () => ({ status: 204 }) });
    device();
    expect(await selfUnenroll()).toBe(true);
    server({ "DELETE /v1/approver/enrollment": () => ({ status: 401, body: { code: "device_revoked" } }) });
    expect(await selfUnenroll()).toBe(true);
    server({ "DELETE /v1/approver/enrollment": () => ({ status: 500, body: { error: "no" } }) });
    expect(await selfUnenroll()).toBe(false);
    bindDevice(null);
    expect(await selfUnenroll()).toBe(false);
  });
});

// The routes that show or answer a request need the person's session beside
// the device token. The device alone reaches the push routes, the removal of
// itself and the refresh.
describe("the person's session on the device lane", () => {
  const SAYS = "Sign in to Straza in this browser to see and answer approvals.";
  const OTHER = "This browser is set up for another user. Remove it under Devices, then set it up again.";
  const decision = { request_id: "apr_1", verdict: "approve" as const, challenge: "c", signature: "s", ts: 1 };
  const shown: [string, string, () => Promise<unknown>][] = [
    ["pending", "GET /v1/approver/pending", () => pending("decidable")],
    ["history", "GET /v1/approver/history", () => history("")],
    ["decide", "POST /v1/approver/decide", () => decide(decision)],
  ];
  const alone: [string, string, () => Promise<unknown>][] = [
    ["the push registration", "PUT /v1/approver/push", () => pushRegister({})],
    ["the push removal", "DELETE /v1/approver/push", () => pushRemove({})],
    ["the removal of this browser", "DELETE /v1/approver/enrollment", () => selfUnenroll()],
  ];

  it.each(shown)("%s carries the session beside the device token", async (_name, route, call) => {
    const calls = server({ [route]: () => ({ status: 200, body: {} }) });
    device();
    await call();
    expect(calls.map((c) => [c.bearer, c.session])).toEqual([["tok_old", "ses_1"]]);
  });

  it.each(shown)("%s makes no call without a session", async (_name, route, call) => {
    const calls = server({ [route]: () => ({ status: 200, body: {} }) });
    const d = device();
    signedIn.token = null;
    await expect(call()).rejects.toMatchObject({ status: 401, code: "session_required", message: SAYS });
    expect(calls).toHaveLength(0);
    expect(d.stored).not.toHaveBeenCalled();
  });

  it.each(alone)("%s goes out without the session, signed in or not", async (_name, route, call) => {
    const calls = server({ [route]: () => ({ status: 204 }) });
    device();
    await call();
    signedIn.token = null;
    await call();
    expect(calls.map((c) => [c.bearer, c.session])).toEqual([["tok_old", undefined], ["tok_old", undefined]]);
  });

  it.each(shown)("%s ends the session in this tab on session_required and keeps the key", async (_name, route, call) => {
    const calls = server({ [route]: () => ({ status: 401, body: { code: "session_required", error: SAYS } }) });
    const d = device();
    await expect(call()).rejects.toMatchObject({ status: 401, code: "session_required", revoked: false });
    expect(vi.mocked(session.lose).mock.calls).toEqual([[SAYS, "ses_1"]]);
    expect(d.onRevoked).not.toHaveBeenCalled();
    expect(d.onOtherUser).not.toHaveBeenCalled();
    expect(d.sign).not.toHaveBeenCalled();
    expect(calls).toHaveLength(1);
  });

  it.each(shown)("%s tells the shell of another person's browser on session_other_user, and keeps the session and the key", async (_name, route, call) => {
    const calls = server({ [route]: () => ({ status: 403, body: { code: "session_other_user", error: OTHER } }) });
    const d = device();
    await expect(call()).rejects.toMatchObject({ status: 403, code: "session_other_user", message: OTHER });
    expect(d.onOtherUser).toHaveBeenCalledTimes(1);
    expect(session.lose).not.toHaveBeenCalled();
    expect(d.onRevoked).not.toHaveBeenCalled();
    expect(calls).toHaveLength(1);
  });

  // The person who set the browser up is disabled or locked. Straza judges
  // the device first and never says whose session it is, so the renewal of
  // the session tells: it succeeds for somebody else, and for that person
  // it ends the session.
  it.each(shown)("%s takes user_inactive for another person's browser once the session renewed", async (_name, route, call) => {
    const calls = server({ [route]: () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } }) });
    const d = device();
    await expect(call()).rejects.toMatchObject({ status: 403, code: "session_other_user", message: OTHER });
    expect(d.onOtherUser).toHaveBeenCalledTimes(1);
    expect(session.refresh).toHaveBeenCalledTimes(1);
    expect(vi.mocked(session.refresh).mock.invocationCallOrder[0]).toBeLessThan(d.onOtherUser.mock.invocationCallOrder[0]);
    expect(session.lose).not.toHaveBeenCalled();
    expect(d.onRevoked).not.toHaveBeenCalled();
    expect(calls).toHaveLength(1);
  });

  it.each(shown)("%s ends as signed out when the renewal ends the session, and is nobody else's browser", async (_name, route, call) => {
    server({ [route]: () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } }) });
    vi.mocked(session.refresh).mockImplementation(async () => { signedIn.token = null; throw new ApiError("this device or user has been revoked", 403); });
    const d = device();
    await expect(call()).rejects.toMatchObject({ status: 401, code: "session_required" });
    expect(d.onOtherUser).not.toHaveBeenCalled();
    expect(d.onRevoked).not.toHaveBeenCalled();
  });

  it.each<[string, ApiError]>([["does not reach Straza", new ApiError("unreachable", 0, true)], ["meets an outage", new ApiError("Straza is temporarily unavailable", 503)]])(
    "changes nothing when the renewal %s, and asks again at the next call", async (_name, why) => {
      server({ "GET /v1/approver/pending": () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } }) });
      vi.mocked(session.refresh).mockRejectedValue(why);
      const d = device();
      for (let i = 1; i <= 2; i++) {
        await expect(pending("mine")).rejects.toMatchObject({ status: 503, code: "service_unavailable" });
        expect(session.refresh).toHaveBeenCalledTimes(i);
      }
      expect(d.onOtherUser).not.toHaveBeenCalled();
      expect(session.lose).not.toHaveBeenCalled();
      expect(signedIn.token).toBe("ses_1");
    });

  it("renews no session for user_inactive once the person signed out", async () => {
    server({ "GET /v1/approver/pending": () => { signedIn.token = null; return { status: 401, body: { code: "user_inactive", error: "user is not active" } }; } });
    const d = device();
    await expect(pending("mine")).rejects.toMatchObject({ status: 401, code: "session_required" });
    expect(session.refresh).not.toHaveBeenCalled();
    expect(d.onOtherUser).not.toHaveBeenCalled();
  });

  it.each(["/v1/approver/refresh/challenge", "/v1/approver/refresh"])("takes user_inactive at %s for another person's browser too", async (refused) => {
    server({
      "GET /v1/approver/pending": () => ({ status: 401, body: { code: "token_expired", error: "expired" } }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      ["POST " + refused]: () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } }),
    });
    const d = device();
    await expect(pending("mine")).rejects.toMatchObject({ status: 403, code: "session_other_user", message: OTHER });
    expect(d.onOtherUser).toHaveBeenCalledTimes(1);
    expect(d.onRevoked).not.toHaveBeenCalled();
    expect(session.lose).not.toHaveBeenCalled();
  });

  it("leaves user_inactive of a call without the session as it is", async () => {
    server({ "PUT /v1/approver/push": () => ({ status: 401, body: { code: "user_inactive", error: "user is not active" } }) });
    const d = device();
    await expect(pushRegister({})).rejects.toMatchObject({ status: 401, code: "user_inactive" });
    expect(session.refresh).not.toHaveBeenCalled();
    expect(d.onOtherUser).not.toHaveBeenCalled();
  });

  it("drops a device it does not keep with that device's own token, and lets a failure be", async () => {
    const calls = server({ "DELETE /v1/approver/enrollment": () => ({ status: 204 }) });
    device();
    await dropDevice("tok_new_device");
    expect(calls.map((c) => [c.method, c.path, c.bearer, c.session])).toEqual([["DELETE", "/v1/approver/enrollment", "tok_new_device", undefined]]);
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("network"); }));
    await expect(dropDevice("tok_new_device")).resolves.toBeUndefined();
  });

  it.each(shown)("%s is not sent again when the person signs out while the device token is renewed", async (_name, route, call) => {
    const calls = server({
      [route]: () => ({ status: 401, body: { code: "token_expired", error: "expired" } }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => { signedIn.token = null; return { status: 200, body: { device_token: "tok_new", expires_in: 60 } }; },
    });
    device();
    await expect(call()).rejects.toMatchObject({ status: 401, code: "session_required" });
    expect(calls.map((c) => c.path.split("?")[0])).toEqual([route.split(" ")[1], "/v1/approver/refresh/challenge", "/v1/approver/refresh"]);
  });

  it("sends the session again after the device token was renewed", async () => {
    const calls = server({
      "GET /v1/approver/pending": (c) => (c.bearer === "tok_old" ? { status: 401, body: { code: "token_expired", error: "expired" } } : { status: 200, body: [] }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => ({ status: 200, body: { device_token: "tok_new", expires_in: 60 } }),
    });
    device();
    await pending("mine");
    expect(calls.map((c) => [c.path.split("?")[0], c.session])).toEqual([
      ["/v1/approver/pending", "ses_1"],
      ["/v1/approver/refresh/challenge", undefined],
      ["/v1/approver/refresh", undefined],
      ["/v1/approver/pending", "ses_1"],
    ]);
  });
});

// A signed decision asks for a fresh device token, and a fresh token in the
// answer is stored and used exactly as a renewed one: the tab sends it from
// then on and onToken writes it to the record the other tabs read.
describe("a decision that hands back a fresh token", () => {
  const body = { request_id: "apr_1", verdict: "approve" as const, challenge: "c", signature: "s", ts: 1, reason: "on call" };
  type Row = { name: string; status: number; answer: unknown; onToken: [string, number] | null; refused?: string };
  const rows: Row[] = [
    { name: "an answer with a fresh token stores it with its life", status: 200, answer: { state: "approved", device_token: "tok_fresh", expires_in: 604800 }, onToken: ["tok_fresh", 604800] },
    { name: "an answer without a token stores nothing", status: 200, answer: { state: "approved" }, onToken: null },
    { name: "an answer with an empty token stores nothing", status: 200, answer: { state: "denied", device_token: "", expires_in: 604800 }, onToken: null },
    { name: "an answer whose token is not a string stores nothing", status: 200, answer: { state: "approved", device_token: 7, expires_in: 604800 }, onToken: null },
    { name: "an answer with a token and no life stores it as a renewal would", status: 200, answer: { state: "approved", device_token: "tok_fresh" }, onToken: ["tok_fresh", 0] },
    { name: "a decision already made stores nothing", status: 409, answer: { state: "approved", device_token: "tok_fresh", expires_in: 604800 }, onToken: null, refused: "" },
    { name: "a decider without the right stores nothing", status: 403, answer: { code: "not_authorized", error: "not yours" }, onToken: null, refused: "not_authorized" },
    { name: "a signature that does not verify stores nothing", status: 401, answer: { code: "challenge_rejected", error: "stale" }, onToken: null, refused: "challenge_rejected" },
  ];

  it.each(rows)("$name", async (row) => {
    const calls = server({ "POST /v1/approver/decide": () => ({ status: row.status, body: row.answer }) });
    const d = device();
    if (row.refused !== undefined) {
      await expect(decide(body)).rejects.toMatchObject({ status: row.status, code: row.refused });
    } else {
      expect(await decide(body)).toEqual(row.answer);
    }
    // The signed fields travel as they were, with the ask for a fresh token.
    expect(calls).toHaveLength(1);
    expect(calls[0].body).toEqual({ ...body, renew_token: true });
    expect(calls[0].bearer).toBe("tok_old");
    if (row.onToken) {
      expect(d.onToken).toHaveBeenCalledTimes(1);
      expect(d.onToken).toHaveBeenCalledWith(...row.onToken);
      expect(d.token).toBe(row.onToken[0]);
    } else {
      expect(d.onToken).not.toHaveBeenCalled();
      expect(d.token).toBe("tok_old");
    }
    expect(d.onRevoked).not.toHaveBeenCalled();
  });

  it("stores the decision's token before it answers, so the next call carries it", async () => {
    let stored = false;
    const calls = server({
      "POST /v1/approver/decide": () => ({ status: 200, body: { state: "approved", device_token: "tok_fresh", expires_in: 604800 } }),
      "GET /v1/approver/pending": () => ({ status: 200, body: [] }),
    });
    const d = device({ onToken: vi.fn(async () => { await Promise.resolve(); stored = true; }) });
    await decide(body);
    expect(stored).toBe(true);
    await pending("mine");
    expect(calls[1].bearer).toBe("tok_fresh");
    expect(d.sign).not.toHaveBeenCalled();
  });

  it("a decision whose fresh token cannot be stored still answers its state, and the tab sends the fresh token next", async () => {
    // The record keeps the old token, because its write fails.
    const record = "tok_old";
    const calls = server({
      "POST /v1/approver/decide": () => ({ status: 200, body: { state: "approved", device_token: "tok_fresh", expires_in: 604800 } }),
      "GET /v1/approver/pending": () => ({ status: 200, body: [] }),
    });
    const d = device({ stored: vi.fn(async () => record), onToken: vi.fn(async () => { throw new Error("QuotaExceededError"); }) });
    expect(await decide<{ state: string }>(body)).toEqual({ state: "approved", device_token: "tok_fresh", expires_in: 604800 });
    expect(d.onToken).toHaveBeenCalledWith("tok_fresh", 604800);
    expect(d.token).toBe("tok_fresh");
    await pending("mine");
    expect(calls.map((c) => c.method + " " + c.path.split("?")[0] + " " + c.bearer)).toEqual([
      "POST /v1/approver/decide tok_old",
      "GET /v1/approver/pending tok_fresh",
    ]);
    expect(d.sign).not.toHaveBeenCalled();
    expect(d.onRevoked).not.toHaveBeenCalled();
  });

  it("a renewal whose token cannot be stored still fails the call that needed it", async () => {
    server({
      "GET /v1/approver/pending": () => ({ status: 401, body: { code: "token_expired", error: "expired" } }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => ({ status: 200, body: { device_token: "tok_new", expires_in: 604800 } }),
    });
    const quota = new Error("QuotaExceededError");
    device({ onToken: vi.fn(async () => { throw quota; }) });
    await expect(pending("mine")).rejects.toBe(quota);
  });

  it("a decision on an expired token renews with the key, then stores the decision's token", async () => {
    const calls = server({
      "POST /v1/approver/decide": (c) => (c.bearer === "tok_old"
        ? { status: 401, body: { code: "token_expired", error: "expired" } }
        : { status: 200, body: { state: "approved", device_token: "tok_fresh", expires_in: 604800 } }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => ({ status: 200, body: { device_token: "tok_new", expires_in: 604800 } }),
    });
    const d = device();
    await decide(body);
    expect(calls.map((c) => c.method + " " + c.path + " " + c.bearer)).toEqual([
      "POST /v1/approver/decide tok_old",
      "POST /v1/approver/refresh/challenge ",
      "POST /v1/approver/refresh ",
      "POST /v1/approver/decide tok_new",
    ]);
    expect(vi.mocked(d.onToken).mock.calls).toEqual([["tok_new", 604800], ["tok_fresh", 604800]]);
    expect(d.token).toBe("tok_fresh");
  });
});

// Another tab of this browser may have renewed the device's token, which
// ends the one this tab holds. The stored record decides between taking
// that token and renewing with the key: it is read before each call, and
// again after a refusal.
describe("a token another tab renewed", () => {
  const trail = (calls: Call[]) => calls.map((c) => c.method + " " + c.path.split("?")[0] + " " + c.bearer);
  const renewal = ["POST /v1/approver/refresh/challenge ", "POST /v1/approver/refresh "];
  // answers is a stored read that answers in turn and then keeps its last
  // answer. An Error is a read that throws.
  const answers = (...xs: (string | Error)[]) => {
    let n = 0;
    return async () => {
      const x = xs[Math.min(n++, xs.length - 1)];
      if (x instanceof Error) throw x;
      return x;
    };
  };
  const jammed = new Error("another tab is holding it open");
  const quota = new Error("QuotaExceededError");
  // polls is the number of calls the row makes, one by default. unwritable
  // is a record the tab can read and not write, so the write of a renewed
  // token fails and the first call throws that failure. reads overrides the
  // count of stored reads.
  type Row = {
    name: string; code: string; stored?: () => Promise<string>; record?: Partial<Enrollment>; opens: string[]; want: string[]; token: string; refused?: boolean;
    polls?: number; unwritable?: boolean; reads?: number;
  };
  const rows: Row[] = [
    {
      name: "a tab whose stored token differs sends its first call with the stored token, without a refused call or a renewal",
      code: "token_expired", stored: answers("tok_other"), opens: ["tok_other"],
      want: ["GET /v1/approver/pending tok_other"], token: "tok_other",
    },
    {
      name: "takes the token of a stored record of this device before the call",
      code: "token_expired", stored: () => storedToken("dev_1"), record: { deviceId: "dev_1", deviceToken: "tok_other" }, opens: ["tok_other"],
      want: ["GET /v1/approver/pending tok_other"], token: "tok_other",
    },
    {
      name: "a stored read that throws before the call uses the tab's own token",
      code: "token_expired", stored: answers(jammed), opens: ["tok_old"],
      want: ["GET /v1/approver/pending tok_old"], token: "tok_old",
    },
    {
      name: "an empty stored record before the call leaves the tab's own token in use",
      code: "token_expired", stored: answers(""), opens: ["tok_old"],
      want: ["GET /v1/approver/pending tok_old"], token: "tok_old",
    },
    {
      name: "a stored record of another device before the call leaves the tab's own token in use",
      code: "token_expired", stored: () => storedToken("dev_1"), record: { deviceId: "dev_2", deviceToken: "tok_other" }, opens: ["tok_old"],
      want: ["GET /v1/approver/pending tok_old"], token: "tok_old",
    },
    {
      name: "takes a token another tab renewed from the stored record, without renewing",
      code: "token_expired", stored: answers("tok_old", "tok_other"), opens: ["tok_other"],
      want: ["GET /v1/approver/pending tok_old", "GET /v1/approver/pending tok_other"], token: "tok_other",
    },
    {
      name: "takes a token another tab renewed when the failed one does not verify, without renewing",
      code: "token_invalid", stored: answers("tok_old", "tok_other"), opens: ["tok_other"],
      want: ["GET /v1/approver/pending tok_old", "GET /v1/approver/pending tok_other"], token: "tok_other",
    },
    {
      name: "renews with the key when the stored token is the one that failed",
      code: "token_expired", opens: ["tok_new"],
      want: ["GET /v1/approver/pending tok_old", ...renewal, "GET /v1/approver/pending tok_new"], token: "tok_new",
    },
    {
      name: "renews with the key when no record is stored",
      code: "token_expired", stored: answers(""), opens: ["tok_new"],
      want: ["GET /v1/approver/pending tok_old", ...renewal, "GET /v1/approver/pending tok_new"], token: "tok_new",
    },
    {
      name: "renews with the key when the stored record cannot be read",
      code: "token_invalid", stored: answers(jammed), opens: ["tok_new"],
      want: ["GET /v1/approver/pending tok_old", ...renewal, "GET /v1/approver/pending tok_new"], token: "tok_new",
    },
    {
      name: "renews with the key when the stored record is another device's, and takes nothing from it",
      code: "token_expired", stored: () => storedToken("dev_1"), record: { deviceId: "dev_2", deviceToken: "tok_other" }, opens: ["tok_new"],
      want: ["GET /v1/approver/pending tok_old", ...renewal, "GET /v1/approver/pending tok_new"], token: "tok_new",
    },
    {
      name: "renews with the key when the stored token it took is refused too",
      code: "token_expired", stored: answers("tok_other"), opens: ["tok_new"],
      want: ["GET /v1/approver/pending tok_other", ...renewal, "GET /v1/approver/pending tok_new"], token: "tok_new",
    },
    {
      name: "tries a token taken after a refusal once and hands its refusal to the caller, without renewing",
      code: "token_expired", stored: answers("tok_old", "tok_other"), opens: [],
      want: ["GET /v1/approver/pending tok_old", "GET /v1/approver/pending tok_other"], token: "tok_other", refused: true,
    },
    {
      name: "a record that never changes after the tab's own renewal costs one refusal and one renewal over five polls",
      code: "token_expired", stored: answers("tok_old"), opens: ["tok_new"], unwritable: true, polls: 5, reads: 6,
      want: ["GET /v1/approver/pending tok_old", ...renewal, ...Array<string>(4).fill("GET /v1/approver/pending tok_new")], token: "tok_new",
    },
  ];

  it.each(rows)("$name", async (row) => {
    const calls = server({
      "GET /v1/approver/pending": (c) => (row.opens.includes(c.bearer) ? { status: 200, body: [] } : { status: 401, body: { code: row.code, error: "replaced" } }),
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => ({ status: 200, body: { device_token: "tok_new", expires_in: 60 } }),
    });
    idb.record = row.record;
    const d = device({
      ...(row.stored ? { stored: vi.fn(row.stored) } : {}),
      ...(row.unwritable ? { onToken: vi.fn(async () => { throw quota; }) } : {}),
    });
    for (let i = 0; i < (row.polls ?? 1); i++) {
      if (i === 0 && row.unwritable) await expect(pending("mine")).rejects.toBe(quota);
      else if (row.refused) await expect(pending("mine")).rejects.toMatchObject({ status: 401, code: row.code });
      else await pending("mine");
    }
    expect(trail(calls)).toEqual(row.want);
    // One read before the call, and one more after a refusal.
    expect(d.stored).toHaveBeenCalledTimes(row.reads ?? (row.want.length > 1 ? 2 : 1));
    expect(d.token).toBe(row.token);
    const renewed = row.want.includes(renewal[1]);
    expect(d.sign).toHaveBeenCalledTimes(renewed ? 1 : 0);
    if (renewed) expect(d.onToken).toHaveBeenCalledWith("tok_new", 60);
    else expect(d.onToken).not.toHaveBeenCalled();
    expect(d.onRevoked).not.toHaveBeenCalled();
  });

  it("a decision's fresh token reaches the other tab through the record, without a refused call", async () => {
    // The decision mints a fresh token and ends the one it replaced, so the
    // stub opens every route to the newest token alone.
    let current = "tok_old";
    let refused = 0;
    const calls = server({
      "GET /v1/approver/pending": (c) => {
        if (c.bearer === current) return { status: 200, body: [] };
        refused++;
        return { status: 401, body: { code: "token_expired", error: "replaced" } };
      },
      "POST /v1/approver/decide": (c) => {
        if (c.bearer !== current) {
          refused++;
          return { status: 401, body: { code: "token_expired", error: "replaced" } };
        }
        current = "tok_fresh";
        return { status: 200, body: { state: "approved", device_token: current, expires_in: 604800 } };
      },
    });
    let record = "tok_old";
    const tab = () => device({ stored: vi.fn(async () => record), onToken: vi.fn(async (t: string) => { record = t; }) });
    const [a, b] = [tab(), tab()];
    // Both tabs have read the record before the decision.
    bindDevice(b);
    await pending("mine");
    bindDevice(a);
    await pending("mine");
    await decide({ request_id: "apr_1", verdict: "approve", challenge: "c", signature: "s", ts: 1 });
    expect(a.onToken).toHaveBeenCalledWith("tok_fresh", 604800);
    expect(record).toBe("tok_fresh");
    // Tab B polls after tab A decided and sends no replaced token.
    bindDevice(b);
    for (let i = 0; i < 3; i++) await pending("mine");
    expect(refused).toBe(0);
    expect(calls.slice(-3).map((c) => c.bearer)).toEqual(["tok_fresh", "tok_fresh", "tok_fresh"]);
    expect(calls.filter((c) => c.path.startsWith("/v1/approver/refresh"))).toHaveLength(0);
    expect(b.onToken).not.toHaveBeenCalled();
    expect(b.sign).not.toHaveBeenCalled();
    expect([a.token, b.token]).toEqual(["tok_fresh", "tok_fresh"]);
  });

  it("two tabs over one record settle after one renewal", async () => {
    // tok_old has expired, so the stub opens the list to the token it minted
    // last and refuses everything older.
    let current = "";
    let minted = 0;
    let refused = 0;
    const calls = server({
      "GET /v1/approver/pending": (c) => {
        if (current !== "" && c.bearer === current) return { status: 200, body: [] };
        refused++;
        return { status: 401, body: { code: "token_expired", error: "replaced" } };
      },
      "POST /v1/approver/refresh/challenge": () => ({ status: 200, body: { challenge: "chal_r" } }),
      "POST /v1/approver/refresh": () => {
        current = "tok_" + ++minted;
        return { status: 200, body: { device_token: current, expires_in: 60 } };
      },
    });
    let record = "tok_old";
    const tab = () => device({ stored: vi.fn(async () => record), onToken: vi.fn(async (t: string) => { record = t; }) });
    const [a, b] = [tab(), tab()];
    // Tab A's expired token is the one refusal, and it brings the renewal.
    bindDevice(a);
    await pending("mine");
    expect(refused).toBe(1);
    bindDevice(b);
    for (let i = 0; i < 10; i++) await pending("mine");
    expect(refused).toBe(1);
    expect(calls.filter((c) => c.path === "/v1/approver/refresh")).toHaveLength(1);
    expect(calls.slice(-10).map((c) => c.bearer)).toEqual(Array(10).fill("tok_1"));
    expect(b.onToken).not.toHaveBeenCalled();
    expect([a.token, b.token]).toEqual(["tok_1", "tok_1"]);
    expect(record).toBe("tok_1");
  });
});
