import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import { OUTAGE_SAID, STORED_SAID, outageError, storedError } from "@/test/stored-fixture";
import { ApiError, type ServerRow, connectAgents, connectDelete, connectFinish, connectStart, connectToken, selfServers } from "@/lib/api";
import { notify } from "@/lib/notify";
import { refresh } from "@/lib/session";
import { dayWord } from "@/lib/words";
import { leaveFor } from "./come-back";
import { CredentialsTab } from "./credentials-tab";
import type { SelfState } from "./context";
import * as W from "./credential-words";
import { CAME_BACK_SIGNED_OUT, NO_ANSWER } from "./words";

// The MCP servers page against a mocked /v1/self/servers lane and a mocked
// shell: the block of each server, the account of every kind of row, the
// sentence behind each row's help icon, the paste that sends the value once and
// keeps none of it, the confirms, the agents switch on the person's own
// row, and the provider sign-in that leaves in this tab and is finished
// when the tab comes back.

const held = vi.hoisted(() => ({ state: null as unknown as SelfState }));
vi.mock("./context", () => ({ useSelf: () => held.state }));
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  selfServers: vi.fn(),
  connectToken: vi.fn(),
  connectStart: vi.fn(),
  connectFinish: vi.fn(),
  connectAgents: vi.fn(),
  connectDelete: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("@/lib/session", () => ({ refresh: vi.fn() }));
vi.mock("./come-back", async (orig) => ({ ...(await orig<typeof import("./come-back")>()), leaveFor: vi.fn() }));

const AGENT = "joe-java-developer-agent";
const SECRET = "ghp_secret_value_never_shown";
const PAST_DAY = new Date(Date.now() - 9 * 86400000).toISOString().slice(0, 10);
const PAST = PAST_DAY + "T00:00:00Z";
const LATER = new Date(Date.now() + 30 * 86400000).toISOString().slice(0, 10) + "T00:00:00Z";
const FUTURE = new Date(Date.now() + 3600000).toISOString();
const UPDATED = "2026-09-01T10:00:00Z";

// tok and sig are a token server and a sign-in server as the lane answers
// them, each caller with its own and nothing set.
const tok = (over: Partial<ServerRow> = {}): ServerRow => ({ app: "github", runtime: "remote", kind: "token", agents: "own", reached: true, connected: false, allow_agents: false, ...over });
const sig = (over: Partial<ServerRow> = {}): ServerRow => ({ app: "midpoint", runtime: "remote", kind: "oauth", provider: "keycloak", agents: "own", reached: true, connected: false, allow_agents: false, ...over });
const shared = (app: string, runtime = "remote"): ServerRow => ({ app, runtime, kind: "static", reached: true, connected: false });

function ownRows(): ServerRow[] {
  return [
    { app: "demo-tools", runtime: "remote", kind: "none", reached: true, connected: false },
    shared("filesystem", "command"),
    tok({ agents: "sponsor" }),
    tok({ app: "gitlab", reached: false, connected: true, fingerprint: "b81e", updated_at: "2026-08-02T10:00:00Z" }),
    tok({ app: "jira", connected: true, fingerprint: "1a2b", expires_at: PAST, updated_at: "2026-08-20T10:00:00Z" }),
    sig(),
    shared("sentry"),
  ];
}

function agentRows(): ServerRow[] {
  return [shared("filesystem", "command"), tok({ agents: "sponsor" }), sig()];
}

// SIGN_IN_ROW is a server the person has not signed in to yet.
const SIGN_IN_ROW: ServerRow = sig();

const setServers = vi.fn();
const readServers = vi.fn();

function shell(over: Partial<SelfState> = {}): SelfState {
  return {
    session: { user: "alice", grants: "", servers: 0 },
    self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: [AGENT] },
    refreshSelf: vi.fn(),
    enrollment: null,
    setEnrollment: vi.fn(),
    storage: { usable: true, outlook: "unknown" },
    notice: null,
    setNotice: vi.fn(),
    sheets: { enable: false, phone: false },
    setSheet: vi.fn(),
    setServers,
    readServers,
    ...over,
  } as SelfState;
}

// answers is the /v1/self/servers lane: the person's list, then each
// agent's, by the user the call names.
function answers(own: ServerRow[], agent: ServerRow[] = agentRows()) {
  vi.mocked(selfServers).mockImplementation(async (user = "") => (user ? agent : own));
}

function show() {
  return render(
    <TooltipProvider>
      <CredentialsTab />
    </TooltipProvider>,
  );
}

// blocks reads the table the way a person reads it: each server's name, with
// who calls it.
const blocks = () =>
  [...document.querySelectorAll("tbody[data-server]")].map((b) =>
    (b.querySelector("th[scope=rowgroup]") as HTMLElement).textContent + ": " + [...b.querySelectorAll("[data-caller]")].map((c) => c.textContent).join(", "));

const rowOf = (name: string) => document.querySelector('[data-credential="' + name + '"]') as HTMLElement;
const accountOf = (name: string) => (rowOf(name).querySelector("[data-account]") as HTMLElement).textContent;
const agentRow = (app: string) => rowOf(app + " for " + AGENT);
const cellOf = (name: string, column: string) => rowOf(name).querySelector('[data-column="' + column + '"]') as HTMLElement;
const ready = (name: string) => waitFor(() => expect(rowOf(name)).toBeTruthy());

// helpOf opens the help icon beside a row's account and reads its sentence.
async function helpOf(name: string): Promise<string> {
  await userEvent.click(within(cellOf(name, "account")).getByRole("button", { name: "Help: " + W.whyName(name) }));
  return (await screen.findByRole("tooltip")).textContent || "";
}

// switchHelp opens the help icon beside the switch of the person's own row.
async function switchHelp(app: string): Promise<string> {
  await userEvent.click(screen.getByRole("button", { name: "Help: " + W.actionName(W.SWITCH_LABEL, app) }));
  return (await screen.findByRole("tooltip")).textContent || "";
}

// actionsOf reads a row's actions cell in order: "switch" for the switch,
// and the label and the variant of each button.
const actionsOf = (name: string) =>
  [...cellOf(name, "actions").querySelectorAll("button")]
    .filter((b) => !b.hasAttribute("data-help"))
    .map((b) => (b.getAttribute("role") === "switch" ? "switch" : b.textContent + ":" + b.getAttribute("data-variant")));

beforeEach(() => {
  vi.clearAllMocks();
  held.state = shell();
  window.history.replaceState(null, "", "/self-service/servers");
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("the MCP servers page", () => {
  it("draws a block for each server, the ones with a problem first, with one read for the person and one for each agent", async () => {
    answers(ownRows());
    show();
    await ready("github for " + AGENT);

    expect(blocks()).toEqual([
      "github: you, " + AGENT, "jira: you", "midpoint: you, " + AGENT,
      "demo-tools: you", "filesystem: you, " + AGENT, "sentry: you",
      "gitlab: you",
    ]);
    expect([...document.querySelectorAll("thead th")].map((th) => th.textContent)).toEqual([W.COL_SERVER, W.COL_CALLER, W.COL_ACCOUNT, W.COL_ACTIONS]);
    // The name of a server heads every line of its block.
    expect(document.querySelector('[data-server="github"] th')?.getAttribute("rowspan")).toBe("2");
    expect(vi.mocked(selfServers).mock.calls).toEqual([[""], [AGENT]]);
    // The menu's count and Home read the rows this page holds.
    expect(setServers.mock.lastCall?.[0]).toHaveLength(ownRows().length + agentRows().length);
    expect(readServers).not.toHaveBeenCalled();
    // Whoever must act on these rows is a person, and this page is their
    // way to act, so no sentence here sends them to a command line.
    expect(document.body.textContent).not.toContain("strazactl");
    expect(screen.queryByRole("group")).toBeNull();
  });

  it("starts a new sign-in from the row of one past its expiry", async () => {
    answers([sig({ connected: true, expires_at: PAST })], []);
    vi.mocked(connectStart).mockResolvedValue({ authorize_url: "https://idp.example/authorize", expires_in: 300 });
    show();
    await ready("midpoint");

    await userEvent.click(within(cellOf("midpoint", "actions")).getByRole("button", { name: W.actionName(W.SIGN_IN_AGAIN, "midpoint") }));
    await waitFor(() => expect(vi.mocked(connectStart)).toHaveBeenCalledWith("midpoint"));
  });

  it("keeps a sign-in signed in while the page stays open past the expiry it read", async () => {
    // Straza renews the sign-in meanwhile, and the page has not read that.
    answers([sig({ connected: true, expires_at: new Date(Date.now() + 200).toISOString() })], []);
    const page = show();
    await ready("midpoint");
    await new Promise((r) => setTimeout(r, 250));
    held.state = shell();
    page.rerender(<TooltipProvider><CredentialsTab /></TooltipProvider>);

    expect(accountOf("midpoint")).toBe(W.YOUR_SIGN_IN);
  });

  it("says who calls the server, the agent by its pill", async () => {
    answers(ownRows());
    show();
    await ready("github for " + AGENT);

    expect(cellOf("github", "caller").textContent).toBe(W.YOU);
    expect(cellOf("github", "caller").querySelector("svg")).toBeNull();
    const agent = cellOf("github for " + AGENT, "caller");
    expect(agent.textContent).toBe(AGENT);
    expect(agent.querySelector("svg")).toBeTruthy();
  });

  type AccountCase = { name: string; own: ServerRow[]; agent?: ServerRow[]; row: string; word: string; tone: string; help: string | null };
  const ACCOUNT: AccountCase[] = [
    { name: "the person's row out of reach", own: [tok({ reached: false, connected: true, updated_at: UPDATED })], row: "github",
      word: "Out of reach", tone: "plain", help: "Your roles no longer reach github, so nothing uses this token." },
    { name: "the person's row out of reach, with an agent on it", own: [tok({ agents: "sponsor", reached: false, connected: true, allow_agents: true })], agent: [tok({ agents: "sponsor" })], row: "github",
      word: "Out of reach", tone: "plain", help: "Your roles no longer reach github. " + AGENT + " still calls github as you with this token." },
    { name: "the person's sign-in out of reach, with an agent on it", own: [sig({ agents: "sponsor", reached: false, connected: true, allow_agents: true })], agent: [sig({ agents: "sponsor" })], row: "midpoint",
      word: "Out of reach", tone: "plain", help: "Your roles no longer reach midpoint. " + AGENT + " still calls midpoint as you with this sign-in." },
    { name: "an agent's sign-in out of reach", own: [], agent: [sig({ reached: false, connected: true })], row: "midpoint for " + AGENT,
      word: "Out of reach", tone: "plain", help: AGENT + "'s roles no longer reach midpoint, so nothing uses this sign-in." },
    { name: "a server that needs no account", own: [{ app: "demo-tools", runtime: "remote", kind: "none", reached: true, connected: false }], row: "demo-tools",
      word: "No account needed", tone: "plain", help: null },
    { name: "a shared secret", own: [shared("sentry")], row: "sentry", word: "Shared account", tone: "plain", help: null },
    { name: "a shared secret, for an agent", own: [], agent: [shared("sentry")], row: "sentry for " + AGENT, word: "Shared account", tone: "plain", help: null },
    { name: "a command server", own: [shared("filesystem", "command")], row: "filesystem", word: "Shared account", tone: "plain", help: null },
    { name: "a container server", own: [shared("fetch", "oci")], row: "fetch", word: "Shared account", tone: "plain", help: null },
    { name: "a kind that this page does not know", own: [{ app: "odd", runtime: "remote", kind: "service_token", reached: true, connected: false }], row: "odd", word: "Shared account", tone: "plain", help: null },
    { name: "the person's sign-in", own: [sig({ connected: true, expires_at: FUTURE, updated_at: UPDATED, scopes: ["openid"] })], row: "midpoint",
      word: "Your sign-in", tone: "ok", help: null },
    { name: "the person's sign-in with no expiry", own: [sig({ connected: true, updated_at: UPDATED })], row: "midpoint", word: "Your sign-in", tone: "ok", help: null },
    { name: "the person's sign-in, not renewed before it expired", own: [sig({ connected: true, expires_at: PAST, updated_at: UPDATED })], row: "midpoint",
      word: "Expired", tone: "warn", help: "The sign-in stopped working on " + dayWord(PAST) + ". Calls are refused. Sign in again to fix this." },
    { name: "the person's sign-in, not connected", own: [sig()], row: "midpoint",
      word: "Not signed in", tone: "warn", help: W.ownNotSignedIn("midpoint", "keycloak") },
    { name: "an agent's own sign-in", own: [], agent: [sig({ connected: true })], row: "midpoint for " + AGENT, word: "Its own sign-in", tone: "ok", help: null },
    { name: "an agent's sign-in, with an account of its own", own: [sig({ agents: "client_credentials" })], agent: [sig({ agents: "client_credentials" })], row: "midpoint for " + AGENT,
      word: "Its own account", tone: "ok", help: AGENT + " calls midpoint with an account of its own, which Straza signs in for it." },
    { name: "the person's sign-in, not connected, where agents have accounts of their own", own: [sig({ agents: "client_credentials" })], agent: [sig({ agents: "client_credentials" })], row: "midpoint",
      word: "Not signed in", tone: "warn", help: W.ownNotSignedIn("midpoint", "keycloak") },
    { name: "an agent's sign-in, the person's expired", own: [sig({ agents: "sponsor", connected: true, allow_agents: true, expires_at: PAST })], agent: [sig({ agents: "sponsor" })], row: "midpoint for " + AGENT,
      word: "Cannot sign in", tone: "warn", help: W.cannotSignIn(AGENT, "midpoint", true) },
    { name: "an agent's sign-in, each caller its own", own: [], agent: [sig()], row: "midpoint for " + AGENT,
      word: "Cannot sign in", tone: "warn", help: W.cannotSignIn(AGENT, "midpoint", false) },
    { name: "an agent's sign-in, the person not signed in", own: [sig({ agents: "sponsor" })], agent: [sig({ agents: "sponsor" })], row: "midpoint for " + AGENT,
      word: "Cannot sign in", tone: "warn", help: W.cannotSignIn(AGENT, "midpoint", true) },
    { name: "an agent's sign-in, lent the person's", own: [sig({ agents: "sponsor", connected: true, allow_agents: true })], agent: [sig({ agents: "sponsor" })], row: "midpoint for " + AGENT,
      word: "Your sign-in", tone: "ok", help: W.lentSentence(AGENT, "midpoint") },
    { name: "the person's token, set until a day", own: [tok({ connected: true, set_by: "alice", updated_at: UPDATED, expires_at: LATER, fingerprint: "3f9a" })], row: "github",
      word: "Your token", tone: "ok", help: "Your agents call the server as you with this token. Set by you on " + dayWord(UPDATED) + ", until " + dayWord(LATER) + "." },
    { name: "the person's token, set with no end", own: [tok({ connected: true, set_by: "alice", updated_at: UPDATED })], row: "github",
      word: "Your token", tone: "ok", help: "Your agents call the server as you with this token. Set by you on " + dayWord(UPDATED) + "." },
    { name: "the person's token, expired", own: [tok({ connected: true, expires_at: PAST, updated_at: UPDATED })], row: "github",
      word: "Expired", tone: "warn", help: W.expiredSentence("github", dayWord(PAST), "") },
    { name: "the person's token, not set", own: [tok()], row: "github", word: "No token", tone: "warn", help: W.ownNotSet("github") },
    { name: "an agent's token, set by somebody else", own: [], agent: [tok({ connected: true, set_by: "bob", updated_at: UPDATED })], row: "github for " + AGENT,
      word: "Its own token", tone: "ok", help: W.setSentence(AGENT, dayWord(UPDATED), "bob") },
    { name: "an agent's token, expired", own: [], agent: [tok({ connected: true, set_by: "alice", expires_at: PAST })], row: "github for " + AGENT,
      word: "Expired", tone: "warn", help: W.expiredSentence("github", dayWord(PAST), AGENT) },
    { name: "an agent's token, lent the person's", own: [tok({ agents: "sponsor", connected: true, allow_agents: true, updated_at: UPDATED })], agent: [tok({ agents: "sponsor" })], row: "github for " + AGENT,
      word: "Your token", tone: "ok", help: W.lentSentence(AGENT, "github") },
    { name: "an agent's token, on the shared account", own: [], agent: [tok({ agents: "shared" })], row: "github for " + AGENT,
      word: "Shared account", tone: "plain", help: W.sharedAccountSentence(AGENT, "github") },
    { name: "an agent's token, not set, the switch off", own: [tok({ agents: "sponsor", connected: true, allow_agents: false })], agent: [tok({ agents: "sponsor" })], row: "github for " + AGENT,
      word: "No token", tone: "warn", help: W.agentNotSet(AGENT, "github", true) },
    { name: "an agent's token, not set, each caller its own", own: [], agent: [tok()], row: "github for " + AGENT,
      word: "No token", tone: "warn", help: W.agentNotSet(AGENT, "github", false) },
  ];

  it.each(ACCOUNT)("says the account of $name", async ({ own, agent, row, word, tone, help }) => {
    answers(own, agent || []);
    show();
    await ready(row);

    const chip = rowOf(row).querySelector("[data-account]") as HTMLElement;
    expect([chip.textContent, chip.getAttribute("data-tone")]).toEqual([word, tone]);
    if (help === null) {
      expect(within(cellOf(row, "account")).queryByRole("button")).toBeNull();
    } else {
      expect(await helpOf(row)).toBe(help);
    }
    // Neither the fingerprint nor the scopes help a person here.
    expect(rowOf(row).textContent).not.toContain("3f9a");
    expect(rowOf(row).textContent).not.toContain("openid");
  });

  type ActionCase = { name: string; own: ServerRow[]; agent?: ServerRow[]; row: string; actions: string[] };
  const LENDING = tok({ agents: "sponsor", connected: true, allow_agents: true });
  const ACTIONS: ActionCase[] = [
    { name: "a token out of reach", own: [tok({ reached: false, connected: true })], row: "github", actions: ["Disconnect:ghost"] },
    { name: "a sign-in out of reach", own: [sig({ reached: false, connected: true })], row: "midpoint", actions: ["Disconnect:ghost"] },
    { name: "a server out of reach with nothing stored", own: [tok({ reached: false })], row: "github", actions: [] },
    { name: "the person's token, not set", own: [tok()], row: "github", actions: ["Paste a token:outline"] },
    { name: "an agent's token, not set", own: [], agent: [tok()], row: "github for " + AGENT, actions: ["Paste a token:outline"] },
    { name: "an agent's token, lent the person's", own: [LENDING], agent: [tok({ agents: "sponsor" })], row: "github for " + AGENT, actions: ["Paste a token:ghost"] },
    { name: "an agent's token, on the shared account", own: [], agent: [tok({ agents: "shared" })], row: "github for " + AGENT, actions: ["Paste a token:ghost"] },
    { name: "the person's token, set", own: [tok({ connected: true })], row: "github", actions: ["Replace:ghost", "Remove:ghost"] },
    { name: "the person's token, set, where agents may run on it", own: [tok({ agents: "sponsor", connected: true })], row: "github", actions: ["switch", "Replace:ghost", "Remove:ghost"] },
    { name: "an agent's token, set", own: [LENDING], agent: [tok({ agents: "sponsor", connected: true })], row: "github for " + AGENT, actions: ["Replace:ghost", "Remove:ghost"] },
    { name: "the person's token, expired", own: [tok({ agents: "sponsor", connected: true, expires_at: PAST })], row: "github", actions: ["Paste a token:outline", "Remove:ghost"] },
    { name: "an agent's token, expired", own: [], agent: [tok({ connected: true, expires_at: PAST })], row: "github for " + AGENT, actions: ["Paste a token:outline", "Remove:ghost"] },
    { name: "the person's sign-in, not connected", own: [sig()], row: "midpoint", actions: ["Sign in:outline"] },
    { name: "the person's sign-in, connected", own: [sig({ connected: true })], row: "midpoint", actions: ["Disconnect:ghost"] },
    { name: "the person's sign-in, expired", own: [sig({ agents: "sponsor", connected: true, expires_at: PAST })], row: "midpoint", actions: ["Sign in again:outline", "Disconnect:ghost"] },
    { name: "the person's sign-in, connected, where agents may run on it", own: [sig({ agents: "sponsor", connected: true })], row: "midpoint", actions: ["switch", "Disconnect:ghost"] },
    { name: "an agent's sign-in, lent the person's", own: [sig({ agents: "sponsor", connected: true, allow_agents: true })], agent: [sig({ agents: "sponsor" })], row: "midpoint for " + AGENT, actions: [] },
    { name: "an agent's sign-in, not connected", own: [], agent: [sig()], row: "midpoint for " + AGENT, actions: [] },
    { name: "an agent's sign-in, with an account of its own", own: [], agent: [sig({ agents: "client_credentials" })], row: "midpoint for " + AGENT, actions: [] },
    { name: "a shared secret", own: [shared("sentry")], row: "sentry", actions: [] },
    { name: "a command server", own: [shared("filesystem", "command")], row: "filesystem", actions: [] },
  ];

  it.each(ACTIONS)("offers the actions of $name", async ({ own, agent, row, actions }) => {
    answers(own, agent || []);
    show();
    await ready(row);

    expect(actionsOf(row)).toEqual(actions);
    if (!actions.length) expect(cellOf(row, "actions").childElementCount).toBe(0);
    if (actions.includes("switch")) expect(screen.getByText("My agents may use it")).toBeTruthy();
    for (const b of cellOf(row, "actions").querySelectorAll("button:not([data-help]):not([role=switch])")) {
      expect(b.getAttribute("aria-label")).toBe(W.actionName(b.textContent || "", row));
    }
    // No button of the table is red: the confirm it opens is.
    for (const b of document.querySelectorAll("tbody button")) {
      expect(b.getAttribute("data-variant")).not.toBe("destructive");
      expect(b.className).not.toContain("danger");
    }
  });

  it("puts the switch on the person's own row and never on an agent's", async () => {
    answers([LENDING, sig({ agents: "sponsor", connected: true, allow_agents: false })], [tok({ agents: "sponsor" }), sig({ agents: "sponsor" })]);
    show();
    await ready("github for " + AGENT);

    const switches = [...document.querySelectorAll("[data-agents-switch]")];
    expect(switches.map((s) => s.closest("tr")?.getAttribute("data-credential"))).toEqual(["midpoint", "github"]);
    expect(within(cellOf("github", "actions")).getByText(W.SWITCH_LABEL)).toBeTruthy();
    expect(within(agentRow("github")).queryByRole("switch")).toBeNull();
    expect(within(agentRow("midpoint")).queryByRole("switch")).toBeNull();
    expect(await switchHelp("github")).toBe(W.switchOn([AGENT], "github", "token"));
  });

  it("cuts a long server name and wraps a long agent name", async () => {
    const APP = "github-enterprise-cloud-for-the-platform-team";
    const LONG = "a-very-long-agent-name-that-runs-past-its-column";
    held.state = shell({ self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: [LONG] } });
    answers([tok({ app: APP })], [tok({ app: APP })]);
    show();
    await ready(APP + " for " + LONG);

    const server = document.querySelector('[data-server="' + APP + '"] th [title]') as HTMLElement;
    expect([server.textContent, server.title]).toEqual([APP, APP]);
    expect(server.className).toContain("truncate");
    const agent = cellOf(APP + " for " + LONG, "caller").querySelector("[data-caller]") as HTMLElement;
    expect(agent.textContent).toBe(LONG);
    expect(agent.className).toContain("wrap-anywhere");
  });

  it("sends a pasted token once, with its expiry, and keeps none of it", async () => {
    const user = userEvent.setup();
    answers([tok({ agents: "sponsor" })], []);
    vi.mocked(connectToken).mockResolvedValue({ fingerprint: "3f9a", expires_at: "2026-12-31T00:00:00Z", set_by: "alice", allow_agents: false });
    show();
    await ready("github");

    await user.click(within(rowOf("github")).getByRole("button", { name: W.actionName(W.PASTE, "github") }));
    expect(await screen.findByText(W.pasteTitle("github", false, ""))).toBeTruthy();
    expect(screen.getByText(W.sealedLine("github", "remote"))).toBeTruthy();

    // An empty save says so at the box and never reaches the server.
    await user.click(screen.getByRole("button", { name: W.SAVE_TOKEN }));
    expect(screen.getByText(W.tokenRequired("github"))).toBeTruthy();
    expect(connectToken).not.toHaveBeenCalled();

    const box = screen.getByLabelText(W.TOKEN_LABEL) as HTMLInputElement;
    await user.type(box, SECRET);
    const day = screen.getByLabelText(W.EXPIRY_LABEL) as HTMLInputElement;
    await act(async () => {
      day.value = "2026-12-31";
      day.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await user.click(screen.getByRole("button", { name: W.SAVE_TOKEN }));

    await waitFor(() => expect(accountOf("github")).toBe(W.YOUR_TOKEN));
    expect(vi.mocked(connectToken).mock.calls).toEqual([["github", SECRET, "2026-12-31T00:00:00Z", ""]]);
    expect(await helpOf("github")).toBe(W.setSentence("", dayWord(new Date().toISOString()), "you", dayWord("2026-12-31T00:00:00Z")));
    expect(notify.ok).toHaveBeenCalledWith(W.tokenSaved("github", "", true));
    expect(document.body.textContent).not.toContain(SECRET);
  });

  it("names the agent in the paste and sends its user", async () => {
    const user = userEvent.setup();
    answers(ownRows());
    vi.mocked(connectToken).mockResolvedValue({ fingerprint: "9c02", set_by: "alice", allow_agents: false });
    show();
    await ready("github for " + AGENT);

    await user.click(within(agentRow("github")).getByRole("button", { name: W.actionName(W.PASTE, "github for " + AGENT) }));
    expect(await screen.findByText(W.pasteTitle("github", false, AGENT))).toBeTruthy();
    await user.type(screen.getByLabelText(W.TOKEN_LABEL), SECRET);
    await user.click(screen.getByRole("button", { name: W.SAVE_TOKEN }));

    await waitFor(() => expect(accountOf("github for " + AGENT)).toBe(W.ITS_TOKEN));
    expect(vi.mocked(connectToken).mock.calls).toEqual([["github", SECRET, "", AGENT]]);
    expect(notify.ok).toHaveBeenCalledWith(W.tokenSaved("github", AGENT, true));
    expect(await helpOf("github for " + AGENT)).toBe(W.setSentence(AGENT, dayWord(new Date().toISOString()), "you"));
    expect(document.body.textContent).not.toContain(SECRET);
  });

  // Each case is a server, the probe strazad answers, whom the token is
  // for, the line under the paste sheet's title and the toast. A REST API
  // server stores a token without a test and answers probe none. An older
  // strazad answers no probe, and it always tested.
  const TESTED = "Straza tests it against github once, then keeps only an encrypted copy. Nothing shows it again.";
  const UNTESTED = "Not tested, because a test request could change data at invoices. Kept encrypted, never shown again.";
  const rest = tok({ app: "invoices", runtime: "rest" });
  const probes: [string, ServerRow, string | undefined, string, string, string][] = [
    ["a remote server that tested it", tok(), "ok", "", TESTED, "Token saved. Your agents call github as you."],
    ["a remote server of an older strazad", tok(), undefined, "", TESTED, "Token saved. Your agents call github as you."],
    ["a REST API server", rest, "none", "", UNTESTED, "Token saved, not tested. Your agents call invoices as you."],
    ["a REST API server, for an agent", rest, "none", AGENT, UNTESTED, "Token saved, not tested. " + AGENT + " calls invoices as itself."],
  ];
  it.each(probes)("says whether Straza tests the token on %s", async (_case, server, probe, who, line, toast) => {
    const user = userEvent.setup();
    answers(who ? [] : [server], who ? [server] : []);
    vi.mocked(connectToken).mockResolvedValue({ fingerprint: "3f9a", set_by: "alice", allow_agents: false, ...(probe ? { probe } : {}) });
    show();
    const name = who ? server.app + " for " + who : server.app;
    await ready(name);

    await user.click(within(rowOf(name)).getByRole("button", { name: W.actionName(W.PASTE, name) }));
    expect(await screen.findByText(line)).toBeTruthy();
    await user.type(screen.getByLabelText(W.TOKEN_LABEL), SECRET);
    await user.click(screen.getByRole("button", { name: W.SAVE_TOKEN }));

    await waitFor(() => expect(accountOf(name)).toBe(who ? W.ITS_TOKEN : W.YOUR_TOKEN));
    expect(vi.mocked(notify.ok).mock.calls).toEqual([[toast]]);
  });

  it("quotes the server's sentence when a paste is refused and empties the box", async () => {
    const user = userEvent.setup();
    answers([tok({ agents: "sponsor" })], []);
    vi.mocked(connectToken).mockRejectedValue(new ApiError("github refused the token or did not answer (401 Unauthorized). Check the token and try again.", 400));
    show();
    await ready("github");

    await user.click(within(rowOf("github")).getByRole("button", { name: W.actionName(W.PASTE, "github") }));
    await user.type(await screen.findByLabelText(W.TOKEN_LABEL), SECRET);
    await user.click(screen.getByRole("button", { name: W.SAVE_TOKEN }));

    const block = await waitFor(() => {
      const el = document.querySelector("[data-paste-sheet] [data-refused-error]");
      if (!el) throw new Error("no refusal yet");
      return el;
    });
    expect(block.textContent).toBe(W.NOT_SAVED + " Straza refused it: github refused the token or did not answer (401 Unauthorized). Check the token and try again. If this keeps happening, tell your administrator.");
    expect((screen.getByLabelText(W.TOKEN_LABEL) as HTMLInputElement).value).toBe("");
    expect(accountOf("github")).toBe(W.NO_TOKEN);
    expect(document.body.textContent).not.toContain(SECRET);
  });

  it("asks before it removes a token, then sends one DELETE", async () => {
    const user = userEvent.setup();
    answers([tok({ connected: true, fingerprint: "3f9a", set_by: "alice", updated_at: UPDATED })], []);
    vi.mocked(connectDelete).mockResolvedValue({});
    show();
    await ready("github");

    await user.click(screen.getByRole("button", { name: W.actionName(W.REMOVE, "github") }));
    expect(await screen.findByText(W.removeTokenTitle("github", ""))).toBeTruthy();
    expect(screen.getByText(W.removeTokenBody("github", ""))).toBeTruthy();
    expect(connectDelete).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: W.CANCEL }));
    await waitFor(() => expect(screen.queryByText(W.removeTokenTitle("github", ""))).toBeNull());
    expect(accountOf("github")).toBe(W.YOUR_TOKEN);

    await user.click(screen.getByRole("button", { name: W.actionName(W.REMOVE, "github") }));
    const confirm = await screen.findByRole("button", { name: W.REMOVE_TOKEN });
    // The confirm's button carries the red that no button of the table does.
    expect(confirm.className).toContain("bg-danger");
    await user.click(confirm);
    await waitFor(() => expect(accountOf("github")).toBe(W.NO_TOKEN));
    expect(vi.mocked(connectDelete).mock.calls).toEqual([["github", ""]]);
    expect(notify.ok).toHaveBeenCalledWith(W.TOKEN_REMOVED);
  });

  it("names the agent when it removes the token set for it", async () => {
    const user = userEvent.setup();
    answers([], [tok({ connected: true, set_by: "alice", updated_at: UPDATED })]);
    vi.mocked(connectDelete).mockResolvedValue({});
    show();
    await ready("github for " + AGENT);

    await user.click(screen.getByRole("button", { name: W.actionName(W.REMOVE, "github for " + AGENT) }));
    expect(await screen.findByText(W.removeTokenTitle("github", AGENT))).toBeTruthy();
    expect(screen.getByText(W.removeTokenBody("github", AGENT))).toBeTruthy();
    await user.click(screen.getByRole("button", { name: W.REMOVE_TOKEN }));
    await waitFor(() => expect(accountOf("github for " + AGENT)).toBe(W.NO_TOKEN));
    expect(vi.mocked(connectDelete).mock.calls).toEqual([["github", AGENT]]);
  });

  it("drops a row nobody reaches any more once its credential is removed", async () => {
    const user = userEvent.setup();
    answers([tok(), tok({ app: "gitlab", reached: false, connected: true, fingerprint: "b81e", updated_at: "2026-08-02T10:00:00Z" })], []);
    vi.mocked(connectDelete).mockResolvedValue({});
    show();
    await ready("gitlab");

    await user.click(within(rowOf("gitlab")).getByRole("button", { name: W.actionName(W.DISCONNECT, "gitlab") }));
    expect(await screen.findByText(W.leftoverTitle("gitlab", "token"))).toBeTruthy();
    expect(screen.getByText("Your roles no longer reach gitlab, so nothing uses it.")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: W.REMOVE_TOKEN }));

    await waitFor(() => expect(rowOf("gitlab")).toBeNull());
    expect(vi.mocked(connectDelete).mock.calls).toEqual([["gitlab", ""]]);
    expect(notify.ok).toHaveBeenCalledWith(W.LEFTOVER_GONE);
  });

  it.each([
    { name: "one agent, on a token", kind: tok, agents: [AGENT], says: "Your roles no longer reach github. " + AGENT + " still calls github as you with this token." },
    { name: "several agents, on a token", kind: tok, agents: [AGENT, "otto"], says: "Your roles no longer reach github. 2 of your agents still call github as you with this token." },
    { name: "several agents, on a sign-in", kind: sig, agents: [AGENT, "otto"], says: "Your roles no longer reach midpoint. 2 of your agents still call midpoint as you with this sign-in." },
  ])("says before it removes what still runs on it: $name", async ({ kind, agents, says }) => {
    const user = userEvent.setup();
    const mine = kind({ agents: "sponsor", reached: false, connected: true, allow_agents: true });
    held.state = shell({ self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: agents } });
    answers([mine], [kind({ agents: "sponsor" })]);
    show();
    await ready(mine.app);

    await user.click(within(rowOf(mine.app)).getByRole("button", { name: W.actionName(W.DISCONNECT, mine.app) }));
    const asks = await screen.findByRole("alertdialog");
    expect(within(asks).getByText(says + " Those calls are refused after this.")).toBeTruthy();
    expect(asks.textContent).not.toContain("nothing uses");
  });

  it("asks before it disconnects a sign-in, and the switch goes with it", async () => {
    const user = userEvent.setup();
    answers([sig({ agents: "sponsor", connected: true, allow_agents: true, updated_at: UPDATED })], []);
    vi.mocked(connectDelete).mockResolvedValue({});
    show();
    await ready("midpoint");

    expect(screen.getByRole("switch", { name: W.SWITCH_LABEL })).toBeTruthy();
    await user.click(screen.getByRole("button", { name: W.actionName(W.DISCONNECT, "midpoint") }));
    expect(await screen.findByText(W.disconnectTitle("midpoint"))).toBeTruthy();
    expect(screen.getByText(W.disconnectBody("midpoint"))).toBeTruthy();
    await user.click(screen.getByRole("button", { name: W.DISCONNECT }));

    await waitFor(() => expect(accountOf("midpoint")).toBe(W.NOT_SIGNED_IN));
    expect(vi.mocked(connectDelete).mock.calls).toEqual([["midpoint", ""]]);
    expect(notify.ok).toHaveBeenCalledWith(W.DISCONNECTED);
    expect(screen.queryByRole("switch")).toBeNull();
    expect(actionsOf("midpoint")).toEqual(["Sign in:outline"]);
  });

  it("patches the agents switch once and says what it means", async () => {
    const user = userEvent.setup();
    answers([tok({ agents: "sponsor", connected: true, fingerprint: "3f9a", set_by: "alice", updated_at: UPDATED })], [tok({ agents: "sponsor" })]);
    vi.mocked(connectAgents).mockResolvedValue({ allow_agents: true });
    show();
    await ready("github for " + AGENT);

    expect(await switchHelp("github")).toBe(W.switchOff([AGENT], "github", "token"));
    expect(accountOf("github for " + AGENT)).toBe(W.NO_TOKEN);
    await user.click(screen.getByRole("switch", { name: W.SWITCH_LABEL }));

    await waitFor(() => expect(accountOf("github for " + AGENT)).toBe(W.YOUR_TOKEN));
    expect(vi.mocked(connectAgents).mock.calls).toEqual([["github", true, ""]]);
    expect(notify.ok).toHaveBeenCalledWith(W.switchedOn("github"));
    expect(setServers.mock.lastCall?.[0]).toEqual(expect.arrayContaining([expect.objectContaining({ app: "github", who: "", allow_agents: true })]));
    expect(await switchHelp("github")).toBe(W.switchOn([AGENT], "github", "token"));
  });

  it("says under the row when the switch was refused", async () => {
    const user = userEvent.setup();
    answers([tok({ agents: "sponsor", connected: true, updated_at: UPDATED })], [tok({ agents: "sponsor" })]);
    vi.mocked(connectAgents).mockRejectedValue(new ApiError("github no longer lets agents run on a sponsor's token", 409));
    show();
    await ready("github");

    await user.click(screen.getByRole("switch", { name: W.SWITCH_LABEL }));

    const block = await waitFor(() => {
      const el = rowOf("github").querySelector("[data-refused-error]");
      if (!el) throw new Error("no refusal yet");
      return el;
    });
    expect(block.textContent).toBe(W.SWITCH_NOT_CHANGED + " Straza refused it: github no longer lets agents run on a sponsor's token. If this keeps happening, tell your administrator.");
    expect(accountOf("github for " + AGENT)).toBe(W.NO_TOKEN);
    expect(notify.ok).not.toHaveBeenCalled();
  });

  it("offers no switch where each caller signs in for themselves", async () => {
    answers([sig({ connected: true, expires_at: FUTURE, updated_at: UPDATED, scopes: ["openid"] })], []);
    show();
    await ready("midpoint");

    expect(accountOf("midpoint")).toBe(W.YOUR_SIGN_IN);
    expect(screen.queryByRole("switch")).toBeNull();
    expect(screen.getByRole("button", { name: W.actionName(W.DISCONNECT, "midpoint") })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Sign in again/ })).toBeNull();
  });

  it("renews the session inside the press and leaves for the provider in this tab", async () => {
    const user = userEvent.setup();
    const AUTH = "https://kc.example/auth?state=abc";
    answers([SIGN_IN_ROW], []);
    const order: string[] = [];
    vi.mocked(refresh).mockImplementation(async () => { order.push("refresh"); return {} as never; });
    vi.mocked(connectStart).mockImplementation(async () => { order.push("start"); return { authorize_url: AUTH, expires_in: 600 }; });
    vi.mocked(leaveFor).mockImplementation(() => { order.push("leave"); });
    const open = vi.fn();
    window.open = open;
    show();
    await ready("midpoint");

    await user.click(screen.getByRole("button", { name: W.actionName(W.SIGN_IN, "midpoint") }));

    await waitFor(() => expect(leaveFor).toHaveBeenCalledWith(AUTH));
    expect(order).toEqual(["refresh", "start", "leave"]);
    expect(open).not.toHaveBeenCalled();
    expect(accountOf("midpoint")).toBe(W.NOT_SIGNED_IN);
  });

  it("finishes a sign-in that came back, with the address wiped before the request leaves", async () => {
    const done: ServerRow = { ...SIGN_IN_ROW, connected: true, updated_at: "2026-09-14T08:00:00Z", expires_at: FUTURE, scopes: ["openid"] };
    let rows = [SIGN_IN_ROW];
    vi.mocked(selfServers).mockImplementation(async () => rows);
    let addressAtPost = "";
    vi.mocked(connectFinish).mockImplementation(async () => {
      addressAtPost = window.location.href;
      rows = [done];
      return { app: "midpoint", provider: "keycloak", allow_agents: false };
    });
    held.state = shell({ self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: [] } });
    window.history.replaceState(null, "", "/self-service/servers#connect&code=c0de&state=st4te");
    show();

    await waitFor(() => expect(accountOf("midpoint")).toBe(W.YOUR_SIGN_IN));
    expect(vi.mocked(connectFinish).mock.calls).toEqual([["c0de", "st4te"]]);
    expect(addressAtPost.endsWith("/self-service/servers")).toBe(true);
    expect(window.location.hash).toBe("");
    expect(notify.ok).toHaveBeenCalledWith(W.signedInToast("midpoint"));
    expect(document.querySelector("[data-finishing]")).toBeNull();
  });

  it("sends a code once, so a second mount of the tab finds nothing to finish", async () => {
    answers([SIGN_IN_ROW], []);
    vi.mocked(connectFinish).mockResolvedValue({ app: "midpoint" });
    window.history.replaceState(null, "", "/self-service/servers#connect&code=c0de&state=st4te");
    const first = show();
    await waitFor(() => expect(connectFinish).toHaveBeenCalledTimes(1));
    first.unmount();
    show();
    await ready("midpoint");

    expect(connectFinish).toHaveBeenCalledTimes(1);
  });

  it("prints the server's sentence above the table when the sign-in is someone else's", async () => {
    const SENTENCE = "ivan started this sign-in to midpoint, and you are signed in as alice, so nothing was stored. If someone sent you the link, tell an administrator. To connect your own account, start the sign-in yourself";
    answers([SIGN_IN_ROW], []);
    vi.mocked(connectFinish).mockRejectedValue(new ApiError(SENTENCE, 403));
    window.history.replaceState(null, "", "/self-service/servers#connect&code=c0de&state=ivans");
    show();

    const block = await waitFor(() => {
      const el = document.querySelector("[data-refused-error]");
      if (!el) throw new Error("no refusal yet");
      return el;
    });
    expect(block.textContent).toBe(W.SIGN_IN_NOT_FINISHED + " Straza refused it: " + SENTENCE + ". If this keeps happening, tell your administrator.");
    expect(block.closest("tr")).toBeNull();
    await ready("midpoint");
    expect(accountOf("midpoint")).toBe(W.NOT_SIGNED_IN);
    expect(notify.ok).not.toHaveBeenCalled();
  });

  it("hands the signed-out card its notice when the session turns out to be over", async () => {
    answers([SIGN_IN_ROW], []);
    vi.mocked(connectFinish).mockRejectedValue(new ApiError("session is no longer active", 401));
    const setNotice = vi.fn();
    held.state = shell({ setNotice });
    window.history.replaceState(null, "", "/self-service/servers#connect&code=c0de&state=st4te");
    show();

    await waitFor(() => expect(setNotice).toHaveBeenCalledWith({ tone: "warn", text: CAME_BACK_SIGNED_OUT, signedOut: true }));
    expect(window.location.hash).toBe("");
  });

  it("says what the provider answered when it said no", async () => {
    answers([SIGN_IN_ROW], []);
    window.history.replaceState(null, "", "/self-service/servers#connect&error=access_denied");
    show();

    expect(await screen.findByText(W.providerSaidNo("access_denied"))).toBeTruthy();
    expect(connectFinish).not.toHaveBeenCalled();
    expect(window.location.hash).toBe("");
  });

  it("says under the row when the sign-in could not be started", async () => {
    const user = userEvent.setup();
    answers([sig()], []);
    vi.mocked(connectStart).mockRejectedValue(new ApiError("no identity provider is configured for midpoint", 409));
    show();
    await ready("midpoint");

    await user.click(screen.getByRole("button", { name: W.actionName(W.SIGN_IN, "midpoint") }));

    expect(await within(rowOf("midpoint")).findByText(/no identity provider is configured for midpoint/)).toBeTruthy();
    expect(within(rowOf("midpoint")).getByText(W.SIGN_IN_NOT_STARTED)).toBeTruthy();
    expect(leaveFor).not.toHaveBeenCalled();
    expect(accountOf("midpoint")).toBe(W.NOT_SIGNED_IN);
  });

  it("says it is reading, then that there is none when no role reaches a server", async () => {
    let answer: (rows: ServerRow[]) => void = () => {};
    vi.mocked(selfServers).mockImplementation((user = "") => (user ? Promise.resolve([]) : new Promise((r) => { answer = r; })));
    show();

    expect(await screen.findByText(W.READING)).toBeTruthy();
    await act(async () => { answer([]); });
    expect(await screen.findByText("No MCP server yet")).toBeTruthy();
    expect(document.querySelector("table")).toBeNull();
    expect(setServers.mock.calls).toEqual([[[]]]);
  });

  it("keeps the rows it has under the unreachable line when a read fails", async () => {
    vi.mocked(selfServers).mockImplementation(async (user = "") => {
      if (user) throw new ApiError("unreachable", 0, true);
      return ownRows();
    });
    show();
    await ready("github");

    expect((document.querySelector("[data-read-problem]") as HTMLElement).textContent).toContain(NO_ANSWER);
    expect(document.body.textContent).not.toContain("strazad");
    expect(rowOf("github")).toBeTruthy();
    expect(agentRow("github")).toBeNull();
    // Rows that miss an owner are not the whole, so Home does not count them.
    expect(setServers).not.toHaveBeenCalled();
    expect(readServers).toHaveBeenCalledTimes(1);
  });

  it("never says that there is none when the server did not answer at all", async () => {
    vi.mocked(selfServers).mockRejectedValue(new ApiError("unreachable", 0, true));
    show();

    expect(await screen.findByText(NO_ANSWER, { exact: false })).toBeTruthy();
    expect(document.querySelector("table, [data-calm]")).toBeNull();
    expect(setServers).not.toHaveBeenCalled();
  });

  it("reads once for a person who sponsors no agent", async () => {
    held.state = shell({ self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: [] } });
    answers([tok()]);
    show();
    await ready("github");

    expect(vi.mocked(selfServers).mock.calls).toEqual([[""]]);
  });
});

// A connection route that stored the change and could not load it yet. The
// rows are read again, the sheet or the confirm closes, and only Straza's
// sentence stands above the table. Any other answer keeps the act's own
// heading.
describe("a connection change that Straza stored and could not load", () => {
  const set = tok({ agents: "sponsor", connected: true, fingerprint: "3f9a", set_by: "alice", updated_at: UPDATED });
  const press = async (name: string) => { await userEvent.click(within(rowOf("github")).getByRole("button", { name: W.actionName(name, "github") })); };
  type Act = { name: string; fails: (err: ApiError) => void; before: ServerRow; after: ServerRow; heading: string; act: () => Promise<void> };
  const acts: Act[] = [
    { name: "a pasted token", fails: (err) => vi.mocked(connectToken).mockRejectedValue(err), before: tok({ agents: "sponsor" }), after: set, heading: W.NOT_SAVED, act: async () => {
      await press(W.PASTE);
      await userEvent.type(await screen.findByLabelText(W.TOKEN_LABEL), SECRET);
      await userEvent.click(screen.getByRole("button", { name: W.SAVE_TOKEN }));
    } },
    { name: "the switch for agents", fails: (err) => vi.mocked(connectAgents).mockRejectedValue(err), before: set, after: { ...set, allow_agents: true }, heading: W.SWITCH_NOT_CHANGED, act: async () => {
      await userEvent.click(screen.getByRole("switch", { name: W.SWITCH_LABEL }));
    } },
    { name: "a removed token", fails: (err) => vi.mocked(connectDelete).mockRejectedValue(err), before: set, after: tok({ agents: "sponsor" }), heading: W.TOKEN_NOT_REMOVED, act: async () => {
      await press(W.REMOVE);
      await userEvent.click(await screen.findByRole("button", { name: W.REMOVE_TOKEN }));
    } },
    { name: "a finished sign-in", fails: (err) => vi.mocked(connectFinish).mockRejectedValue(err), before: tok({ agents: "sponsor" }), after: set, heading: W.SIGN_IN_NOT_FINISHED, act: async () => undefined },
  ];
  const open = async (a: Act) => {
    answers([a.before], []);
    if (a.heading === W.SIGN_IN_NOT_FINISHED) window.history.replaceState(null, "", "/self-service/servers#connect&code=c0de&state=st4te");
    show();
    await ready("github");
  };

  it.each(acts)("shows Straza's sentence and the new row after $name", async (a) => {
    a.fails(storedError());
    await open(a);
    const reads = vi.mocked(selfServers).mock.calls.length;
    answers([a.after], []);
    await a.act();
    await waitFor(() => expect(document.querySelector("[data-stored-note]")?.textContent).toBe(STORED_SAID));
    expect(document.querySelector("[data-stored-note]")?.closest("tr")).toBeNull();
    expect(document.querySelector("[data-refused-error]")).toBeNull();
    for (const role of ["dialog", "alertdialog"]) await waitFor(() => expect(screen.queryByRole(role)).toBeNull());
    if (a.heading !== W.SIGN_IN_NOT_FINISHED) {
      await waitFor(() => expect(vi.mocked(selfServers).mock.calls.length).toBeGreaterThan(reads));
      await waitFor(() => expect(accountOf("github")).toBe(a.after.connected ? W.YOUR_TOKEN : W.NO_TOKEN));
    } else {
      await waitFor(() => expect(vi.mocked(selfServers).mock.calls.filter((c) => c[0] === "").length).toBe(2));
    }
    expect(notify.ok).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain(SECRET);
  });

  it.each(acts)("keeps the refusal of $name when another 503 stored nothing", async (a) => {
    a.fails(outageError());
    await open(a);
    await a.act();
    await waitFor(() => expect(document.querySelector("[data-refused-error]")?.textContent).toBe(a.heading + " Straza refused it: " + OUTAGE_SAID + ". If this keeps happening, tell your administrator."));
    expect(document.querySelector("[data-stored-note]")).toBeNull();
    expect(vi.mocked(selfServers).mock.calls.filter((c) => c[0] === "").length).toBe(1);
  });

  it("drops the sentence when the person starts the next act", async () => {
    const a = acts[0];
    a.fails(storedError());
    await open(a);
    answers([a.after], []);
    await a.act();
    await waitFor(() => expect(document.querySelector("[data-stored-note]")).not.toBeNull());
    await waitFor(() => expect(accountOf("github")).toBe(W.YOUR_TOKEN));
    await press(W.REMOVE);
    await waitFor(() => expect(document.querySelector("[data-stored-note]")).toBeNull());
  });
});
