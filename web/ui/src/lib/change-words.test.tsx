import { describe, expect, it } from "vitest";
import type { ManifestDoc, SecretRow } from "./api";
import { pausedWords, whenWords } from "./change-words";

// When you publish says what Straza does on each kind of server. A REST
// API server has no process and no connection to reopen: Straza loads it
// again from the document and sends nothing to the API.
const doc = (runtime: string, credential?: string): ManifestDoc => ({ straza: { runtime: { kind: runtime }, ...(credential ? { credential: { kind: credential } } : {}) } });
const RELOAD = "Straza loads the server again from the new document and sends no request to the API.";
const RETRY = "A call in flight gets an error and can be retried.";
const KEPT = "Access rows and stored secrets stay as they are.";

describe("the When you publish words", () => {
  const CASES: [string, "connection" | "credential" | "settings", ManifestDoc, ManifestDoc, string[]][] = [
    ["a REST API server's connection", "connection", doc("rest"), doc("rest"), [RELOAD, KEPT]],
    ["a remote server's connection", "connection", doc("remote"), doc("remote"), ["Straza closes its connections to the old address, connects to the new one and reads the tools again.", RETRY, KEPT]],
    ["a command server's connection", "connection", doc("command"), doc("command"), ["Straza stops the process, starts it with the new command and reads the tools again.", RETRY, KEPT]],
    ["a container server's connection", "connection", doc("oci"), doc("oci"), ["Straza stops the container, starts one from the new image and reads the tools again.", RETRY, KEPT]],
    ["a move from remote to rest", "connection", doc("remote"), doc("rest"), ["Straza stops the old runtime, starts the new one and reads the tools again.", RETRY, KEPT]],
    ["a REST API server's settings", "settings", doc("rest"), doc("rest"), [RELOAD]],
    ["a remote server's settings", "settings", doc("remote"), doc("remote"), ["Straza reconnects to the server."]],
    ["a command server's settings", "settings", doc("command"), doc("command"), ["Straza reconnects to the server."]],
    ["a REST API server's credential set to none", "credential", doc("rest", "static"), doc("rest"), ["Calls run without a credential from now on.", "The stored shared secret stays, unused. Remove it on the Server authentication card."]],
    ["a remote server's credential set to none", "credential", doc("remote", "static"), doc("remote"), ["Calls and health checks run without a credential from now on.", "The stored shared secret stays, unused. Remove it on the Server authentication card."]],
    ["a command server's credential set to none", "credential", doc("command", "static"), doc("command"), ["Calls and health checks run without a credential from now on.", "The stored shared secret stays, unused. Remove it on the Server authentication card."]],
  ];
  it.each(CASES)("says what publishing does to %s", (_, which, before, after, words) => {
    expect(whenWords({ name: "invoices", paused: false, which, before, after, changed: true })).toEqual(words);
  });

  // Enable loads a REST API server again from its document, and starts a
  // server of every other kind.
  const PAUSED: [string, ManifestDoc, string, string][] = [
    ["a REST API server", doc("rest"), "invoices stays paused. Enable loads it with this change.", "invoices keeps the new settings and stays paused. Enable loads it with them."],
    ["a remote server", doc("remote"), "invoices stays paused. Enable starts it with this change.", "invoices keeps the new settings and stays paused. Enable starts it with them."],
    ["a command server", doc("command"), "invoices stays paused. Enable starts it with this change.", "invoices keeps the new settings and stays paused. Enable starts it with them."],
  ];
  it.each(PAUSED)("leaves the reload out while %s is paused, and says what Enable does", (_, d, line, toast) => {
    expect(whenWords({ name: "invoices", paused: true, which: "settings", before: d, after: d, changed: true })).toEqual([line]);
    expect(pausedWords("invoices", d.straza?.runtime?.kind || "remote")).toBe(toast);
  });
});

// A call of a server with one shared secret and no secret for it is
// refused on every runtime kind, so a change to one shared secret says what
// the stored secrets make of it. A role's own secret serves that role's
// calls only, so with only those stored neither sentence holds. Stored
// secrets that were not read say nothing.
describe("the When you publish words of a change to one shared secret", () => {
  const EVERY = "Every call carries the one shared secret from now on.";
  const REFUSED = "Calls are refused until a shared secret is set on the Server authentication card.";
  const SHARED: SecretRow = { id: "s1", scope: "app", role: "", fingerprint: "3f9a" };
  const ROLE: SecretRow = { id: "s2", scope: "role", role: "billing", fingerprint: "b7e2" };
  const CASES: [string, string, SecretRow[] | null | undefined, string[]][] = [
    ...["remote", "command", "oci", "rest"].flatMap((kind): [string, string, SecretRow[], string[]][] => [
      ["a " + kind + " server with the shared secret stored", kind, [SHARED], [EVERY]],
      ["a " + kind + " server with no secret stored", kind, [], [REFUSED]],
    ]),
    ["a REST API server with the shared secret and a role's own stored", "rest", [ROLE, SHARED], ["Calls carry the shared secret from now on. Roles with their own secret keep using it."]],
    ["a remote server with only a role's own secret stored", "remote", [ROLE], []],
    ["a remote server whose stored secrets were not read", "remote", null, []],
    ["a remote server whose stored secrets are not asked", "remote", undefined, []],
  ];
  it.each(CASES)("says what publishing does to %s", (_, kind, secrets, words) => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before: doc(kind), after: doc(kind, "static"), changed: true, secrets })).toEqual(words);
  });

  // The stored secret can stay unused only when one is stored.
  const UNUSED = "The stored shared secret stays, unused. Remove it on the Server authentication card.";
  it.each([
    ["the shared secret stored", [SHARED], true],
    ["no secret stored", [], false],
    ["only a role's own secret stored", [ROLE], false],
    ["the stored secrets not read", undefined, true],
  ] as [string, SecretRow[] | undefined, boolean][])("says the stored secret stays unused on a change to none with %s", (_, secrets, said) => {
    const words = whenWords({ name: "invoices", paused: false, which: "credential", before: doc("rest", "static"), after: doc("rest"), changed: true, secrets });
    expect(words.includes(UNUSED)).toBe(said);
  });

  // A shared secret saved for the other credential type is refused, said
  // in place of what the stored secret would carry, and so is a role's own
  // saved so. A shared secret that names no type counts as one saved to be
  // sent.
  const OTHER = "Calls are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type.";
  const BUT = "Calls carry the shared secret from now on. Roles with their own secret keep using it.";
  const ROLE_OTHER = "Calls carry the shared secret from now on. Calls of a role whose own secret was saved for the other credential type are refused until that secret is stored again.";
  const FETCHED: SecretRow = { ...SHARED, kind: "service_token" };
  const SENT: SecretRow = { ...SHARED, kind: "static" };
  const ROLE_FETCHED: SecretRow = { ...ROLE, kind: "service_token" };
  const ROLE_SENT: SecretRow = { id: "s3", scope: "role", role: "payroll", kind: "static", fingerprint: "c4f1" };
  const KINDS: [string, string, SecretRow[], string[]][] = [
    ["the shared secret saved for a token address", "service_token", [FETCHED], [OTHER]],
    ["the shared secret saved for a token address and a role's own", "service_token", [ROLE, FETCHED], [OTHER]],
    ["the shared secret and a role's own both saved for a token address", "service_token", [ROLE_FETCHED, FETCHED], [OTHER]],
    ["the shared secret saved for a token address, from no credential", "none", [FETCHED], [OTHER]],
    ["the shared secret saved to be sent", "none", [SENT], [EVERY]],
    ["the shared secret saved to be sent and a role's own", "none", [ROLE, SENT], [BUT]],
    ["the shared secret saved to be sent and a role's own saved to be sent", "none", [ROLE_SENT, SENT], [BUT]],
    ["the shared secret saved to be sent and a role's own saved for a token address", "service_token", [ROLE_FETCHED, SENT], [ROLE_OTHER]],
    ["a shared secret that names no type and a role's own saved for a token address", "none", [ROLE_FETCHED, SHARED], [ROLE_OTHER]],
    ["the shared secret saved to be sent and a role's own of each type", "none", [ROLE_FETCHED, ROLE_SENT, SENT], [ROLE_OTHER]],
    ["only a role's own saved for a token address", "none", [ROLE_FETCHED], []],
  ];
  it.each(KINDS)("says what a change to one shared secret does with %s", (_, before, secrets, words) => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before: doc("rest", before), after: doc("rest", "static"), changed: true, secrets })).toEqual(words);
  });

  // Agents that fall back to a shared secret saved for the other credential
  // type are refused, said in place of the line that they run on it.
  const callerDoc = (kind: string, agents?: string): ManifestDoc => ({ straza: { runtime: { kind: "rest" }, credential: { kind, ...(agents ? { agents } : {}) } } });
  const TOKEN = "Each person's calls carry their own token from now on, and a person without one is refused until they paste it on the Credentials tab of their self-service page.";
  const SIGN_IN = "Each person's calls carry their own sign-in from now on, and a person who has not signed in is refused until they do.";
  const AGENTS: [string, ManifestDoc, ManifestDoc, SecretRow[], string[]][] = [
    ["a server's own token turned into a token, its shared secret saved for the token address", callerDoc("service_token"), callerDoc("token", "shared"), [FETCHED],
      [TOKEN, "Agents with no token of their own are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type."]],
    ["a server's own token turned into a sign-in, its shared secret saved for the token address", callerDoc("service_token"), callerDoc("oauth", "shared"), [FETCHED],
      [SIGN_IN, "Agents with no sign-in of their own are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type."]],
    ["a token whose agents come to share a secret saved for the token address", callerDoc("token"), callerDoc("token", "shared"), [FETCHED],
      ["Agents with no token of their own are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type."]],
    ["a token whose agents come to share a secret saved to be sent", callerDoc("token"), callerDoc("token", "shared"), [SENT],
      ["Agents with no token of their own run on this server's shared secret. People never fall back to it."]],
    ["a token whose agents come to share a secret that names no type", callerDoc("token"), callerDoc("token", "shared"), [SHARED],
      ["Agents with no token of their own run on this server's shared secret. People never fall back to it."]],
  ];
  it.each(AGENTS)("says what agents run on with %s", (_, before, after, secrets, words) => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before, after, changed: true, secrets })).toEqual(words);
  });

  // Agents in a role whose own secret was saved for the other credential
  // type are refused, said after the line that agents run on the shared
  // secret when that one is not saved for the other type.
  const RUN = "Agents with no token of their own run on this server's shared secret. People never fall back to it.";
  const ROLE_FETCHED_2: SecretRow = { id: "s4", scope: "role", role: "payroll", kind: "service_token", fingerprint: "d2e9" };
  const ROLE_FETCHED_3: SecretRow = { id: "s5", scope: "role", role: "audit", kind: "service_token", fingerprint: "e1f0" };
  const AGENT_ROLES: [string, SecretRow[], string[]][] = [
    ["a role's own saved for a token address", [SENT, ROLE_FETCHED],
      [RUN + " Agents in billing are refused until its secret is stored again on the Server authentication card. It was saved for the other credential type."]],
    ["two roles' own saved for a token address", [SENT, ROLE_FETCHED, ROLE_FETCHED_2],
      [RUN + " Agents in billing and payroll are refused until their secrets are stored again on the Server authentication card. They were saved for the other credential type."]],
    ["three roles' own saved for a token address", [SENT, ROLE_FETCHED, ROLE_FETCHED_2, ROLE_FETCHED_3],
      [RUN + " Agents in billing, payroll and audit are refused until their secrets are stored again on the Server authentication card. They were saved for the other credential type."]],
    ["a role's own saved for a token address and no shared secret", [ROLE_FETCHED],
      [RUN + " Agents in billing are refused until its secret is stored again on the Server authentication card. It was saved for the other credential type."]],
    ["a role's own saved to be sent", [SENT, ROLE_SENT], [RUN]],
    ["the shared secret and a role's own saved for a token address", [FETCHED, ROLE_FETCHED],
      ["Agents with no token of their own are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type."]],
  ];
  it.each(AGENT_ROLES)("says which agents are refused with %s", (_, secrets, words) => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before: callerDoc("token"), after: callerDoc("token", "shared"), changed: true, secrets })).toEqual(words);
  });

  it("says nothing of the shared secret when the kind stays one shared secret", () => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before: doc("rest", "static"), after: doc("rest", "static"), changed: true, secrets: [] })).toEqual([]);
  });
});

// A server's own token is got at the token address with the stored row
// saved for it. A row saved to be sent, or no row at all, refuses calls,
// and so does a role's own row saved to be sent, for that role's calls.
describe("the When you publish words of a change to a server's own token", () => {
  const own = (grant: string, extra: Record<string, unknown> = {}): ManifestDoc => ({ straza: { runtime: { kind: "rest" }, credential: { kind: "service_token", serviceToken: { grant, tokenUrl: "https://login.example.com/token", clientId: "invoices", ...extra } } } });
  const GETS = "Straza gets a token at the token address and adds it to every call from now on.";
  const SHARED: SecretRow = { id: "s1", scope: "app", role: "", fingerprint: "3f9a" };
  const FETCHED: SecretRow = { ...SHARED, kind: "service_token" };
  const SENT: SecretRow = { ...SHARED, kind: "static" };
  const ROLE_FETCHED: SecretRow = { id: "s2", scope: "role", role: "billing", kind: "service_token", fingerprint: "b7e2" };
  const ROLE_SENT: SecretRow = { id: "s3", scope: "role", role: "payroll", kind: "static", fingerprint: "c4f1" };
  const UNUSED = "The stored shared secret stays, unused. Remove it on the Server authentication card.";
  const ROLES_REFUSED = "Calls of a role whose own secret was saved for the other credential type are refused until that secret is stored again.";
  const TO_OWN: [string, string, string, SecretRow[] | null | undefined, string[]][] = [
    ["the shared secret saved to be sent, a client secret", "static", "secret", [SENT],
      [GETS, "Calls are refused until the client secret is stored on the Server authentication card. The stored secret was saved for the other credential type."]],
    ["the shared secret saved to be sent, a private key", "static", "assertion", [SENT],
      [GETS, "Calls are refused until the private key is stored on the Server authentication card. The stored secret was saved for the other credential type."]],
    ["no secret stored, a client secret", "static", "secret", [], [GETS, "Calls are refused until the client secret is stored on the Server authentication card."]],
    ["only a role's own saved to be sent, a private key", "none", "assertion", [ROLE_SENT], [GETS, "Calls are refused until the private key is stored on the Server authentication card."]],
    ["only a role's own saved for the token address", "none", "assertion", [ROLE_FETCHED], [GETS]],
    ["only roles' own of each type", "static", "secret", [ROLE_SENT, ROLE_FETCHED], [GETS]],
    ["the shared secret saved for the token address", "static", "secret", [FETCHED], [GETS]],
    ["the shared secret saved for the token address and a role's own saved to be sent", "static", "secret", [ROLE_SENT, FETCHED], [GETS, ROLES_REFUSED]],
    ["a shared secret that names no type and a role's own saved to be sent", "none", "secret", [ROLE_SENT, SHARED], [GETS, ROLES_REFUSED]],
    ["the shared secret and a role's own saved for the token address", "static", "secret", [ROLE_FETCHED, FETCHED], [GETS]],
    ["the stored secrets not read", "static", "secret", null, [GETS]],
    ["the stored secrets not asked", "static", "assertion", undefined, [GETS]],
    ["agents on a shared secret saved for the token address", "token", "secret", [FETCHED], [GETS]],
  ];
  it.each(TO_OWN)("says what a change to a server's own token does with %s", (_, before, grant, secrets, words) => {
    const from: ManifestDoc = { straza: { runtime: { kind: "rest" }, credential: { kind: before, ...(before === "token" ? { agents: "shared" } : {}) } } };
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before: from, after: own(grant), changed: true, secrets })).toEqual(words);
  });

  // A move between one shared secret and a server's own token keeps the
  // stored row for the other type, which is not unused.
  it.each([
    ["one shared secret to a server's own token", doc("rest", "static"), own("secret"), [SENT]],
    ["a server's own token to one shared secret", own("secret"), doc("rest", "static"), [FETCHED]],
    ["a server's own token to agents on the shared secret", own("secret"), { straza: { runtime: { kind: "rest" }, credential: { kind: "token", agents: "shared" } } }, [FETCHED]],
  ] as [string, ManifestDoc, ManifestDoc, SecretRow[]][])("never says the stored secret stays unused on a move from %s", (_, before, after, secrets) => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before, after, changed: true, secrets })).not.toContain(UNUSED);
  });

  it("says the stored secret stays unused on a move from a server's own token to none", () => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before: own("secret"), after: doc("rest"), changed: true, secrets: [FETCHED] })).toEqual(["Calls run without a credential from now on.", UNUSED]);
  });

  // The stored value was made for the grant it was stored under, so a new
  // grant refuses calls until the value it takes is stored.
  const GRANTS: [string, ManifestDoc, ManifestDoc, string[]][] = [
    ["a client secret to a private key", own("secret"), own("assertion"), ["Calls are refused until the private key is stored on the Server authentication card."]],
    ["a private key to a client secret", own("assertion"), own("secret"), ["Calls are refused until the client secret is stored on the Server authentication card."]],
    ["the same grant with new scopes", own("secret"), own("secret", { scopes: ["read"] }), []],
  ];
  it.each(GRANTS)("says what a change from %s does", (_, before, after, words) => {
    expect(whenWords({ name: "invoices", paused: false, which: "credential", before, after, changed: true, secrets: [FETCHED] })).toEqual(words);
  });
});

// The Change tools sheet of a REST API server: the reload, and the Settings
// sheet's sentence about a tool left out once a tool leaves the document.
describe("the When you publish words of a REST API server's tools", () => {
  const tool = (name: string, path: string) => ({ name, access: "read", description: name + ".", request: { method: "GET", path } });
  const rest = (...tools: ReturnType<typeof tool>[]): ManifestDoc => ({ straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.invoicely.example/v2", tools } } } });
  const A = tool("a", "/a"), B = tool("b", "/b");
  const LEFT = "Tools you leave out leave every session's list at once.";
  const REACH = "A role reaches an added or renamed tool only when its access covers the new name.";
  const PAUSED = "invoices stays paused. Enable loads it with this change.";
  const TOOLS: [string, boolean, ManifestDoc, string[]][] = [
    ["a tool removed", false, rest(A), [RELOAD, LEFT]],
    ["a tool renamed", false, rest(A, { ...B, name: "c" }), [RELOAD, REACH]],
    ["a tool added", false, rest(A, B, tool("c", "/c")), [RELOAD, REACH]],
    ["a description changed", false, rest(A, { ...B, description: "B, now." }), [RELOAD]],
    ["a tool removed and one added", false, rest(A, tool("c", "/c")), [RELOAD, LEFT, REACH]],
    ["a tool removed while the server is paused", true, rest(A), [PAUSED, LEFT]],
    ["a tool renamed while the server is paused", true, rest({ ...A, name: "z" }, B), [PAUSED, REACH]],
    ["a description changed while the server is paused", true, rest(A, { ...B, description: "B, now." }), [PAUSED]],
  ];
  it.each(TOOLS)("says what publishing does for %s", (_, paused, after, words) => {
    expect(whenWords({ name: "invoices", paused, which: "tools", before: rest(A, B), after, changed: true })).toEqual(words);
  });

  it("says nothing before an edit", () => {
    expect(whenWords({ name: "invoices", paused: false, which: "tools", before: rest(A, B), after: rest(A, B), changed: false })).toEqual([]);
  });

  // strazad offers only the tools straza.exposure.tools lets through, on a
  // REST API server too, so an added or renamed tool that no entry of a
  // narrowed exposure admits stays out of every list.
  const NARROW = "invoices exposes only some of its tools. An added or renamed tool stays out until the Tools exposed setting names it.";
  const exposing = (d: ManifestDoc, tools: string[]): ManifestDoc => ({ straza: { ...d.straza, exposure: { tools } } });
  const C = tool("c", "/c");
  const NARROWED: [string, string[], ManifestDoc, string[]][] = [
    ["a tool added that no entry admits", ["a", "b"], rest(A, B, C), [RELOAD, REACH, NARROW]],
    ["a tool renamed that no entry admits", ["a", "b"], rest(A, { ...B, name: "c" }), [RELOAD, REACH, NARROW]],
    ["a tool added that an entry names", ["a", "b", "c"], rest(A, B, C), [RELOAD, REACH]],
    ["a tool added that a pattern admits", ["a", "c*"], rest(A, B, C), [RELOAD, REACH]],
    ["a tool removed", ["a"], rest(A), [RELOAD, LEFT]],
    ["a description changed", ["a"], rest(A, { ...B, description: "B, now." }), [RELOAD]],
    ["a tool added where every tool is exposed", ["a", "*"], rest(A, B, C), [RELOAD, REACH]],
    ["a tool added where the exposure list is empty", [], rest(A, B, C), [RELOAD, REACH]],
  ];
  it.each(NARROWED)("says what publishing does for %s", (_, exposed, after, words) => {
    expect(whenWords({ name: "invoices", paused: false, which: "tools", before: exposing(rest(A, B), exposed), after: exposing(after, exposed), changed: true })).toEqual(words);
  });

  it("keeps the Settings sheet's sentence about tools left out whole", () => {
    const remote: ManifestDoc = { straza: { runtime: { kind: "remote" }, exposure: { tools: ["*"] } } };
    const narrowed: ManifestDoc = { straza: { runtime: { kind: "remote" }, exposure: { tools: ["a"] } } };
    expect(whenWords({ name: "notes", paused: false, which: "settings", before: remote, after: narrowed, changed: true })).toEqual([
      "Straza reconnects to the server.",
      LEFT + " Access rows that name them stay and reach nothing until you expose them again.",
    ]);
  });
});
