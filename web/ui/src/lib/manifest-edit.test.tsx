import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import { readImport } from "@/components/wizard/import-reader";
import type { Credential, ManifestDoc } from "./api";
import { toYAML } from "./manifest";
import {
  type ChangeRow, type Connection, type CredentialEdit, type Settings, changeRows, coveredBy, editBaseUrl, editConnection, editCredential, editSettings, injectMoves, joinArgs,
  readConnection, readCredential, readSettings, restNamesNew, restRemoves, splitArgs,
} from "./manifest-edit";
import { type RestToolDoc, editRestTools } from "./rest-model";
import { PLACE, RESERVE, UPLOAD, UPLOAD_KEY } from "@/test/address-fixture";

// The fixtures are stored manifests as GET /v1/admin/apps answers them:
// the JSON of the parsed app.yaml with the server's defaults applied.
const MIDPOINT: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "midpoint", description: "midPoint IGA operations, per-user identity." },
  server: { name: "io.github.evolveum/midpoint-mcp", version: "0.3.1-dev", description: "midPoint over MCP", remotes: [{ type: "streamable-http", url: "http://mcp-midpoint-http:3001/mcp" }] },
  straza: {
    runtime: { kind: "remote", remote: { url: "http://mcp-midpoint-http:3001/mcp", auth: "inject" } },
    credential: { kind: "oauth", agents: "own", oauth: { provider: "keycloak", scopes: ["openid"] }, inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } },
    exposure: { tools: ["*"] },
    limits: { rps: 10 },
  },
};
const SCOUT: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "scout-tools", description: "Search and read the team's scouting notes." },
  server: { name: "scout-tools", version: "0" },
  straza: {
    runtime: { kind: "remote", remote: { url: "http://scout-tools.internal:8080/mcp", auth: "inject" } },
    credential: { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } },
    exposure: { tools: ["*"] },
  },
};
const ECHO: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "u3-echo" },
  server: { name: "io.github.straza/u3-echo", version: "0.1.0" },
  straza: {
    runtime: { kind: "command", command: { exec: "/var/lib/straza/u3-echo", args: ["--stdio"], env: [{ name: "LOG_LEVEL", value: "info" }], workdir: "/var/lib/straza" } },
    credential: { kind: "static", inject: { as: "env", name: "ECHO_TOKEN", template: "{{secret}}" } },
    exposure: { tools: ["*"] },
  },
};
const CUSTOM: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "legacy-api" },
  server: { name: "legacy-api", version: "2" },
  straza: {
    runtime: { kind: "remote", remote: { url: "https://legacy.internal/mcp", auth: "inject" } },
    credential: { kind: "static", inject: { as: "header", name: "Authorization", template: "Token {{secret}}" } },
    exposure: { tools: ["*"] },
  },
};
const PATTERNS: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "notes", namespace: "team-a" },
  server: { name: "notes", version: "1.4.0" },
  straza: {
    runtime: { kind: "remote", remote: { url: "http://notes.internal/mcp", auth: "passthrough" } },
    exposure: { tools: ["read_*", "search_notes", "gone_tool"] },
    limits: { cpu: "500m", mem: "256Mi", rps: 5 },
  },
};
// PLAY is a REST API server that gets its own token with a private key,
// and PLAY_HIDDEN the same server as the list answers it when the secret
// scan masked its client id.
const PLAY: ManifestDoc = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "play" },
  server: { name: "play", version: "0" },
  straza: {
    runtime: { kind: "rest", rest: { baseUrl: "https://androidpublisher.googleapis.com", tools: [{ name: "reviews_list", access: "read", description: "Lists the reviews.", request: { method: "GET", path: "/reviews" } }] } },
    credential: { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", scopes: ["https://www.googleapis.com/auth/androidpublisher", "openid"] } },
    exposure: { tools: ["*"] },
  },
};
const PLAY_HIDDEN: ManifestDoc = { ...PLAY, straza: { ...PLAY.straza, credential: { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "[REDACTED]" } } } };
const FIXTURES: [string, ManifestDoc][] = [["midpoint", MIDPOINT], ["scout-tools", SCOUT], ["u3-echo", ECHO], ["legacy-api", CUSTOM], ["notes", PATTERNS], ["play", PLAY], ["play with a masked client id", PLAY_HIDDEN]];
const TOOLS = ["read_note", "search_notes", "list_tags", "create_note", "delete_note"];

const copy = <T,>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
// without drops the dotted paths from a copy, so what remains is what an
// edit must leave exactly as installed.
function without(doc: ManifestDoc, paths: string[]): unknown {
  const out = copy(doc) as Record<string, unknown>;
  for (const p of paths) {
    const keys = p.split(".");
    let at: Record<string, unknown> | undefined = out;
    for (const k of keys.slice(0, -1)) at = at && (at[k] as Record<string, unknown> | undefined);
    if (at) delete at[keys[keys.length - 1]];
  }
  return out;
}

const conn = (doc: ManifestDoc, p: Partial<Connection>) => editConnection(doc, { ...readConnection(doc), ...p });
const cred = (doc: ManifestDoc, p: Partial<CredentialEdit>) => editCredential(doc, { ...readCredential(doc), ...p });
const sets = (doc: ManifestDoc, p: Partial<Settings>) => editSettings(doc, { ...readSettings(doc, TOOLS), ...p }, TOOLS);

describe("the Change sheets' edit model", () => {
  it.each(FIXTURES)("gives back %s unchanged from a read then a write with no change, and never touches the input", (_, doc) => {
    const before = copy(doc);
    expect(editConnection(doc, readConnection(doc))).toEqual(before);
    expect(editCredential(doc, readCredential(doc))).toEqual(before);
    expect(editSettings(doc, readSettings(doc, TOOLS), TOOLS)).toEqual(before);
    expect(doc).toEqual(before);
  });

  const OWN = { connection: ["straza.runtime"], credential: ["straza.credential"], settings: ["metadata.description", "straza.exposure", "straza.limits"] };
  const EDITS: [string, keyof typeof OWN, ManifestDoc, () => ManifestDoc][] = [
    ["a new address on midpoint", "connection", MIDPOINT, () => conn(MIDPOINT, { url: "https://midpoint.internal/mcp" })],
    ["a new argument on u3-echo", "connection", ECHO, () => conn(ECHO, { args: "--stdio --verbose" })],
    ["a new variable on u3-echo", "connection", ECHO, () => conn(ECHO, { env: [{ name: "LOG_LEVEL", value: "debug" }, { name: "TZ", value: "UTC" }] })],
    ["each caller's own token on scout-tools", "credential", SCOUT, () => cred(SCOUT, { kind: "token", agents: "shared" })],
    ["new scopes on midpoint", "credential", MIDPOINT, () => cred(MIDPOINT, { scopes: "openid profile" })],
    ["a new header shape on legacy-api", "credential", CUSTOM, () => cred(CUSTOM, { sent: "header", headerName: "X-Legacy-Key" })],
    ["picked tools and a timeout on midpoint", "settings", MIDPOINT, () => sets(MIDPOINT, { expose: "only", picked: ["read_note"], timeout: "45", desc: "" })],
    ["no rate limit on notes", "settings", PATTERNS, () => sets(PATTERNS, { rps: "" })],
  ];
  it.each(EDITS)("changes only its own block for %s", (_, card, doc, edit) => {
    const after = edit();
    expect(without(after, OWN[card])).toEqual(without(doc, OWN[card]));
    expect(after).not.toEqual(doc);
  });

  it("keeps every key of the installed block that the card does not show", () => {
    const mp = conn(MIDPOINT, { url: "https://midpoint.internal/mcp" });
    expect(mp.straza?.runtime).toEqual({ kind: "remote", remote: { url: "https://midpoint.internal/mcp", auth: "inject" } });
    const echo = conn(ECHO, { args: "--stdio --verbose" });
    expect(echo.straza?.runtime?.command).toEqual({ exec: "/var/lib/straza/u3-echo", args: ["--stdio", "--verbose"], env: [{ name: "LOG_LEVEL", value: "info" }], workdir: "/var/lib/straza" });
    const scopes = cred(MIDPOINT, { scopes: "openid profile" }).straza?.credential;
    expect(scopes).toEqual({ kind: "oauth", agents: "own", oauth: { provider: "keycloak", scopes: ["openid", "profile"] }, inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } });
  });

  it("drops the old runtime block when the kind changes and writes the new one", () => {
    const oci = conn(ECHO, { kind: "oci", image: "ghcr.io/straza/u3-echo:0.1.0" });
    expect(oci.straza?.runtime).toEqual({ kind: "oci", oci: { image: "ghcr.io/straza/u3-echo:0.1.0" } });
    expect(oci.straza?.credential).toEqual(ECHO.straza?.credential);
    expect(conn(ECHO, { kind: "oci", image: "x" }).straza?.runtime?.command).toBeUndefined();
    expect(conn(conn(ECHO, { kind: "remote" }), {}).straza?.runtime?.kind).toBe("remote");
    expect(editConnection(ECHO, { ...readConnection(ECHO), kind: "oci", image: "x", exec: "changed" })).toEqual(conn(ECHO, { kind: "oci", image: "x" }));
    expect(editConnection(ECHO, { ...readConnection(ECHO), kind: "command" })).toEqual(ECHO);
  });

  const MOVES: [string, ManifestDoc, Partial<Connection>, NonNullable<ManifestDoc["straza"]>["credential"]][] = [
    ["from HTTP to a command, into the variable the sheet asks for", SCOUT, { kind: "command", exec: "/usr/local/bin/scout", envName: " SCOUT_TOKEN " },
      { kind: "static", inject: { as: "env", name: "SCOUT_TOKEN", template: "{{secret}}" } }],
    ["from a command to HTTP, into the named header the sheet asks for", ECHO, { kind: "remote", url: "https://echo.internal/mcp", sent: "header", headerName: "X-Echo-Key" },
      { kind: "static", inject: { as: "header", name: "X-Echo-Key", template: "{{secret}}" } }],
    ["from a command to HTTP, as a bearer token", ECHO, { kind: "remote", url: "https://echo.internal/mcp", sent: "bearer" },
      { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }],
    ["from a command to a container, where the variable still fits", ECHO, { kind: "oci", image: "ghcr.io/straza/u3-echo:0.1.0" }, ECHO.straza?.credential],
  ];
  it.each(MOVES)("rewrites how the shared secret travels %s", (_, doc, p, want) => {
    const after = conn(doc, p);
    expect(after.straza?.credential).toEqual(want);
    expect(injectMoves(doc, p.kind || "")).toBe(JSON.stringify(want) !== JSON.stringify(doc.straza?.credential));
  });

  it("keeps a template the cards cannot write unless the sent-as choice or the kind changes", () => {
    const read = readCredential(CUSTOM);
    expect(read.sent).toBe("keep");
    expect(cred(CUSTOM, {}).straza?.credential).toEqual(CUSTOM.straza?.credential);
    expect(conn(CUSTOM, { url: "https://legacy.example/mcp" }).straza?.credential).toEqual(CUSTOM.straza?.credential);
    expect(cred(CUSTOM, { sent: "bearer" }).straza?.credential?.inject).toEqual({ as: "header", name: "Authorization", template: "Bearer {{secret}}" });
    expect(cred(CUSTOM, { kind: "token", sent: "bearer" }).straza?.credential).toEqual({ kind: "token", agents: "own", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } });
  });

  const KINDS: [string, Partial<CredentialEdit>, NonNullable<ManifestDoc["straza"]>["credential"] | undefined][] = [
    ["none drops the block", { kind: "none" }, undefined],
    ["a token server takes agents and the sent-as shape", { kind: "token", agents: "sponsor", sent: "header", headerName: "X-Scout-Token" },
      { kind: "token", agents: "sponsor", inject: { as: "header", name: "X-Scout-Token", template: "{{secret}}" } }],
    ["a sign-in server always sends a bearer header", { kind: "oauth", agents: "own", provider: "keycloak", scopes: "openid, profile" },
      { kind: "oauth", agents: "own", oauth: { provider: "keycloak", scopes: ["openid", "profile"] }, inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }],
  ];
  it.each(KINDS)("writes a new credential kind in the wizard's shape: %s", (_, p, want) => {
    expect(cred(SCOUT, p).straza?.credential).toEqual(want);
  });

  it("keeps patterns and names the checkboxes cannot show, and cpu and mem with them", () => {
    const read = readSettings(PATTERNS, TOOLS);
    expect(read).toEqual({ desc: "", expose: "only", picked: ["search_notes"], kept: ["read_*", "gone_tool"], rps: "5", timeout: "" });
    const more = sets(PATTERNS, { picked: ["read_note", "search_notes"] });
    expect(more.straza?.exposure?.tools).toEqual(["read_*", "search_notes", "gone_tool", "read_note"]);
    expect(more.straza?.limits).toEqual({ cpu: "500m", mem: "256Mi", rps: 5 });
    expect(sets(PATTERNS, { rps: "", timeout: "45" }).straza?.limits).toEqual({ cpu: "500m", mem: "256Mi", timeoutSeconds: 45 });
    expect(sets(PATTERNS, { rps: "" }).straza?.limits).toEqual({ cpu: "500m", mem: "256Mi" });
    expect(sets(PATTERNS, { expose: "all" }).straza?.exposure).toEqual({ tools: ["*"] });
    expect(sets(MIDPOINT, { rps: "" }).straza?.limits).toBeUndefined();
    expect(sets(SCOUT, { rps: "2.5" }).straza?.limits).toEqual({ rps: 2.5 });
    expect(sets(MIDPOINT, { desc: "  Reads allowed.  " }).metadata).toEqual({ name: "midpoint", description: "Reads allowed." });
    expect(sets(MIDPOINT, { desc: "" }).metadata).toEqual({ name: "midpoint" });
  });

  it("writes YAML that reads back in the shape the server expects", () => {
    const moved = readImport(toYAML(conn(SCOUT, { kind: "command", exec: "/usr/local/bin/scout", args: '--stdio --title "Scout notes"', envName: "SCOUT_TOKEN", env: [{ name: "TZ", value: "UTC" }] })));
    expect(moved).toMatchObject({
      kind: "command", exec: "/usr/local/bin/scout", args: ["--stdio", "--title", "Scout notes"], env: [{ name: "TZ", value: "UTC" }],
      credential: { kind: "static", as: "env", name: "SCOUT_TOKEN", template: "{{secret}}" },
    });
    expect(toYAML(conn(ECHO, { args: "--stdio --verbose" }))).toBe([
      "apiVersion: straza.dev/v1beta1",
      "kind: App",
      "metadata:",
      "  name: u3-echo",
      "server:",
      "  name: io.github.straza/u3-echo",
      "  version: 0.1.0",
      "straza:",
      "  runtime:",
      "    kind: command",
      "    command:",
      "      exec: /var/lib/straza/u3-echo",
      "      args:",
      '        - "--stdio"',
      '        - "--verbose"',
      "      env:",
      "        - name: LOG_LEVEL",
      "          value: info",
      "      workdir: /var/lib/straza",
      "  credential:",
      "    kind: static",
      "    inject:",
      "      as: env",
      "      name: ECHO_TOKEN",
      '      template: "{{secret}}"',
      "  exposure:",
      "    tools:",
      '      - "*"',
      "",
    ].join("\n"));
    const limits = toYAML(sets(PATTERNS, { rps: "10", timeout: "45" }));
    expect(limits).toContain("  limits:\n    cpu: 500m\n    mem: 256Mi\n    rps: 10\n    timeoutSeconds: 45\n");
  });

  // A value a YAML decoder resolves to another type has to travel quoted.
  // The registry record is stored verbatim, so rewriting one of its values
  // would change what the record says, and .inf or .nan would be refused.
  const QUOTED = [
    ["a date", "2025-09-09"], ["a timestamp", "2025-09-09T10:30:00Z"], ["hexadecimal", "0x1F"], ["octal", "0o17"], ["binary", "0b1010"],
    ["an exponent", "1e3"], ["a leading dot float", ".5"], ["a trailing dot float", "1."], ["an underscored number", "1_000"],
    ["a signed number", "-12"], ["infinity", ".inf"], ["negative infinity", "-.Inf"], ["not a number", ".NaN"],
    ["a boolean word", "yes"], ["a boolean word in caps", "OFF"], ["the short boolean", "n"], ["true", "True"],
    ["null", "Null"], ["a tilde", "~"], ["a plain integer", "42"], ["the secret placeholder", "Bearer {{secret}}"],
  ];
  it.each(QUOTED)("quotes a value a decoder would read as something other than a string: %s", (_, value) => {
    expect(toYAML({ server: { field: value } })).toBe('server:\n  field: ' + JSON.stringify(value) + "\n");
  });

  const PLAIN = [
    ["a URL", "http://scout-tools.internal:8080/mcp"], ["an executable path", "/usr/local/bin/mcp-server"], ["a name with a dash", "scout-tools"],
    ["a version with three parts", "0.3.1-dev"], ["an image reference", "ghcr.io/org/server:1.2"], ["an api version", "straza.dev/v1beta1"],
    ["a tool name", "read_note"], ["a sentence", "Search and read the team's scouting notes."], ["a variable name", "SCOUT_TOKEN"],
  ];
  it.each(PLAIN)("keeps a plain string plain: %s", (_, value) => {
    expect(toYAML({ field: value })).toBe("field: " + value + "\n");
  });

  it("carries a registry record's own values through an edit unchanged", () => {
    const dated: ManifestDoc = { ...SCOUT, server: { name: "scout-tools", version: "1.4", published: "2025-09-09", weight: "0x1F" } };
    const yaml = toYAML(conn(dated, { url: "https://scout-tools.internal/mcp" }));
    expect(yaml).toContain('  published: "2025-09-09"\n');
    expect(yaml).toContain('  weight: "0x1F"\n');
    expect(yaml).toContain('  version: "1.4"\n');
  });

  it("reads an exposure pattern the way the manager's glob does", () => {
    expect(coveredBy(["read_*"], "read_note")).toBe("read_*");
    expect(coveredBy(["read_*"], "search_notes")).toBe("");
    expect(coveredBy(["*_note", "gone_tool"], "read_note")).toBe("*_note");
    expect(coveredBy(["get.*"], "get.one")).toBe("get.*");
    expect(coveredBy(["get.*"], "getxone")).toBe("");
    expect(coveredBy(["gone_tool"], "gone_tool")).toBe("");
  });

  it("names each changed field with its words now and after saving", () => {
    expect(changeRows(SCOUT, conn(SCOUT, { url: "https://scout-tools.internal/mcp" }))).toEqual([["Address", "http://scout-tools.internal:8080/mcp", "https://scout-tools.internal/mcp"]]);
    expect(changeRows(SCOUT, conn(SCOUT, { kind: "command", exec: "/usr/local/bin/scout", envName: "SCOUT_TOKEN" })).map((r) => r[0])).toEqual(["Transport", "Executable", "Sent as", "Rate limit"]);
    expect(changeRows(SCOUT, conn(SCOUT, { kind: "command", exec: "/usr/local/bin/scout", envName: "SCOUT_TOKEN" }), 30, 20)[3]).toEqual(
      ["Rate limit", "20 calls per second, per session, the default.", "Not limited."]);
    expect(changeRows(ECHO, conn(ECHO, { kind: "oci", image: "ghcr.io/straza/u3-echo:0.1.0" }))).toEqual([
      ["Transport", "stdio, a process Straza starts on the strazad host", "A container Straza runs with docker on the strazad host"],
      ["Environment", "LOG_LEVEL=info", "none"],
      ["Image", "none", "ghcr.io/straza/u3-echo:0.1.0"],
    ]);
    expect(changeRows(SCOUT, cred(SCOUT, { kind: "token", agents: "shared" }))).toEqual([
      ["Type", "One shared secret", "Each person's own token"],
      ["Sent as", "Authorization: Bearer <secret>", "Authorization: Bearer <the person's token>"],
      ["Agents with nothing of their own", "not asked", "Use this server's shared secret."],
    ]);
    expect(changeRows(MIDPOINT, sets(MIDPOINT, { rps: "", timeout: "45", expose: "only", picked: ["read_note", "search_notes"] }), 30, 20)).toEqual([
      ["Tools exposed", "All tools, including ones it adds later.", "Only read_note, search_notes."],
      ["Rate limit", "10 calls per second, per session.", "20 calls per second, per session, the default."],
      ["Per-call timeout", "30 s per call, the server-wide default.", "45 s per call."],
    ]);
    expect(changeRows(MIDPOINT, MIDPOINT)).toEqual([]);
  });

  it("names a REST API server's transport in its long words and its rate as the remote default", () => {
    const rest: ManifestDoc = { straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.invoicely.example/v2", tools: [] } }, limits: { rps: 10 } } };
    expect(changeRows(SCOUT, rest, 30, 20)[0]).toEqual(["Transport", "Streamable HTTP", "A REST API Straza calls itself, with one request for each tool"]);
    expect(changeRows(rest, sets(rest, { rps: "" }), 30, 20)).toEqual([["Rate limit", "10 calls per second, per session.", "20 calls per second, per session, the default."]]);
  });

  it("writes arguments as words and reads the same arguments back", () => {
    const args = ["--title", "My Server", "", 'say "hi"', "C:\\tools"];
    expect(joinArgs(args)).toBe('--title "My Server" "" "say \\"hi\\"" C:\\tools');
    expect(splitArgs(joinArgs(args))).toEqual(args);
    expect(splitArgs("  --stdio   --port 8080 ")).toEqual(["--stdio", "--port", "8080"]);
  });
});

// INVOICES is a REST API server's whole stored document as the servers list
// answers it: fixed headers, one of them masked, a credential block,
// limits, and a member this console does not know in the rest block and in
// a tool. A change of its tools or its base address changes only those.
const LIST: RestToolDoc = { name: "list", access: "read", description: "Lists the invoices.", request: { method: "GET", path: "/invoices" },
  params: { status: { in: "query", type: "string", enum: ["open", "paid"], description: "Only invoices in this state." } }, responseHeaders: ["X-Total-Count"] };
const SEND: RestToolDoc = { name: "send", access: "write", description: "Sends one invoice.", request: { method: "POST", path: "/invoices/{id}/send", encoding: "json" },
  params: { id: { in: "path", type: "string", required: true } }, body: { type: "object", properties: { note: { type: "string" } } }, maxResponseBytes: 4096, futureMember: { kept: true } };
const REMOVE: RestToolDoc = { name: "remove", access: "destructive", description: "Removes one customer.", request: { method: "DELETE", path: "/customers/{id}" } };
const INVOICES = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "invoices", description: "The company's invoices." },
  server: { name: "invoices", version: "0" },
  straza: {
    runtime: { kind: "rest", rest: {
      baseUrl: "https://api.invoicely.example/v2",
      headers: [{ name: "Accept-Version", value: "2024-10" }, { name: "X-Tenant", value: "[REDACTED]" }],
      tools: [LIST, SEND, REMOVE],
      futureBlock: { kept: [1, "two"] },
    } },
    credential: { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } },
    limits: { rps: 10, timeoutSeconds: 45 },
  },
} as ManifestDoc;
const toolsOf = (doc: ManifestDoc) => (doc.straza?.runtime?.rest?.tools || []) as RestToolDoc[];
const withTools = (tools: RestToolDoc[]): ManifestDoc => {
  const out = JSON.parse(JSON.stringify(INVOICES)) as ManifestDoc;
  (out.straza?.runtime?.rest as { tools: RestToolDoc[] }).tools = tools;
  return out;
};

describe("the edits of a REST API server's Change sheets", () => {
  it("changes one tool and leaves the whole rest of the document as it was, in its data and in the YAML", () => {
    const before = JSON.stringify(INVOICES);
    const out = editRestTools(INVOICES, [LIST, { ...SEND, description: "Sends one invoice by mail." }, REMOVE]);
    const want = JSON.parse(before);
    want.straza.runtime.rest.tools[1].description = "Sends one invoice by mail.";
    expect(out).toEqual(want);
    expect(parse(toYAML(out))).toEqual(want);
    expect(JSON.stringify(INVOICES)).toBe(before);
  });

  it("gives back the stored document for the stored tools", () => {
    expect(editRestTools(INVOICES, toolsOf(INVOICES))).toEqual(INVOICES);
  });

  it.each<[string, string, string]>([
    ["a new address", "https://api.invoicely.example/v3", "https://api.invoicely.example/v3"],
    ["a new address with spaces around it", "  https://eu.invoicely.example/v2 ", "https://eu.invoicely.example/v2"],
    ["the stored address", "https://api.invoicely.example/v2", "https://api.invoicely.example/v2"],
  ])("sets %s by path and leaves the whole rest of the document as it was", (_case, typed, stored) => {
    const before = JSON.stringify(INVOICES);
    const out = editBaseUrl(INVOICES, typed);
    const want = JSON.parse(before);
    want.straza.runtime.rest.baseUrl = stored;
    expect(out).toEqual(want);
    expect(parse(toYAML(out))).toEqual(want);
    expect(JSON.stringify(INVOICES)).toBe(before);
  });

  // A tool is the same tool before and after when its request and its
  // name match, else when its request matches, so a rename keeps its row.
  // A tool that keeps its name and changes otherwise is marked changed.
  const ROWS: [string, RestToolDoc[], ChangeRow[]][] = [
    ["no change", [LIST, SEND, REMOVE], []],
    ["the tools in another order", [REMOVE, LIST, SEND], []],
    ["a tool removed", [LIST, SEND], [["DELETE /customers/{id}", "remove", "none"]]],
    ["a tool added", [LIST, SEND, REMOVE, { ...REMOVE, name: "payments_list", request: { method: "GET", path: "/payments" } }], [["GET /payments", "none", "payments_list"]]],
    ["a tool renamed", [LIST, { ...SEND, name: "deliver" }, REMOVE], [["POST /invoices/{id}/send", "send", "deliver"]]],
    ["a tool that keeps its name and changes its description", [{ ...LIST, description: "Lists them." }, SEND, REMOVE], [["GET /invoices", "list", "list", true]]],
    ["a tool that keeps its name and changes its access", [LIST, { ...SEND, access: "destructive" }, REMOVE], [["POST /invoices/{id}/send", "send", "send", true]]],
    ["a tool that keeps its name and changes a member this console does not know", [LIST, { ...SEND, futureMember: { kept: false } }, REMOVE], [["POST /invoices/{id}/send", "send", "send", true]]],
    ["a tool renamed that also changes otherwise", [LIST, { ...SEND, name: "deliver", access: "destructive" }, REMOVE], [["POST /invoices/{id}/send", "send", "deliver"]]],
    ["a tool written with its members in another order", [LIST, { futureMember: { kept: true }, ...SEND }, REMOVE], []],
    ["one added, one removed and one renamed", [{ ...LIST, name: "invoices_list" }, SEND, { ...REMOVE, name: "payments_list", request: { method: "GET", path: "/payments" } }],
      [["GET /invoices", "list", "invoices_list"], ["GET /payments", "none", "payments_list"], ["DELETE /customers/{id}", "remove", "none"]]],
  ];
  it.each(ROWS)("names each tool of %s by its request, with its name now and after publishing", (_case, tools, rows) => {
    expect(changeRows(INVOICES, withTools(tools), 30, 20)).toEqual(rows);
  });

  // A tool that sends a file to an address is named by its method and
  // hosts, and a tool whose from follows a rename is changed.
  const ADDRESS: [string, RestToolDoc[], ChangeRow[]][] = [
    ["no change", [RESERVE, UPLOAD], []],
    ["its description changed", [RESERVE, { ...UPLOAD, description: "Sends it." }], [[UPLOAD_KEY, "upload_send", "upload_send", true]]],
    ["the tool it takes its address from renamed", [{ ...RESERVE, name: "reserve" }, { ...UPLOAD, request: { ...UPLOAD.request, address: { ...UPLOAD.request.address, from: { reserve: PLACE } } } }],
      [["POST /v1/appAssetLibraryImages", "asset_image_reserve", "reserve"], [UPLOAD_KEY, "upload_send", "upload_send", true]]],
    ["the tool removed", [RESERVE], [[UPLOAD_KEY, "upload_send", "none"]]],
  ];
  it.each(ADDRESS)("names a tool that sends a file to an address by its hosts, with %s", (_case, tools, rows) => {
    expect(changeRows(withTools([RESERVE, UPLOAD]), withTools(tools), 30, 20)).toEqual(rows);
  });

  it("pairs a tool with the stored tool of its request and name before another of the same request", () => {
    const twins = [{ ...LIST, name: "list_open" }, { ...LIST, name: "list_paid" }];
    expect(changeRows(withTools(twins), withTools([twins[1]]), 30, 20)).toEqual([["GET /invoices", "list_open", "none"]]);
  });

  it("names a new base address", () => {
    expect(changeRows(INVOICES, editBaseUrl(INVOICES, "https://api.invoicely.example/v3"), 30, 20)).toEqual([
      ["Base address", "https://api.invoicely.example/v2", "https://api.invoicely.example/v3"],
    ]);
  });

  // The fixed headers are named in the document's order, never with a
  // value. A header whose value changes under its name reads its name,
  // changed, and a masked value sent back as the mask is no change.
  const VERSION = { name: "Accept-Version", value: "2024-10" };
  const TENANT = { name: "X-Tenant", value: "[REDACTED]" };
  const withHeaders = (headers?: { name: string; value: string }[]): ManifestDoc => {
    const out = JSON.parse(JSON.stringify(INVOICES));
    if (headers) out.straza.runtime.rest.headers = headers;
    else delete out.straza.runtime.rest.headers;
    return out as ManifestDoc;
  };
  const HEADERS: [string, ManifestDoc, ManifestDoc, string[][]][] = [
    ["no change", INVOICES, withHeaders([VERSION, TENANT]), []],
    ["a header added", INVOICES, withHeaders([VERSION, TENANT, { name: "X-Region", value: "eu-west" }]), [["Fixed headers", "Accept-Version, X-Tenant", "Accept-Version, X-Tenant, X-Region"]]],
    ["a header removed", INVOICES, withHeaders([TENANT]), [["Fixed headers", "Accept-Version, X-Tenant", "X-Tenant"]]],
    ["a value changed", INVOICES, withHeaders([{ ...VERSION, value: "2025-01" }, TENANT]), [["Fixed headers", "Accept-Version, X-Tenant", "Accept-Version (changed), X-Tenant"]]],
    ["a masked value set anew", INVOICES, withHeaders([VERSION, { ...TENANT, value: "acme-eu" }]), [["Fixed headers", "Accept-Version, X-Tenant", "Accept-Version, X-Tenant (changed)"]]],
    ["the headers in another order", INVOICES, withHeaders([TENANT, VERSION]), [["Fixed headers", "Accept-Version, X-Tenant", "X-Tenant, Accept-Version"]]],
    ["every header removed", INVOICES, withHeaders([]), [["Fixed headers", "Accept-Version, X-Tenant", "none"]]],
    ["the headers block removed", INVOICES, withHeaders(), [["Fixed headers", "Accept-Version, X-Tenant", "none"]]],
    ["a first header", withHeaders(), withHeaders([VERSION]), [["Fixed headers", "none", "Accept-Version"]]],
    ["an empty list for no block", withHeaders(), withHeaders([]), []],
  ];
  it.each(HEADERS)("names the fixed headers of %s, never a value", (_case, before, after, rows) => {
    const got = changeRows(before, after, 30, 20);
    expect(got).toEqual(rows);
    for (const value of ["2024-10", "2025-01", "[REDACTED]", "acme-eu", "eu-west"]) expect(JSON.stringify(got)).not.toContain(value);
  });

  const ADDED = { ...REMOVE, name: "payments_list", request: { method: "GET", path: "/payments" } };
  it.each<[string, RestToolDoc[], boolean, boolean]>([
    ["a tool removed", [LIST, SEND], true, false],
    ["a tool renamed", [LIST, { ...SEND, name: "deliver" }, REMOVE], false, true],
    ["a tool added", [LIST, SEND, REMOVE, ADDED], false, true],
    ["a tool changed under its name", [LIST, { ...SEND, access: "destructive" }, REMOVE], false, false],
    ["no change", [LIST, SEND, REMOVE], false, false],
  ])("says whether %s removes a tool and whether it adds or renames one", (_case, tools, removes, names) => {
    expect(restRemoves(INVOICES, withTools(tools))).toBe(removes);
    expect(restNamesNew(INVOICES, withTools(tools))).toBe(names);
  });
});

describe("the Credential sheet's edit of a server's own token", () => {
  const URL_ = "https://oauth2.googleapis.com/token";
  const SA = "sa@p.iam.gserviceaccount.com";
  const SCOPES = ["https://www.googleapis.com/auth/androidpublisher", "openid"];

  it("reads the stored block into the fields, and a masked value as an empty field it marks hidden", () => {
    expect(readCredential(PLAY)).toMatchObject({ kind: "service_token", grant: "assertion", tokenUrl: URL_, clientId: SA, tokenScopes: SCOPES.join(" "), hidden: [] });
    expect(readCredential(PLAY_HIDDEN)).toMatchObject({ kind: "service_token", grant: "assertion", tokenUrl: URL_, clientId: "", tokenScopes: "", hidden: ["clientId"] });
    expect(readCredential(INVOICES)).toMatchObject({ kind: "static", grant: "secret", tokenUrl: "", clientId: "", tokenScopes: "", hidden: [] });
  });

  // Each case is a stored document, what the person changes, and the
  // credential block the sheet writes. A field left as it was read keeps
  // its stored value, a mask included, so strazad sees no change there.
  const EDITS: [string, ManifestDoc, Partial<CredentialEdit>, Credential][] = [
    ["new scopes beside a masked client id", PLAY_HIDDEN, { tokenScopes: "openid" },
      { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: URL_, clientId: "[REDACTED]", scopes: ["openid"] } }],
    ["a client id typed in place of the mask, trimmed", PLAY_HIDDEN, { clientId: " other@p.iam.gserviceaccount.com " },
      { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: URL_, clientId: "other@p.iam.gserviceaccount.com" } }],
    ["a client id typed and cleared again, which keeps the mask", PLAY_HIDDEN, { clientId: "" }, PLAY_HIDDEN.straza?.credential as Credential],
    ["every scope removed", PLAY, { tokenScopes: "  " }, { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: URL_, clientId: SA } }],
    ["the proof changed to a client secret", PLAY, { grant: "secret" }, { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: URL_, clientId: SA, scopes: SCOPES } }],
    ["a new token address, trimmed", PLAY, { tokenUrl: " https://oauth2.example.com/token " }, { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://oauth2.example.com/token", clientId: SA, scopes: SCOPES } }],
    ["a server's own token in place of one shared secret, with no inject and no agents", INVOICES, { kind: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", tokenScopes: "invoices.read" },
      { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", scopes: ["invoices.read"] } }],
    ["one shared secret in place of a server's own token", PLAY, { kind: "static", sent: "bearer" }, { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }],
  ];
  it.each(EDITS)("writes %s and leaves every other key as stored", (_case, doc, p, want) => {
    const before = JSON.stringify(doc);
    const after = cred(doc, p);
    expect(after.straza?.credential).toEqual(want);
    expect(without(after, ["straza.credential"])).toEqual(without(doc, ["straza.credential"]));
    expect(JSON.stringify(doc)).toBe(before);
  });

  it("writes a new block in the order strazad keeps it", () => {
    const block = cred(INVOICES, { kind: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", tokenScopes: "a" }).straza?.credential;
    expect(Object.keys(block || {})).toEqual(["kind", "serviceToken"]);
    expect(Object.keys(block?.serviceToken || {})).toEqual(["grant", "tokenUrl", "clientId", "scopes"]);
  });

  // Each case is a change and its rows in What changes.
  const ROWS: [string, ManifestDoc, ManifestDoc, string[][]][] = [
    ["no change, a mask included", PLAY_HIDDEN, cred(PLAY_HIDDEN, {}), []],
    ["a server's own token in place of one shared secret", INVOICES, cred(INVOICES, { kind: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client" }), [
      ["Type", "One shared secret", "Server's own token"],
      ["Sent as", "Authorization: Bearer <secret>", "Authorization: Bearer <token>"],
      ["Proves itself with", "none", "a client secret"],
      ["Token address", "none", "https://login.example.com/oauth2/token"],
      ["Client id", "none", "invoices-client"],
    ]],
    ["the proof", PLAY, cred(PLAY, { grant: "secret" }), [["Proves itself with", "a private key", "a client secret"]]],
    ["new scopes", PLAY, cred(PLAY, { tokenScopes: "openid" }), [["Scopes", SCOPES.join(" "), "openid"]]],
    ["every scope removed", PLAY, cred(PLAY, { tokenScopes: "" }), [["Scopes", SCOPES.join(" "), "none"]]],
    ["a first scope", PLAY_HIDDEN, cred(PLAY_HIDDEN, { tokenScopes: "openid" }), [["Scopes", "none", "openid"]]],
    ["a new token address and client id", PLAY, cred(PLAY, { tokenUrl: "https://oauth2.example.com/token", clientId: "other" }), [["Token address", URL_, "https://oauth2.example.com/token"], ["Client id", SA, "other"]]],
    ["a client id typed in place of the mask", PLAY_HIDDEN, cred(PLAY_HIDDEN, { clientId: "other" }), [["Client id", "[REDACTED]", "other"]]],
    ["one shared secret in place of a server's own token", PLAY, cred(PLAY, { kind: "static", sent: "bearer" }), [["Type", "Server's own token", "One shared secret"], ["Sent as", "Authorization: Bearer <token>", "Authorization: Bearer <secret>"]]],
  ];
  it.each(ROWS)("names the fields of a server's own token for %s", (_case, before, after, rows) => {
    expect(changeRows(before, after, 30, 20)).toEqual(rows);
  });
});
