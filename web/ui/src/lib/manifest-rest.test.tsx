import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import { EMPTY_FORM, type Form, buildManifest, leaveRemote, manifestYAML, needsSecret } from "./manifest";
import { NO_SELECTION, type HeaderRow, type ImportTool, type RestToolDoc, type Selection, headerRow, keysOf, restHeaders, restRuntime, tickedTools, withEdit, withTick } from "./rest-model";
import { INVOICES, importTool } from "@/test/rest-fixture";

// The app.yaml of the wizard's REST API way: the runtime block of kind
// rest with the ticked tools, and the credential block of none or of one
// shared secret in a header, as strazad reads them back from the YAML.

const BASE = "https://api.invoicely.example/v2";
const REST: Form = { ...EMPTY_FORM, name: "invoices", mode: "rest", runtime: "rest", base: BASE };

// ODD is a tool whose members hold every shape a file can give: numbers,
// booleans, null, nested lists, keys and strings that a YAML reader would
// take for something else, and a member this console does not know.
const ODD = importTool("POST", "/reports/{reportId}/schedules", "report_schedule_create", "Schedules a report: weekly # or monthly.", {
  request: { method: "POST", path: "/reports/{reportId}/schedules", encoding: "json" },
  params: {
    reportId: { in: "path", type: "string", required: true, description: "- the report's id, such as rep_1" },
    on: { in: "query", type: "boolean", fixed: true },
    limit: { in: "query", type: "integer", enum: [1, 10, 100], description: "007" },
    "X-Trace": { in: "header", name: "X-Trace", type: "string", description: "{{secret}} is not sent here" },
  },
  body: {
    type: "object",
    properties: {
      every: { type: "string", enum: ["week", "month", "yes", "null", "1.0", "2026-12-08", "~"] },
      "<name>": { type: "string", description: "a: b" },
      notes: { type: "array", items: { type: "object", properties: { at: { type: "number", minimum: -1.5 } } } },
      grid: { type: "array", items: { type: "array", items: { type: "integer" } }, default: [[1, 2], []] },
      blank: { type: "string", description: "", default: null },
      lines: { type: "string", description: "first line\nsecond line\twith a tab " },
    },
    required: ["every"],
  },
  responseHeaders: ["Link", "X-Rate-Limit"],
  maxResponseBytes: 65536,
  futureMember: { kept: [true, null, "{{secret}}", "%pct", "@at", "`tick`"] },
});
const TOOLS: ImportTool[] = [...INVOICES.tools, ODD];
const KEYS = keysOf(TOOLS);

// sent builds the document for the form, the selection and the fixed
// header rows and reads it back from the YAML, as strazad reads what the
// console sends.
function sent(f: Form, s: Selection, rows: HeaderRow[] = []) {
  const yaml = manifestYAML(buildManifest(f, restRuntime(f.base.trim(), tickedTools(TOOLS, s), restHeaders(rows))));
  return parse(yaml) as { straza: { runtime: Record<string, unknown> & { rest: { baseUrl: string; headers?: unknown; tools: RestToolDoc[] } }; credential?: unknown }; [k: string]: unknown };
}
const all = (s: Selection) => KEYS.reduce((acc, k) => withTick(acc, k, true), s);

describe("the manifest of a REST API server", () => {
  // Each case is the credential answers and the block strazad reads.
  const credentials: [string, Partial<Form>, unknown][] = [
    ["no credential", { cred: "none" }, undefined],
    ["one shared secret as a bearer", { cred: "static", sentAs: "bearer" }, { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }],
    ["one shared secret as basic auth", { cred: "static", sentAs: "basic" }, { kind: "static", inject: { as: "header", name: "Authorization", template: "Basic {{secret}}" } }],
    ["one shared secret in a named header", { cred: "static", sentAs: "header", headerName: " X-Api-Key " }, { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } }],
    // A variable is not a way on a REST API server, so a choice left from
    // a command or a container becomes the named header.
    ["one shared secret with the variable of another way", { cred: "static", sentAs: "env", envName: "API_TOKEN", headerName: "X-Api-Key" }, { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } }],
    // A server's own token writes its block and nothing else under
    // credential: no inject and no agents. Scopes are absent when none was
    // typed, and split on spaces otherwise.
    ["a server's own token with a client secret and no scopes", { cred: "service_token", grant: "secret", tokenUrl: " https://login.example.com/oauth2/token ", clientId: " invoices-client ", tokenScopes: "  " },
      { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client" } }],
    ["a server's own token with a client secret and scopes", { cred: "service_token", grant: "secret", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", tokenScopes: " invoices.read   invoices.write " },
      { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", scopes: ["invoices.read", "invoices.write"] } }],
    ["a server's own token with a private key and no scopes", { cred: "service_token", grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com" },
      { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com" } }],
    ["a server's own token with a private key and scopes", { cred: "service_token", grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", tokenScopes: "https://www.googleapis.com/auth/cloud-platform" },
      { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", scopes: ["https://www.googleapis.com/auth/cloud-platform"] } }],
    ["a server's own token with the answers of other kinds left over", { cred: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", agents: "shared", sentAs: "header", headerName: "X-Api-Key", provider: "keycloak", scopes: "openid" },
      { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client" } }],
  ];
  it.each(credentials)("writes %s", (_case, over, want) => {
    const doc = sent({ ...REST, ...over }, all(NO_SELECTION));
    expect(doc.straza.credential).toEqual(want);
    expect(doc.straza.runtime.kind).toBe("rest");
    expect(doc.straza.runtime.rest.baseUrl).toBe(BASE);
    expect(doc.straza.runtime.rest.headers).toBeUndefined();
    expect(doc).toMatchObject({ apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "invoices" }, straza: { exposure: { tools: ["*"] } } });
  });

  // Each case is the picked kind, the runtime the wizard switches to, and
  // what the switch does to the pick. A caller kind stays on an HTTP way,
  // a REST API server's included, and drops to none on a process.
  const switches: [string, string, Partial<Form>][] = [
    ["token", "rest", {}],
    ["oauth", "rest", {}],
    ["token", "remote", {}],
    ["token", "command", { cred: "none" }],
    ["oauth", "oci", { cred: "none" }],
    ["static", "command", {}],
    // A server's own token works on a REST API server only.
    ["service_token", "rest", {}],
    ["service_token", "remote", { cred: "none" }],
    ["service_token", "command", { cred: "none" }],
    ["service_token", "oci", { cred: "none" }],
  ];
  it.each(switches)("keeps or drops the kind %s when the wizard switches to %s", (cred, runtime, want) => {
    expect(leaveRemote({ ...EMPTY_FORM, cred }, runtime)).toEqual(want);
  });

  it("writes the block of a server's own token in the order strazad keeps it", () => {
    const doc = sent({ ...REST, cred: "service_token", grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", tokenScopes: "a b" }, all(NO_SELECTION));
    const cred = doc.straza.credential as { serviceToken: Record<string, unknown> };
    expect(Object.keys(cred)).toEqual(["kind", "serviceToken"]);
    expect(Object.keys(cred.serviceToken)).toEqual(["grant", "tokenUrl", "clientId", "scopes"]);
  });

  it("stores the typed client secret or private key after the publish, as for one shared secret", () => {
    for (const grant of ["secret", "assertion"]) expect(needsSecret({ ...REST, cred: "service_token", grant })).toBe(true);
    expect(EMPTY_FORM.grant).toBe("secret");
  });

  // Each case is the rows of the fixed headers list and the headers
  // strazad reads, or undefined for no headers member.
  const row = (name: string, value: string): HeaderRow => ({ ...headerRow(), name, value });
  const fixed: [string, HeaderRow[], unknown][] = [
    ["no header for no row", [], undefined],
    ["no header for a row with nothing typed", [row("", "")], undefined],
    ["the headers in the order of the rows", [row("Notion-Version", "2022-06-28"), row(" Accept-Version ", "2")],
      [{ name: "Notion-Version", value: "2022-06-28" }, { name: "Accept-Version", value: "2" }]],
    ["a value a YAML reader would take for another type as text", [row("X-Flag", "yes"), row("X-Date", "2022-06-28"), row("X-Num", "007"), row("X-Tpl", "{{secret}}")],
      [{ name: "X-Flag", value: "yes" }, { name: "X-Date", value: "2022-06-28" }, { name: "X-Num", value: "007" }, { name: "X-Tpl", value: "{{secret}}" }]],
  ];
  it.each(fixed)("writes %s", (_case, rows, want) => {
    const rest = sent(REST, all(NO_SELECTION), rows).straza.runtime.rest;
    expect(rest.headers).toEqual(want);
    expect(Object.hasOwn(rest, "headers")).toBe(want !== undefined);
    expect(Object.keys(rest)).toEqual(want === undefined ? ["baseUrl", "tools"] : ["baseUrl", "headers", "tools"]);
  });

  it("writes the base address as typed, without the white space around it", () => {
    expect(sent({ ...REST, base: "  " + BASE + " " }, all(NO_SELECTION)).straza.runtime.rest.baseUrl).toBe(BASE);
  });

  it("keeps no block of another way, from the fields or from a registry record", () => {
    const record = { apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "weather" }, server: { name: "io.github.example/weather" }, straza: { runtime: { kind: "remote", remote: { url: "https://weather.example/mcp" } } } };
    const doc = sent({ ...REST, url: "https://weather.example/mcp", exec: "/bin/x", image: "x:1", imported: { doc: record, text: "" } }, all(NO_SELECTION));
    expect(Object.keys(doc.straza.runtime)).toEqual(["kind", "rest"]);
  });

  it("sends only the ticked tools, in the order of the answer", () => {
    const s = withTick(withTick(NO_SELECTION, KEYS[5], true), KEYS[0], true);
    expect(sent(REST, s).straza.runtime.rest.tools.map((t) => t.name)).toEqual(["invoices_list", "report_schedule_create"]);
  });

  it("sends every member of each ticked tool as the import answered it, and the edited ones as edited", () => {
    let s = all(NO_SELECTION);
    s = withEdit(s, KEYS[0], { name: "invoices_all" });
    s = withEdit(s, KEYS[1], { access: "read", body: { query: "The words or the number to look for." } });
    s = withEdit(s, KEYS[5], { description: "Schedules one report.", params: { limit: "How many rows: 1, 10 or 100." } });
    const back = sent(REST, s).straza.runtime.rest.tools;
    expect(back).toHaveLength(TOOLS.length);
    // An edited tool differs from the answer in the edited fields only.
    expect(back[0]).toEqual({ ...TOOLS[0].tool, name: "invoices_all" });
    expect(back[1]).toEqual({ ...TOOLS[1].tool, access: "read", body: { type: "object", properties: { query: { type: "string", description: "The words or the number to look for." } }, required: ["query"] } });
    const odd = TOOLS[5].tool;
    expect(back[5]).toEqual({ ...odd, description: "Schedules one report.", params: { ...odd.params, limit: { ...odd.params?.limit, description: "How many rows: 1, 10 or 100." } } });
    // Every other tool comes back member for member.
    for (const i of [2, 3, 4]) expect(back[i]).toEqual(TOOLS[i].tool);
  });

  it("sends a tool nobody edited member for member, whatever its members hold", () => {
    const back = sent(REST, withTick(NO_SELECTION, KEYS[5], true)).straza.runtime.rest.tools;
    expect(back).toEqual([ODD.tool]);
  });
});
