import { describe, expect, it } from "vitest";
import type { DraftDetail, DraftFinding, DraftItem } from "./api";
import { type Act, actsOf, affectedOf, asksNothingNew, filesOf, hostUses, oneServer, openActs, uploadHosts } from "./draft-acts";
import { type Acks, publishBody } from "./drafts-model";
import { COVERS_DETAIL, CUT_RISK, DETAIL, DRAFT_86, DRAFT_87, DRAFT_91, HOST_RISK, role } from "@/test/drafts-fixture";
import {
  APPLE_HOST, GOOGLE_TOKEN_HOST, PACKAGES, PLAY_HOST, TWO_SERVERS, appItem, credentialLine, detailOf, draftOf, filesLine, newHostLine, packageDetail, remoteApp, restApp, risksOf, secretLine, signedLine,
} from "@/test/publish-fixture";

// What a person confirms in a publish: which lines of a verdict share one
// row and one act, what a row of an address says, and what a publish sends.

const NONE: Acks = { ticked: {}, typed: {} };
const acts = (d: DraftDetail) => actsOf(d.draft, d.verdict.risks);
const keys = (a: Act) => a.lines.map((f) => f.key);
const tick = (key: string, code: string, object: string, sentence: string, over: Partial<DraftFinding> = {}): DraftFinding => ({ code, class: "risk", ack: "tick", object, key, sentence, ...over });
// one is a draft of one server with the lines given.
const one = (doc: string, risks: DraftFinding[], existed = false) => detailOf(draftOf("1", "t", [appItem("desk", doc, existed)]), { risks });
const all = (list: Act[]): Acks => ({ ticked: Object.fromEntries(list.map((a) => [a.id, true])), typed: Object.fromEntries(list.map((a) => [a.id, a.expect])) });

describe("the acts of a draft", () => {
  it.each(PACKAGES)("makes one act per host and one of the files of %s", (name, store, d) => {
    const hosts = store === "play" ? [PLAY_HOST, GOOGLE_TOKEN_HOST] : [APPLE_HOST];
    expect(acts(d).map((a) => [a.host, a.files, a.kind, a.expect])).toEqual([...hosts.map((h) => [h, false, "name", h]), ["", true, "tick", ""]]);
    expect(acts(d).flatMap(keys).sort()).toEqual(d.verdict.risks.map((f) => f.key).sort());
    expect(keys(acts(d)[0])).toEqual(store === "play" ? [name + "-credential", name + "-host"] : [name + "-credential", name + "-host", name + "-signed/REPLACE-WITH-THE-KEY-ID"]);
  });

  it("keeps one host of two servers as two acts", () => {
    expect(acts(TWO_SERVERS).map((a) => [a.lines[0].object, a.host, keys(a)])).toEqual([
      ["App/desk", "api.example.com", ["desk-credential", "desk-host"]],
      ["App/shelf", "api.example.com", ["shelf-credential", "shelf-host"]],
    ]);
  });

  it("asks a tick for an address that no line asks to type", () => {
    const [a] = acts(one(restApp("desk", "https://api.example.com"), [newHostLine("desk", "api.example.com")]));
    expect([a.host, a.kind, a.expect]).toEqual(["api.example.com", "tick", ""]);
  });

  // The lines of a draft that name no host keep the acts they had: the
  // lines of one kind share one, and a line without a kind has its own.
  it.each<[string, DraftDetail, [string, string[]][]]>([
    ["turns a policy off", DRAFT_91, [["demo-tools-readers-access", ["k91-guard"]], ["2", ["k91-demo-tools-readers", "k91-operator"]]]],
    ["adds a role and a policy", DRAFT_86, [["", ["k86-local"]]]],
    ["widens a role", COVERS_DETAIL, [["", ["k-covers"]]]],
  ])("keeps the acts of a draft that %s", (_name, d, want) => {
    expect(acts(d).map((a) => [a.expect, keys(a)])).toEqual(want);
    expect(acts(d).every((a) => !a.host && !a.files)).toBe(true);
  });

  it("keeps a line it does not know as an act of its own, and joins one only by its typed host", () => {
    const unknown = tick("k-new", "future.code", "App/desk", "desk does something new at api.example.com.");
    const typed = { ...unknown, key: "k-typed", ack: "typed" as const, typed: "API.example.com" };
    const d = one(restApp("desk", "https://api.example.com"), [newHostLine("desk", "api.example.com"), unknown, typed]);
    expect(acts(d).map((a) => [a.host, keys(a)])).toEqual([["api.example.com", ["desk-host", "k-typed"]], ["", ["k-new"]]]);
  });

  it("keeps a line this reader cannot read as an act nobody here can confirm", () => {
    const [a] = actsOf(DETAIL.draft, [CUT_RISK]);
    expect([a.host, a.blocked]).toEqual(["", true]);
  });

  it("keeps the files line of a server too old to list its files as the server's sentence", () => {
    const line = filesLine("desk", "The tool put sends files from the agent's machine to api.example.com.", undefined);
    expect(acts(one(restApp("desk", "https://api.example.com"), [line])).map((a) => a.files)).toEqual([false]);
  });
});

describe("what goes to an address", () => {
  const at = (cred?: object) => one(restApp("desk", "https://api.example.com/v1", cred), [credentialLine("desk", "api.example.com"), newHostLine("desk", "api.example.com")]);
  const uses = (d: DraftDetail) => acts(d).filter((a) => a.host).map((a) => hostUses(d.draft, a));
  it.each<[string, object | undefined, string[]]>([
    ["a token got with a key", { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://login.example.com/token", clientId: "a" } }, ["Calls, with the server's token"]],
    ["a token got with a secret", { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "a" } }, ["Calls, with the server's token"]],
    ["a token Straza signs", { kind: "service_token", serviceToken: { grant: "self_signed", subject: "user" } }, ["Calls, with a token Straza signs"]],
    ["one shared secret", { kind: "static" }, ["Calls, with the shared secret"]],
    ["each person's sign-in", { kind: "oauth", oauth: { provider: "okta" } }, ["Calls, with each person's sign-in"]],
    ["each person's token", { kind: "token", agents: "own" }, ["Calls, with each person's token"]],
    ["no credential", undefined, ["Calls, no sign-in"]],
  ])("says it for %s", (_name, cred, words) => {
    expect(uses(at(cred))).toEqual([{ words, said: [] }]);
  });

  it("says a caller's identity passed through as a sign-in", () => {
    const d = one(remoteApp("desk", "https://api.example.com/mcp").replace('"url"', '"auth":"passthrough","url"'), [credentialLine("desk", "api.example.com", "every caller's sign-in", "passthrough")]);
    expect(uses(d)[0].words).toEqual(["Calls, with each person's sign-in"]);
  });

  it("says both uses of a host that is the server's address and its token address", () => {
    const cred = { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://api.example.com/token", clientId: "a" } };
    const token = { ...newHostLine("desk", "api.example.com"), key: "k-t", code: "server.token-new-host" };
    const d = one(restApp("desk", "https://api.example.com", cred), [newHostLine("desk", "api.example.com"), token]);
    expect(uses(d)).toEqual([{ words: ["Calls, with the server's token", "Gets the token, with the client secret"], said: [] }]);
  });

  // The words of a row stand for the plain lines alone. A line that says
  // more keeps its sentence in view.
  const unusual = { ...credentialLine("desk", "10.0.0.5"), key: "k-u", code: "server.unusual-host", sentence: "desk is reached at 10.0.0.5, an address of a private network that Straza's own requests should not reach." };
  const headers = { ...credentialLine("desk", "api.example.com"), key: "k-h", sentence: "Straza will send the fixed header X-Team of desk to api.example.com, a host desk has not used before.", after: "headers X-Team api.example.com" };
  const moved = { ...newHostLine("desk", "api.example.com"), key: "k-m", sentence: "The address of desk moves to /v2 on the same host.", before: "api.example.com/v1", after: "api.example.com/v2" };
  it.each<[string, DraftFinding, string, boolean]>([
    ["an unusual host", unusual, "https://10.0.0.5", false],
    ["a fixed header", headers, "https://api.example.com", false],
    ["an address that moves on its host", moved, "https://api.example.com/v2", true],
  ])("keeps the sentence of %s", (_name, line, url, existed) => {
    const d = one(restApp("desk", url), [line], existed);
    expect(uses(d)).toEqual([{ words: ["Calls, no sign-in"], said: [line] }]);
  });

  it("keeps every sentence where the document does not say what goes there", () => {
    const d = one("a: [", [credentialLine("desk", "api.example.com")]);
    expect(uses(d)).toEqual([{ words: [], said: [credentialLine("desk", "api.example.com")] }]);
  });
});

describe("the files a server may send", () => {
  it.each(PACKAGES)("lists the tools of %s with where they go", (_name, store, d) => {
    const a = acts(d).find((x) => x.files) as Act;
    expect(filesOf(a).map((r) => [r.tool, r.limits.length])).toEqual(store === "play" ? [["bundle_upload", 1], ["image_upload", 1]] : [["upload_send", 1]]);
    expect(uploadHosts(d.draft, a)).toEqual(store === "play" ? [] : ["*.blobstore.apple.com", "*.object-storage.apple.com"]);
  });

  it("puts two limits of one tool in one row", () => {
    const files = [{ tool: "put", types: ["image/png"], max_bytes: 10 }, { tool: "thumb", types: ["image/png"], max_bytes: 10 }, { tool: "put", types: ["*/*"], max_bytes: 20 }];
    const [a] = acts(one(restApp("desk", "https://api.example.com"), [filesLine("desk", "2 tools send files.", files)]));
    expect(filesOf(a).map((r) => [r.tool, r.limits.map((l) => l.maxBytes)])).toEqual([["put", [10, 20]], ["thumb", [10]]]);
  });
});

describe("what a publish sends", () => {
  it.each([...PACKAGES.map(([name, , d]) => [name, d] as const), ["two servers", TWO_SERVERS] as const, ["a policy that is turned off", DRAFT_91] as const, ["a changed policy", DRAFT_87] as const])(
    "sends every key of %s with its own tick or text, whatever shares a row", (_name, d) => {
      const list = acts(d);
      const typed = Object.fromEntries(d.verdict.risks.filter((f) => f.ack === "typed").map((f) => [f.key, f.typed]));
      expect(publishBody(3, d.verdict, list, all(list))).toEqual({ revision: 3, risk_digest: d.verdict.risk_digest, ticked: d.verdict.risks.map((f) => f.key), typed });
      expect(publishBody(3, d.verdict, list, NONE)).toMatchObject({ ticked: [], typed: {} });
    },
  );

  it("sends the keys of the confirmed rows alone", () => {
    const list = acts(TWO_SERVERS);
    expect(publishBody(1, TWO_SERVERS.verdict, list, { ticked: {}, typed: { [list[1].id]: " API.example.com " } })).toMatchObject({ ticked: ["shelf-credential", "shelf-host"], typed: { "shelf-credential": "api.example.com" } });
    expect(publishBody(1, TWO_SERVERS.verdict, list, { ticked: {}, typed: { [list[1].id]: "api.examp1e.com" } })).toMatchObject({ ticked: [], typed: {} });
  });
});

describe("what is still open", () => {
  const word = (d: DraftDetail, a: Acks = NONE) => openActs(acts(d), a);
  it.each<[string, DraftDetail, string[]]>([
    ["a store server", packageDetail("play", "alpha"), ["2 addresses", "files"]],
    ["another", packageDetail("asc", "alpha"), ["1 address", "files"]],
    ["two servers", TWO_SERVERS, ["2 addresses"]],
    ["a policy and two roles", DRAFT_91, ["1 policy", "2 roles"]],
    ["a role", COVERS_DETAIL, ["1 role"]],
  ])("names what %s leaves open", (_name, d, want) => {
    expect(word(d)).toEqual(want);
    expect(word(d, all(acts(d)))).toEqual([]);
  });
  it("counts an object once however many of its lines are open", () => {
    const lines = [tick("a", "access.gated", "Role/desk-a", "x"), tick("b", "access.deny-removed", "Role/desk-a", "y")];
    expect(openActs(actsOf(DETAIL.draft, lines), NONE)).toEqual(["1 role"]);
  });
});

describe("a revision that a value made", () => {
  const was = packageDetail("asc", "alpha");
  const list = acts(was);
  const now = (risks: DraftFinding[]) => ({ ...was.verdict, revision: 2, risks });
  const filled = risksOf("asc", "asc-alpha", "ABC123DEFG");
  const extra = tick("k-extra", "future.code", "App/asc-alpha", "asc-alpha does something new.");
  it.each<[string, DraftFinding[], Acks, boolean]>([
    ["the same lines", was.verdict.risks, all(list), true],
    ["a line whose words after name the key id just typed", filled, all(list), true],
    ["one line less", was.verdict.risks.slice(1), all(list), true],
    ["a new line", [...filled, extra], all(list), false],
    ["a line with another sentence", filled.map((f) => (f.code === "server.token-signed" ? signedLine("asc-alpha", "api.example.com", "ABC123DEFG") : f)), all(list), false],
    ["the files with another list", [...filled.slice(0, 3), { ...filled[3], key: "k-files-2" }], all(list), false],
    ["the same lines, with one never confirmed", was.verdict.risks, { ...all(list), ticked: {} }, false],
  ])("asks nothing new for %s: %s", (_name, risks, acks, want) => {
    expect(asksNothingNew(now(risks), list, acks)).toBe(want);
  });
});

describe("the server a draft is about", () => {
  const app = appItem("desk", restApp("desk", "https://api.example.com"));
  const roleItem = (name: string, server: string): DraftItem => ({ kind: "Role", name, op: "put", doc: role(name, server, ["ticket_read"]), existed: false });
  const set = (name: string, match: string, apps: string): DraftItem => ({
    kind: "PolicySet", name, op: "put", existed: false,
    doc: "apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata: {name: " + name + "}\nspec:\n  match: {roles: [" + match + "]}\n  rules:\n    - {id: a, tools: [mcp.call], apps: [" + apps + "], effect: allow}\n",
  });
  it.each<[string, DraftItem[], string | null]>([
    ["one server alone", [app], "desk"],
    ["one server it changes", [{ ...app, existed: true }], "desk"],
    ["a server with its role and the role's policy", [app, roleItem("desk-read", "desk"), set("desk-access", "desk-read", "desk, other")], "desk"],
    ["a server with a policy of that server alone", [app, set("desk-access", "dev", "desk")], "desk"],
    ["a server and a role of another one", [app, roleItem("shelf-read", "shelf")], null],
    ["a server and a policy of another one", [app, set("shelf-access", "dev", "shelf")], null],
    ["a server and an item withheld from the reader", [app, { kind: "Role", name: "x", op: "put", existed: true, withheld: "Straza leaves it out." }], null],
    ["a server it removes", [{ kind: "App", name: "desk", op: "remove", existed: true }], null],
    ["two servers", TWO_SERVERS.draft.items, null],
    ["a role", [roleItem("desk-read", "desk")], null],
    ["a policy", [set("desk-access", "dev", "desk")], null],
  ])("reads %s", (_name, items, want) => {
    expect(oneServer(detailOf(draftOf("1", "t", items), {}))).toBe(want);
  });
  it.each(PACKAGES)("reads the package %s", (name, _store, d) => {
    expect(oneServer(d)).toBe(name);
  });
});

describe("who a draft affects", () => {
  const gain = (r: string, n: number, holders?: string[]) => ({ role: r, server: "desk", tool: "ticket_read", holders_count: n, holders, before: "not-reachable" as const, after: "runs" as const });
  const roles = (...names: string[]) => names.map((name): DraftItem => ({ kind: "Role", name, op: "put", doc: role(name, "desk", ["ticket_read"]), existed: true }));
  const d = (items: DraftItem[], v: Partial<DraftDetail["verdict"]>) => affectedOf(detailOf(draftOf("1", "t", items), v));
  it("says nobody, one person and several", () => {
    expect(d(roles("a", "b"), { gains: [gain("a", 0), gain("b", 0)] })).toEqual({ people: 0, roles: 2, each: [] });
    expect(d(roles("a"), { gains: [gain("a", 1)] })).toEqual({ people: 1, roles: 1, each: [] });
    expect(d(roles("a", "b"), { gains: [gain("a", 3), gain("b", 0)] })).toEqual({ people: 3, roles: 2, each: [] });
  });
  it("counts a person who holds two roles once where the names are there, and names each role where they are not", () => {
    expect(d(roles("a", "b"), { gains: [gain("a", 2, ["ann", "bob"]), gain("b", 2, ["bob", "cid"])] })).toEqual({ people: 3, roles: 2, each: [] });
    expect(d(roles("a", "b"), { gains: [gain("a", 2), gain("b", 2)] })).toEqual({ people: null, roles: 2, each: [{ role: "a", n: 2 }, { role: "b", n: 2 }] });
  });
  it("reads the roles a policy changes something for", () => {
    expect(affectedOf(DRAFT_91)).toEqual({ people: null, roles: 2, each: [{ role: "demo-tools-readers", n: 1 }, { role: "operator", n: 2 }] });
  });
  it.each<[string, DraftItem[], Partial<DraftDetail["verdict"]>]>([
    ["no role is touched", [appItem("desk", restApp("desk", "https://api.example.com"))], { warnings: [secretLine("desk")] }],
    ["the verdict does not say who holds a role", roles("a"), {}],
    ["rows are hidden from the reader", roles("a"), { gains: [gain("a", 0)], info: [{ code: "info.gains-hidden", class: "info", key: "h", sentence: "2 rows are left out." }] }],
  ])("says nothing where %s", (_name, items, v) => {
    expect(d(items, v)).toBeNull();
  });
  it("leaves the unknown host line of the older fixture to its typed host", () => {
    expect(actsOf(DETAIL.draft, [HOST_RISK]).map((a) => a.host)).toEqual(["api.githubcopilot.com"]);
  });
});
