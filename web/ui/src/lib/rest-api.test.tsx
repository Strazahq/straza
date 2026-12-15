import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { OPENAPI_MAX_BYTES, importOpenAPI } from "./rest-api";
import { OPENAPI_TOO_LARGE } from "./rest-words";
import { INVOICES } from "@/test/rest-fixture";

// importOpenAPI hands one OpenAPI file to strazad's import route and
// answers what the route reads from it, or throws the route's refusal.

vi.mock("./session", () => ({ token: () => "tok", lose: vi.fn() }));

type Sent = { url: string; method: string; headers: Record<string, string>; body: unknown };
let sent: Sent[] = [];
let answer: { status: number; body: unknown; headers: Record<string, string> };

beforeEach(() => {
  sent = [];
  answer = { status: 200, body: INVOICES, headers: {} };
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init: RequestInit) => {
    sent.push({ url: String(input), method: String(init.method), headers: init.headers as Record<string, string>, body: init.body });
    return new Response(JSON.stringify(answer.body), { status: answer.status, headers: { "Content-Type": "application/json", ...answer.headers } });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

const bytes = (...parts: (string | number[])[]) => {
  const out: number[] = [];
  for (const p of parts) out.push(...(typeof p === "string" ? new TextEncoder().encode(p) : p));
  return new Uint8Array(out).buffer;
};

describe("the read of an OpenAPI file", () => {
  it("posts a file typed as text unchanged under the server name, and answers the route's answer", async () => {
    const file = "openapi: 3.0.3\r\ninfo: {title: Invoicely, version: '2.4'}\r\n";
    expect(await importOpenAPI("invoices", file)).toEqual(INVOICES);
    expect(sent).toHaveLength(1);
    expect(sent[0].url).toBe("/v1/admin/apps/import/openapi?name=invoices");
    expect(sent[0].method).toBe("POST");
    expect(sent[0].body).toBe(file);
    expect(sent[0].headers.Authorization).toBe("Bearer tok");
  });

  it.each<[string, string, string]>([
    ["no name, for the route to take it from the title", "", "/v1/admin/apps/import/openapi?name="],
    ["a name with characters a query must escape", "a&b=c", "/v1/admin/apps/import/openapi?name=a%26b%3Dc"],
  ])("puts %s in the query", async (_case, name, url) => {
    await importOpenAPI(name, "{}");
    expect(sent[0].url).toBe(url);
  });

  it.each<[string, ArrayBuffer]>([
    ["a JSON file with a byte order mark", bytes([0xef, 0xbb, 0xbf], '{"openapi":"3.1.0"}')],
    ["a YAML file with letters outside ASCII and CR LF line ends", bytes("info:\r\n  title: Fakturačné API, účty\r\n")],
    ["a YAML file with a byte that is not UTF-8", bytes("info:\n  title: Caf", [0xe9], "\n", [0xff, 0xfe])],
    ["a file in UTF-16 with its byte order mark", bytes([0xff, 0xfe, 0x6f, 0x00, 0x3a, 0x00])],
    ["an empty file", bytes()],
  ])("sends the bytes of %s as they are", async (_case, file) => {
    const before = [...new Uint8Array(file)];
    await importOpenAPI("invoices", file);
    const body = sent[0].body;
    expect(body).toBeInstanceOf(ArrayBuffer);
    expect([...new Uint8Array(body as ArrayBuffer)]).toEqual(before);
  });

  it.each<[string, string | ArrayBuffer, boolean]>([
    ["a file of 1 MiB", new ArrayBuffer(OPENAPI_MAX_BYTES), true],
    ["a file one byte over 1 MiB", new ArrayBuffer(OPENAPI_MAX_BYTES + 1), false],
    ["a text of 1 MiB in UTF-8", "é".repeat(OPENAPI_MAX_BYTES / 2), true],
    ["a text of fewer characters than 1 MiB and more bytes", "é".repeat(OPENAPI_MAX_BYTES / 2) + "x", false],
  ])("sends %s only when it fits", async (_case, file, fits) => {
    const got = await importOpenAPI("invoices", file).catch((e: unknown) => e);
    if (fits) {
      expect(sent).toHaveLength(1);
      return;
    }
    expect(sent).toEqual([]);
    expect(got).toBeInstanceOf(ApiError);
    expect((got as ApiError).status).toBe(413);
    expect((got as ApiError).message).toBe(OPENAPI_TOO_LARGE);
  });

  it.each<[number, string, Record<string, string>, number]>([
    [413, "this server reads a request body of at most 512 KiB (server.maxBodyBytes), and this file is larger. Convert it on your machine with strazactl apps import --openapi", {}, 0],
    [422, "the file is not valid YAML: yaml: line 3: did not find expected key", {}, 0],
    [429, "Straza: this file was not read, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds.", { "Retry-After": "2" }, 2],
  ])("throws the route's %i with its sentence as it is", async (status, sentence, headers, retry) => {
    answer = { status, body: { error: sentence }, headers };
    const got = (await importOpenAPI("invoices", "{}").catch((e: unknown) => e)) as ApiError;
    expect(got).toBeInstanceOf(ApiError);
    expect(got.status).toBe(status);
    expect(got.message).toBe(sentence);
    expect(got.retryAfter).toBe(retry);
  });

  it("waits 30 seconds for the route, which works for seconds on a large file", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", (_input: RequestInfo | URL, init: RequestInit) =>
      new Promise((_resolve, reject) => init.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")))),
    );
    let done: unknown = null;
    const read = importOpenAPI("invoices", "{}").catch((e: unknown) => (done = e));
    await vi.advanceTimersByTimeAsync(29999);
    expect(done).toBeNull();
    await vi.advanceTimersByTimeAsync(1);
    await read;
    expect(done).toBeInstanceOf(ApiError);
    expect((done as ApiError).unreachable).toBe(true);
  });
});
