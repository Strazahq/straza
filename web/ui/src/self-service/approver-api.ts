// The device-token lane of the self-service page: every /v1/approver call
// rides the device token minted at enrolment, and the calls that show or
// answer a request carry the person's session token beside it, in the
// Straza-Session header, because a browser does not say who sits in front of
// it. Without a session those calls are not made. The push routes, the
// removal of this browser and the refresh take the device token alone. The
// lane applies the doctrine the phone app follows: a token_expired answer is
// refreshed by signing a fresh server challenge with the device key and
// the call retried once, and a device_revoked answer destroys the local
// credential. A refused session never touches the key. The console's api.ts
// is not reused here because it takes every 401 for the end of the session.
import type { ApiError } from "@/lib/api";
import { lose, refresh, token as sessionToken } from "@/lib/session";
import { refreshMessage } from "./sign";
import { SET_UP_FOR_OTHER } from "./words";

const TIMEOUT_MS = 10000;

// ApproverError carries what the page branches on: the status, the
// server's machine code, and the three classes that end a lane.
export class ApproverError extends Error {
  status: number;
  code: string;
  unreachable: boolean;
  revoked: boolean;
  notEnrolled: boolean;
  data: unknown;
  constructor(message: string, fields: Partial<Pick<ApproverError, "status" | "code" | "unreachable" | "revoked" | "notEnrolled" | "data">> = {}) {
    super(message);
    this.status = fields.status ?? 0;
    this.code = fields.code ?? "";
    this.unreachable = fields.unreachable ?? false;
    this.revoked = fields.revoked ?? false;
    this.notEnrolled = fields.notEnrolled ?? false;
    this.data = fields.data;
  }
}

// SIGN_IN_FIRST is the server's own sentence for a call without a session,
// which the lane says itself when there is none to send.
const SIGN_IN_FIRST = "Sign in to Straza in this browser to see and answer approvals.";

type Answer = { ok: boolean; status: number; data: unknown; retryAfter: number };

// http is the lane's one fetch wrapper: JSON in and out, a hard timeout so
// a hung server reads as unreachable, and no status interpretation.
async function http(method: string, path: string, body?: unknown, bearer?: string, session?: string): Promise<Answer> {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), TIMEOUT_MS);
  const headers: Record<string, string> = {};
  let payload: string | undefined;
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    payload = JSON.stringify(body);
  }
  if (bearer) headers["Authorization"] = "Bearer " + bearer;
  if (session) headers["Straza-Session"] = session;
  let resp: Response;
  try {
    resp = await fetch(path, { method, headers, body: payload, signal: ctrl.signal });
  } catch {
    throw new ApproverError("Straza did not answer", { unreachable: true });
  } finally {
    clearTimeout(timer);
  }
  let data: unknown = null;
  try {
    data = await resp.json();
  } catch {
    // a non-JSON body: the status carries the outcome
  }
  const retryAfter = Number(resp.headers.get("Retry-After")) || 0;
  return { ok: resp.ok, status: resp.status, data, retryAfter };
}

function field(data: unknown, name: string): string {
  if (data && typeof data === "object" && name in data) {
    const v = (data as Record<string, unknown>)[name];
    return typeof v === "string" ? v : "";
  }
  return "";
}

function failure(r: Answer, fallback?: string): ApproverError {
  return new ApproverError(field(r.data, "error") || fallback || "HTTP " + r.status, { status: r.status, code: field(r.data, "code"), data: r.data });
}

// Device is the bound credential: the id, the live token, a signing
// closure over the non-extractable key, the three callbacks the refresh
// and revoke doctrine needs, and onOtherUser, which hears that this browser
// is another person's. stored answers the token in the stored record, or ""
// when there is none. This module never sees key material.
export type Device = {
  id: string;
  token: string;
  sign: (message: string) => Promise<string>;
  stored: () => Promise<string>;
  onToken: (token: string, expiresIn: number) => Promise<void>;
  onRevoked: () => Promise<void>;
  onOtherUser: () => void;
};

let device: Device | null = null;

// seen holds, per device, the last token read from the stored record, so a
// token this tab renewed and could not store stays in use while the record
// still holds the old one.
const seen = new WeakMap<Device, string>();

export function bindDevice(d: Device | null): void {
  device = d;
}

export function boundDevice(): Device | null {
  return device;
}

// adopt puts a fresh token into use as a renewal does: this tab sends it
// from now on, and onToken stores it in the record the other tabs read.
async function adopt(d: Device, token: string, data: unknown): Promise<void> {
  d.token = token;
  const expiresIn = data && typeof data === "object" ? Number((data as Record<string, unknown>).expires_in) || 0 : 0;
  await d.onToken(token, expiresIn);
}

// refreshToken is the key-signed, bearer-less refresh: an expired token
// must not block its own refresh, so the device signs a fresh challenge.
async function refreshToken(d: Device): Promise<string> {
  const c = await http("POST", "/v1/approver/refresh/challenge", { approver_device_id: d.id });
  const challenge = field(c.data, "challenge");
  if (!c.ok || !challenge) {
    if (c.status === 404) {
      await d.onRevoked();
      throw new ApproverError("this browser's approver device is gone from the server. Set this browser up again to approve from it", { revoked: true, status: 404 });
    }
    throw failure(c, "Straza did not accept this browser's key");
  }
  const signature = await d.sign(refreshMessage(d.id, challenge));
  const r = await http("POST", "/v1/approver/refresh", { approver_device_id: d.id, challenge, signature });
  if (r.status === 401 && field(r.data, "code") === "device_revoked") {
    await d.onRevoked();
    throw new ApproverError("this browser's approver device was revoked", { revoked: true, code: "device_revoked", status: 401 });
  }
  const token = field(r.data, "device_token");
  if (!r.ok || !token) throw failure(r, "Straza did not accept this browser's key");
  await adopt(d, token, r.data);
  return token;
}

// approver calls one /v1/approver route with the device token: an expired
// token, or one the server cannot verify, is proved again with the device
// key once and the call retried; device_revoked wipes and throws; everything
// else reaches the caller with its status and code. A token the server
// cannot verify is what a browser holds after the server was reset or its
// signing key retired. A renewal ends the token it replaced, so another
// tab's renewal ends this tab's token soon after. The stored record is read
// before each call and after a refusal, and a token there that another tab
// renewed is taken. A record that cannot be read keeps the tab's token.
// person says that the route shows or answers a request, so the call carries
// the session and is not made without one.
export async function approver<T>(method: string, path: string, body?: unknown, person = false): Promise<T> {
  const d = device;
  if (!d) throw new ApproverError("this browser is not enrolled to decide", { notEnrolled: true });
  // The session is read before each send, so a call that waited for a renewal
  // is not sent once the person signed out.
  let session: string | null = null;
  const signedOut = () => new ApproverError(SIGN_IN_FIRST, { status: 401, code: "session_required" });
  const takeSession = () => {
    if (!person) return;
    session = sessionToken();
    if (!session) throw signedOut();
  };
  takeSession();
  const send = async (bearer: string) => {
    takeSession();
    return http(method, path, body, bearer, session || undefined);
  };
  // refused acts on the refusals of a call that carries the session, and none
  // of them touches the key. session_required ends the session in this tab,
  // and session_other_user tells the shell. user_inactive says that the
  // person who set this browser up is disabled or locked, and not whether
  // that person is the one signed in, so the session is renewed first: a
  // renewal that succeeds is somebody else's, and a refused one ends the
  // session. Without an answer the call fails as one that met an outage.
  const refused = async (e: unknown): Promise<unknown> => {
    const code = person && e instanceof ApproverError ? e.code : "";
    if (code === "session_required") lose((e as ApproverError).message, session);
    if (code !== "session_other_user" && code !== "user_inactive") return e;
    if (code === "user_inactive") {
      if (!sessionToken()) return signedOut();
      try {
        await refresh();
      } catch (why) {
        const { status } = why as ApiError;
        if (status === 401 || status === 403) return signedOut();
        return new ApproverError("HTTP 503", { status: 503, code: "service_unavailable" });
      }
    }
    d.onOtherUser();
    return new ApproverError(SET_UP_FOR_OTHER, { status: 403, code: "session_other_user" });
  };
  const latest = await d.stored().catch(() => "");
  if (latest && latest !== seen.get(d)) {
    seen.set(d, latest);
    d.token = latest;
  }
  const sent = d.token;
  let r = await send(sent);
  const code = r.status === 401 ? field(r.data, "code") : "";
  if (code === "token_expired" || code === "token_invalid") {
    const stored = await d.stored().catch(() => "");
    if (stored) seen.set(d, stored);
    if (stored && stored !== sent) d.token = stored;
    else await refreshToken(d).catch(async (e: unknown) => { throw await refused(e); });
    r = await send(d.token);
  }
  if (r.status === 401 && field(r.data, "code") === "device_revoked") {
    await d.onRevoked();
    throw new ApproverError("this browser's approver device was revoked. Set this browser up again to approve from it", { revoked: true, code: "device_revoked", status: 401 });
  }
  if (!r.ok) throw await refused(failure(r));
  return r.data as T;
}

// EnrollAnswer is the 201 of POST /v1/approver/enroll. With state pending
// the device waits until pending_until to be allowed on the person's phone,
// and until then every route of the queue answers it 403 device_pending. An
// answer without a state comes from an older strazad and means allowed.
export type EnrollAnswer = {
  approver_device_id: string;
  device_token: string;
  expires_in: number;
  project?: { id?: string; name?: string } | null;
  user?: { id?: string; username?: string } | null;
  webpush?: { vapid_public_key?: string } | null;
  state?: "allowed" | "pending";
  pending_until?: string;
};

// enrollDevice registers the generated key. Unauthenticated by contract:
// the one-time enrol token is the credential. A refusal without a reason
// keeps its bare status, which the page words itself.
export async function enrollDevice(body: unknown): Promise<EnrollAnswer> {
  const r = await http("POST", "/v1/approver/enroll", body);
  if (!r.ok) throw failure(r);
  return r.data as EnrollAnswer;
}

// selfUnenroll retires this device's own server row, best effort: the
// person's revoke must never be blocked by the network or a dead token, so
// every failure resolves false and the local teardown proceeds. An expired
// token gets the key-signed refresh and one retry, which is why the caller
// runs this before destroying the key. True means the row is gone.
export async function selfUnenroll(): Promise<boolean> {
  const d = device;
  if (!d) return false;
  try {
    let r = await http("DELETE", "/v1/approver/enrollment", undefined, d.token);
    if (r.status === 401 && field(r.data, "code") === "token_expired") {
      await refreshToken(d);
      r = await http("DELETE", "/v1/approver/enrollment", undefined, d.token);
    }
    if (r.status === 401 && field(r.data, "code") === "device_revoked") return true;
    return r.status === 204;
  } catch {
    return false;
  }
}

// dropDevice asks Straza to forget a device that this browser enrolled and
// does not keep, with that device's own token. It is best effort: a device
// that stays is listed under Devices.
export async function dropDevice(token: string): Promise<void> {
  await http("DELETE", "/v1/approver/enrollment", undefined, token).catch(() => undefined);
}

export type PendingScope = "decidable" | "mine";

export const pending = <T,>(scope: PendingScope) => approver<T[]>("GET", "/v1/approver/pending?scope=" + encodeURIComponent(scope), undefined, true);
export const history = <T,>(cursor: string) =>
  approver<{ items: T[]; next_cursor: string }>("GET", "/v1/approver/history" + (cursor ? "?cursor=" + encodeURIComponent(cursor) : ""), undefined, true);

// DecideBody is the signed decision: the id, the verdict, the challenge the
// row carried, the signature over the canonical message and its clock.
export type DecideBody = { request_id: string; verdict: "approve" | "deny"; challenge: string; signature: string; ts: number; reason?: string };

// decide posts a signed decision and asks for a fresh device token, which
// the signature does not cover. A fresh token in the answer is put into use
// as a renewed one is, before the answer returns. An answer without one
// keeps the token this tab holds. strazad has recorded the decision by the
// time it answers, so a fresh token the record cannot take stays in use in
// this tab, and the decision still returns as made.
export async function decide<T>(body: DecideBody): Promise<T> {
  const d = device;
  const answer = await approver<T>("POST", "/v1/approver/decide", { ...body, renew_token: true }, true);
  const token = field(answer, "device_token");
  if (d && token) await adopt(d, token, answer).catch(() => undefined);
  return answer;
}

// The push route is one row per device and kind: registering is a PUT that
// replaces the device's earlier route of that kind, and removing takes the
// same body back.
export const pushRegister = (body: unknown) => approver<unknown>("PUT", "/v1/approver/push", body);
export const pushRemove = (body: unknown) => approver<unknown>("DELETE", "/v1/approver/push", body);
