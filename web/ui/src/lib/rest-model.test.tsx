import { describe, expect, it } from "vitest";
import type { ManifestDoc } from "./api";
import {
  NO_SELECTION, accessProblem, addressFrom, addressProblem, baseProblem, carried, credentialHeader, descriptionProblem, editHeaders, fromFile, headerProblem, headerProblems, headerRow, headerRows, keyChanges, keysOf,
  membersOf, nameProblem, newerRows, replaceTools, restHeaders, restRuntime, sameValue, storedRows, tickedTools, ticksProblem, toolProblems, toolsReady, twinNames, withEdit,
  withTick, withUpdate, type HeaderRow, type KeyChange, type Member, type RestBlock, type RestRows, type RestToolDoc, type Selection,
} from "./rest-model";
import {
  BASE_EMPTY, BASE_HTTPS, BASE_PARTS, DESCRIBE, HEADER_BAD, NAME_RULE, NAME_THE_HEADER, OVER_LIMIT, PICK_ONE, READ_OFF, HEADER_HOST, TYPE_AGAIN, VALUE_BAD, VALUE_MISSING,
  credentialTravels, headerFrames, headerOverrides, listedTwice, onlyStraza, otherMethod, servedTooLong, twinNamed,
} from "./rest-words";
import { FINISH, PLACE, RESERVE, UPLOAD, UPLOAD_KEY } from "@/test/address-fixture";
import { INVOICES, importTool } from "@/test/rest-fixture";

describe("the ticks of the Tools step", () => {
  it.each<[number, string]>([
    [0, PICK_ONE],
    [1, ""],
    [200, ""],
    [201, OVER_LIMIT],
  ])("with %i ticked answer %j", (n, want) => {
    expect(ticksProblem(n)).toBe(want);
  });
});

describe("a tool name", () => {
  const n61 = "a".repeat(61);
  it.each<[string, string, string, string]>([
    ["empty", "invoices", "", NAME_RULE],
    ["with a space", "invoices", "list invoices", NAME_RULE],
    ["with a slash", "invoices", "invoices/list", NAME_RULE],
    ["with a letter outside ASCII", "invoices", "naïve_list", NAME_RULE],
    ["with markup", "invoices", "<img src=x onerror=alert(1)>", NAME_RULE],
    ["of 62 characters", "a", "a".repeat(62), NAME_RULE],
    ["of letters, digits, _ . and -", "invoices", "Invoices.list_v2-all", ""],
    ["of 61 characters, served as 64", "a", n61, ""],
    ["of 61 characters, served as 65", "ab", n61, servedTooLong("ab__" + n61)],
    ["served as 65 under a longer server name", "invoices-and-payments-of-the-company", "payment_refund_partially_now", servedTooLong("invoices-and-payments-of-the-company__payment_refund_partially_now")],
  ])("%s answers its sentence", (_case, server, name, want) => {
    expect(nameProblem(name, server)).toBe(want);
  });

  it("names the real pair in the sentence of a served name over 64", () => {
    expect(nameProblem("payment_refund_" + "x".repeat(40), "invoices")).toBe(
      "invoices__payment_refund_" + "x".repeat(40) + " is longer than 64 characters with the server's name in front. Shorten the tool name.",
    );
  });
});

describe("a tool description", () => {
  it.each<[string, string, string]>([
    ["empty", "", DESCRIBE],
    ["only white space", "  \n\t", DESCRIBE],
    ["one sentence", "Lists the invoices.", ""],
    ["markup", "<img src=x onerror=alert(1)>", ""],
  ])("%s answers its sentence", (_case, text, want) => {
    expect(descriptionProblem(text)).toBe(want);
  });
});

describe("a tool's access", () => {
  it.each<[string, string, string]>([
    ["GET", "read", ""],
    ["POST", "read", ""],
    ["POST", "write", ""],
    ["PUT", "read", READ_OFF],
    ["PATCH", "read", READ_OFF],
    ["DELETE", "read", READ_OFF],
    ["PATCH", "write", ""],
    ["DELETE", "destructive", ""],
    ["PUT", "destructive", ""],
  ])("%s marked %s answers its sentence", (method, access, want) => {
    expect(accessProblem(method, access)).toBe(want);
  });
});

describe("the problems of one tool", () => {
  it("answers each field's sentence for the server it is served under", () => {
    const t: RestToolDoc = { name: "", access: "read", description: " ", request: { method: "DELETE", path: "/a" } };
    expect(toolProblems(t, "invoices", false)).toEqual({ name: NAME_RULE, description: DESCRIBE, access: READ_OFF });
  });
  it("answers nothing for a tool the server takes", () => {
    expect(toolProblems(INVOICES.tools[0].tool, "invoices", false)).toEqual({ name: "", description: "", access: "" });
  });
  it.each<[string, string, string, string]>([
    ["a good name", "invoices", "invoices_list", twinNamed("invoices_list")],
    ["a name the rule refuses", "invoices", "list invoices", NAME_RULE],
    ["a name served over 64", "x".repeat(50), "invoices_list", servedTooLong("x".repeat(50) + "__invoices_list")],
  ])("answers, for a tool that shares %s with another ticked tool, one sentence under the name", (_case, server, name, want) => {
    expect(toolProblems({ ...INVOICES.tools[0].tool, name }, server, true).name).toBe(want);
  });
});

describe("the base address", () => {
  it.each<[string, string]>([
    ["", BASE_EMPTY],
    ["https://api.example.com/v2", ""],
    ["HTTPS://API.example.com", ""],
    ["https://api.example.com:8443/v2/", ""],
    ["http://api.example.com", BASE_HTTPS],
    ["ftp://api.example.com", BASE_HTTPS],
    ["api.example.com/v2", BASE_HTTPS],
    ["http://localhost:8080/v1", ""],
    ["http://LOCALHOST/v1", ""],
    ["http://127.0.0.1", ""],
    ["http://[::1]:9000/api", ""],
    // The server's loopback is every dotted address of 127.0.0.0/8, and only
    // that form of it.
    ["http://127.0.0.2:8080", ""],
    ["http://127.0.0.01", BASE_HTTPS],
    ["http://127.1", BASE_HTTPS],
    ["http://128.0.0.1", BASE_HTTPS],
    ["http://[0:0:0:0:0:0:0:1]", BASE_HTTPS],
    ["http://localhost.example.com", BASE_HTTPS],
    ["http://localhost@api.example.com", BASE_HTTPS],
    ["http://api.example.com@localhost", BASE_PARTS],
    ["https://user:secret@api.example.com", BASE_PARTS],
    ["https://@api.example.com", BASE_PARTS],
    ["https://api.example.com/v2?key=1", BASE_PARTS],
    ["https://api.example.com/v2?", BASE_PARTS],
    ["https://api.example.com/v2#top", BASE_PARTS],
    ["https://api.example.com#", BASE_PARTS],
    // An https address the server does not take as absolute is left to its
    // verdict, because none of the three sentences says what is wrong.
    ["https://", ""],
    ["https:api.example.com", ""],
  ])("%j answers its sentence", (url, want) => {
    expect(baseProblem(url)).toBe(want);
  });
});

describe("the header the credential travels in", () => {
  it.each<[string, string, string]>([
    ["empty", "", "Name the header the secret travels in."],
    ["only white space", "   ", "Name the header the secret travels in."],
    ["a plain name", "X-Api-Key", ""],
    ["a name with white space around it", " X-Api-Key ", ""],
    ["every character a name may hold", "!#$%&'*+-.^_`|~09AZaz", ""],
    ["64 characters", "X".repeat(64), ""],
    ["65 characters", "X".repeat(65), HEADER_BAD],
    ["a space inside", "X Api Key", HEADER_BAD],
    ["a colon", "X-Api-Key:", HEADER_BAD],
    ["a letter outside ASCII", "X-Schlüssel", HEADER_BAD],
    ["markup", "<b>", HEADER_BAD],
    // The secret may travel in the three credential headers.
    ["Authorization", "Authorization", ""],
    ["Proxy-Authorization", "proxy-authorization", ""],
    ["Cookie", "Cookie", ""],
    ["Host", "Host", "Straza sets Host itself on every request. Name another header."],
    ["host in lower case", "host", HEADER_HOST],
    ["Content-Length", "Content-Length", "The secret cannot travel in Content-Length. That header shapes the request itself. Name another, such as Authorization."],
    ["content-type in lower case", "content-type", headerFrames("content-type")],
    ["Transfer-Encoding", "Transfer-Encoding", headerFrames("Transfer-Encoding")],
    ["Connection in upper case", "CONNECTION", headerFrames("CONNECTION")],
    ["Upgrade", "Upgrade", headerFrames("Upgrade")],
    ["TE", "TE", headerFrames("TE")],
    ["Trailer", "trailer", headerFrames("trailer")],
    ["a name that only starts like one Straza sets", "Content-Language", ""],
    ["X-HTTP-Method-Override", "X-HTTP-Method-Override", "X-HTTP-Method-Override can change what a request does. Name another header."],
    ["x-http-method in lower case", "x-http-method", headerOverrides("x-http-method")],
    ["X-Method-Override", "X-METHOD-OVERRIDE", headerOverrides("X-METHOD-OVERRIDE")],
  ])("%s answers its sentence", (_case, name, want) => {
    expect(headerProblem(name)).toBe(want);
  });
});

describe("the keys of the tools", () => {
  it("keys a tool by its method and path", () => {
    expect(keysOf(INVOICES.tools)).toEqual([
      "GET /invoices", "POST /invoices/search", "PATCH /invoices/{invoiceId}", "POST /invoices/{invoiceId}/remind", "DELETE /customers/{customerId}",
    ]);
  });
  it("tells apart two tools of one method and path", () => {
    const twins = [importTool("GET", "/a/{x}", "a_x", "One."), importTool("GET", "/a/{x}", "a_plus_x", "Two.")];
    const keys = keysOf(twins);
    expect(keys[0]).toBe("GET /a/{x}");
    expect(new Set(keys).size).toBe(2);
  });
});

describe("the selection", () => {
  const keys = keysOf(INVOICES.tools);

  it("opens with nothing ticked", () => {
    expect(tickedTools(INVOICES.tools, NO_SELECTION)).toEqual([]);
  });

  it("ticks and unticks one tool", () => {
    const on = withTick(NO_SELECTION, keys[1], true);
    expect(tickedTools(INVOICES.tools, on).map((t) => t.name)).toEqual(["invoices_search"]);
    expect(tickedTools(INVOICES.tools, withTick(on, keys[1], false))).toEqual([]);
    expect(NO_SELECTION.ticked.size).toBe(0);
  });

  it("keeps the edits of each field apart", () => {
    let s = withTick(NO_SELECTION, keys[0], true);
    s = withEdit(s, keys[0], { name: "list" });
    s = withEdit(s, keys[0], { description: "Lists." });
    expect(s.edits.get(keys[0])).toEqual({ name: "list", description: "Lists." });
  });

  it("keeps ticks and edits for the operations a second read still holds", () => {
    let s = withTick(NO_SELECTION, keys[0], true);
    s = withTick(s, keys[4], true);
    s = withEdit(s, keys[0], { name: "list" });
    s = withEdit(s, keys[4], { access: "write" });
    // A newer file renames invoices_list, adds an operation and drops
    // DELETE /customers/{customerId}.
    const newer = [importTool("GET", "/invoices", "list_invoices", "Lists invoices."), importTool("GET", "/payments", "payments_list", "Lists payments.")];
    const kept = carried(s, keysOf(newer));
    expect([...kept.ticked]).toEqual(["GET /invoices"]);
    expect([...kept.edits.keys()]).toEqual(["GET /invoices"]);
    expect(tickedTools(newer, kept)).toEqual([{ name: "list", access: "read", description: "Lists invoices.", request: { method: "GET", path: "/invoices" } }]);
  });
});

describe("the tools that go out", () => {
  const keys = keysOf(INVOICES.tools);

  it("sends each ticked tool as it came, with only name, description and access replaced", () => {
    const future = importTool("POST", "/invoices/{id}/send", "invoice_send", "Sends one invoice.", {
      request: { method: "POST", path: "/invoices/{id}/send", encoding: "form", later: true },
      params: { id: { in: "path", type: "string", required: true, slashes: false, later: { x: 1 } } },
      body: { type: "object", properties: { note: { type: "string" } } },
      responseHeaders: ["X-Request-Id"],
      maxResponseBytes: 2048,
      laterMember: ["kept"],
    });
    let s = withTick(NO_SELECTION, keysOf([future])[0], true);
    s = withEdit(s, "POST /invoices/{id}/send", { name: "send", description: "Sends it.", access: "destructive" });
    expect(tickedTools([future], s)).toEqual([{ ...future.tool, name: "send", description: "Sends it.", access: "destructive" }]);
    expect(future.tool.name).toBe("invoice_send");
  });

  it("sends them in the order of the answer, whatever the order of the ticks", () => {
    let s = withTick(NO_SELECTION, keys[4], true);
    s = withTick(s, keys[0], true);
    expect(tickedTools(INVOICES.tools, s).map((t) => t.name)).toEqual(["invoices_list", "customer_delete"]);
  });

  it.each<[string, { name: string; value: string }[] | undefined, object]>([
    ["no headers member for no header", undefined, { baseUrl: "https://api.invoicely.example/v2", tools: [INVOICES.tools[0].tool] }],
    ["no headers member for an empty list", [], { baseUrl: "https://api.invoicely.example/v2", tools: [INVOICES.tools[0].tool] }],
    ["the headers in the order given", [{ name: "Notion-Version", value: "2022-06-28" }, { name: "Accept-Version", value: "2" }],
      { baseUrl: "https://api.invoicely.example/v2", headers: [{ name: "Notion-Version", value: "2022-06-28" }, { name: "Accept-Version", value: "2" }], tools: [INVOICES.tools[0].tool] }],
  ])("builds the runtime block of kind rest with %s", (_case, headers, rest) => {
    const s = withTick(NO_SELECTION, keys[0], true);
    const out = restRuntime("https://api.invoicely.example/v2", tickedTools(INVOICES.tools, s), headers);
    expect(out).toEqual({ kind: "rest", rest });
    expect(Object.hasOwn(out.rest, "headers")).toBe(Object.hasOwn(rest, "headers"));
  });

  it("replaces only the tools of a stored block", () => {
    const stored: RestBlock = {
      baseUrl: "https://api.invoicely.example/v2",
      headers: [{ name: "Accept-Version", value: "2024-06-01" }],
      tools: [INVOICES.tools[4].tool],
      laterMember: { kept: true },
    };
    const s = withTick(NO_SELECTION, keys[1], true);
    expect(replaceTools(stored, tickedTools(INVOICES.tools, s))).toEqual({ ...stored, tools: [INVOICES.tools[1].tool] });
    expect(stored.tools).toEqual([INVOICES.tools[4].tool]);
  });
});

describe("whether the Tools step may go on", () => {
  const keys = keysOf(INVOICES.tools);
  it.each<[string, (s: typeof NO_SELECTION) => typeof NO_SELECTION, string, boolean]>([
    ["nothing ticked", (s) => s, "invoices", false],
    ["one good tool ticked", (s) => withTick(s, keys[0], true), "invoices", true],
    ["a ticked tool with no name", (s) => withEdit(withTick(s, keys[0], true), keys[0], { name: "" }), "invoices", false],
    ["an unticked tool with no name", (s) => withEdit(withTick(s, keys[1], true), keys[0], { name: "" }), "invoices", true],
    ["a ticked tool with no description", (s) => withEdit(withTick(s, keys[0], true), keys[0], { description: "" }), "invoices", false],
    ["a ticked PATCH marked read", (s) => withEdit(withTick(s, keys[2], true), keys[2], { access: "read" }), "invoices", false],
    ["a ticked tool served over 64 characters", (s) => withTick(s, keys[3], true), "x".repeat(42), false],
    ["two ticked tools of one name", (s) => withEdit(withTick(withTick(s, keys[0], true), keys[1], true), keys[1], { name: "invoices_list" }), "invoices", false],
    ["a ticked tool named like a tool not ticked", (s) => withEdit(withTick(s, keys[1], true), keys[1], { name: "invoices_list" }), "invoices", true],
  ])("%s", (_case, make, server, want) => {
    expect(toolsReady(INVOICES.tools, make(NO_SELECTION), server)).toBe(want);
  });

  it("refuses 201 ticked tools", () => {
    const many = Array.from({ length: 201 }, (_, i) => importTool("GET", "/t/" + i, "t_" + i, "Reads " + i + "."));
    const all = keysOf(many).reduce((s, k) => withTick(s, k, true), NO_SELECTION);
    expect(toolsReady(many, all, "invoices")).toBe(false);
    expect(toolsReady(many.slice(0, 200), carried(all, keysOf(many.slice(0, 200))), "invoices")).toBe(true);
  });
});

describe("the names two ticked tools share", () => {
  const keys = keysOf(INVOICES.tools);
  it.each<[string, (s: typeof NO_SELECTION) => typeof NO_SELECTION, string[]]>([
    ["none, with nothing ticked", (s) => s, []],
    ["none, with names apart", (s) => withTick(withTick(s, keys[0], true), keys[1], true), []],
    ["the name an edit gives a second tool", (s) => withEdit(withTick(withTick(s, keys[0], true), keys[1], true), keys[1], { name: "invoices_list" }), ["invoices_list"]],
    ["none, when the other tool is not ticked", (s) => withEdit(withTick(s, keys[1], true), keys[1], { name: "invoices_list" }), []],
    ["a name that differs only in case is another name", (s) => withEdit(withTick(withTick(s, keys[0], true), keys[1], true), keys[1], { name: "Invoices_List" }), []],
  ])("are %s", (_case, make, want) => {
    expect([...twinNames(INVOICES.tools, make(NO_SELECTION))]).toEqual(want);
  });
});

describe("the parameters and body members of a tool", () => {
  const tool: RestToolDoc = {
    name: "invoice_send",
    access: "write",
    description: "Sends one invoice.",
    request: { method: "POST", path: "/invoices/{id}/send", encoding: "json" },
    params: {
      id: { in: "path", type: "string", required: true, description: "The invoice's id." },
      cc: { in: "query", name: "copy_to", type: "string" },
      "X-Trace": { in: "header", type: "string", required: false, description: "" },
    },
    body: {
      type: "object",
      required: ["message"],
      properties: { message: { type: "string", description: "A note above the invoice." }, attach: { type: "boolean" }, anything: true },
      additionalProperties: false,
    },
  };

  it("lists each parameter by its key, then each member of an object body, with where it travels", () => {
    expect(membersOf(tool)).toEqual<Member[]>([
      { place: "params", name: "id", where: "path", required: true, description: "The invoice's id." },
      { place: "params", name: "cc", where: "query", required: false, description: "" },
      { place: "params", name: "X-Trace", where: "header", required: false, description: "" },
      { place: "body", name: "message", where: "body", required: true, description: "A note above the invoice." },
      { place: "body", name: "attach", where: "body", required: false, description: "" },
      // A member whose schema is not a mapping has no place for a description.
      { place: "body", name: "anything", where: "body", required: false, description: null },
    ]);
  });

  it.each<[string, Partial<RestToolDoc>, Member[]]>([
    ["a tool with no parameters and no body", {}, []],
    ["a body of type array, whose items have no name", { body: { type: "array", items: { type: "string" } } }, []],
    ["a body without properties", { body: { type: "object" } }, []],
    ["a body that is one text", { body: { type: "string" } }, []],
  ])("lists none for %s", (_case, more, want) => {
    expect(membersOf({ name: "t", access: "write", description: "T.", request: { method: "POST", path: "/t" }, ...more })).toEqual(want);
  });

  it("lists the limits of the files a member takes, and a body that is one file as the member body", () => {
    const mark = { types: ["image/png"], maxBytes: 5 };
    const file = { type: "string", "x-straza-file": mark };
    const of = (body: Record<string, unknown>) => membersOf({ ...tool, params: undefined, body }).map((m) => [m.name, m.required, m.description, m.files]);
    expect(of({ type: "object", required: ["a"], properties: { a: file, rows: { type: "array", items: { type: "object", properties: { b: file } } }, note: { type: "string" } } }))
      .toEqual([["a", true, "", [mark]], ["rows", false, "", [mark]], ["note", false, "", undefined]]);
    expect(of({ ...file, description: "The logo." })).toEqual([["body", true, "The logo.", [mark]]]);
  });

  it("keeps the description of a body that is one file when a newer file changes its limits", () => {
    const whole = (maxBytes: number, description: string): RestToolDoc => ({ ...tool, body: { type: "string", description, "x-straza-file": { types: ["image/png"], maxBytes } } });
    expect(fromFile(whole(5, "Mine."), whole(9, "Theirs.")).tool.body).toEqual({ type: "string", description: "Mine.", "x-straza-file": { types: ["image/png"], maxBytes: 9 } });
    const form: RestToolDoc = { ...tool, params: undefined, body: { type: "object", properties: { pic: { type: "string", "x-straza-file": { types: ["image/png"], maxBytes: 9 } } } } };
    expect(keyChanges({ ...whole(5, "Mine."), params: undefined }, form)).toEqual<KeyChange[]>([
      { place: "body", name: "pic", where: "body", change: "added", fixed: [], files: [{ types: ["image/png"], maxBytes: 9 }] },
      { place: "body", name: "body", where: "body", change: "removed", fixed: [], files: [{ types: ["image/png"], maxBytes: 5 }] },
    ]);
  });

  it("writes an edited description where the manifest holds it, and keeps every other member", () => {
    const item = { tool, tags: [], notes: [] };
    const key = keysOf([item])[0];
    let s = withTick(NO_SELECTION, key, true);
    s = withEdit(s, key, { params: { id: "Which invoice." } });
    s = withEdit(s, key, { params: { "X-Trace": "A trace id." }, body: { message: "Shown above the invoice." } });
    s = withEdit(s, key, { body: { attach: "Attach the PDF." } });
    const [out] = tickedTools([item], s);
    expect(out.params).toEqual({
      id: { in: "path", type: "string", required: true, description: "Which invoice." },
      cc: { in: "query", name: "copy_to", type: "string" },
      "X-Trace": { in: "header", type: "string", required: false, description: "A trace id." },
    });
    expect(out.body).toEqual({
      type: "object",
      required: ["message"],
      properties: { message: { type: "string", description: "Shown above the invoice." }, attach: { type: "boolean", description: "Attach the PDF." }, anything: true },
      additionalProperties: false,
    });
    expect(tool.params?.id.description).toBe("The invoice's id.");
    expect((tool.body?.properties as Record<string, { description?: string }>).message.description).toBe("A note above the invoice.");
  });

  it.each<[string, Record<string, string>, Record<string, string>]>([
    ["a parameter a newer file no longer holds", { gone: "Gone." }, {}],
    ["a body member with no place for a description", {}, { anything: "Anything." }],
    ["a body member a newer file no longer holds", {}, { gone: "Gone." }],
  ])("leaves the tool as it came for an edit of %s", (_case, params, body) => {
    const item = { tool, tags: [], notes: [] };
    const key = keysOf([item])[0];
    const s = withEdit(withTick(NO_SELECTION, key, true), key, { params, body });
    expect(tickedTools([item], s)).toEqual([tool]);
  });

  it("keeps parameters named like members of every object as parameters", () => {
    const odd: RestToolDoc = {
      name: "odd", access: "read", description: "Odd.", request: { method: "GET", path: "/odd" },
      params: JSON.parse('{"__proto__": {"in": "query", "type": "string"}, "constructor": {"in": "query", "type": "string"}}'),
    };
    const item = { tool: odd, tags: [], notes: [] };
    const key = keysOf([item])[0];
    const s = withEdit(withTick(NO_SELECTION, key, true), key, { params: JSON.parse('{"__proto__": "A.", "constructor": "B."}') });
    const [out] = tickedTools([item], s);
    expect(Object.keys(out.params as object)).toEqual(["__proto__", "constructor"]);
    expect(JSON.stringify(out.params)).toBe('{"__proto__":{"in":"query","type":"string","description":"A."},"constructor":{"in":"query","type":"string","description":"B."}}');
    expect(Object.getPrototypeOf(out.params)).toBe(Object.prototype);
    expect(membersOf(odd).map((m) => m.name)).toEqual(["__proto__", "constructor"]);
  });
});

// The Change tools sheet of a published REST API server lists the stored
// tools, every one ticked. A newer file adds only the operations whose
// method and path no stored tool has, unticked, after the stored tools. A
// stored tool stays exactly as stored, and one the file does not hold is
// marked with the chip.
describe("the rows of a stored server's Change tools sheet", () => {
  const STORED: RestToolDoc[] = [
    { name: "list", access: "read", description: "Lists the invoices.", request: { method: "GET", path: "/invoices" },
      params: { status: { in: "query", type: "string", fixed: "open", description: "Only invoices in this state." } },
      responseHeaders: ["X-Total-Count"], maxResponseBytes: 65536, futureMember: { kept: true } },
    { name: "send", access: "destructive", description: "Sends one invoice by mail.", request: { method: "POST", path: "/invoices/{id}/send" },
      params: { id: { in: "path", type: "string", required: true, description: "Which invoice." } },
      body: { type: "object", properties: { note: { type: "string", description: "Shown above it." } } } },
    { name: "remove", access: "destructive", description: "Removes one customer.", request: { method: "DELETE", path: "/customers/{id}" } },
  ];
  const FILE = [
    importTool("GET", "/invoices", "invoices_list", "Lists the invoices of one customer, newest first.", {
      params: { status: { in: "query", type: "string", enum: ["open", "paid"] } }, tags: ["Invoices"], notes: ["name-shortened"],
    }),
    importTool("GET", "/payments", "payments_list", "Lists the payments.", { tags: ["Payments"] }),
    importTool("POST", "/invoices/{id}/send", "invoice_send", "Sends one finalized invoice.", { tags: ["Invoices"] }),
    importTool("GET", "/reports", "reports_get", "Reads a report.", { tags: ["Reports"] }),
  ];
  const keysOfRows = (r: RestRows) => keysOf(r.tools);

  it("lists the stored tools in the document's order, every one ticked and unedited", () => {
    const r = storedRows(STORED);
    expect(r.tools.map((t) => t.tool)).toEqual(STORED);
    expect(r.tools.every((t) => t.tags.length === 0 && t.notes.length === 0)).toBe(true);
    expect([...r.selection.ticked]).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]);
    expect(r.selection.edits.size).toBe(0);
    expect(r.notInFile.size).toBe(0);
    expect(tickedTools(r.tools, r.selection)).toEqual(STORED);
  });

  it("lists the stored tools as stored, then the file's new operations in the file's order", () => {
    const r = newerRows(STORED, FILE, storedRows(STORED));
    expect(keysOfRows(r)).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}", "GET /payments", "GET /reports"]);
    expect(r.tools.slice(0, 3).map((t) => t.tool)).toEqual(STORED);
    expect(r.tools.slice(0, 3).every((t) => t.tags.length === 0 && t.notes.length === 0)).toBe(true);
    expect(r.tools.slice(3)).toEqual([FILE[1], FILE[3]]);
  });

  it.each<[string, (r: RestRows) => unknown, unknown]>([
    ["every stored tool ticked", (r) => ["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"].map((k) => r.selection.ticked.has(k)), [true, true, true]],
    ["every new operation unticked", (r) => ["GET /payments", "GET /reports"].map((k) => r.selection.ticked.has(k)), [false, false]],
    ["the chip on the stored tool the file does not hold, and on no other row", (r) => [...r.notInFile], ["DELETE /customers/{id}"]],
    ["the stored tools going out member for member as stored", (r) => tickedTools(r.tools, r.selection), STORED],
  ])("answers %s after a read", (_case, read, want) => {
    expect(read(newerRows(STORED, FILE, storedRows(STORED)))).toEqual(want);
  });

  it("keeps a stored tool the admin unticked unticked, and its edits, across a read", () => {
    let was = storedRows(STORED);
    was = { ...was, selection: withEdit(withTick(was.selection, "DELETE /customers/{id}", false), "GET /invoices", { description: "Lists them." }) };
    const r = newerRows(STORED, FILE, was);
    expect(r.selection.ticked.has("DELETE /customers/{id}")).toBe(false);
    expect(tickedTools(r.tools, r.selection)).toEqual([{ ...STORED[0], description: "Lists them." }, STORED[1]]);
  });

  it("keeps a new operation the admin ticked from an earlier file when a later file still holds it, and drops one it does not", () => {
    const first = newerRows(STORED, FILE, storedRows(STORED));
    const ticked = { ...first, selection: withEdit(withTick(first.selection, "GET /payments", true), "GET /payments", { name: "payments" }) };
    const later = newerRows(STORED, [FILE[1], FILE[0]], ticked);
    expect(keysOfRows(later)).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}", "GET /payments"]);
    expect(later.selection.ticked.has("GET /payments")).toBe(true);
    expect(later.selection.edits.get("GET /payments")).toEqual({ name: "payments" });
    expect([...later.notInFile]).toEqual(["POST /invoices/{id}/send", "DELETE /customers/{id}"]);
    const without = newerRows(STORED, [FILE[0]], ticked);
    expect(keysOfRows(without)).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]);
    expect(tickedTools(without.tools, without.selection)).toEqual(STORED);
  });

  it("adds no operation of a method and path two stored tools share, and keeps both stored tools", () => {
    const twins: RestToolDoc[] = [
      { name: "a_one", access: "read", description: "One.", request: { method: "GET", path: "/a" } },
      { name: "a_two", access: "read", description: "Two.", request: { method: "GET", path: "/a" } },
    ];
    const r = newerRows(twins, [importTool("GET", "/a", "a", "A."), importTool("GET", "/a", "b", "B."), importTool("GET", "/b", "b", "B.")], storedRows(twins));
    expect(r.tools.map((t) => t.tool.name)).toEqual(["a_one", "a_two", "b"]);
    expect(r.notInFile.size).toBe(0);
    expect(tickedTools(r.tools, r.selection)).toEqual(twins);
  });

  it("marks every stored tool for a file that holds none of them", () => {
    const r = newerRows(STORED, [FILE[1]], storedRows(STORED));
    expect([...r.notInFile]).toEqual(["GET /invoices", "POST /invoices/{id}/send", "DELETE /customers/{id}"]);
    expect(tickedTools(r.tools, r.selection)).toEqual(STORED);
  });
});

// A tool that sends a file to an address names in request.address.from the
// tools whose answers hold it. The table cannot make one, and keeps one it
// finds member for member.
describe("a tool that sends a file to an address", () => {
  const STORED = [RESERVE, UPLOAD, FINISH];
  const was = storedRows(STORED);
  const RESERVE_KEY = "POST /v1/appAssetLibraryImages";
  const edited = (change: (s: Selection) => Selection, r: RestRows = was) => ({ ...r, selection: change(r.selection) });
  const from = (r: RestRows) => tickedTools(r.tools, r.selection).find((t) => t.request.address)?.request.address?.from;
  const says = (r: RestRows) => addressProblem(addressFrom(UPLOAD, r.tools, r.selection));

  it("has a key of its method and hosts, and one of its own for a second tool of the same", () => {
    expect(keysOf(storedRows([UPLOAD, { ...UPLOAD, name: "upload_again" }, RESERVE]).tools)).toEqual([UPLOAD_KEY, UPLOAD_KEY + " #2", RESERVE_KEY]);
  });

  it.each<[string, RestRows]>([
    ["no edit", was],
    ["another tool edited", edited((s) => withEdit(s, "PATCH /v1/appAssetLibraryImages/{id}", { name: "done", description: "Done." }))],
    ["a file read again", newerRows(STORED, [importTool("POST", "/v1/appAssetLibraryImages", "images_create", "Creates one.", { request: RESERVE.request, body: RESERVE.body }), importTool("PUT", "/v1/other", "upload_send", "Other.")], was)],
  ])("goes out member for member as stored after %s", (_case, r) => {
    expect(tickedTools(r.tools, r.selection)[1]).toEqual(UPLOAD);
    expect(toolsReady(r.tools, r.selection, "asc")).toBe(true);
  });

  it("changes in its name, description and access alone", () => {
    const r = edited((s) => withEdit(s, UPLOAD_KEY, { name: "picture_send", description: "Sends one picture.", access: "destructive" }));
    expect(tickedTools(r.tools, r.selection)).toEqual([RESERVE, { ...UPLOAD, name: "picture_send", description: "Sends one picture.", access: "destructive" }, FINISH]);
    expect(JSON.stringify(UPLOAD)).toBe(JSON.stringify(STORED[1]));
  });

  // Each case is what the admin did to the rows, the tools the address
  // comes from in the document that goes out, and the sentence of the row.
  const FILE = [importTool("POST", "/v2/images", "asset_image_reserve", "Reserves an upload."), importTool("GET", "/v1/apps", "apps_list", "Lists the apps.")];
  const read = newerRows(STORED, FILE, was);
  const twoFrom: RestToolDoc = { ...UPLOAD, request: { ...UPLOAD.request, address: { hosts: ["*.blobstore.apple.com"], from: { asset_image_reserve: PLACE, asset_image_finish: "data.url" } } } };
  const NOT_TICKED = (name: string) => "Takes its address from " + name + ", which is not ticked.";
  const CASES: [string, RestRows, Record<string, string>, string][] = [
    ["the tool renamed", edited((s) => withEdit(s, RESERVE_KEY, { name: "image_reserve" })), { image_reserve: PLACE }, ""],
    ["the tool renamed and named back", edited((s) => withEdit(withEdit(s, RESERVE_KEY, { name: "x" }), RESERVE_KEY, { name: "asset_image_reserve" })), { asset_image_reserve: PLACE }, ""],
    ["two tools that trade their names", edited((s) => withEdit(withEdit(s, RESERVE_KEY, { name: "asset_image_finish" }), "PATCH /v1/appAssetLibraryImages/{id}", { name: "asset_image_reserve" })), { asset_image_finish: PLACE }, ""],
    ["the tool unticked", edited((s) => withTick(s, RESERVE_KEY, false)), { asset_image_reserve: PLACE }, NOT_TICKED("asset_image_reserve")],
    ["the tool renamed and unticked", edited((s) => withTick(withEdit(s, RESERVE_KEY, { name: "image_reserve" }), RESERVE_KEY, false)), { image_reserve: PLACE }, NOT_TICKED("image_reserve")],
    ["the tool unticked with its name emptied", edited((s) => withTick(withEdit(s, RESERVE_KEY, { name: "" }), RESERVE_KEY, false)), { asset_image_reserve: PLACE }, NOT_TICKED("asset_image_reserve")],
    // The file holds the operation under a new path and the same name.
    ["the file's tool of that name ticked in its place", edited((s) => withTick(withTick(s, RESERVE_KEY, false), "POST /v2/images", true), read), { asset_image_reserve: PLACE }, ""],
    ["a tool of another name ticked in its place", edited((s) => withTick(withTick(s, RESERVE_KEY, false), "GET /v1/apps", true), read), { asset_image_reserve: PLACE }, NOT_TICKED("asset_image_reserve")],
  ];
  it.each(CASES)("names the tools its address comes from, with %s", (_case, r, want, sentence) => {
    expect(from(r)).toEqual(want);
    expect(says(r)).toBe(sentence);
    expect(toolsReady(r.tools, r.selection, "asc")).toBe(sentence === "");
  });

  it("names the first of two tools that is not ticked, and takes a rename of either", () => {
    const rows = storedRows([RESERVE, twoFrom, FINISH]);
    const r = edited((s) => withTick(withEdit(s, RESERVE_KEY, { name: "reserve" }), "PATCH /v1/appAssetLibraryImages/{id}", false), rows);
    expect(from(r)).toEqual({ reserve: PLACE, asset_image_finish: "data.url" });
    expect(addressProblem(addressFrom(twoFrom, r.tools, r.selection))).toBe(NOT_TICKED("asset_image_finish"));
  });

  it("holds nothing back while the tool with the address is not ticked itself", () => {
    const r = edited((s) => withTick(withTick(s, UPLOAD_KEY, false), RESERVE_KEY, false));
    expect(toolsReady(r.tools, r.selection, "asc")).toBe(true);
  });
});

// typed answers rows as the admin types them, each a name and a value.
const typed = (...pairs: [string, string][]): HeaderRow[] => pairs.map(([name, value]) => ({ ...headerRow(), name, value }));
// says answers the sentence under each row, "" for none.
const says = (rows: HeaderRow[], credential = "") => headerProblems(rows, credential).map((s) => (s ? s.text : ""));

// The fixed headers of a REST API server: each sentence the console says
// itself under a row, as strazad's runtime.rest.headers check refuses the
// same rows in internal/manager/manifest_rest.go.
describe("a fixed header", () => {
  const ONLY_STRAZA = ["Authorization", "proxy-authorization", "COOKIE", "Content-Length", "content-type", "Transfer-Encoding", "Connection", "Upgrade", "TE", "Trailer"];
  const OVERRIDES = ["X-HTTP-Method-Override", "x-http-method", "X-Method-Override"];
  type Case = [string, [string, string][], string, string[]];
  const rows: Case[] = [
    ["a name and a value", [["Notion-Version", "2022-06-28"]], "", [""]],
    ["a value with no name", [["", "2022-06-28"]], "", [NAME_THE_HEADER]],
    ["a name with a space", [["Notion Version", "2022-06-28"]], "", [HEADER_BAD]],
    ["a name with a letter outside ASCII", [["Nötion-Version", "1"]], "", [HEADER_BAD]],
    ["a name of 65 characters", [["X".repeat(65), "1"]], "", [HEADER_BAD]],
    ["a name of 64 characters", [["X".repeat(64), "1"]], "", [""]],
    ["a name with white space around it", [[" Notion-Version ", "1"]], "", [""]],
    ["Host in any case", [["HOST", "api.example.com"]], "", [HEADER_HOST]],
    ...ONLY_STRAZA.map((n): Case => [n, [[n, "1"]], "", [onlyStraza(n)]]),
    ...OVERRIDES.map((n): Case => [n, [[n, "DELETE"]], "", [otherMethod(n)]]),
    ["the header the credential travels in, in another case", [["x-api-key", "1"]], "X-Api-Key", [credentialTravels("x-api-key")]],
    ["Authorization when the credential travels in it", [["Authorization", "1"]], "Authorization", [onlyStraza("Authorization")]],
    ["a name twice, without regard to case", [["Accept-Version", "1"], ["accept-version", "2"]], "", ["", listedTwice("accept-version")]],
    ["a refused name twice", [["Cookie", "a"], ["cookie", "b"]], "", [onlyStraza("Cookie"), listedTwice("cookie")]],
    ["a name with no value", [["Notion-Version", ""]], "", [VALUE_MISSING]],
    ["a value of 1,024 characters", [["X-A", "v".repeat(1024)]], "", [""]],
    ["a value of 1,025 characters", [["X-A", "v".repeat(1025)]], "", [VALUE_BAD]],
    ["a value with a line break", [["X-A", "a\nb"]], "", [VALUE_BAD]],
    ["a value with a letter outside ASCII", [["X-A", "naïve"]], "", [VALUE_BAD]],
    ["a value with a delete character", [["X-A", "a\u007fb"]], "", [VALUE_BAD]],
    ["a value of a space, a tab and printable characters", [["X-A", " \t!~"]], "", [""]],
    ["a row with no name and no value", [["", ""]], "", [""]],
  ];
  it.each(rows)("%s answers its sentence", (_case, pairs, credential, want) => {
    expect(says(typed(...pairs), credential)).toEqual(want);
  });

  it.each<[string, [string, string], "name" | "value"]>([
    ["a name sentence", ["Cookie", "1"], "name"],
    ["a missing name", ["", "1"], "name"],
    ["a value sentence", ["X-A", ""], "value"],
    ["a bad value", ["X-A", "naïve"], "value"],
  ])("puts %s at its field", (_case, pair, field) => {
    expect(headerProblems(typed(pair), "")[0]?.field).toBe(field);
  });

  it("writes the rows in their order with the names trimmed, and leaves out a row with nothing typed", () => {
    expect(restHeaders(typed([" Notion-Version ", "2022-06-28"], ["", ""], ["Accept-Version", " 2 "]))).toEqual([
      { name: "Notion-Version", value: "2022-06-28" },
      { name: "Accept-Version", value: " 2 " },
    ]);
    expect(restHeaders([])).toEqual([]);
  });

  it("gives each row its own id", () => {
    const ids = [...headerRows([{ name: "A", value: "1" }, { name: "B", value: "2" }]), headerRow(), headerRow()].map((r) => r.id);
    expect(new Set(ids).size).toBe(4);
  });
});

// A stored value Straza answers as the mask shows as an empty field. The
// mask goes back as it came while the name stays and the field stays
// empty, because strazad puts the stored value back by the header's name.
describe("a fixed header whose stored value is hidden", () => {
  const STORED = [{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "[REDACTED]" }];
  const edit = (patch: Partial<HeaderRow>) => {
    const rows = headerRows(STORED);
    rows[1] = { ...rows[1], ...patch };
    return rows;
  };
  it("reads as an empty value, marked hidden, beside a plain value as stored", () => {
    expect(headerRows(STORED).map((r) => [r.name, r.value, r.hidden])).toEqual([["Accept-Version", "2024-10", ""], ["X-Tenant", "", "X-Tenant"]]);
  });

  it.each<[string, Partial<HeaderRow>, { name: string; value: string }, string]>([
    ["left as it is", {}, { name: "X-Tenant", value: "[REDACTED]" }, ""],
    ["given a new value", { value: "acme" }, { name: "X-Tenant", value: "acme" }, ""],
    ["renamed", { name: "X-Org" }, { name: "X-Org", value: "" }, TYPE_AGAIN],
    ["renamed in case only", { name: "x-tenant" }, { name: "x-tenant", value: "" }, TYPE_AGAIN],
    ["renamed and given a value", { name: "X-Org", value: "acme" }, { name: "X-Org", value: "acme" }, ""],
    ["renamed and named back", { name: " X-Tenant " }, { name: "X-Tenant", value: "[REDACTED]" }, ""],
    ["with its name emptied", { name: "" }, { name: "", value: "" }, NAME_THE_HEADER],
  ])("goes back %s", (_case, patch, want, sentence) => {
    const rows = edit(patch);
    expect(restHeaders(rows)).toEqual([STORED[0], want]);
    expect(says(rows)).toEqual(["", sentence]);
  });

  it("asks for the value again at the value field after a rename", () => {
    expect(headerProblems(edit({ name: "X-Org" }), "")[1]).toEqual({ text: TYPE_AGAIN, field: "value" });
  });
});

describe("the documents a fixed headers list writes", () => {
  const doc = (credential?: unknown, headers?: unknown) => ({
    apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "invoices" },
    straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.invoicely.example/v2", ...(headers ? { headers } : {}), tools: [], later: { kept: true } } }, ...(credential ? { credential } : {}) },
  }) as ManifestDoc;

  it.each<[string, unknown, string]>([
    ["a secret in a named header", { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } }, "X-Api-Key"],
    ["a bearer token", { kind: "token", agents: "own", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }, "Authorization"],
    ["a secret in a variable", { kind: "static", inject: { as: "env", name: "API_KEY", template: "{{secret}}" } }, ""],
    ["no credential", undefined, ""],
  ])("names the header the credential travels in for %s", (_case, credential, want) => {
    expect(credentialHeader(doc(credential))).toBe(want);
  });

  it.each<[string, unknown, { name: string; value: string }[], unknown]>([
    ["sets the headers of a block with none", undefined, [{ name: "Notion-Version", value: "2022-06-28" }], [{ name: "Notion-Version", value: "2022-06-28" }]],
    ["replaces the stored headers", [{ name: "A", value: "1" }], [{ name: "B", value: "2" }], [{ name: "B", value: "2" }]],
    ["writes no headers member for an empty list", [{ name: "A", value: "1" }], [], undefined],
  ])("%s and keeps every other member of the block", (_case, stored, headers, want) => {
    const before = doc(undefined, stored);
    const snapshot = JSON.stringify(before);
    const after = editHeaders(before, headers);
    const rest = after.straza?.runtime?.rest as RestBlock;
    expect(rest.headers).toEqual(want);
    expect(Object.hasOwn(rest, "headers")).toBe(want !== undefined);
    expect({ ...rest, headers: undefined }).toEqual({ ...(before.straza?.runtime?.rest as RestBlock), headers: undefined });
    expect(JSON.stringify(before)).toBe(snapshot);
  });
});

// A stored tool takes its request from a newer file: params and body from
// the file, everything else as stored, a fixed value kept where the file
// still carries its parameter, and every stored description kept.
describe("a stored tool updated from a newer file", () => {
  const STORED: RestToolDoc = {
    name: "send", access: "write", description: "Sends one invoice.", request: { method: "POST", path: "/invoices/{id}/send", encoding: "json" },
    params: {
      id: { in: "path", type: "string", required: true, description: "Which invoice." },
      lang: { in: "query", type: "string", fixed: "en", description: "Always English." },
      tenant: { in: "header", name: "X-Tenant", type: "string", fixed: "[REDACTED]" },
      mode: { in: "query", type: "string", fixed: "fast" },
      old: { in: "query", type: "string", fixed: "1" },
      page: { in: "query", type: "integer" },
      off: { in: "query", type: "boolean", fixed: false },
    },
    body: { type: "object", properties: { note: { type: "string", description: "Shown above it." }, gone: { type: "string" } } },
    responseHeaders: ["X-Request-Id"], maxResponseBytes: 4096, futureMember: { kept: true },
  };
  const FILE: RestToolDoc = {
    name: "invoice_send", access: "destructive", description: "Sends one finalized invoice.", request: { method: "POST", path: "/invoices/{id}/send", encoding: "form" },
    params: {
      id: { in: "path", type: "integer", required: true, description: "The invoice id." },
      lang: { in: "query", type: "string", enum: ["en", "de"] },
      tenant: { in: "header", name: "X-Tenant", type: "string" },
      mode: { in: "header", type: "string" },
      page: { in: "query", type: "integer", description: "The page." },
      off: { in: "query", type: "boolean" },
      cursor: { in: "query", type: "string", description: "Where the page starts." },
    },
    body: { type: "object", properties: { note: { type: "string", maxLength: 200, description: "A note." }, cc: { type: "string", description: "Copy to." } }, required: ["note"] },
    responseHeaders: ["Link"], maxResponseBytes: 9999, laterMember: 1,
  };
  const out = fromFile(STORED, FILE);
  const params = out.tool.params as Record<string, Record<string, unknown>>;

  it.each<[string, () => unknown, unknown]>([
    ["the stored name", () => out.tool.name, "send"],
    ["the stored description", () => out.tool.description, "Sends one invoice."],
    ["the stored access", () => out.tool.access, "write"],
    ["the file's request, its encoding included", () => out.tool.request, FILE.request],
    ["the stored response headers", () => out.tool.responseHeaders, ["X-Request-Id"]],
    ["the stored answer limit", () => out.tool.maxResponseBytes, 4096],
    ["a stored member this console does not know", () => out.tool.futureMember, { kept: true }],
    ["no member of the file that this console does not know", () => Object.hasOwn(out.tool, "laterMember"), false],
    ["the parameters in the file's order", () => Object.keys(params), ["id", "lang", "tenant", "mode", "page", "off", "cursor"]],
    ["a fixed value exactly as stored where the file has its parameter in the same place", () => params.lang, STORED.params?.lang],
    ["a masked fixed value in its place", () => params.tenant, STORED.params?.tenant],
    ["a fixed value of false as stored", () => params.off, STORED.params?.off],
    ["the file's entry with the stored description for a parameter both have", () => params.id, { in: "path", type: "integer", required: true, description: "Which invoice." }],
    ["the file's entry where the stored parameter has no description", () => params.page, FILE.params?.page],
    ["the file's entry for a fixed value the file has in another place", () => params.mode, FILE.params?.mode],
    ["a parameter only the file has as the file gives it", () => params.cursor, FILE.params?.cursor],
    ["the file's body with the stored description of each member both have", () => out.tool.body,
      { type: "object", properties: { note: { type: "string", maxLength: 200, description: "Shown above it." }, cc: { type: "string", description: "Copy to." } }, required: ["note"] }],
    ["the fixed values it drops, in the stored order", () => out.dropped, ["mode", "old"]],
  ])("answers %s", (_case, got, want) => {
    expect(got()).toEqual(want);
  });

  it("keeps the stored tool and the file's tool as they were", () => {
    expect(STORED.params?.id.type).toBe("string");
    expect((FILE.body?.properties as Record<string, { description?: string }>).note.description).toBe("A note.");
  });

  it.each<[string, Partial<RestToolDoc>, string[]]>([
    ["a file tool with no parameters drops them all and every fixed value", { params: undefined }, ["lang", "tenant", "mode", "old", "off"]],
    ["a file tool with no body drops the body", { body: undefined }, ["mode", "old"]],
  ])("%s", (_case, file, dropped) => {
    const f = { ...FILE, ...file };
    const o = fromFile(STORED, f);
    expect(Object.hasOwn(o.tool, "params")).toBe(f.params !== undefined);
    expect(Object.hasOwn(o.tool, "body")).toBe(f.body !== undefined);
    expect(o.dropped).toEqual(dropped);
  });

  it("adds the file's parameters and body to a stored tool that has none", () => {
    const bare: RestToolDoc = { name: "send", access: "write", description: "Sends.", request: { method: "POST", path: "/invoices/{id}/send" } };
    const o = fromFile(bare, FILE);
    expect(o.tool).toEqual({ ...bare, request: FILE.request, params: FILE.params, body: FILE.body });
    expect(o.dropped).toEqual([]);
  });

  it("answers a tool equal as values to the stored one when the file holds what is stored", () => {
    const o = fromFile(STORED, { ...STORED, name: "other", description: "Other.", params: STORED.params, body: STORED.body });
    expect(sameValue(STORED, o.tool)).toBe(true);
  });

  it("answers another tool when the file changes only the encoding", () => {
    const o = fromFile(STORED, { ...STORED, request: { ...STORED.request, encoding: "form" } });
    expect(o.tool.request).toEqual({ method: "POST", path: "/invoices/{id}/send", encoding: "form" });
    expect(sameValue(STORED, o.tool)).toBe(false);
  });
});

// A const an admin wrote into a body member stays, or is named when the
// file no longer has the member. A default is no fixed value.
describe("the body consts of a stored tool updated from a newer file", () => {
  const tool = (properties: Record<string, unknown>): RestToolDoc => ({
    name: "send", access: "write", description: "Sends.", request: { method: "POST", path: "/invoices/{id}/send", encoding: "json" },
    body: { type: "object", properties },
  });
  const KIND = { type: "string", const: "invoice", description: "Always an invoice." };
  const META = { type: "object", properties: { source: { type: "string", const: "straza" }, tags: { type: "array", items: [{ const: "a" }] } } };
  it.each<[string, Record<string, unknown>, Record<string, unknown>, Record<string, unknown>, string[]]>([
    ["a stored const the file lacks is kept as stored", { kind: KIND }, { kind: { type: "string", maxLength: 9 } }, { kind: KIND }, []],
    ["a const the file gives another value is kept as stored", { kind: KIND }, { kind: { type: "string", const: "receipt" } }, { kind: KIND }, []],
    ["a const equal in both follows the file, with the stored description", { kind: KIND }, { kind: { type: "string", const: "invoice", maxLength: 9 } },
      { kind: { type: "string", const: "invoice", maxLength: 9, description: "Always an invoice." } }, []],
    ["a nested const is kept through its top-level member", { meta: META },
      { meta: { type: "object", properties: { source: { type: "string" }, tags: { type: "array", items: [{ const: "a" }] }, extra: { type: "string" } } } }, { meta: META }, []],
    ["nested consts equal in both follow the file", { meta: META }, { meta: { ...META, required: ["source"] } }, { meta: { ...META, required: ["source"] } }, []],
    ["a member with a const that the file dropped is named", { kind: KIND, note: { type: "string" } }, { note: { type: "string" } }, { note: { type: "string" } }, ["kind"]],
    ["a member without a const that the file dropped is not named", { kind: KIND, note: { type: "string" } }, { kind: KIND }, { kind: KIND }, []],
    ["a changed default follows the file", { level: { type: "string", default: "low" } }, { level: { type: "string", default: "high" } }, { level: { type: "string", default: "high" } }, []],
    ["a const inside a default is no fixed value", { level: { type: "object", default: { const: 1 } } }, { level: { type: "object", default: { const: 2 } } },
      { level: { type: "object", default: { const: 2 } } }, []],
  ])("%s", (_case, stored, file, want, dropped) => {
    const o = fromFile(tool(stored), tool(file));
    expect(o.tool.body).toEqual({ type: "object", properties: want });
    expect(o.dropped).toEqual(dropped);
  });

  it("keeps a hidden const as stored where the file holds a value", () => {
    const hidden = { type: "string", const: "[REDACTED]" };
    expect(fromFile(tool({ token: hidden }), tool({ token: { type: "string", const: "a plain word" } })).tool.body).toEqual({ type: "object", properties: { token: hidden } });
  });

  it.each<[string, Partial<RestToolDoc>]>([
    ["a file tool with no body", { body: undefined }],
    ["a file body without members", { body: { type: "array", items: { type: "string" } } }],
  ])("names every member with a const for %s", (_case, file) => {
    expect(fromFile(tool({ kind: KIND, meta: META, note: { type: "string" } }), { ...tool({}), ...file }).dropped).toEqual(["kind", "meta"]);
  });

  it("names a dropped fixed parameter before a dropped body member", () => {
    const stored = { ...tool({ kind: KIND }), params: { lang: { in: "query", type: "string", fixed: "en" } } };
    expect(fromFile(stored, tool({})).dropped).toEqual(["lang", "kind"]);
  });
});

// A stored tool differs from the file when fromFile answers another
// document, compared as values without the order of keys. A stored text
// holding a mask equals whatever the file holds at that place.
describe("whether a stored value equals the file's", () => {
  it.each<[string, unknown, unknown, boolean]>([
    ["the same members in another order", { a: 1, b: { c: [1, "x"] } }, { b: { c: [1, "x"] }, a: 1 }, true],
    ["a member with no value and none", { a: 1, b: undefined }, { a: 1 }, true],
    ["another text", { a: "x" }, { a: "y" }, false],
    ["another number", { a: 1 }, { a: 2 }, false],
    ["a number and its text", { a: 1 }, { a: "1" }, false],
    ["a member more", { a: 1 }, { a: 1, b: 2 }, false],
    ["a member less", { a: 1, b: 2 }, { a: 1 }, false],
    ["a list in another order", ["a", "b"], ["b", "a"], false],
    ["a longer list", ["a"], ["a", "b"], false],
    ["a list and a mapping", [], {}, false],
    ["null and a mapping", null, {}, false],
    ["the mask and a text", { d: "[REDACTED]" }, { d: "a key" }, true],
    ["the mask and a number", { fixed: "[REDACTED]" }, { fixed: 42 }, true],
    ["a text holding the mask and another text", { d: "Send [REDACTED] here." }, { d: "Send abc here." }, true],
    ["an address with its query hidden", { d: "See https://docs.example/a?… first." }, { d: "See https://docs.example/a?v=2 first." }, true],
    ["an address with its fragment hidden", { d: "https://docs.example/a#…" }, { d: "https://docs.example/a#top" }, true],
    ["a stored text and a file text holding the mask", { d: "a key" }, { d: "[REDACTED]" }, false],
  ])("%s: %s", (_case, stored, file, want) => {
    expect(sameValue(stored, file)).toBe(want);
  });
});

// The keys a newer file adds to a stored tool or removes from it, as the
// detail row under the tool lists them: a key and the place it travels in
// together, so a parameter that moves is removed from one place and added
// in the other. A removed key carries the fixed values the stored tool
// holds for it.
describe("the keys a newer file adds or removes", () => {
  const tool = (params?: Record<string, Record<string, unknown>>, body?: Record<string, unknown>): RestToolDoc => ({
    name: "getItem", access: "read", description: "Reads one item.", request: { method: "GET", path: "/items/{id}" }, ...(params && { params }), ...(body && { body }),
  });
  const ID = { in: "path", type: "string", required: true };
  const added = (name: string, where: string, place: KeyChange["place"] = "params"): KeyChange => ({ place, name, where, change: "added", fixed: [] });
  const removed = (name: string, where: string, fixed: unknown[] = [], place: KeyChange["place"] = "params"): KeyChange => ({ place, name, where, change: "removed", fixed });
  const KIND = { type: "string", const: "invoice" };
  const META = { type: "object", properties: { source: { type: "string", const: "straza" }, tags: { type: "array", items: [{ const: "a" }] } } };

  it.each<[string, RestToolDoc, RestToolDoc, KeyChange[]]>([
    ["an added parameter", tool({ id: ID }), tool({ id: ID, fields: { in: "query", type: "string" } }), [added("fields", "query")]],
    ["a removed parameter with a fixed value", tool({ id: ID, mode: { in: "query", type: "string", fixed: "fast" } }), tool({ id: ID }), [removed("mode", "query", ["fast"])]],
    ["a removed parameter without one", tool({ id: ID, page: { in: "query", type: "integer" } }), tool({ id: ID }), [removed("page", "query")]],
    ["a parameter that moves to another place, with its fixed value", tool({ mode: { in: "query", type: "string", fixed: "fast" } }), tool({ mode: { in: "header", type: "string" } }),
      [added("mode", "header"), removed("mode", "query", ["fast"])]],
    ["a body member with a const that the file's body lacks", tool(undefined, { type: "object", properties: { kind: KIND, note: { type: "string" } } }),
      tool(undefined, { type: "object", properties: { note: { type: "string" } } }), [removed("kind", "body", ["invoice"], "body")]],
    ["a tool the file does not change", tool({ id: ID }, { type: "object", properties: { kind: KIND } }), tool({ id: ID }, { type: "object", properties: { kind: KIND } }), []],
    ["the added keys first, then the removed ones", tool({ id: ID, mode: { in: "query", type: "string", fixed: "fast" } }), tool({ id: ID, fields: { in: "query", type: "string" } }),
      [added("fields", "query"), removed("mode", "query", ["fast"])]],
    ["a fixed value of false as a fixed value", tool({ off: { in: "query", type: "boolean", fixed: false } }), tool({}), [removed("off", "query", [false])]],
    ["a fixed value of null as none", tool({ off: { in: "query", type: "boolean", fixed: null } }), tool({}), [removed("off", "query")]],
    ["a hidden fixed value as Straza answered it", tool({ tenant: { in: "header", name: "X-Tenant", type: "string", fixed: "[REDACTED]" } }), tool({}), [removed("tenant", "header", ["[REDACTED]"])]],
    ["each const of a removed body member, at any depth", tool(undefined, { type: "object", properties: { meta: META } }), tool(undefined, { type: "object", properties: {} }),
      [removed("meta", "body", ["straza", "a"], "body")]],
    ["a body member that keeps its key and changes its const as no key change", tool(undefined, { type: "object", properties: { kind: KIND } }),
      tool(undefined, { type: "object", properties: { kind: { type: "string", const: "receipt" } } }), []],
    ["a parameter and a body member of one name apart", tool({ note: { in: "query", type: "string" } }), tool(undefined, { type: "object", properties: { note: { type: "string" } } }),
      [added("note", "body", "body"), removed("note", "query")]],
    ["every stored member for a file tool with no parameters and no body", tool({ id: ID }, { type: "object", properties: { kind: KIND } }), tool(),
      [removed("id", "path"), removed("kind", "body", ["invoice"], "body")]],
    ["every stored body member for a file body without members", tool(undefined, { type: "object", properties: { kind: KIND } }), tool(undefined, { type: "array", items: { type: "string" } }),
      [removed("kind", "body", ["invoice"], "body")]],
  ])("answers %s", (_case, stored, file, want) => {
    expect(keyChanges(stored, file)).toEqual(want);
  });

  it("answers the same keys for the file's tool and for the tool fromFile makes of it", () => {
    const stored = tool({ id: ID, mode: { in: "query", type: "string", fixed: "fast" }, lang: { in: "query", type: "string", fixed: "en" } }, { type: "object", properties: { kind: KIND } });
    const file = tool({ id: { ...ID, description: "The id." }, mode: { in: "header", type: "string" }, lang: { in: "query", type: "string" }, fields: { in: "query", type: "string" } });
    expect(keyChanges(stored, fromFile(stored, file).tool)).toEqual(keyChanges(stored, file));
  });
});

describe("the rows of a newer file that changes a stored tool", () => {
  const STORED: RestToolDoc[] = [
    { name: "list", access: "read", description: "Lists the invoices.", request: { method: "GET", path: "/invoices" },
      params: { status: { in: "query", type: "string", fixed: "open", description: "Only invoices in this state." } } },
    { name: "send", access: "write", description: "Sends one invoice.", request: { method: "POST", path: "/invoices/{id}/send" },
      params: { id: { in: "path", type: "string", required: true, description: "Which invoice." }, lang: { in: "query", type: "string", fixed: "en" } },
      body: { type: "object", properties: { note: { type: "string", description: "Shown above it." } } } },
    { name: "remove", access: "destructive", description: "Removes one customer.", request: { method: "DELETE", path: "/customers/{id}" } },
  ];
  const FILE = [
    // list again, its parameter in another key order and with a description the stored one keeps.
    importTool("GET", "/invoices", "invoices_list", "Lists all.", { params: { status: { type: "string", in: "query", description: "A state." } } }),
    importTool("POST", "/invoices/{id}/send", "invoice_send", "Sends one finalized invoice.", {
      params: { id: { in: "path", type: "string", required: true }, cursor: { in: "query", type: "string" } },
      body: { type: "object", properties: { note: { type: "string" }, cc: { type: "string" }, bcc: { type: "string" } } },
    }),
    importTool("GET", "/payments", "payments_list", "Lists the payments."),
  ];
  const SEND_KEY = "POST /invoices/{id}/send";
  const read = () => newerRows(STORED, FILE, storedRows(STORED));
  const UPDATED: RestToolDoc = {
    ...STORED[1],
    params: { id: { in: "path", type: "string", required: true, description: "Which invoice." }, cursor: { in: "query", type: "string" } },
    body: { type: "object", properties: { note: { type: "string", description: "Shown above it." }, cc: { type: "string" }, bcc: { type: "string" } } },
  };

  it("offers the update only for a stored tool the file holds otherwise, and changes no row by itself", () => {
    const r = read();
    expect([...r.updates.keys()]).toEqual([SEND_KEY]);
    expect(r.updates.get(SEND_KEY)).toEqual({ stored: STORED[1], tool: UPDATED, keys: [
      { place: "params", name: "cursor", where: "query", change: "added", fixed: [] },
      { place: "body", name: "cc", where: "body", change: "added", fixed: [] },
      { place: "body", name: "bcc", where: "body", change: "added", fixed: [] },
      { place: "params", name: "lang", where: "query", change: "removed", fixed: ["en"] },
    ] });
    expect(r.updated.size).toBe(0);
    expect(tickedTools(r.tools, r.selection)).toEqual(STORED);
    expect(storedRows(STORED).updates.size).toBe(0);
  });

  // A file the reader guessed is a note on the stored tool that gains it,
  // with the stored request and with the file's. A guess that the stored
  // tool holds already, or that a kept member hides, is none.
  const file = { type: "string", "x-straza-file": { types: ["*/*"], maxBytes: 5 } };
  const text = { type: "string" };
  const of = (properties: Record<string, unknown>) => ({ type: "object", properties });
  it.each<[string, Record<string, unknown>, Record<string, unknown>, string[], string[]]>([
    ["a new argument", of({ note: text }), of({ note: text, scan: file }), ["scan"], ["scan"]],
    ["a text that becomes a file", of({ scan: text }), of({ scan: file }), ["scan"], ["scan"]],
    ["a whole body", of({ note: text }), file, ["body"], ["body"]],
    ["one beside a file stored already", of({ scan: file }), of({ scan: file, copy: file }), ["scan", "copy"], ["copy"]],
    ["one of the same name in another place", of({ scan: file }), of({ scan: file, rows: { type: "array", items: of({ scan: file }) } }), ["scan"], ["scan"]],
    ["a list of files", of({}), of({ scans: { type: "array", items: file } }), ["scans"], ["scans"]],
    ["a file stored already", of({ scan: file }), of({ scan: file, cc: text }), ["scan"], []],
    ["a member whose const is kept", of({ meta: of({ kind: { const: "a" }, scan: text }) }), of({ meta: of({ scan: file }), cc: text }), ["scan"], []],
    ["no guess", of({}), of({ scan: file }), [], []],
  ])("notes the guess of %s", (_case, was, now, names, want) => {
    const stored = [{ ...STORED[1], body: was }];
    const op = importTool("POST", "/invoices/{id}/send", "x", "X.", { params: STORED[1].params, body: now });
    const r = newerRows(stored, [{ ...op, notes: ["file-size-set", ...(names.length ? ["file-guessed"] : [])], ...(names.length && { names: { "file-guessed": names } }) }], storedRows(stored));
    expect(r.updates.size).toBe(1);
    for (const rows of [r, withUpdate(r, SEND_KEY, true), withUpdate(withUpdate(r, SEND_KEY, true), SEND_KEY, false)]) {
      expect([rows.tools[0].notes, rows.tools[0].names]).toEqual(want.length ? [["file-guessed"], { "file-guessed": want }] : [[], undefined]);
    }
  });

  it("sends the updated tool after the update, and the stored one again after the undo", () => {
    const on = withUpdate(read(), SEND_KEY, true);
    expect([...on.updated]).toEqual([SEND_KEY]);
    expect(tickedTools(on.tools, on.selection)).toEqual([STORED[0], UPDATED, STORED[2]]);
    const off = withUpdate(on, SEND_KEY, false);
    expect(off.updated.size).toBe(0);
    expect(tickedTools(off.tools, off.selection)).toEqual(STORED);
  });

  it("puts the admin's edits of name, description, access and descriptions on top of the update", () => {
    let r = withUpdate(read(), SEND_KEY, true);
    r = { ...r, selection: withEdit(r.selection, SEND_KEY, { name: "send_now", access: "destructive", params: { cursor: "Where to start." }, body: { cc: "Copy to." } }) };
    const [, sent] = tickedTools(r.tools, r.selection);
    expect(sent.name).toBe("send_now");
    expect(sent.access).toBe("destructive");
    expect(sent.params?.cursor).toEqual({ in: "query", type: "string", description: "Where to start." });
    expect((sent.body?.properties as Record<string, unknown>).cc).toEqual({ type: "string", description: "Copy to." });
  });

  it("does nothing for a key with no update", () => {
    const r = read();
    expect(withUpdate(r, "GET /invoices", true)).toBe(r);
  });

  it("keeps an update across a later read that still changes the tool, with the later file's request, and drops one it does not", () => {
    const on = withUpdate(read(), SEND_KEY, true);
    const later = newerRows(STORED, [importTool("POST", "/invoices/{id}/send", "x", "X.", { params: { id: { in: "path", type: "string", required: true } } })], on);
    expect([...later.updated]).toEqual([SEND_KEY]);
    const { body: _body, ...bodiless } = STORED[1];
    expect(tickedTools(later.tools, later.selection)[1]).toEqual({ ...bodiless, params: { id: STORED[1].params?.id } });
    const same = newerRows(STORED, [importTool("POST", "/invoices/{id}/send", "x", "X.", { params: STORED[1].params, body: STORED[1].body })], on);
    expect(same.updated.size).toBe(0);
    expect(same.updates.size).toBe(0);
    expect(tickedTools(same.tools, same.selection)).toEqual(STORED);
  });

  it.each<[string, unknown[], unknown[], number]>([
    ["no update where a stored value is masked and the file holds the value", ["[REDACTED]", "paid"], ["the tenant word", "paid"], 0],
    ["no update where a stored address hides its query and the file holds it", ["https://docs.example/s?…"], ["https://docs.example/s?v=2"], 0],
    ["an update where an unmasked stored value differs", ["open", "paid"], ["open", "paid", "void"], 1],
  ])("offers %s", (_case, stored, file, n) => {
    const masked: RestToolDoc[] = [{ ...STORED[0], params: { status: { in: "query", type: "string", enum: stored } } }];
    const r = newerRows(masked, [importTool("GET", "/invoices", "x", "X.", { params: { status: { in: "query", type: "string", enum: file } } })], storedRows(masked));
    expect(r.updates.size).toBe(n);
  });
});
