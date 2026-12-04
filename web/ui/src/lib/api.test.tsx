import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, listAudit, listAuditPage } from "./api";

// listAuditPage reads the audit route listAudit reads and says whether the
// server cut the page short at its size bound, which it marks with the
// header X-Straza-Page-Cut: true.

vi.mock("./session", () => ({ token: () => "tok", lose: vi.fn() }));

const ROWS = [{ seq: 6, ce: "{}" }, { seq: 7, ce: "{}" }];

let sent: string[] = [];
let answer: { status: number; body: unknown; headers: Record<string, string> } = { status: 200, body: ROWS, headers: {} };

beforeEach(() => {
  sent = [];
  answer = { status: 200, body: ROWS, headers: {} };
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    sent.push(String(input));
    return new Response(JSON.stringify(answer.body), { status: answer.status, headers: { "Content-Type": "application/json", ...answer.headers } });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("the audit page read", () => {
  it.each<[string, Record<string, string>, boolean]>([
    ["a page the server cut", { "X-Straza-Page-Cut": "true" }, true],
    ["a page with no cut header", {}, false],
    ["a page whose cut header is not true", { "X-Straza-Page-Cut": "false" }, false],
    ["a page whose cut header is some other word", { "X-Straza-Page-Cut": "yes" }, false],
  ])("reads %s", async (_name, headers, cut) => {
    answer.headers = headers;
    expect(await listAuditPage("after=5&limit=10")).toEqual({ rows: ROWS, cut });
    expect(sent).toEqual(["/v1/admin/audit?after=5&limit=10"]);
  });

  it("throws the server's refusal and hands back no page", async () => {
    answer = { status: 403, body: { error: "your role does not include Audit" }, headers: { "X-Straza-Page-Cut": "true" } };
    const err = (await listAuditPage("limit=10").catch((e) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(403);
    expect(err.message).toBe("your role does not include Audit");
  });

  it("leaves listAudit answering the bare rows", async () => {
    answer.headers = { "X-Straza-Page-Cut": "true" };
    expect(await listAudit("after=5&limit=10")).toEqual(ROWS);
    expect(sent).toEqual(["/v1/admin/audit?after=5&limit=10"]);
  });
});
