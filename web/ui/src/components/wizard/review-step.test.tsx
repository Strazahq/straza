import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { ReviewStep } from "./review-step";
import type { Row } from "./parts";
import type { Dry } from "./use-dry-run";
import { ApiError, getConfig } from "@/lib/api";
import { EMPTY_FORM, type Form, buildManifest, manifestYAML } from "@/lib/manifest";
import { type RestRuntime, restRuntime } from "@/lib/rest-model";
import { INVOICES } from "@/test/rest-fixture";

vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), getConfig: vi.fn() }));

const URL_ = "http://demo-tools:3001/mcp";
const OK: Dry = { state: "ok", runtime: "remote", credential: "none" };
const ROWS: Row[] = [
  { key: "install", label: "Publish scout-tools", state: "pending" },
  { key: "check", label: "Check scout-tools", state: "pending" },
];

const form = (over: Partial<Form>): Form => ({ ...EMPTY_FORM, name: "scout-tools", url: URL_, ...over });
const mount = (f: Form, dry: Dry = OK, rest?: RestRuntime) => render(<ReviewStep f={f} yaml={manifestYAML(buildManifest(f, rest))} dry={dry} rows={ROWS} ran={false} problem={null} rest={rest} />);
// A REST API server with the tools of the invoices file ticked.
const BASE = INVOICES.base_url;
const REST: Partial<Form> = { mode: "rest", runtime: "rest", url: "", base: BASE };
const restOf = (n: number) => restRuntime(BASE, INVOICES.tools.slice(0, n).map((t) => t.tool));
const fact = (label: string) => document.querySelector('[data-fact="' + label + '"]') as HTMLElement | null;
const labels = () => [...document.querySelectorAll("[data-review-facts] dt")].map((d) => d.textContent);
const lead = (label: string) => {
  const el = fact(label) as HTMLElement;
  const fate = el.querySelector("[data-secret-fate]");
  return (el.textContent || "").slice(0, (el.textContent || "").length - (fate ? (fate.textContent || "").length : 0));
};

describe("the Review of Add MCP server", () => {
  beforeEach(() => {
    vi.mocked(getConfig).mockReset().mockResolvedValue({ apps: { upstream_timeout_seconds: 30, default_remote_rps: 20 } } as never);
  });

  // Each case is a runtime, the answers that go with it, and the Runs fact
  // the server card says for it.
  const runs: [string, Partial<Form>, string][] = [
    ["remote", {}, "Over HTTP at " + URL_],
    ["command", { mode: "command", runtime: "command", url: "", exec: "/usr/local/bin/mcp-server", args: "--stdio --verbose" }, "On the strazad host, as a process Straza starts: /usr/local/bin/mcp-server --stdio --verbose"],
    ["oci", { mode: "oci", runtime: "oci", url: "", image: "ghcr.io/org/server:1.2" }, "On the strazad host, as a container Straza runs from ghcr.io/org/server:1.2"],
  ];
  it.each(runs)("says where a %s server runs", (_kind, over, want) => {
    mount(form(over));
    expect(fact("Runs")?.textContent).toBe(want);
  });

  it("says a REST API server is called at its base address, as the manifest writes it", () => {
    mount(form(REST), OK, restOf(1));
    expect(fact("Runs")?.textContent).toBe("Straza calls the REST API at " + BASE);
    expect(fact("Runs")?.querySelector(".font-mono")?.textContent).toBe(BASE);
    expect(labels()).toEqual(["Name", "Runs", "Fixed headers", "Credential", "Tools", "Limits"]);
  });

  // Each case is the fixed headers of a REST API server and the fact the
  // server card says, as the server's Overview says it.
  const fixed: [string, { name: string; value: string }[], string[] | null][] = [
    ["None. for no header", [], null],
    ["each header as name: value, in order", [{ name: "Notion-Version", value: "2022-06-28" }, { name: "Accept-Version", value: "2" }], ["Notion-Version: 2022-06-28", "Accept-Version: 2"]],
  ];
  it.each(fixed)("says %s", (_case, headers, want) => {
    mount(form(REST), OK, restRuntime(BASE, INVOICES.tools.slice(0, 1).map((t) => t.tool), headers));
    const shown = [...(fact("Fixed headers") as HTMLElement).querySelectorAll("[data-fixed-header]")].map((h) => h.textContent);
    if (want === null) expect(fact("Fixed headers")?.textContent).toBe("None.");
    expect(shown).toEqual(want ?? []);
  });

  it("says no fixed headers fact for a server of another way", () => {
    mount(form({}));
    expect(fact("Fixed headers")).toBeNull();
  });

  // Each case is the answers of a server's own token, and the facts Review
  // says of them: the token address, the proof as a pill, the client id
  // and the scopes, or the pill none.
  const own: [string, Partial<Form>, string, string, string, string | null][] = [
    ["a private key and no scopes", { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", tokenScopes: " " },
      "https://oauth2.googleapis.com/token", "a private key", "sa@p.iam.gserviceaccount.com", null],
    ["a client secret and two scopes", { grant: "secret", tokenUrl: " https://login.example.com/oauth2/token ", clientId: "invoices-client", tokenScopes: "invoices.read  invoices.write" },
      "https://login.example.com/oauth2/token", "a client secret", "invoices-client", "invoices.read invoices.write"],
  ];
  it.each(own)("reviews a server's own token with %s as facts", (_case, over, url, proof, client, scopes) => {
    mount(form({ ...REST, cred: "service_token", ...over }), OK, restOf(1));
    expect(labels()).toEqual(["Name", "Runs", "Fixed headers", "Credential", "Proves itself with", "Token address", "Client id", "Scopes", "Tools", "Limits"]);
    expect(lead("Credential")).toBe("Server's own token");
    expect(fact("Credential")?.querySelector("[data-secret-fate]")?.textContent).toBe("Stored encrypted after publishing. Never shown again.");
    expect(fact("Token address")?.querySelector(".font-mono")?.textContent).toBe(url);
    expect(fact("Proves itself with")?.querySelector(".rounded-pill")?.textContent).toBe(proof);
    expect(fact("Client id")?.querySelector(".font-mono")?.textContent).toBe(client);
    if (scopes) expect(fact("Scopes")?.querySelector(".font-mono")?.textContent).toBe(scopes);
    else expect(fact("Scopes")?.querySelector(".rounded-pill")?.textContent).toBe("none");
  });

  // Each case is the answers of a token the server signs itself, a client id
  // and a token address typed under another grant among them, and the facts
  // Review says of it.
  const signed: [string, Partial<Form>, [string, string][]][] = [
    ["a subject", { keyId: "2X9R4HXF34", subject: "user", audience: "appstoreconnect-v1" }, [["Key id", "2X9R4HXF34"], ["Subject", "user"], ["Audience", "appstoreconnect-v1"]]],
    ["an issuer alone", { issuer: " 57246542 " }, [["Issuer", "57246542"]]],
  ];
  it.each(signed)("reviews a token the server signs itself with %s as the facts that are set", (_case, over, want) => {
    mount(form({ ...REST, cred: "service_token", grant: "self_signed", tokenUrl: "https://login.example.com/token", clientId: "invoices", ...over }), OK, restOf(1));
    expect(labels()).toEqual(["Name", "Runs", "Fixed headers", "Credential", "Proves itself with", ...want.map(([label]) => label), "Tools", "Limits"]);
    expect(fact("Proves itself with")?.querySelector(".rounded-pill")?.textContent).toBe("a token Straza signs");
    for (const [label, value] of want) expect(fact(label)?.querySelector(".font-mono")?.textContent).toBe(value);
    expect(document.body.textContent).not.toMatch(/client secret/i);
  });

  // Each case is how many of the invoices file's tools are ticked, and the
  // pills of the Tools fact: the count, then each access that has a tool.
  const pills: [number, string[]][] = [
    [1, ["1 tool", "1 read"]],
    [2, ["2 tools", "1 read", "1 write"]],
    [5, ["5 tools", "1 read", "3 write", "1 destructive"]],
  ];
  it.each(pills)("counts %i ticked tools of a REST API server by access", (n, want) => {
    mount(form(REST), OK, restOf(n));
    expect([...(fact("Tools") as HTMLElement).querySelectorAll("[data-tools-fact]")].map((p) => p.textContent)).toEqual(want);
    expect(document.querySelector("[data-manifest]")?.textContent).toContain("baseUrl: " + BASE);
  });

  // Each case is a credential, the answers that go with it, the lead of the
  // Credential fact, and the sentence about the secret under it.
  const credentials: [string, Partial<Form>, string, string | undefined][] = [
    // A server that takes no credential says nothing more about a secret.
    ["none", {}, "None.", undefined],
    ["one shared secret in a named header", { cred: "static", sentAs: "header", headerName: "X-Demo-Key" }, "One shared secret, sent in the X-Demo-Key header",
      "Stored encrypted after publishing. Never shown again."],
    ["one shared secret as a bearer", { cred: "static", sentAs: "bearer" }, "One shared secret, sent in the Authorization header",
      "Stored encrypted after publishing. Never shown again."],
    ["one shared secret the process reads", { mode: "command", runtime: "command", url: "", exec: "/usr/local/bin/mcp-server", cred: "static", envName: "API_TOKEN" }, "One shared secret, which the process reads from API_TOKEN",
      "Stored encrypted after publishing. Never shown again."],
    ["each person's own token", { cred: "token", sentAs: "bearer" }, "Each person's own token, sent in the Authorization header",
      "Nothing is stored now. Each person pastes their own token under MCP servers on their self-service page after publishing."],
    ["each person's own token with the agents' shared secret", { cred: "token", agents: "shared", sentAs: "bearer" }, "Each person's own token, sent in the Authorization header",
      "The shared secret for agents is stored encrypted after publishing. Each person pastes their own token under MCP servers on their self-service page."],
    ["each person's own sign-in", { cred: "oauth", agents: "sponsor", provider: "keycloak", scopes: "openid" }, "Each person's own sign-in through keycloak",
      "Nothing is stored now. Each person signs in through keycloak under MCP servers on their self-service page."],
  ];
  it.each(credentials)("says the credential of %s, with what happens to the secret", (_case, over, want, fate) => {
    mount(form(over));
    expect(lead("Credential")).toBe(want);
    expect(fact("Credential")?.querySelector("[data-secret-fate]")?.textContent).toBe(fate);
  });

  // Each case is a caller kind, an agents choice, and the row's name as
  // the card says it.
  const agents: [string, string, string][] = [
    ["token", "own", "Refused"],
    ["token", "sponsor", "Run on their sponsor's token"],
    ["token", "shared", "Use this server's shared secret"],
    ["oauth", "own", "Refused"],
    ["oauth", "sponsor", "Run on their sponsor's sign-in"],
    ["oauth", "shared", "Use a shared account"],
  ];
  it.each(agents)("names the %s server's agents choice %s as its row says it", (cred, value, want) => {
    mount(form({ cred, agents: value, sentAs: "bearer", provider: "keycloak" }));
    expect(fact("Agents")?.textContent).toBe(want);
  });

  it("leaves Agents out for a credential that has no caller of its own, and Description out when it is empty", () => {
    mount(form({ cred: "static", sentAs: "bearer" }));
    expect(labels()).toEqual(["Name", "Runs", "Credential", "Tools", "Limits"]);
    expect(fact("Name")?.textContent).toBe("scout-tools");
    expect(fact("Name")?.querySelector(".font-mono")).toBeTruthy();
  });

  it("says the description when there is one", () => {
    mount(form({ desc: "Search the scout notes" }));
    expect(labels()).toEqual(["Name", "Description", "Runs", "Credential", "Tools", "Limits"]);
    expect(fact("Description")?.textContent).toBe("Search the scout notes");
  });

  it("names every tool, the server-wide time per call and the remote rate it read once from the config", async () => {
    mount(form({}));
    expect(fact("Tools")?.textContent).toBe("Every tool the server lists");
    await waitFor(() => expect(fact("Limits")?.textContent).toBe("30 s per call. 20 calls per second, per session, the default."));
    expect(getConfig).toHaveBeenCalledTimes(1);
  });

  it("says the remote default rate for a REST API server with no rate of its own", async () => {
    mount(form({ runtime: "rest", url: "" }));
    await waitFor(() => expect(fact("Limits")?.textContent).toBe("30 s per call. 20 calls per second, per session, the default."));
  });

  it("says a command server with no rate is not limited", async () => {
    mount(form({ mode: "command", runtime: "command", url: "", exec: "/usr/local/bin/mcp-server" }));
    await waitFor(() => expect(fact("Limits")?.textContent).toBe("30 s per call. Not limited."));
  });

  it("says the remote default beside a timeout of the record's own", async () => {
    const doc = { apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "weather" }, server: { name: "io.github.example/weather" }, straza: { runtime: { kind: "remote", remote: { url: URL_ } }, limits: { timeoutSeconds: 20 } } };
    mount(form({ imported: { doc, text: "" } }));
    await waitFor(() => expect(fact("Limits")?.textContent).toBe("20 s per call. 20 calls per second, per session, the default."));
  });

  // Each case is a config read this session cannot use.
  const unread: [string, () => Promise<never>][] = [
    ["may not read it", () => Promise.reject(new ApiError("forbidden", 403))],
    ["does not reach strazad", () => Promise.reject(new ApiError("unreachable", 0, true))],
    ["reads no time in it", () => Promise.resolve({} as never)],
  ];
  it.each(unread)("leaves the time per call unnamed when the session %s", async (_case, answer) => {
    vi.mocked(getConfig).mockImplementation(answer);
    mount(form({}));
    await waitFor(() => expect(getConfig).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 0));
    expect(fact("Limits")?.textContent).toBe("The server-wide time per call. The default for a remote server.");
  });

  it("says an imported record's own tools and limits", async () => {
    const doc = { apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "weather" }, server: { name: "io.github.example/weather" }, straza: { runtime: { kind: "remote", remote: { url: URL_ } }, exposure: { tools: ["echo", "get-sum"] }, limits: { rps: 5, timeoutSeconds: 20 } } };
    mount(form({ imported: { doc, text: "" } }));
    expect(fact("Tools")?.textContent).toBe("Only echo, get-sum.");
    await waitFor(() => expect(getConfig).toHaveBeenCalled());
    expect(fact("Limits")?.textContent).toBe("20 s per call. 5 calls per second, per session.");
  });

  // Each case is what the dry run answers, the banner's state and its words.
  const verdicts: [string, Dry, string, string][] = [
    ["accepts it", OK, "ok", "accepted"],
    ["refuses it", { state: "refused", text: "remote url must be absolute" }, "refused", "refusedremote url must be absolute"],
    ["is not reached", { state: "unreachable" }, "unreachable", "Straza is unreachable, so the manifest is not checked here. Save and publish will say."],
    ["has not answered", { state: "pending" }, "pending", "Checking the manifest with Straza."],
  ];
  it.each(verdicts)("sets the verdict as one banner when the server %s", (_case, dry, state, want) => {
    mount(form({}), dry);
    expect(document.querySelector('[data-verdict="' + state + '"]')?.textContent).toBe(want);
  });

  it("numbers the rows under What will happen, says nobody can call it yet, and folds the manifest closed", () => {
    mount(form({}));
    expect(screen.getByRole("heading", { level: 3, name: "What will happen" })).toBeTruthy();
    expect([...document.querySelectorAll("[data-landed] li")].map((li) => li.textContent)).toEqual(["1Publish scout-tools", "2Check scout-tools"]);
    expect(document.querySelector("[data-nobody-until-role]")?.textContent).toBe("Nobody can call it until a role gives access to its tools.");
    const fold = document.querySelector("[data-yaml-fold]") as HTMLDetailsElement;
    expect(fold.open).toBe(false);
    expect(fold.querySelector("summary")?.textContent).toBe("View as YAMLapp.yaml, as it will be sent");
    expect(document.querySelector("[data-manifest]")?.textContent).toContain("url: " + URL_);
  });
});
