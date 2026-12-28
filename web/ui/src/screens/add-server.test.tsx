import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render as rtlRender, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { parse } from "yaml";
import { AddServer } from "./add-server";
import { TooltipProvider } from "@/components/ui/tooltip";
import { Landed } from "@/components/wizard/parts";
import { RECHECK_UNREACHABLE } from "@/components/wizard/use-install";
import { ApiError, type DraftVerdict, dryRunApp, getConfig, importServerJSON, listApps, listProviders, recheckApp, setSecret } from "@/lib/api";
import { checkDraft, createDraft, publishDraft } from "@/lib/drafts-api";
import { take } from "@/lib/handoff";
import { NAME_RULE } from "@/lib/manifest";
import { navigate } from "@/lib/router";
import { notify } from "@/lib/notify";
import { version } from "@/lib/public";
import { OPENAPI_MAX_BYTES, importOpenAPI } from "@/lib/rest-api";
import type { OpenAPIImport } from "@/lib/rest-model";
import { BASE_HINT, BASE_LABEL, CLIENT_ID, FROM_FILE, GRANTS, REST_WAY, SERVICE_TOKEN, TOKEN_URL, firstCall, restLive, restNotLoaded } from "@/lib/rest-wizard-words";
import {
  ADD_HEADER, BASE_EMPTY, BASE_HTTPS, BASE_PARTS, DROP_SAY, FILE_HINT, FILE_LABEL, FILE_MISSING, HEADERS_HINT, HEADERS_LABEL, HEADERS_LIMIT, HEADER_BAD, HEADER_HOST, headerNameLabel, headerValueLabel,
  NAME_RULE as TOOL_NAME_RULE, NAME_THE_HEADER, OPENAPI_TOO_LARGE, OVER_LIMIT, PICK_ONE, REMOVE_HEADER, TOOLS_LINE, VALUE_BAD, VALUE_MISSING, credentialTravels, headerFrames,
  headerOverrides, listedTwice, onlyStraza, otherMethod,
} from "@/lib/rest-words";
import { credentialMore } from "@/lib/runtime-words";
import { SECRET_WAITS } from "@/lib/save-words";
import { ADDRESS_HINT, AGENT_ROWS, CALLER_NOT_HERE, COMMAND_OFF, CREDENTIAL_CHOICES, ENV_WARNING_SHORT, IMPORT_RECORD, LEDE, OCI_OFF, OTHER_WAYS, RUNTIMES, SERVER_NAME_HINT } from "@/lib/words";
import { VERDICT } from "@/test/drafts-fixture";
import { OUTAGE_SAID, STORED_SAID, outageError, storedError } from "@/test/stored-fixture";
import { INVOICES, importTool, manyTools } from "@/test/rest-fixture";

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApps: vi.fn(), listProviders: vi.fn(), dryRunApp: vi.fn(), setSecret: vi.fn(), recheckApp: vi.fn(), importServerJSON: vi.fn(), getConfig: vi.fn(),
}));
vi.mock("@/lib/rest-api", async (orig) => ({ ...(await orig<typeof import("@/lib/rest-api")>()), importOpenAPI: vi.fn() }));
// The wizard publishes through the shared saves, so the drafts calls are
// faked here and the whole chain runs: check, draft, publish, then the
// secret and the probe on the server the publish made.
vi.mock("@/lib/drafts-api", async (orig) => ({ ...(await orig<typeof import("@/lib/drafts-api")>()), checkDraft: vi.fn(), createDraft: vi.fn(), publishDraft: vi.fn() }));
vi.mock("@/lib/public", () => ({ version: vi.fn() }));
// The session's standing: root by default, and a server admin in the case
// that proves the wizard is locked for an account that may not register.
const sess = vi.hoisted(() => ({ areas: null as Record<string, true> | null, servers: 0 }));
vi.mock("@/lib/session", () => ({ adminAreas: () => sess.areas, adminServers: () => sess.servers, mayWrite: (area: string) => sess.areas === null || !!sess.areas[area] }));
vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn(), undo: vi.fn() } }));
// The sheet has its own suite; here it only has to open with the server.
vi.mock("@/components/test-a-call", () => ({
  TestACall: ({ open, app, tools }: { open: boolean; app: { name: string }; tools: string[] }) => (open ? <div data-test-a-call>{app.name + ": " + tools.join(", ")}</div> : null),
}));

// render mounts the wizard under the tooltip provider the console mounts
// at its root, which the help beside a label needs.
const render =(ui: Parameters<typeof rtlRender>[0]) => rtlRender(ui, { wrapper: TooltipProvider });

const URL_ = "http://demo-tools:3001/mcp";
const TOOLS = ["echo", "get-sum", "get-env"];
const failure = (message: string, status: number, unreachable = false) => Object.assign(new Error(message), { status, unreachable });
const scout = (over: Record<string, unknown> = {}) => ({ id: "app-9", name: "scout-tools", version: "0", runtime: "remote", status: "running", detail: "", tools: TOOLS, reached_by: [], ...over });
const DEMO = { id: "a1", name: "demo-tools", runtime: "remote", status: "running", tools: ["echo"], reached_by: ["dev-tools"] };
const CLEAN: DraftVerdict = { ...VERDICT, refused: [], risks: [], warnings: [], unchecked: [], passed: [], info: [], gains: [], needs: [], risk_digest: "" };
const DRAFT60 = { id: "60", revision: 1, state: "open" as const, door: "console" as const, authors: [], items: [], title: "Add server scout-tools", created_at: "", updated_at: "" };
// The dry run answers what the manifest declares, the way the server reads it.
const dryAnswer = (yaml: string) => Promise.resolve({
  name: "scout-tools", tools: ["*"],
  runtime: (/runtime:\n\s+kind: (\w+)/.exec(yaml) || ["", "remote"])[1],
  credential: (/credential:\n\s+kind: (\w+)/.exec(yaml) || ["", "none"])[1],
});

const box = (name: string) => screen.getByRole("textbox", { name });
const click = async (role: string, name: string) => userEvent.click(screen.getByRole(role, { name }));
const radio = (name: string) => screen.getByRole("radio", { name });
// The cards are found by their own names, the names a person reads, never
// by the kind the manifest writes.
const runtimeCard = (kind: string) => radio((RUNTIMES.find((r) => r.key === kind) as { name: string }).name);
const credentialCard = (kind: string) => radio((CREDENTIAL_CHOICES.find((c) => c.kind === kind) as { label: string }).label);
const agentsRow = (value: string, kind = "token") => radio((AGENT_ROWS[kind].find((r) => r.value === value) as { name: string }).name);
// headOf is the line of a radio's row, and factsOf the pills at its right.
const headOf = (r: HTMLElement) => (r.closest("[data-row]") as HTMLElement).firstElementChild as HTMLElement;
const factsOf = (r: HTMLElement) => [...headOf(r).querySelectorAll(".rounded-pill")].map((p) => p.textContent);
// tipOf opens the help icon of label inside el, reads its sentence and
// closes it again.
async function tipOf(label: string, el: HTMLElement = document.body): Promise<string> {
  const icon = within(el).getByRole("button", { name: "Help: " + label });
  await userEvent.pointer({ keys: "[MouseLeft]", target: icon });
  const text = screen.getByRole("tooltip").textContent || "";
  await userEvent.pointer({ keys: "[MouseLeft]", target: icon });
  return text;
}
const heading = (name: string) => screen.findByRole("heading", { level: 2, name });
// LOADED is the budget of a case that ran out of vitest's 5 s, or of a wait
// that ran out of testing-library's 1 s, under make ui-test's full load,
// and that passes alone well inside both.
const LOADED = 30000;
const foot = () => within(document.querySelector("[data-wizard-foot]") as HTMLElement);
const footButtons = () => foot().getAllByRole("button").map((b) => b.textContent);
const textOf = (selector: string) => (document.querySelector(selector) as HTMLElement | null)?.textContent || "";
// fold reads the manifest under its closed View as YAML line, which keeps
// the document in the page.
const fold = async () => {
  expect((document.querySelector("[data-yaml-fold]") as HTMLDetailsElement).open).toBe(false);
  expect(document.querySelector("[data-yaml-fold] summary")?.textContent).toBe("View as YAMLapp.yaml, as it will be sent");
  return (document.querySelector("[data-manifest]") as HTMLElement).textContent || "";
};
const choose = async (combo: string, option: string) => {
  await click("combobox", combo);
  await userEvent.click(await screen.findByRole("option", { name: option }));
};

// toCredential names the server, picks its runtime, and moves past Next.
async function toCredential(name = "scout-tools", runtime: "remote" | "command" = "remote") {
  render(<AddServer />);
  await userEvent.type(box("server name"), name);
  if (runtime === "command") {
    await userEvent.click(runtimeCard("command"));
    await userEvent.type(box("executable"), "/usr/local/bin/mcp-server");
  } else await userEvent.type(box("server address"), URL_);
  await click("button", "Next: Credential");
  await heading("Credential");
}
// toReview picks a static secret sent in the named header X-Demo-Key.
async function toReview() {
  await toCredential();
  await userEvent.click(credentialCard("static"));
  await userEvent.type(screen.getByLabelText("secret"), "hunter2");
  await choose("sent as", "A named header");
  await userEvent.type(box("header name"), "X-Demo-Key");
  await click("button", "Next: Review");
  await heading("Review");
}
async function toCheck() {
  await toReview();
  await click("button", "Save and publish");
  await heading("Check");
}

describe("the Add MCP server wizard", () => {
  beforeEach(() => {
    vi.mocked(listApps).mockReset().mockResolvedValue([DEMO]);
    vi.mocked(listProviders).mockReset().mockResolvedValue([{ name: "keycloak", scopes: ["openid", "profile"], redirect_uri: "http://localhost:8420/v1/connect/callback" }]);
    vi.mocked(version).mockReset().mockResolvedValue({ version: "t", commit: "t", go: "g", profile: "standalone", runtimes: ["remote", "command"] });
    vi.mocked(dryRunApp).mockReset().mockImplementation(dryAnswer);
    vi.mocked(checkDraft).mockReset().mockResolvedValue({ items: [], verdict: CLEAN });
    vi.mocked(createDraft).mockReset().mockResolvedValue({ draft: DRAFT60, verdict: CLEAN });
    // A publish makes the server, so the list the wizard reads next names it.
    vi.mocked(publishDraft).mockReset().mockImplementation(async () => {
      vi.mocked(listApps).mockResolvedValue([DEMO, scout({ status: "starting", tools: [] })]);
      return { draft: { ...DRAFT60, state: "published" }, snapshot: "3be0a1", servers: [{ name: "scout-tools", change: "created", status: "starting" }], next: [] };
    });
    vi.mocked(setSecret).mockReset().mockResolvedValue({ id: "c1", scope: "app", role: "", fingerprint: "a1c4" });
    vi.mocked(recheckApp).mockReset().mockResolvedValue(scout());
    vi.mocked(importServerJSON).mockReset();
    vi.mocked(getConfig).mockReset().mockResolvedValue({ apps: { upstream_timeout_seconds: 30 } } as never);
    vi.mocked(navigate).mockReset();
    vi.mocked(notify.ok).mockReset();
    vi.mocked(notify.warn).mockReset();
    vi.mocked(notify.failed).mockReset();
  });

  it("opens on the Server step under the step strip, with no lede, the HTTP row and the address focused", async () => {
    render(<AddServer />);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Add MCP server");
    expect(document.querySelector("[data-page-head] p")).toBeNull();
    const steps = within(screen.getByRole("list", { name: "wizard steps" })).getAllByRole("listitem");
    expect(steps.map((s) => s.textContent)).toEqual(["1Server", "2Credential", "3Review", "4Check"]);
    expect(steps[0].getAttribute("aria-current")).toBe("step");
    expect((await heading("Server")).textContent).toBe("Server");
    expect((await heading("Server")).parentElement?.parentElement?.querySelector("p")).toBeNull();
    // The standalone stand-in runs commands and has no docker, so the
    // choice is HTTP or a command, each a row with its short line.
    await waitFor(() => expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual([RUNTIMES[0].name, RUNTIMES[1].name]));
    expect(runtimeCard("remote").getAttribute("aria-checked")).toBe("true");
    for (const r of RUNTIMES.slice(0, 2)) {
      expect(runtimeCard(r.key).textContent).toBe(r.name + r.line);
      // A row names its choice in words and draws no raw kind beside it.
      expect(runtimeCard(r.key).querySelector(".font-mono")).toBeNull();
    }
    expect(document.activeElement).toBe(box("server address"));
    expect(screen.getByText(ADDRESS_HINT)).toBeTruthy();
    expect(screen.getByText(SERVER_NAME_HINT)).toBeTruthy();
    // Before the dry run has run, the line under the fields stays empty.
    expect(screen.queryByRole("status")).toBeNull();
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(crumbs.textContent).toBe("Straza/MCP servers/Add");
    await userEvent.click(within(crumbs).getByRole("link", { name: "MCP servers" }));
    expect(navigate).toHaveBeenCalledWith("servers", undefined);
  });

  it("confirms a free name and applies the manifest rule as you type", async () => {
    render(<AddServer />);
    await userEvent.type(box("server name"), "scout-tools");
    expect(await screen.findByText("scout-tools is free")).toBeTruthy();
    await userEvent.clear(box("server name"));
    await userEvent.type(box("server name"), "Bad Name");
    expect(screen.getByText(NAME_RULE)).toBeTruthy();
  });

  it("draws the address first, then the name, then the description", async () => {
    render(<AddServer />);
    await heading("Server");
    const order = [box("server address"), box("server name"), box("server description")];
    for (let i = 1; i < order.length; i++) {
      expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
  });

  // Each case is a typed address and the name it suggests: the host's first
  // label after a leading mcp, api or www, with no port, folded to the name
  // rule, and nothing for an IP address.
  const suggested: [string, string][] = [
    ["https://mcp.github.com/mcp", "github"],
    ["http://objects-demo:3002/mcp", "objects-demo"],
    ["https://api.www.Linear.app/mcp", "linear"],
    ["https://user@mcp.Example_Corp.io:8443/v1", "example-corp"],
    ["http://10.0.0.7:3001/mcp", ""],
    ["http://[::1]:3001/mcp", ""],
  ];
  it.each(suggested)("names the server from the address %s while the name is not typed", async (address, want) => {
    render(<AddServer />);
    await userEvent.click(box("server address"));
    await userEvent.paste(address);
    expect((box("server name") as HTMLInputElement).value).toBe(want);
  });

  it("stops the name following the address once a name is typed, even after the name is cleared", async () => {
    render(<AddServer />);
    await userEvent.type(box("server address"), "https://mcp.github.com/mcp");
    expect((box("server name") as HTMLInputElement).value).toBe("github");
    await userEvent.type(box("server name"), "-team");
    expect((box("server name") as HTMLInputElement).value).toBe("github-team");
    await userEvent.clear(box("server address"));
    await userEvent.type(box("server address"), URL_);
    expect((box("server name") as HTMLInputElement).value).toBe("github-team");
    await userEvent.clear(box("server name"));
    await userEvent.type(box("server address"), "x");
    expect((box("server name") as HTMLInputElement).value).toBe("");
  });

  it("stops at a twin name and offers Open it", async () => {
    render(<AddServer />);
    await userEvent.type(box("server name"), "demo-tools");
    await userEvent.type(box("server address"), URL_);
    expect((await screen.findByText(/A server named demo-tools already exists\./)).textContent).toContain("Open it");
    await click("button", "Next: Credential");
    expect(screen.getByRole("heading", { level: 2 }).textContent).toBe("Server");
    expect(document.activeElement).toBe(box("server name"));
    await click("link", "Open it");
    expect(navigate).toHaveBeenCalledWith("servers", ["a1"]);
  });

  // An App put of a live server's name changes that server, and the check
  // refuses nothing for it, so a name that went live after the list was
  // read, or that no list could check, is refused by the check's existed
  // answer in the Server step's words.
  const LIVE = { items: [{ kind: "App" as const, name: "scout-tools", op: "put" as const, doc: "", existed: true }], verdict: CLEAN };
  const TAKEN = "Nothing was saved.A server named scout-tools already exists. Go back to Server and pick another name.";
  const saveNote = () => document.querySelector('[data-save-note="refused"]') as HTMLElement | null;
  it.each(["Save draft", "Save and publish"])("stops %s when the check answers the name as a live server, and stores nothing", async (button) => {
    vi.mocked(checkDraft).mockResolvedValue(LIVE);
    await toReview();
    await click("button", button);
    await waitFor(() => expect(saveNote()).not.toBeNull());
    expect(saveNote()!.textContent).toBe(TAKEN);
    for (const fn of [createDraft, publishDraft, setSecret]) expect(fn).not.toHaveBeenCalled();
    expect(screen.getByRole("heading", { level: 2, name: "Review" })).toBeTruthy();
  }, LOADED);

  it("says a name is not checked when the servers list could not be read, and the save still refuses a live one", async () => {
    vi.mocked(listApps).mockRejectedValue(failure("strazad did not answer", 0, true));
    vi.mocked(checkDraft).mockResolvedValue(LIVE);
    render(<AddServer />);
    await userEvent.type(box("server name"), "scout-tools");
    const wait = { timeout: LOADED };
    expect(await screen.findByText("The servers list could not be read, so this name is not checked here. Saving still refuses a name that a server already has.", undefined, wait)).toBeTruthy();
    await userEvent.type(box("server address"), URL_);
    await click("button", "Next: Credential");
    await screen.findByRole("heading", { level: 2, name: "Credential" }, wait);
    await click("button", "Next: Review");
    await screen.findByRole("heading", { level: 2, name: "Review" }, wait);
    await click("button", "Save and publish");
    await waitFor(() => expect(saveNote()).not.toBeNull(), wait);
    expect(saveNote()!.textContent).toBe(TAKEN);
    for (const fn of [createDraft, publishDraft]) expect(fn).not.toHaveBeenCalled();
  }, LOADED);

  it("keeps Next clickable, focuses the first missing field and says what is missing", async () => {
    render(<AddServer />);
    const next = foot().getByRole("button", { name: "Next: Credential" });
    expect(next.hasAttribute("disabled") || next.getAttribute("aria-disabled") === "true").toBe(false);
    await userEvent.click(next);
    expect(await screen.findByText("Name the server. " + NAME_RULE)).toBeTruthy();
    expect(screen.getByText("Say where Straza reaches it: an http or https address.")).toBeTruthy();
    expect(document.activeElement).toBe(box("server address"));
    await userEvent.type(box("server name"), "scout-tools");
    await waitFor(() => expect(screen.queryByText("Name the server. " + NAME_RULE)).toBeNull());
    await userEvent.type(box("server address"), "ftp://demo-tools");
    await userEvent.click(next);
    expect(await screen.findByText("The address must start with http:// or https://.")).toBeTruthy();
    expect(document.activeElement).toBe(box("server address"));
  });

  // otherWays opens the closed fold under the fields and reads each way it
  // lists with the sentence that says why this server cannot use it.
  const otherWays = async () => {
    expect(document.querySelector("[data-other-ways]")).toBeNull();
    await click("button", OTHER_WAYS);
    return [...document.querySelectorAll("[data-way-off]")].map((li) => li.textContent);
  };

  it("moves the container behind the fold with the docker sentence, and offers it when /version lists no runtimes", async () => {
    const first = render(<AddServer />);
    await waitFor(() => expect(screen.queryByRole("radio", { name: RUNTIMES[2].name })).toBeNull());
    expect(await otherWays()).toEqual([RUNTIMES[2].name + OCI_OFF]);
    first.unmount();
    vi.mocked(version).mockReset().mockResolvedValue(null);
    render(<AddServer />);
    await waitFor(() => expect(version).toHaveBeenCalled());
    expect(screen.queryByRole("button", { name: OTHER_WAYS })).toBeNull();
    await userEvent.click(runtimeCard("oci"));
    expect(runtimeCard("oci").getAttribute("aria-disabled")).toBeNull();
    expect(box("image")).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: "server address" })).toBeNull();
  });

  it("offers no choice when HTTP is the only way, and folds the command and the container with why", async () => {
    vi.mocked(version).mockReset().mockResolvedValue({ version: "t", commit: "t", go: "g", profile: "enterprise", runtimes: ["remote"] });
    render(<AddServer />);
    await waitFor(() => expect(screen.queryByRole("radiogroup")).toBeNull());
    expect(screen.queryAllByRole("radio")).toEqual([]);
    expect(box("server address")).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: "executable" })).toBeNull();
    expect(await otherWays()).toEqual([RUNTIMES[1].name + COMMAND_OFF, RUNTIMES[2].name + OCI_OFF]);
  });

  it("opens the paste box from Import a registry record beside the heading, and closes it again", async () => {
    render(<AddServer />);
    const door = screen.getByRole("button", { name: IMPORT_RECORD });
    expect(door.getAttribute("aria-expanded")).toBe("false");
    await userEvent.click(door);
    expect(door.getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(box("server.json"));
    expect(screen.queryByRole("textbox", { name: "server address" })).toBeNull();
    expect(screen.queryAllByRole("radio")).toEqual([]);
    await userEvent.click(door);
    expect(door.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("textbox", { name: "server.json" })).toBeNull();
    expect(box("server address")).toBeTruthy();
  });

  it("checks the manifest with the server as you type, debounced", async () => {
    render(<AddServer />);
    await userEvent.type(box("server name"), "scout-tools");
    await userEvent.type(box("server address"), URL_);
    expect((await screen.findByText("Straza accepts this server.")).className).toContain("text-ok");
    expect(screen.getByRole("status").textContent).toBe("Straza accepts this server.");
    const calls = vi.mocked(dryRunApp).mock.calls;
    expect(calls.length).toBeLessThan(4);
    expect(calls[calls.length - 1][0]).toContain("url: " + URL_);
    vi.mocked(dryRunApp).mockRejectedValue(failure('manifest: invalid App "scout-tools": remote url must be absolute', 422));
    await userEvent.type(box("server address"), "x");
    expect((await screen.findByText(/remote url must be absolute/)).className).toContain("text-danger");
    vi.mocked(dryRunApp).mockRejectedValue(failure("unreachable", 0, true));
    await userEvent.type(box("server address"), "y");
    expect(await screen.findByText("Straza is unreachable, so the manifest is not checked here. Save and publish will say.")).toBeTruthy();
  });

  it("shows each credential row's fact and draws a remote static header server in the fold", async () => {
    await toCredential();
    expect(screen.getByText(LEDE.credential as string)).toBeTruthy();
    expect(screen.getByText(LEDE.credential as string).textContent).toBe("Agents never see the credential.");
    for (const c of CREDENTIAL_CHOICES) expect(factsOf(credentialCard(c.kind))).toEqual([c.fact]);
    for (const c of CREDENTIAL_CHOICES) expect(headOf(credentialCard(c.kind)).querySelector(".font-mono")).toBeNull();
    expect(screen.queryByText("Straza's audit still names who called.")).toBeNull();
    expect(await tipOf("None")).toBe("Straza's audit still names who called.");
    expect(screen.queryByText("Nothing to set for this choice.")).toBeNull();
    await userEvent.click(credentialCard("static"));
    expect(screen.getByLabelText("secret").getAttribute("type")).toBe("password");
    expect(await tipOf("Secret")).toBe("Stored encrypted. Never shown again.");
    await choose("sent as", "A named header");
    await userEvent.type(screen.getByLabelText("secret"), "hunter2");
    await userEvent.type(box("header name"), "X-Demo-Key");
    expect(screen.getByText("X-Demo-Key: <secret>")).toBeTruthy();
    const yaml = await fold();
    for (const want of ["name: scout-tools", "url: " + URL_, "kind: static", "as: header", "name: X-Demo-Key", 'template: "{{secret}}"', '- "*"']) expect(yaml).toContain(want);
    expect(yaml).not.toContain("hunter2");
    expect(yaml).not.toContain("agents:");
  });

  it("greys the caller cards on a command runtime, and a sign-in pick falls back to none", async () => {
    await toCredential("cmd-tools");
    await userEvent.click(credentialCard("oauth"));
    expect(await fold()).toContain("kind: oauth");
    await click("button", "Back");
    await userEvent.click(runtimeCard("command"));
    await userEvent.type(box("executable"), "/usr/local/bin/mcp-server");
    expect(await fold()).not.toContain("credential:");
    await click("button", "Next: Credential");
    await heading("Credential");
    expect(credentialCard("none").getAttribute("aria-checked")).toBe("true");
    for (const kind of ["token", "oauth"]) {
      expect(credentialCard(kind).getAttribute("aria-disabled")).toBe("true");
      expect(document.getElementById(credentialCard(kind).getAttribute("aria-describedby") || "")?.textContent).toBe(CALLER_NOT_HERE);
    }
  });

  it("presets bearer on the token card, writes the agents rows and asks the shared secret", async () => {
    await toCredential();
    await userEvent.click(credentialCard("token"));
    expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A bearer token in Authorization");
    expect([...(document.querySelector("[data-credential-box]") as HTMLElement).querySelectorAll(".rounded-pill")].map((p) => p.textContent)).toEqual(["nothing yet", "each person pastes their own"]);
    expect(screen.queryByLabelText("secret")).toBeNull();
    expect(screen.queryByRole("textbox", { name: "header name" })).toBeNull();
    let yaml = await fold();
    for (const want of ["kind: token", "agents: own", "name: Authorization", 'template: "Bearer {{secret}}"']) expect(yaml).toContain(want);
    for (const r of AGENT_ROWS.token) expect(agentsRow(r.value).querySelector(".font-mono")).toBeNull();
    await userEvent.click(agentsRow("sponsor"));
    yaml = (document.querySelector("[data-manifest]") as HTMLElement).textContent || "";
    expect(yaml).toContain("agents: sponsor");
    expect(screen.queryByLabelText("secret")).toBeNull();
    await userEvent.click(agentsRow("shared"));
    expect(await tipOf("Secret for agents")).toBe("Stored encrypted after you publish. Only agents use it.");
    await click("button", "Next: Review");
    expect(await screen.findByText("Type the secret the server expects. Straza stores it encrypted after you publish.")).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByLabelText("secret"));
    await choose("sent as", "A named header");
    await userEvent.type(screen.getByLabelText("secret"), "shared-1");
    await click("button", "Next: Review");
    expect(await screen.findByText("Name the header the token travels in.")).toBeTruthy();
    expect(document.activeElement).toBe(box("header name"));
  }, LOADED);

  it("blocks a named header without a name on the shared-secret card", async () => {
    await toCredential();
    await userEvent.click(credentialCard("static"));
    await choose("sent as", "A named header");
    await userEvent.type(screen.getByLabelText("secret"), "hunter2");
    await click("button", "Next: Review");
    expect(await screen.findByText("Name the header the secret travels in.")).toBeTruthy();
    expect(document.activeElement).toBe(box("header name"));
    expect(screen.getByRole("heading", { level: 2 }).textContent).toBe("Credential");
  });

  // The server refuses an inject with no name, and so does this stand-in,
  // so a half-filled credential sent to the live check shows as a refusal.
  const NO_NAME = 'manifest: invalid App "scout-tools": credential.inject.name is empty, so Straza does not know which header or environment variable carries the secret. Set it, for example Authorization for a header or API_TOKEN for an environment variable';
  const strict = (yaml: string) => (yaml.includes('name: ""') ? Promise.reject(failure(NO_NAME, 422)) : dryAnswer(yaml));
  const asked = () => vi.mocked(dryRunApp).mock.calls.map((c) => c[0]);
  const askedStatic = () => asked().filter((y) => y.includes("kind: static"));

  it("presets bearer on the shared-secret card of an HTTP server, and the live check accepts it", async () => {
    vi.mocked(dryRunApp).mockImplementation(strict);
    await toCredential();
    await userEvent.click(credentialCard("static"));
    expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A bearer token in Authorization");
    await waitFor(() => expect(askedStatic().length).toBeGreaterThan(0));
    for (const y of askedStatic()) for (const want of ["as: header", "name: Authorization", 'template: "Bearer {{secret}}"']) expect(y).toContain(want);
    await act(async () => { await vi.mocked(dryRunApp).mock.results.at(-1)?.value; });
    expect(document.querySelector('[data-dry-run="refused"]')).toBeNull();
  });

  it("asks the live check nothing while a named header has no name, and asks once it has one", async () => {
    vi.mocked(dryRunApp).mockImplementation(strict);
    await toCredential();
    await userEvent.click(credentialCard("static"));
    await choose("sent as", "A bearer token in Authorization");
    await waitFor(() => expect(asked().at(-1)).toContain("name: Authorization"));
    vi.mocked(dryRunApp).mockClear();
    await choose("sent as", "A named header");
    await act(() => new Promise((r) => setTimeout(r, 600)));
    expect(dryRunApp).not.toHaveBeenCalled();
    await userEvent.type(box("header name"), "X-Demo-Key");
    await waitFor(() => expect(asked().at(-1)).toContain("name: X-Demo-Key"));
    expect(asked().filter((y) => y.includes('name: ""'))).toEqual([]);
    expect(document.querySelector('[data-dry-run="refused"]')).toBeNull();
  }, LOADED);

  it("keeps a typed header name when the shared-secret card is picked after the token card", async () => {
    await toCredential();
    await userEvent.click(credentialCard("token"));
    await choose("sent as", "A named header");
    await userEvent.type(box("header name"), "X-Demo-Key");
    await userEvent.click(credentialCard("static"));
    expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A named header");
    expect((box("header name") as HTMLInputElement).value).toBe("X-Demo-Key");
    expect(await fold()).toContain("name: X-Demo-Key");
  });

  it("writes the provider, its scopes, the bearer inject and agents sponsor on the sign-in card", async () => {
    await toCredential();
    await userEvent.click(credentialCard("oauth"));
    expect(screen.getByRole("combobox", { name: "provider" }).textContent).toBe("keycloak");
    expect((box("scopes") as HTMLInputElement).value).toBe("openid profile");
    expect(document.querySelector("[data-credential-box]")?.textContent).toContain("Register http://localhost:8420/v1/connect/callback at keycloak.");
    expect(screen.queryByLabelText("secret")).toBeNull();
    const yaml = await fold();
    // An agent cannot sign in through a browser, so the card starts on the
    // value that gives an agent a way: its sponsor's sign-in.
    expect(agentsRow("sponsor", "oauth").getAttribute("aria-checked")).toBe("true");
    for (const want of ["kind: oauth", "agents: sponsor", "provider: keycloak", "- openid", "- profile", "as: header", "name: Authorization", 'template: "Bearer {{secret}}"']) expect(yaml).toContain(want);
  });

  it("writes a command runtime's shared secret as an environment variable", async () => {
    await toCredential("cmd-tools", "command");
    await userEvent.click(credentialCard("static"));
    expect(screen.queryByRole("combobox", { name: "sent as" })).toBeNull();
    expect(screen.getByText("an environment variable").className).toContain("rounded-pill");
    expect(screen.getByText(ENV_WARNING_SHORT)).toBeTruthy();
    await userEvent.type(screen.getByLabelText("secret"), "env-1");
    await click("button", "Next: Review");
    expect(await screen.findByText("Name the environment variable the process reads the secret from.")).toBeTruthy();
    await userEvent.type(box("variable name"), "API_TOKEN");
    const yaml = await fold();
    for (const want of ["kind: command", "exec: /usr/local/bin/mcp-server", "as: env", "name: API_TOKEN"]) expect(yaml).toContain(want);
    expect(yaml).not.toContain("as: header");
  });

  it("reviews the server's facts, the server's verdict, the rows, and the manifest under its closed fold", async () => {
    await toReview();
    const facts = await waitFor(() => {
      const el = document.querySelector("[data-server-card] [data-review-facts]") as HTMLElement;
      expect(el.textContent).toContain("30 s per call");
      return el;
    });
    expect([...facts.querySelectorAll("dt")].map((d) => d.textContent)).toEqual(["Name", "Runs", "Credential", "Tools", "Limits"]);
    expect(facts.querySelector('[data-fact="Runs"]')?.textContent).toBe("Over HTTP at " + URL_);
    expect(facts.querySelector('[data-fact="Credential"]')?.textContent).toMatch(/^One shared secret, sent in the X-Demo-Key header/);
    expect(screen.getByText("Stored encrypted after publishing. Never shown again.")).toBeTruthy();
    const verdict = await waitFor(() => {
      const el = document.querySelector('[data-verdict="ok"]') as HTMLElement;
      expect(el).not.toBeNull();
      return el;
    });
    expect(verdict.textContent).toBe("accepted");
    const rows = [...(document.querySelector("[data-landed]") as HTMLElement).querySelectorAll("li")].map((li) => li.textContent);
    expect(rows).toEqual(["1Publish scout-tools", "2Store its secret", "3Check scout-tools"]);
    expect(textOf("[data-nobody-until-role]")).toBe("Nobody can call it until a role gives access to its tools.");
    expect(screen.getByRole("heading", { level: 3, name: "What will happen" })).toBeTruthy();
    expect(await fold()).toContain("name: X-Demo-Key");
    expect(footButtons()).toEqual(["Back", "Save draft", "Save and publish"]);
    expect(screen.getByText(SECRET_WAITS)).toBeTruthy();
  }, LOADED);

  // Each case is what the dry run answers on Review, the state of the
  // banner that says so, and the tone of its fill.
  const verdicts: [string, Error | null, string, string][] = [
    ["accepts the manifest", null, "ok", "bg-ok-bg"],
    ["refuses it", failure('manifest: invalid App "scout-tools": remote url must be absolute', 422), "refused", "bg-danger-bg"],
    ["is not reached", failure("unreachable", 0, true), "unreachable", "bg-unknown-bg"],
  ];
  it.each(verdicts)("sets the verdict as one banner when the server %s", async (_case, answer, state, fill) => {
    await toCredential();
    if (answer) vi.mocked(dryRunApp).mockRejectedValue(answer);
    await click("button", "Next: Review");
    await heading("Review");
    const strip = await waitFor(() => {
      const el = document.querySelector('[data-verdict="' + state + '"]') as HTMLElement;
      expect(el).not.toBeNull();
      return el;
    });
    expect(strip.className.split(" ")).toContain(fill);
  });

  // Each case is the list before and after the steps run: what leads a row
  // and the width of the column it sits in.
  const leads: [string, boolean, string[], string][] = [
    ["its number in a narrow column before the steps run", true, ["1", "2"], "w-4"],
    ["its state in the state column once they ran", false, ["done", "failed"], "w-16"],
  ];
  it.each(leads)("leads each row of What will happen with %s", (_case, numbered, marks, width) => {
    render(<Landed rows={[{ key: "install", label: "Publish scout-tools", state: "done" }, { key: "check", label: "Check scout-tools", state: "failed" }]} numbered={numbered} />);
    const lead = [...document.querySelectorAll("[data-landed] li > span:first-child")];
    expect(lead.map((s) => s.textContent)).toEqual(marks);
    expect(lead.every((s) => s.className.split(" ").includes(width))).toBe(true);
  });

  it("keeps both saves aria-disabled with the server's sentence when the dry run refused", async () => {
    await toReview();
    vi.mocked(dryRunApp).mockRejectedValue(failure('manifest: invalid App "scout-tools": credential.inject.name is required', 422));
    await click("button", "Back");
    await click("button", "Next: Review");
    await screen.findByText("refused");
    for (const name of ["Save draft", "Save and publish"]) {
      const button = foot().getByRole("button", { name });
      expect(button.getAttribute("aria-disabled")).toBe("true");
      expect(button.getAttribute("title")).toContain("credential.inject.name is required");
      await userEvent.click(button);
    }
    expect(checkDraft).not.toHaveBeenCalled();
  });

  it("publishes the YAML as one App put, then stores the secret app-scoped, probes, and ends on What next for a running server", async () => {
    await toReview();
    const sent = (document.querySelector("[data-manifest]") as HTMLElement).textContent || "";
    await click("button", "Save and publish");
    await heading("Check");
    const items = [{ kind: "App", name: "scout-tools", op: "put", doc: sent }];
    expect(checkDraft).toHaveBeenCalledWith({ items });
    expect(createDraft).toHaveBeenCalledWith({ items });
    expect(publishDraft).toHaveBeenCalledWith("60", { revision: 1, risk_digest: "", ticked: [], typed: {} });
    expect(setSecret).toHaveBeenCalledWith("app-9", "hunter2");
    expect(recheckApp).toHaveBeenCalledWith("app-9");
    expect(vi.mocked(publishDraft).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(setSecret).mock.invocationCallOrder[0]);
    expect(vi.mocked(setSecret).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(recheckApp).mock.invocationCallOrder[0]);
    expect(vi.mocked(notify.undo).mock.calls[0][0]).toBe("scout-tools is live.");
    expect(vi.mocked(notify.undo).mock.calls[0][1]).toBe("Undo");
    const next = document.querySelector("[data-what-next]") as HTMLElement;
    expect(textOf("[data-live]")).toBe("scout-tools is live. Straza reached it and read 3 tools.");
    // What next ends the wizard, so no step reads as the current one.
    expect(document.querySelector('[aria-current="step"]')).toBeNull();
    expect(within(next).getByRole("heading", { level: 3, name: "What next" })).toBeTruthy();
    expect(document.querySelector("[data-landed]")).toBeNull();
    expect(document.querySelector("[data-nobody-reaches]")).toBeNull();
    expect([...next.querySelectorAll("[data-next-tile]")].map((t) => t.textContent)).toEqual([
      "Give access to itMake an application role that reaches some or all of its 3 tools.",
      "Open scout-tools",
    ]);
    await userEvent.click(within(next).getByRole("button", { name: "As a strazactl command" }));
    expect(within(next).getByText(/strazactl roles create/).textContent).toBe("strazactl roles create scout-tools-<word> --app scout-tools --tools <tool>,<tool>");
    await userEvent.click(within(next).getByRole("button", { name: "Call it from an agent's machine, once a role reaches it" }));
    const snippet = [...document.querySelectorAll("pre")].map((p) => p.textContent || "").find((t) => t.includes("tools/call")) || "";
    expect(snippet).toContain("scout-tools__echo");
    expect(snippet).toContain("straza mcp --harness claude-code");
    expect(footButtons()).toEqual(["Download app.yaml", "Add another server", "Test a call"]);
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    await click("button", "Test a call");
    expect(document.querySelector("[data-test-a-call]")?.textContent).toBe("scout-tools: echo, get-sum, get-env");
    await userEvent.click(next.querySelector('[data-next-tile="servers"]') as HTMLElement);
    expect(navigate).toHaveBeenCalledWith("servers", ["app-9"]);
  }, LOADED);

  it("opens New role on the server it just added through the hand-off, and offers no policy of its own", async () => {
    await toCheck();
    expect(screen.queryByRole("button", { name: /^Write a policy for it/ })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: /^Give access to it/ }));
    expect(navigate).toHaveBeenCalledWith("roles", ["new"]);
    expect(take("roles-new")).toEqual({ server: "scout-tools" });
    expect(take("roles-new")).toBeNull();
    expect(navigate).not.toHaveBeenCalledWith("policies", ["new"]);
    expect(take("policies-new")).toBeNull();
  }, LOADED);

  it("tells a refused check from an unreachable one, each with its doors", async () => {
    vi.mocked(recheckApp).mockResolvedValue(scout({ status: "degraded", detail: "ping: upstream answered 401 Unauthorized", tools: [] }));
    await toCheck();
    expect(document.querySelector("[data-health]")?.textContent).toBe("Refused. " + URL_ + " answered 401 to the secret you stored. Check the value with whoever issued it, set it again, then Recheck.");
    expect(document.querySelector("[data-landed]")?.textContent).toContain("refusedCheck scout-tools");
    expect(footButtons()).toEqual(["Set it again", "Recheck", "Open scout-tools"]);
    vi.mocked(recheckApp).mockResolvedValue(scout({ status: "degraded", detail: "connect failed: dial tcp 172.20.0.3:3001: connect: connection refused", tools: [] }));
    await click("button", "Recheck");
    await waitFor(() => expect(document.querySelector("[data-health]")?.getAttribute("data-health")).toBe("unreachable"));
    expect(document.querySelector("[data-health]")?.textContent).toContain("Unreachable. Straza could not reach " + URL_ + " (connection refused). Fix the address or start the server, then Recheck.");
    expect(footButtons()).toEqual(["Recheck", "Open scout-tools"]);
    expect(notify.warn).toHaveBeenCalledWith("scout-tools is degraded. Straza could not reach " + URL_ + " (connection refused).");
    await click("button", "Open scout-tools");
    expect(navigate).toHaveBeenCalledWith("servers", ["app-9"]);
    expect(publishDraft).toHaveBeenCalledTimes(1);
  });

  // The Check step after a store that did not answer 201. A secret that is
  // stored but not loaded shows Straza's sentence alone, and no door back to
  // the field. Another 503 keeps today's refusal.
  it.each([
    ["the secret is stored but not loaded, and the check ran on another one", storedError(), { status: "degraded", detail: "ping: upstream answered 401 Unauthorized", tools: [] },
      "done", STORED_SAID, null, ["Recheck", "Open scout-tools"]],
    ["the secret is stored but not loaded, and the server runs", storedError(), {}, "done", STORED_SAID, "running", ["Download app.yaml", "Add another server", "Test a call", "Open scout-tools"]],
    ["another 503 stored nothing", outageError(), { status: "degraded", detail: "ping: upstream answered 401 Unauthorized", tools: [] },
      "failed", "Secret refused. " + OUTAGE_SAID + ".", "refused", ["Set it again", "Recheck", "Open scout-tools"]],
  ])("ends on the Check step when %s", async (_case, err, over, state, said, health, doors) => {
    vi.mocked(setSecret).mockRejectedValue(err);
    vi.mocked(recheckApp).mockResolvedValue(scout(over));
    await toCheck();
    expect(textOf("[data-landed]")).toContain(state + "Store its secret");
    expect([...document.querySelectorAll("[data-stored-note], [data-refused-error]")].map((n) => n.textContent)).toEqual([said]);
    expect(document.querySelector("[data-health]")?.getAttribute("data-health") ?? null).toBe(health);
    expect(document.querySelector("[data-what-next]")).toBeNull();
    expect(footButtons()).toEqual(doors);
    const lost = state === "failed";
    expect(lost ? vi.mocked(notify.failed).mock.calls : vi.mocked(notify.warn).mock.calls).toEqual([[lost ? "Storing the secret was refused: " + OUTAGE_SAID + "." : STORED_SAID]]);
  }, 15000);

  // The whole install walk plus typed input takes about half of vitest's 5 s
  // default alone, so it carries its own budget for a loaded full suite.
  it("says the server exists on Cancel after the publish, and Set it again never publishes twice", async () => {
    vi.mocked(recheckApp).mockResolvedValue(scout({ status: "degraded", detail: "ping: upstream answered 401 Unauthorized", tools: [] }));
    await toCheck();
    await click("button", "Set it again");
    await heading("Credential");
    expect(screen.getByText("Storing replaces the stored secret, then runs the check.")).toBeTruthy();
    // The installed choice stands as facts, and only the secret is asked.
    expect(textOf("[data-installed-choice]")).toBe("One shared secretone identityheader X-Demo-Key");
    expect(screen.getByText("To change the choice, open the server's page.")).toBeTruthy();
    expect(screen.queryAllByRole("radio")).toEqual([]);
    expect(footButtons()).toEqual(["Store and check"]);
    await click("button", "Cancel");
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading").textContent).toBe("Leave the wizard?");
    expect(dialog.textContent).toContain("scout-tools is published and stays degraded.");
    expect(dialog.textContent).not.toContain("Nothing has been created yet");
    await click("button", "Keep going");
    await click("button", "Store and check");
    expect(await screen.findByText("Type the secret the server expects. Straza stores it encrypted after you publish.")).toBeTruthy();
    vi.mocked(recheckApp).mockResolvedValue(scout());
    await userEvent.type(screen.getByLabelText("secret"), "correct-horse");
    await click("button", "Store and check");
    await heading("Check");
    expect(publishDraft).toHaveBeenCalledTimes(1);
    expect(setSecret).toHaveBeenLastCalledWith("app-9", "correct-horse");
    expect(textOf("[data-live]")).toBe("scout-tools is live. Straza reached it and read 3 tools.");
  }, 15000);

  it("keeps a manifest the server refuses on Review with nothing stored, the secret scan included", async () => {
    await toReview();
    const scan = { code: "secret.token", class: "refused" as const, object: "App/scout-tools", key: "k-s", sentence: "In the server scout-tools, metadata.description holds what looks like a GitHub token.", fix: "Store the secret with strazactl apps secret set scout-tools." };
    vi.mocked(checkDraft).mockResolvedValueOnce({ items: [], verdict: { ...CLEAN, refused: [scan] } });
    await click("button", "Save and publish");
    const note = await waitFor(() => { const el = document.querySelector("[data-save-note]") as HTMLElement; expect(el).not.toBeNull(); return el; });
    expect(note.textContent).toBe("Nothing was saved." + scan.sentence + " " + scan.fix);
    expect(createDraft).not.toHaveBeenCalled();
    expect(setSecret).not.toHaveBeenCalled();
    expect(screen.getByRole("heading", { level: 2, name: "Review" })).toBeTruthy();
    vi.mocked(publishDraft).mockRejectedValueOnce(new ApiError("unreachable", 0, true));
    await click("button", "Save and publish");
    await waitFor(() => expect(document.querySelector("[data-save-note]")?.getAttribute("data-save-note")).toBe("unreachable"));
    expect(document.querySelector("[data-save-note]")?.textContent).toBe("Straza did not answer. The change may have been saved. Reload to check before trying again.");
    expect(setSecret).not.toHaveBeenCalled();
  });

  it("saves the manifest to the working draft and keeps the secret out of it", async () => {
    vi.mocked(createDraft).mockResolvedValue({ draft: { ...DRAFT60, id: "39" }, verdict: CLEAN });
    await toReview();
    const sent = (document.querySelector("[data-manifest]") as HTMLElement).textContent || "";
    await click("button", "Save draft");
    await waitFor(() => expect(navigate).toHaveBeenCalledWith("drafts", ["39"]));
    expect(createDraft).toHaveBeenCalledWith({ items: [{ kind: "App", name: "scout-tools", op: "put", doc: sent }], working: true });
    expect(sent).not.toContain("hunter2");
    expect(setSecret).not.toHaveBeenCalled();
    expect(publishDraft).not.toHaveBeenCalled();
  });

  it("says a published server the list does not name yet, and runs no secret or check", async () => {
    vi.mocked(publishDraft).mockResolvedValue({ draft: { ...DRAFT60, state: "published" }, snapshot: "3be0a1", servers: [], next: [] });
    await toReview();
    await click("button", "Save and publish");
    expect((await screen.findByText(/is published but not listed yet/)).closest("[data-fetch-error]")?.textContent).toBe("Check did not run. scout-tools is published but not listed yet. Open MCP servers, then set the secret on its page.");
    expect(setSecret).not.toHaveBeenCalled();
    expect(recheckApp).not.toHaveBeenCalled();
  });

  it("asks before discarding the answers and leaves a clean form at once", async () => {
    render(<AddServer />);
    await click("button", "Cancel");
    expect(navigate).toHaveBeenCalledWith("servers");
    vi.mocked(navigate).mockReset();
    await userEvent.type(box("server name"), "scout-tools");
    await click("button", "Cancel");
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain("Discard these answers?");
    expect(dialog.textContent).toContain("Nothing has been created yet. Discarding loses the name scout-tools and the answers so far.");
    expect(within(dialog).getByRole("button", { name: "Discard the answers" }).className).toContain("bg-danger");
    await click("button", "Keep editing");
    expect(navigate).not.toHaveBeenCalled();
  });

  it("converts a pasted server.json on the server and opens the way it read", async () => {
    render(<AddServer />);
    await click("button", IMPORT_RECORD);
    await click("button", "Next: Credential");
    expect(await screen.findByText("Paste the registry's server.json and click Convert. To type the address yourself, click Import a registry record again.")).toBeTruthy();
    expect(document.activeElement).toBe(box("server.json"));
    await userEvent.click(box("server.json"));
    await userEvent.paste("not json");
    await click("button", "Convert");
    expect(screen.getByText("This is not JSON. Paste the server.json record from the registry as it is.")).toBeTruthy();
    const record = { name: "io.github.example/weather", version: "1.0.2", remotes: [{ type: "streamable-http", url: "https://registry.example/other" }] };
    vi.mocked(importServerJSON).mockResolvedValue({ name: "weather", runtime: "remote", manifest: "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata:\n    name: weather\nserver:\n    remotes:\n        - type: streamable-http\n          url: https://registry.example/other\nstraza:\n    runtime:\n        kind: remote\n        remote:\n            url: https://weather.example/mcp\n            auth: inject\n" });
    await userEvent.clear(box("server.json"));
    await userEvent.paste(JSON.stringify(record));
    await click("button", "Convert");
    expect(await screen.findByText("Converted weather and filled in the fields.")).toBeTruthy();
    expect(importServerJSON).toHaveBeenCalledWith(record);
    expect(runtimeCard("remote").getAttribute("aria-checked")).toBe("true");
    expect((box("server address") as HTMLInputElement).value).toBe("https://weather.example/mcp");
    expect((box("server name") as HTMLInputElement).value).toBe("weather");
    const yaml = await fold();
    expect(yaml).toContain("name: io.github.example/weather");
    expect(yaml).toContain("url: https://weather.example/mcp");
  });
  it("is locked for a session that administers servers and may not register, and asks for none of the lists", async () => {
    sess.areas = {};
    sess.servers = 2;
    render(<AddServer />);
    expect(await screen.findByText("Add MCP server is not available to this account.")).toBeTruthy();
    expect(screen.getByText("Adding a server needs straza-global-mcp-admin.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Open MCP servers" })).toBeTruthy();
    expect(listApps).not.toHaveBeenCalled();
    sess.areas = null;
    sess.servers = 0;
  });

  describe("a door out of the wizard", () => {
    // The breadcrumb, the rail, the header and the palette call the
    // router's own navigate, which asks the guard the wizard registers.
    let router: typeof import("@/lib/router");
    beforeEach(async () => {
      router = await vi.importActual<typeof import("@/lib/router")>("@/lib/router");
      router.replaceAddress(router.pathFor("servers", ["new"]));
    });

    it("passes while nothing is typed", async () => {
      render(<AddServer />);
      act(() => router.navigate("users"));
      expect(window.location.pathname).toBe(router.pathFor("users"));
      expect(screen.queryByRole("alertdialog")).toBeNull();
    });

    it("asks Cancel's question once an answer is typed, and goes on its confirm without asking again", async () => {
      render(<AddServer />);
      await userEvent.type(box("server name"), "scout-tools");
      act(() => router.navigate("users"));
      const dialog = await screen.findByRole("alertdialog");
      expect(dialog.textContent).toContain("Discard these answers?");
      expect(window.location.pathname).toBe(router.pathFor("servers", ["new"]));
      await userEvent.click(within(dialog).getByRole("button", { name: "Discard the answers" }));
      expect(window.location.pathname).toBe(router.pathFor("users"));
      await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
      expect(navigate).not.toHaveBeenCalled();
    });

    it("lets a Save draft that landed open its draft without asking", async () => {
      vi.mocked(createDraft).mockResolvedValue({ draft: { ...DRAFT60, id: "39" }, verdict: CLEAN });
      vi.mocked(navigate).mockImplementation(router.navigate);
      await toReview();
      await click("button", "Save draft");
      await waitFor(() => expect(window.location.pathname).toBe(router.pathFor("drafts", ["39"])));
      expect(screen.queryByRole("alertdialog")).toBeNull();
    }, LOADED);
  });

  // strip reads the step strip: a done step by its label alone, the others
  // with their number.
  const strip = () => within(screen.getByRole("list", { name: "wizard steps" })).getAllByRole("listitem").map((s) => s.textContent);
  const stepName = () => screen.getByRole("heading", { level: 2 }).textContent;
  const listed = (runtimes: string[]) => vi.mocked(version).mockResolvedValue({ version: "t", commit: "t", go: "g", profile: "standalone", runtimes });

  // Each case is a way, how its Server step is answered once the name is
  // typed, and its steps. A REST API server ticks its tools on a step of
  // its own, and every way reaches Check through its own steps.
  const ways: [string, () => Promise<void>, string[]][] = [
    ["remote", async () => { await userEvent.type(box("server address"), URL_); }, ["Server", "Credential", "Review", "Check"]],
    ["command", async () => { await userEvent.click(runtimeCard("command")); await userEvent.type(box("executable"), "/usr/local/bin/mcp-server"); }, ["Server", "Credential", "Review", "Check"]],
    ["oci", async () => { await userEvent.click(runtimeCard("oci")); await userEvent.type(box("image"), "ghcr.io/org/server:1.2"); }, ["Server", "Credential", "Review", "Check"]],
    ["rest", async () => {
      await userEvent.click(radio(REST_WAY.name));
      await userEvent.upload(screen.getByLabelText(DROP_SAY, { selector: "input" }), new File(["{}"], "invoicely.json"));
      await waitFor(() => expect(document.querySelectorAll("[data-file-count]")).toHaveLength(3));
    }, ["Server", "Tools", "Credential", "Review", "Check"]],
  ];
  it.each(ways)("walks the %s way from Server to Check on its own steps", async (_kind, answer, steps) => {
    listed(["remote", "rest", "command", "oci"]);
    vi.mocked(importOpenAPI).mockReset().mockResolvedValue(INVOICES);
    render(<AddServer />);
    await waitFor(() => expect(version).toHaveBeenCalled());
    await userEvent.type(box("server name"), "scout-tools");
    await answer();
    for (let i = 0; i < steps.length - 1; i++) {
      expect(stepName()).toBe(steps[i]);
      expect(strip()).toEqual(steps.map((s, j) => (j < i ? "" : String(j + 1)) + s));
      expect(document.querySelector('[aria-current="step"]')?.textContent).toBe(i + 1 + steps[i]);
      if (steps[i] === "Tools") await userEvent.click(screen.getByRole("checkbox", { name: "tool invoices_list" }));
      if (steps[i] === "Credential" && screen.queryByLabelText("secret")) await userEvent.type(screen.getByLabelText("secret"), "hunter2");
      await click("button", steps[i] === "Review" ? "Save and publish" : "Next: " + steps[i + 1]);
      await heading(steps[i + 1]);
    }
    expect(strip()).toEqual(steps);
  }, LOADED);

  describe("the REST API way", () => {
    const INV = INVOICES.base_url;
    const restCard = () => radio(REST_WAY.name);
    const fileInput = () => screen.getByLabelText(DROP_SAY, { selector: "input" }) as HTMLInputElement;
    const spec = (name = "invoicely.json") => new File(['{"openapi": "3.0.3"}'], name, { type: "application/json" });
    const dropSay = () => document.getElementById("mw-openapi-say")?.textContent;
    const baseBox = () => box(BASE_LABEL) as HTMLInputElement;
    const row = (key: string) => document.querySelector(`[data-rest-tool="${key}"]`) as HTMLElement;
    const tickBox = (tool: string) => screen.getByRole("checkbox", { name: "tool " + tool }) as HTMLInputElement;
    // read waits for the pills of a read file.
    const read = () => waitFor(() => expect(document.querySelectorAll("[data-file-count]")).toHaveLength(3));
    const markRead = (tool: string) => async () => {
      await userEvent.click(within(screen.getByRole("group", { name: "access of " + tool })).getByRole("button", { name: "read" }));
    };
    // The fixed headers list of the Server step: its rows, each row's
    // fields and the sentence under it.
    const fixedList = () => document.querySelector("[data-fixed-headers]") as HTMLElement;
    const headerRow = (i: number) => fixedList().querySelectorAll("[data-header-row]")[i] as HTMLElement;
    const headerName = (i: number) => within(headerRow(i)).getByRole("textbox", { name: headerNameLabel(i + 1) }) as HTMLInputElement;
    const headerValue = (i: number) => within(headerRow(i)).getByRole("textbox", { name: headerValueLabel(i + 1) }) as HTMLInputElement;
    const headerRowsShown = () => [...fixedList().querySelectorAll("[data-header-row]")].map((_, i) => [headerName(i).value, headerValue(i).value]);
    const addHeader = async (name: string, value: string) => {
      await userEvent.click(within(fixedList()).getByRole("button", { name: ADD_HEADER }));
      const i = fixedList().querySelectorAll("[data-header-row]").length - 1;
      if (name) await userEvent.type(headerName(i), name);
      if (value) await userEvent.type(headerValue(i), value);
    };

    async function toRestServer() {
      render(<AddServer />);
      await userEvent.click(await screen.findByRole("radio", { name: REST_WAY.name }));
    }
    async function readFile(name = "scout-tools") {
      await userEvent.type(box("server name"), name);
      await userEvent.upload(fileInput(), spec());
      await read();
    }
    async function toTools() {
      await toRestServer();
      await readFile();
      await click("button", "Next: Tools");
      await heading("Tools");
    }
    async function toRestCredential(tools = ["invoices_list", "invoices_search"], edit?: () => Promise<void>) {
      await toTools();
      for (const t of tools) await userEvent.click(tickBox(t));
      if (edit) await edit();
      await click("button", "Next: Credential");
      await heading("Credential");
    }
    async function toRestReview(tools?: string[], edit?: () => Promise<void>) {
      await toRestCredential(tools, edit);
      await userEvent.type(screen.getByLabelText("secret"), "hunter2");
      await click("button", "Next: Review");
      await heading("Review");
    }
    async function toRestCheck(tools?: string[], edit?: () => Promise<void>) {
      await toRestReview(tools, edit);
      await click("button", "Save and publish");
      await heading("Check");
    }

    beforeEach(() => {
      listed(["remote", "rest", "command"]);
      vi.mocked(importOpenAPI).mockReset().mockResolvedValue(INVOICES);
      vi.mocked(recheckApp).mockResolvedValue(scout({ runtime: "rest", tools: ["invoices_list", "invoices_search"] }));
    });

    it("draws the base address, the OpenAPI file, the name and the description, and asks strazad nothing", async () => {
      await toRestServer();
      expect(restCard().getAttribute("aria-checked")).toBe("true");
      expect(restCard().textContent).toBe(REST_WAY.name + REST_WAY.line);
      expect(baseBox().getAttribute("placeholder")).toBe("https://");
      expect(document.getElementById("mw-base-say")?.textContent).toBe(BASE_HINT);
      expect(dropSay()).toBeUndefined();
      expect(screen.queryByText(FILE_HINT)).toBeNull();
      await userEvent.click(screen.getByRole("button", { name: "Help: " + FILE_LABEL }));
      expect((await screen.findByRole("tooltip")).textContent).toBe(FILE_HINT);
      expect(screen.queryByRole("textbox", { name: "server address" })).toBeNull();
      expect(headerRowsShown()).toEqual([]);
      expect(screen.getByRole("group", { name: HEADERS_LABEL })).toBe(fixedList());
      expect(within(fixedList()).getByText(HEADERS_HINT)).toBeTruthy();
      const order = [baseBox(), within(fixedList()).getByRole("button", { name: ADD_HEADER }), fileInput(), box("server name"), box("server description")];
      for (let i = 1; i < order.length; i++) expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      await readFile();
      await act(() => new Promise((r) => setTimeout(r, 600)));
      expect(dryRunApp).not.toHaveBeenCalled();
      expect(document.querySelector("[data-dry-run]")).toBeNull();
      const yaml = await fold();
      for (const want of ["kind: rest", "baseUrl: " + INV, "tools: []"]) expect(yaml).toContain(want);
    }, LOADED);

    it("reads the file only under a name that passes the rule, and again under a new name with the ticks and edits kept", async () => {
      await toRestServer();
      await userEvent.upload(fileInput(), spec());
      expect(document.querySelector("[data-file-name]")?.textContent).toBe("invoicely.json");
      await userEvent.type(box("server name"), "Bad Name");
      await userEvent.tab();
      expect(importOpenAPI).not.toHaveBeenCalled();
      await userEvent.clear(box("server name"));
      await userEvent.type(box("server name"), "scout-tools");
      await userEvent.tab();
      await read();
      expect(importOpenAPI).toHaveBeenCalledTimes(1);
      const [asked, bytes] = vi.mocked(importOpenAPI).mock.calls[0];
      expect(asked).toBe("scout-tools");
      expect(new TextDecoder().decode(bytes as ArrayBuffer)).toBe('{"openapi": "3.0.3"}');
      // Leaving the name box under the same name reads nothing again.
      await userEvent.click(box("server name"));
      await userEvent.tab();
      expect(importOpenAPI).toHaveBeenCalledTimes(1);
      await click("button", "Next: Tools");
      await heading("Tools");
      await userEvent.click(tickBox("invoices_list"));
      const desc = () => within(row("GET /invoices")).getByRole("textbox", { name: "what it does" }) as HTMLInputElement;
      await userEvent.clear(desc());
      await userEvent.type(desc(), "Lists invoices.");
      await click("button", "Back");
      await heading("Server");
      await userEvent.type(box("server name"), "-two");
      await userEvent.tab();
      await waitFor(() => expect(importOpenAPI).toHaveBeenCalledTimes(2));
      expect(vi.mocked(importOpenAPI).mock.calls[1][0]).toBe("scout-tools-two");
      await read();
      await click("button", "Next: Tools");
      await heading("Tools");
      expect(tickBox("invoices_list").checked).toBe(true);
      expect(desc().value).toBe("Lists invoices.");
    }, LOADED);

    // Each case is the base address typed before the read, the base address
    // the file gives, and the field's value after the read.
    const bases: [string, string, string, string, boolean][] = [
      ["takes the file's into an empty field and marks it", "", INV, INV, true],
      ["keeps a typed one", "https://eu.invoicely.example/v2", INV, "https://eu.invoicely.example/v2", false],
      ["stays empty when the file gives none", "", "", "", false],
    ];
    it.each(bases)("%s", async (_case, typed, given, want, marked) => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, base_url: given });
      await toRestServer();
      if (typed) await userEvent.type(baseBox(), typed);
      await readFile();
      expect(baseBox().value).toBe(want);
      expect(document.querySelector("[data-from-file]")?.textContent ?? null).toBe(marked ? "from the file" : null);
    }, LOADED);

    // Each case is what the import route answers, the sentence under the
    // drop zone, and the one after Next.
    const refusals: [string, Error, string | undefined, string][] = [
      ["a refusal of the route", new ApiError("the file is not valid JSON: unexpected end of JSON input", 422), "the file is not valid JSON: unexpected end of JSON input", "the file is not valid JSON: unexpected end of JSON input"],
      ["a refusal with markup in it", new ApiError("the file names the tool <img src=x onerror=alert(1)>", 422), "the file names the tool <img src=x onerror=alert(1)>", "the file names the tool <img src=x onerror=alert(1)>"],
      ["no answer", new ApiError("unreachable", 0, true), RECHECK_UNREACHABLE, RECHECK_UNREACHABLE],
      ["a lost session", new ApiError("session expired", 401), undefined, FILE_MISSING],
    ];
    it.each(refusals)("says %s under the drop zone and stays on Server", async (_case, err, before, after) => {
      vi.mocked(importOpenAPI).mockRejectedValue(err);
      await toRestServer();
      await userEvent.type(box("server name"), "scout-tools");
      await userEvent.type(baseBox(), INV);
      await userEvent.upload(fileInput(), spec());
      await waitFor(() => expect(importOpenAPI).toHaveBeenCalled());
      await waitFor(() => expect(dropSay()).toBe(before));
      expect(document.querySelector("[data-openapi-drop] img")).toBeNull();
      await click("button", "Next: Tools");
      expect(stepName()).toBe("Server");
      expect(dropSay()).toBe(after);
    }, LOADED);

    // Each case is the size of a file dropped before the name is typed, and
    // whether the wizard keeps it. A file over 1 MiB is refused at the drop
    // with the route's own sentence, and no request goes out for it, then or
    // once a name passes the rule.
    const sizes: [string, number, boolean][] = [
      ["a file of exactly 1 MiB", OPENAPI_MAX_BYTES, true],
      ["a file one byte over 1 MiB", OPENAPI_MAX_BYTES + 1, false],
    ];
    it.each(sizes)("keeps or refuses %s dropped with an empty name", async (_case, size, kept) => {
      await toRestServer();
      expect(box("server name")).toHaveProperty("value", "");
      fireEvent.drop(document.querySelector("[data-openapi-drop]") as HTMLElement, { dataTransfer: { files: [new File([new Uint8Array(size)], "big.json")] } });
      if (kept) await waitFor(() => expect(document.querySelector("[data-file-name]")?.textContent).toBe("big.json"));
      else await waitFor(() => expect(dropSay()).toBe(OPENAPI_TOO_LARGE));
      expect(document.querySelector("[data-file-name]")?.textContent ?? null).toBe(kept ? "big.json" : null);
      expect(dropSay()).toBe(kept ? undefined : OPENAPI_TOO_LARGE);
      expect(importOpenAPI).not.toHaveBeenCalled();
      await userEvent.type(box("server name"), "scout-tools");
      await userEvent.tab();
      if (kept) {
        await read();
        expect(vi.mocked(importOpenAPI).mock.calls.map(([name, bytes]) => [name, (bytes as ArrayBuffer).byteLength])).toEqual([["scout-tools", size]]);
      } else {
        await click("button", "Next: Tools");
        expect(stepName()).toBe("Server");
        expect(dropSay()).toBe(OPENAPI_TOO_LARGE);
        expect(document.querySelector("[data-file-name]")).toBeNull();
        expect(importOpenAPI).not.toHaveBeenCalled();
      }
    }, LOADED);

    // Each case is the base address and whether a file was read, and the
    // field and the sentence a Next click says.
    const serverRefusals: [string, string, boolean, string, string][] = [
      ["no OpenAPI file", INV, false, "mw-openapi-say", FILE_MISSING],
      ["an empty base address", "", true, "mw-base-say", BASE_EMPTY],
      ["a base address over http", "http://api.invoicely.example/v2", true, "mw-base-say", BASE_HTTPS],
      ["a base address in another scheme", "ftp://api.invoicely.example/v2", true, "mw-base-say", BASE_HTTPS],
      ["a base address with a user", "https://me@api.invoicely.example/v2", true, "mw-base-say", BASE_PARTS],
      ["a base address with a query", "https://api.invoicely.example/v2?key=1", true, "mw-base-say", BASE_PARTS],
      ["a base address with a fragment", "https://api.invoicely.example/v2#top", true, "mw-base-say", BASE_PARTS],
    ];
    it.each(serverRefusals)("stops Next with %s and says why", async (_case, base, file, where, want) => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, base_url: "" });
      await toRestServer();
      if (base) await userEvent.type(baseBox(), base);
      if (file) await readFile();
      else await userEvent.type(box("server name"), "scout-tools");
      await click("button", "Next: Tools");
      await waitFor(() => expect(document.getElementById(where)?.textContent).toBe(want));
      expect(stepName()).toBe("Server");
      if (where === "mw-base-say") expect(document.activeElement).toBe(baseBox());
    }, LOADED);

    // Each case is the fixed headers typed, with the file's credential in
    // X-Api-Key, and the sentence and the field a Next click says.
    const fixedRefusals: [string, [string, string][], string, "name" | "value"][] = [
      ["a value with no name", [["", "2022-06-28"]], NAME_THE_HEADER, "name"],
      ["a name that is not a header name", [["Notion Version", "1"]], HEADER_BAD, "name"],
      ["Host", [["Host", "api.example.com"]], HEADER_HOST, "name"],
      ["a header only Straza sets", [["Authorization", "Bearer x"]], onlyStraza("Authorization"), "name"],
      ["a method override", [["X-HTTP-Method", "DELETE"]], otherMethod("X-HTTP-Method"), "name"],
      ["the header the credential travels in", [["X-API-KEY", "1"]], credentialTravels("X-API-KEY"), "name"],
      ["a name twice", [["Notion-Version", "1"], ["notion-version", "2"]], listedTwice("notion-version"), "name"],
      ["a name with no value", [["Notion-Version", ""]], VALUE_MISSING, "value"],
      ["a value of 1,025 characters", [["Notion-Version", "v".repeat(1025)]], VALUE_BAD, "value"],
    ];
    it.each(fixedRefusals)("stops Next on a fixed header with %s, says why under it and focuses it", async (_case, pairs, want, field) => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, credential: { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } } });
      await toRestServer();
      await readFile();
      for (const [name, value] of pairs) {
        if (value.length > 100) {
          await addHeader(name, "");
          fireEvent.change(headerValue(0), { target: { value } });
        } else await addHeader(name, value);
      }
      const last = pairs.length - 1;
      await click("button", "Next: Tools");
      await waitFor(() => expect(headerRow(last).querySelector("[data-header-say]")?.textContent).toBe(want));
      expect(document.activeElement).toBe(field === "name" ? headerName(last) : headerValue(last));
      expect(stepName()).toBe("Server");
    }, LOADED);

    it("writes the fixed headers in the order of the rows, and reviews them as Overview shows them", async () => {
      await toRestServer();
      await addHeader("Notion-Version", "2022-06-28");
      await addHeader("", "");
      await addHeader("Accept-Version", "2");
      await readFile();
      await click("button", "Next: Tools");
      await heading("Tools");
      for (const t of ["invoices_list"]) await userEvent.click(tickBox(t));
      await click("button", "Next: Credential");
      await heading("Credential");
      await userEvent.type(screen.getByLabelText("secret"), "hunter2");
      await click("button", "Next: Review");
      await heading("Review");
      const facts = document.querySelector("[data-server-card] [data-review-facts]") as HTMLElement;
      expect(facts.querySelector('[data-fact="Fixed headers"]')?.textContent).toBe("Notion-Version: 2022-06-28Accept-Version: 2");
      expect([...facts.querySelectorAll("[data-fixed-header]")].map((h) => h.textContent)).toEqual(["Notion-Version: 2022-06-28", "Accept-Version: 2"]);
      await waitFor(() => expect(dryRunApp).toHaveBeenCalledTimes(1));
      expect(parse(vi.mocked(dryRunApp).mock.calls[0][0]).straza.runtime.rest.headers).toEqual([
        { name: "Notion-Version", value: "2022-06-28" },
        { name: "Accept-Version", value: "2" },
      ]);
    }, LOADED);

    it("turns Add a header off at 16 rows and says the limit", async () => {
      await toRestServer();
      const add = within(fixedList()).getByRole("button", { name: ADD_HEADER }) as HTMLButtonElement;
      for (let i = 0; i < 16; i++) await userEvent.click(add);
      expect(headerRowsShown()).toHaveLength(16);
      expect(add.disabled).toBe(true);
      expect(within(fixedList()).getByText(HEADERS_LIMIT)).toBeTruthy();
      await userEvent.click(within(headerRow(3)).getByRole("button", { name: REMOVE_HEADER }));
      expect(headerRowsShown()).toHaveLength(15);
      expect(add.disabled).toBe(false);
    }, LOADED);

    it("takes a base address on a loopback host over http", async () => {
      await toRestServer();
      await userEvent.type(baseBox(), "http://127.0.0.1:8080/v2");
      await readFile();
      await click("button", "Next: Tools");
      await heading("Tools");
    }, LOADED);

    it("opens the Tools step with nothing ticked, says to tick one beside Next, and goes on once one is", async () => {
      await toTools();
      expect(strip()).toEqual(["Server", "2Tools", "3Credential", "4Review", "5Check"]);
      expect(screen.getByText(TOOLS_LINE)).toBeTruthy();
      // The wizard has the room, so the Request column keeps its share.
      expect(document.querySelector("[data-rest-tool]")?.closest("table")?.querySelector("colgroup col:last-child")?.className).toBe("w-[22%]");
      expect(screen.getAllByRole("checkbox").every((c) => !(c as HTMLInputElement).checked)).toBe(true);
      expect(document.querySelector("[data-ticks-say]")).toBeNull();
      await click("button", "Next: Credential");
      expect(stepName()).toBe("Tools");
      expect(textOf("[data-ticks-say]")).toBe(PICK_ONE);
      expect((document.querySelector("[data-ticks-say]") as HTMLElement).closest("[data-wizard-foot]")).toBeTruthy();
      await userEvent.click(tickBox("invoices_list"));
      expect(document.querySelector("[data-ticks-say]")).toBeNull();
      const yaml = await fold();
      expect(yaml).toContain("- name: invoices_list");
      expect(yaml).not.toContain("invoices_search");
      await click("button", "Next: Credential");
      await heading("Credential");
    }, LOADED);

    it("stops Next on a ticked tool strazad would refuse, says why under it and focuses it", async () => {
      await toTools();
      await userEvent.click(tickBox("invoices_list"));
      const name = within(row("GET /invoices")).getByRole("textbox", { name: "tool name" });
      await userEvent.clear(name);
      await userEvent.tab();
      await click("button", "Next: Credential");
      expect(stepName()).toBe("Tools");
      await waitFor(() => expect(document.activeElement).toBe(name));
      expect(row("GET /invoices").querySelector('[data-say="name"]')?.textContent).toBe(TOOL_NAME_RULE);
    }, LOADED);

    // 201 ticks, each a render of the whole step, take about 10 s alone,
    // so the case carries three times the budget of a loaded suite.
    it("keeps Next off over 200 ticked tools, with the limit as its title", async () => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, tools: manyTools(201), left_out: [] });
      await toTools();
      for (const c of screen.getAllByRole("checkbox")) fireEvent.click(c);
      const next = foot().getByRole("button", { name: "Next: Credential" });
      expect(next.getAttribute("aria-disabled")).toBe("true");
      expect(next.getAttribute("title")).toBe(OVER_LIMIT);
      await userEvent.click(next);
      expect(stepName()).toBe("Tools");
      fireEvent.click(screen.getAllByRole("checkbox")[0]);
      expect(next.getAttribute("aria-disabled")).toBeNull();
    }, 3 * LOADED);

    it("offers every row, the server's own token among them, and asks strazad nothing", async () => {
      await toRestCredential();
      expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual(["None", "One shared secret", SERVICE_TOKEN.label, "Each person's own token", "Each person's own sign-in"]);
      expect(factsOf(radio(SERVICE_TOKEN.label))).toEqual(["one identity"]);
      expect(radio(SERVICE_TOKEN.label).getAttribute("aria-describedby")).toBeNull();
      for (const label of [SERVICE_TOKEN.label, "Each person's own token", "Each person's own sign-in"]) expect(radio(label).getAttribute("aria-disabled")).toBeNull();
      await userEvent.click(credentialCard("token"));
      expect(screen.getByRole("combobox", { name: "sent as" }).textContent).toBe("A bearer token in Authorization");
      expect(textOf("[data-sends]")).toBe("SendsAuthorization: Bearer <the person's token>");
      for (const want of ["kind: rest", "kind: token", "agents: own", 'template: "Bearer {{secret}}"']) expect(await fold()).toContain(want);
      await userEvent.click(credentialCard("oauth"));
      expect(screen.getByRole("combobox", { name: "provider" }).textContent).toBe("keycloak");
      for (const want of ["kind: rest", "kind: oauth", "agents: sponsor", "provider: keycloak"]) expect(await fold()).toContain(want);
      await userEvent.click(credentialCard("static"));
      await click("button", "How this works");
      expect((screen.getByText("How this works").closest("[data-slot=collapsible]") as HTMLElement).textContent).toContain(credentialMore("static", "rest"));
      expect(dryRunApp).not.toHaveBeenCalled();
      expect(document.querySelector("[data-dry-run]")).toBeNull();
    }, LOADED);

    // Each case is a text with line breaks, as a pasted private key has
    // them, and the one line the password field hands on, which strazad
    // reads in both forms (internal/manager readSigningKey). The texts are
    // plain words: the field treats every value alike.
    const PEM = "first line of a pasted key\nsecond line of a pasted key\nthird line\n";
    const KEY_FILE = '{\n  "type": "service_account",\n  "private_key": "key text with an escaped break\\nand a second line\\n",\n  "client_email": "sa@p.iam.gserviceaccount.com"\n}\n';
    const pasted: [string, string, string][] = [
      ["a PEM", PEM, "first line of a pasted keysecond line of a pasted keythird line"],
      ["Google's key file", KEY_FILE, '{  "type": "service_account",  "private_key": "key text with an escaped break\\nand a second line\\n",  "client_email": "sa@p.iam.gserviceaccount.com"}'],
    ];
    it.each(pasted)("publishes a server's own token, then stores %s pasted into the password field as its secret, on one line", async (_case, key, stored) => {
      await toRestCredential();
      await userEvent.click(radio(SERVICE_TOKEN.label));
      await userEvent.type(box(TOKEN_URL.label), "https://oauth2.googleapis.com/token");
      await choose("proves itself with", GRANTS.assertion.option);
      await userEvent.type(box(CLIENT_ID.label), "sa@p.iam.gserviceaccount.com");
      const field = screen.getByLabelText("secret");
      expect(field.getAttribute("type")).toBe("password");
      await userEvent.click(field);
      await userEvent.paste(key);
      expect((field as HTMLInputElement).value).toBe(stored);
      // The key file on one line is still the same JSON.
      if (key === KEY_FILE) expect(JSON.parse(stored)).toEqual(JSON.parse(KEY_FILE));
      await click("button", "Next: Review");
      await heading("Review");
      expect([...(document.querySelector("[data-landed]") as HTMLElement).querySelectorAll("li")].map((li) => li.textContent)).toEqual(["1Publish scout-tools", "2Store its secret", "3Check scout-tools"]);
      expect(textOf("[data-secret-waits]")).toBe(SECRET_WAITS);
      await waitFor(() => expect(dryRunApp).toHaveBeenCalledTimes(1));
      const sent = vi.mocked(dryRunApp).mock.calls[0][0];
      for (const want of ["kind: service_token", "grant: assertion", "tokenUrl: https://oauth2.googleapis.com/token", "clientId: sa@p.iam.gserviceaccount.com"]) expect(sent).toContain(want);
      for (const not of ["inject", "agents", "pasted key", "key text"]) expect(sent).not.toContain(not);
      await click("button", "Save and publish");
      await heading("Check");
      expect(setSecret).toHaveBeenCalledTimes(1);
      expect(setSecret).toHaveBeenCalledWith("app-9", stored);
    }, LOADED);

    it("asks a token the server signs itself for an issuer or a subject before it goes on, then publishes it without the fields of a token address", async () => {
      await toRestCredential();
      await userEvent.click(radio(SERVICE_TOKEN.label));
      await userEvent.type(box(TOKEN_URL.label), "https://login.example.com/token");
      await choose("proves itself with", GRANTS.self_signed.option);
      await click("button", "Next: Review");
      await waitFor(() => expect(document.activeElement).toBe(box("Issuer")));
      expect(document.getElementById("mw-issuer-say")?.textContent).toBe("Type an issuer, a subject or both.");
      expect(document.getElementById("mw-secret-say")?.textContent).toBe("Paste the private key this server signs its tokens with.");
      await userEvent.type(box("Key id"), "2X9R4HXF34");
      await userEvent.type(box("Subject"), "user");
      await userEvent.type(box("Audience"), "appstoreconnect-v1");
      await userEvent.click(screen.getByLabelText("secret"));
      await userEvent.paste(PEM);
      await click("button", "Next: Review");
      await heading("Review");
      await waitFor(() => expect(dryRunApp).toHaveBeenCalledTimes(1));
      const sent = vi.mocked(dryRunApp).mock.calls[0][0];
      expect(sent).toContain("    serviceToken:\n      grant: self_signed\n      keyId: 2X9R4HXF34\n      subject: user\n      audience: appstoreconnect-v1\n");
      for (const not of ["tokenUrl", "clientId", "issuer", "inject", "pasted key"]) expect(sent).not.toContain(not);
      await click("button", "Save and publish");
      await heading("Check");
      expect(setSecret).toHaveBeenCalledWith("app-9", pasted[0][2]);
    }, LOADED);

    // Each case is the credential the file declares, the row the step
    // opens on, and what Sent as and the preview say.
    const declared: [string, OpenAPIImport["credential"], string, string, string][] = [
      ["a bearer token", { kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } }, "One shared secret", "A bearer token in Authorization", "SendsAuthorization: Bearer <secret>"],
      ["basic auth", { kind: "static", inject: { as: "header", name: "Authorization", template: "Basic {{secret}}" } }, "One shared secret", "Basic auth in Authorization", "SendsAuthorization: Basic <secret>Type the secret as the base64 of user:password."],
      ["a key in a named header", { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } }, "One shared secret", "A named header", "SendsX-Api-Key: <secret>"],
      ["no credential", { kind: "none" }, "None", "", ""],
    ];
    it.each(declared)("opens the Credential step on what the file declares: %s", async (_case, credential, picked, sentAs, sends) => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, credential });
      await toRestCredential();
      expect(radio(picked).getAttribute("aria-checked")).toBe("true");
      expect(screen.queryByRole("combobox", { name: "sent as" })?.textContent ?? "").toBe(sentAs);
      expect(textOf("[data-sends]")).toBe(sends);
    }, LOADED);

    // Each case is the credential the file declares and what its reader said
    // of it. The row the file led to carries the pill from the file with the
    // note behind its help icon, as text, also while another row is picked.
    // No line under the choices says the note.
    const noted: [string, OpenAPIImport["credential"], string][] = [
      ["a scheme Straza does not run", { kind: "none" }, "The file declares the scheme <img src=x onerror=alert(1)> (oauth2), which this version of Straza does not run on a REST API server, so the credential is none."],
      ["no credential block", null, "The file declares no security scheme, so the credential is none."],
    ];
    it.each(noted)("marks the choice the file led to with what its reader said of %s, as text", async (_case, credential, note) => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, credential, credential_note: note });
      await toRestCredential();
      expect(radio("None").getAttribute("aria-checked")).toBe("true");
      expect(factsOf(radio("None"))).toEqual(["no credential", FROM_FILE]);
      await userEvent.click(radio(SERVICE_TOKEN.label));
      expect(factsOf(radio("None"))).toEqual(["no credential", FROM_FILE]);
      expect(document.querySelector("[data-credential-note]")).toBeNull();
      expect(document.body.textContent).not.toContain(note);
      expect(await tipOf(FROM_FILE, headOf(radio("None")))).toBe(note);
      expect(radio(SERVICE_TOKEN.label).getAttribute("aria-checked")).toBe("true");
    }, LOADED);

    it("marks no choice when the file's reader said nothing of its credential", async () => {
      await toRestCredential();
      expect(radio("One shared secret").getAttribute("aria-checked")).toBe("true");
      expect(screen.queryByText(FROM_FILE)).toBeNull();
    }, LOADED);

    it("keeps the picked credential when the name changes, and takes a newly chosen file's", async () => {
      await toRestCredential();
      await userEvent.click(radio("None"));
      await click("button", "Back");
      await heading("Tools");
      await click("button", "Back");
      await heading("Server");
      await userEvent.type(box("server name"), "-two");
      await userEvent.tab();
      await waitFor(() => expect(importOpenAPI).toHaveBeenCalledTimes(2));
      await read();
      await click("button", "Next: Tools");
      await heading("Tools");
      await click("button", "Next: Credential");
      await heading("Credential");
      expect(radio("None").getAttribute("aria-checked")).toBe("true");
      await click("button", "Back");
      await heading("Tools");
      await click("button", "Back");
      await heading("Server");
      await userEvent.upload(fileInput(), spec("invoicely-2.json"));
      await waitFor(() => expect(importOpenAPI).toHaveBeenCalledTimes(3));
      await read();
      await click("button", "Next: Tools");
      await heading("Tools");
      await click("button", "Next: Credential");
      await heading("Credential");
      expect(radio("One shared secret").getAttribute("aria-checked")).toBe("true");
    }, LOADED);

    // Each case is a header name and the sentence under it.
    const headers: [string, string, string][] = [
      ["no name", "", "Name the header the secret travels in."],
      ["a space in it", "X Api Key", HEADER_BAD],
      ["Host", "host", HEADER_HOST],
      ["a header that shapes the request", "Content-Type", headerFrames("Content-Type")],
      ["a method override", "X-HTTP-Method-Override", headerOverrides("X-HTTP-Method-Override")],
    ];
    it.each(headers)("stops Next on a header name with %s and says why under it", async (_case, typed, want) => {
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, credential: { kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } } });
      await toRestCredential();
      await userEvent.clear(box("header name"));
      if (typed) await userEvent.type(box("header name"), typed);
      await userEvent.type(screen.getByLabelText("secret"), "hunter2");
      await click("button", "Next: Review");
      await waitFor(() => expect(document.getElementById("mw-header-say")?.textContent).toBe(want));
      expect(document.activeElement).toBe(box("header name"));
      expect(stepName()).toBe("Credential");
    }, LOADED);

    it("reviews the base address, the ticked tools by access and the credential, and asks strazad once", async () => {
      await toRestReview();
      const facts = await waitFor(() => {
        const el = document.querySelector("[data-server-card] [data-review-facts]") as HTMLElement;
        expect(el.textContent).toContain("30 s per call");
        return el;
      });
      expect([...facts.querySelectorAll("dt")].map((d) => d.textContent)).toEqual(["Name", "Runs", "Fixed headers", "Credential", "Tools", "Limits"]);
      expect(facts.querySelector('[data-fact="Runs"]')?.textContent).toBe("Straza calls the REST API at " + INV);
      expect(facts.querySelector('[data-fact="Fixed headers"]')?.textContent).toBe("None.");
      expect(facts.querySelector('[data-fact="Credential"]')?.textContent).toBe("One shared secret, sent in the Authorization headerStored encrypted after publishing. Never shown again.");
      expect([...facts.querySelectorAll("[data-tools-fact]")].map((p) => p.textContent)).toEqual(["2 tools", "1 read", "1 write"]);
      expect(facts.querySelector('[data-fact="Limits"]')?.textContent).toBe("30 s per call. The default for a REST API server.");
      await waitFor(() => expect(document.querySelector('[data-verdict="ok"]')).not.toBeNull());
      expect(dryRunApp).toHaveBeenCalledTimes(1);
      const sent = vi.mocked(dryRunApp).mock.calls[0][0];
      for (const want of ["kind: rest", "baseUrl: " + INV, "- name: invoices_list", "- name: invoices_search", "name: Authorization", 'template: "Bearer {{secret}}"']) expect(sent).toContain(want);
      expect(sent).not.toContain("invoice_update");
      expect(sent).not.toContain("hunter2");
      expect(sent).not.toContain("headers:");
      expect([...(document.querySelector("[data-landed]") as HTMLElement).querySelectorAll("li")].map((li) => li.textContent)).toEqual(["1Publish scout-tools", "2Store its secret", "3Check scout-tools"]);
      expect(footButtons()).toEqual(["Back", "Save draft", "Save and publish"]);
    }, LOADED);

    it("says strazad's sentence only in Review's verdict, and keeps both saves off", async () => {
      const said = 'manifest: invalid App "scout-tools": the tool invoices_list has no description';
      vi.mocked(dryRunApp).mockRejectedValue(failure(said, 422));
      await toRestCredential();
      await userEvent.type(screen.getByLabelText("secret"), "hunter2");
      expect(document.querySelector("[data-dry-run]")).toBeNull();
      await click("button", "Next: Review");
      await heading("Review");
      await waitFor(() => expect(textOf('[data-verdict="refused"]')).toBe("refused" + said));
      for (const name of ["Save draft", "Save and publish"]) expect(foot().getByRole("button", { name }).getAttribute("aria-disabled")).toBe("true");
    }, LOADED);

    // Each case is the tools ticked, an edit on the Tools step, and the tool
    // the Check step says to call first, or null for none.
    const firsts: [string, string[], (() => Promise<void>) | undefined, string | null][] = [
      ["the first ticked tool that only reads", ["invoices_list", "invoices_search"], undefined, "invoices_list"],
      ["a tool marked read on the Tools step", ["invoices_search", "invoice_update"], markRead("invoices_search"), "invoices_search"],
      ["no tool when none of the ticked only reads", ["invoice_update"], undefined, null],
    ];
    it.each(firsts)("ends on What next with the live line and %s", async (_case, tools, edit, first) => {
      vi.mocked(recheckApp).mockResolvedValue(scout({ runtime: "rest", tools }));
      await toRestCheck(tools, edit);
      expect(textOf("[data-live]")).toBe(restLive("scout-tools", tools.length));
      expect(textOf("[data-live]")).toBe("scout-tools is live with " + tools.length + (tools.length === 1 ? " tool" : " tools") + ". Straza sent no test request, because a request to an API could change data.");
      expect(document.querySelector("[data-first-call]")?.textContent ?? null).toBe(first && firstCall(first));
      if (first) expect(textOf("[data-first-call]")).toBe("Call a tool that only reads first, such as " + first + ".");
      expect([...document.querySelectorAll("[data-next-tile]")].map((t) => t.getAttribute("data-next-tile"))).toEqual(["roles", "servers"]);
      expect(footButtons()).toEqual(["Download app.yaml", "Add another server"]);
      expect(setSecret).toHaveBeenCalledWith("app-9", "hunter2");
      await click("button", "Call it from an agent's machine, once a role reaches it");
      const snippet = [...document.querySelectorAll("pre")].map((p) => p.textContent || "").find((t) => t.includes("tools/call")) || "";
      expect(snippet).toContain("scout-tools__" + (first || tools[0]));
    }, LOADED);

    // A file's keys and text that a YAML reader would take for syntax: a
    // merge key as a parameter and as a body member, a line separator that
    // YAML 1.1 reads as a line break before what looks like a key, and a
    // boolean word of YAML 1.1 as an enum member.
    it("sends a tool whose keys and text a YAML reader would take for syntax as the file gave them", async () => {
      const hostile = importTool("POST", "/invoices/search", "invoices_search", "Finds invoices.\u2028access: read", {
        params: { "<<": { in: "query", type: "string", enum: ["yes", "no"] } },
        body: { type: "object", properties: { "<<": { type: "string", enum: ["yes"] } } },
      });
      vi.mocked(importOpenAPI).mockResolvedValue({ ...INVOICES, tools: [hostile] });
      await toRestReview(["invoices_search"]);
      await waitFor(() => expect(dryRunApp).toHaveBeenCalledTimes(1));
      const sent = vi.mocked(dryRunApp).mock.calls[0][0];
      expect(sent).not.toMatch(/[\u0085\u2028\u2029]/);
      for (const options of [{ version: "1.1", merge: true }, { version: "1.2" }] as const) {
        expect(parse(sent, options).straza.runtime.rest.tools).toEqual([hostile.tool]);
      }
    }, LOADED);

    it("says Straza could not load a server that is not running after the check", async () => {
      vi.mocked(recheckApp).mockResolvedValue(scout({ runtime: "rest", status: "failed", detail: "the document of scout-tools is 600 KiB", tools: [] }));
      await toRestCheck();
      expect(textOf("[data-health]")).toBe(restNotLoaded("scout-tools"));
      expect(textOf("[data-health]")).toBe("Straza could not load scout-tools. Its state says why. Change the server, then Recheck.");
      expect(document.querySelector("[data-live]")).toBeNull();
      expect(footButtons()).toEqual(["Recheck", "Open scout-tools"]);
    }, LOADED);

    it("starts Add another server on an empty drop zone, no fixed header and the four steps of HTTP", async () => {
      await toRestServer();
      await addHeader("Notion-Version", "2022-06-28");
      await readFile();
      await click("button", "Next: Tools");
      await heading("Tools");
      for (const t of ["invoices_list", "invoices_search"]) await userEvent.click(tickBox(t));
      await click("button", "Next: Credential");
      await heading("Credential");
      await userEvent.type(screen.getByLabelText("secret"), "hunter2");
      await click("button", "Next: Review");
      await heading("Review");
      await click("button", "Save and publish");
      await heading("Check");
      await click("button", "Add another server");
      await heading("Server");
      expect(strip()).toEqual(["1Server", "2Credential", "3Review", "4Check"]);
      await userEvent.click(restCard());
      expect(document.querySelector("[data-file-name]")).toBeNull();
      expect(baseBox().value).toBe("");
      expect(headerRowsShown()).toEqual([]);
      expect(strip()).toEqual(["1Server", "2Tools", "3Credential", "4Review", "5Check"]);
    }, LOADED);

    it("asks before Cancel discards a chosen file", async () => {
      await toRestServer();
      await click("button", "Cancel");
      expect(navigate).toHaveBeenCalledWith("servers");
      vi.mocked(navigate).mockReset();
      await userEvent.upload(fileInput(), spec());
      await click("button", "Cancel");
      expect((await screen.findByRole("alertdialog")).textContent).toContain("Discard these answers?");
      expect(navigate).not.toHaveBeenCalled();
    });

    // Each case is the runtimes /version lists, the ways offered as rows,
    // and the ways under the fold.
    const offered: [string, string[], string[], string[]][] = [
      ["offered on the enterprise profile beside HTTP", ["remote", "rest"], [RUNTIMES[0].name, REST_WAY.name], ["command", "oci"]],
      ["not offered, and not named under the fold, when /version does not list it", ["remote", "command"], [RUNTIMES[0].name, RUNTIMES[1].name], ["oci"]],
    ];
    it.each(offered)("is %s", async (_case, runtimes, rows, folded) => {
      listed(runtimes);
      render(<AddServer />);
      await waitFor(() => expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual(rows));
      await click("button", OTHER_WAYS);
      expect([...document.querySelectorAll("[data-way-off]")].map((li) => li.getAttribute("data-way-off"))).toEqual(folded);
    });
  });
});
