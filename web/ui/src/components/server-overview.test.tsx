import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ServerOverview } from "./server-overview";
import { TooltipProvider } from "@/components/ui/tooltip";
import { type AppRow, type SecretRow, listSecrets, listUsers } from "@/lib/api";
import { notify } from "@/lib/notify";
import { ENV_WARNING_SHORT } from "@/lib/words";

// The person of this suite may change the server. The seats that may not are
// in read-only-seat.test.tsx.
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), mayChange: () => true }));
vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), listSecrets: vi.fn(), listRoles: vi.fn(), setSecret: vi.fn(), removeSecret: vi.fn(), listUsers: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
// The origin line reads the drafts list and has its own suite; here it
// stands in with the props the Overview hands it.
vi.mock("@/components/origin-line", () => ({
  OriginLine: ({ object, file, differs }: { object: string; file?: string; differs?: boolean }) => <div data-origin-stub={object} data-file={file || ""} data-differs={String(!!differs)} />,
}));

const BEARER = { as: "header", name: "Authorization", template: "Bearer {{secret}}" };
const shared = (fingerprint: string, set_at: string): SecretRow => ({ id: "s-" + fingerprint, scope: "app", role: "", fingerprint, set_at });
const forRole = (role: string, fingerprint: string, set_at: string): SecretRow => ({ id: "s-" + fingerprint, scope: "role", role, fingerprint, set_at });
const withCredential = (app: AppRow, credential: Record<string, unknown>): AppRow => ({ ...app, manifest: { ...app.manifest, straza: { ...app.manifest!.straza, credential } } });

// The fixture servers: midpoint as a file in the apps
// directory names it, scout-tools added through the API, u3-echo as a command, and a
// server whose manifest sets every limit.
const midpoint: AppRow = {
  id: "01a07c92", name: "midpoint", runtime: "remote", version: "0.3.1-dev", status: "running", tools: [], reached_by: ["dev-tools"],
  url: "http://mcp-midpoint-http:3001/mcp", file: "/etc/straza/apps/midpoint.app.yaml",
  manifest: {
    apiVersion: "straza.dev/v1beta1", kind: "App",
    metadata: { name: "midpoint", description: "midPoint IGA operations, per-user identity (Switch-To-Principal) - reads allowed, writes approve-gated." },
    server: { name: "midpoint", version: "0.3.1-dev" },
    straza: {
      runtime: { kind: "remote", remote: { url: "http://mcp-midpoint-http:3001/mcp" } },
      credential: { kind: "oauth", agents: "own", oauth: { provider: "keycloak", scopes: ["openid"] }, inject: BEARER },
      exposure: { tools: ["*"] },
      limits: { rps: 10 },
    },
  },
};
const scout: AppRow = {
  id: "01a0913c", name: "scout-tools", runtime: "remote", version: "1.4.0", status: "running", tools: [], reached_by: ["dev-tools", "scout-role"],
  url: "http://scout-tools.internal:8080/mcp",
  manifest: {
    metadata: { name: "scout-tools", description: "Search and read the team's scouting notes." },
    straza: { runtime: { kind: "remote", remote: { url: "http://scout-tools.internal:8080/mcp" } }, credential: { kind: "static", inject: BEARER }, exposure: { tools: ["*"] } },
  },
};
const echo: AppRow = {
  id: "01a0913d", name: "u3-echo", runtime: "command", version: "0.1.0", status: "stopped", paused: true, tools: [], reached_by: [],
  manifest: {
    metadata: { name: "u3-echo" },
    straza: {
      runtime: { kind: "command", command: { exec: "/var/lib/straza/u3-echo", args: ["--stdio"], env: [{ name: "LOG_LEVEL", value: "info" }] } },
      credential: { kind: "static", inject: { as: "env", name: "ECHO_TOKEN", template: "{{secret}}" } },
      exposure: { tools: ["*"] },
    },
  },
};
const limited: AppRow = {
  id: "01a0913e", name: "notes-limited", runtime: "remote", version: "2.0.0", status: "running", tools: [], reached_by: [],
  url: "http://notes.internal:8080/mcp",
  manifest: {
    metadata: { name: "notes-limited" },
    straza: {
      runtime: { kind: "remote", remote: { url: "http://notes.internal:8080/mcp", auth: "passthrough" } },
      exposure: { tools: ["search_notes", "read_note"] },
      limits: { cpu: "500m", mem: "256Mi", rps: 5, timeoutSeconds: 20 },
    },
  },
};
const legacy: AppRow = { id: "app-2", name: "legacy-app", runtime: "command", version: "1.0", status: "running", tools: ["ping"], reached_by: [] };

type Want = string | string[] | { value: string; sub?: string; warn?: string };
type Row = { value: string; sub: string; warn: string };

// facts reads a card's rows in order as label to value; the value leaves
// out the row's buttons and its sub and warn lines, read on their own.
function facts(name: string): [string, Row][] {
  const card = screen.getByRole("region", { name });
  return [...card.querySelectorAll("dt")].map((dt) => {
    const dd = dt.nextElementSibling as HTMLElement;
    const copy = dd.cloneNode(true) as HTMLElement;
    copy.querySelectorAll("button, [data-sub], [data-warn]").forEach((n) => n.remove());
    return [dt.textContent || "", {
      value: (copy.textContent || "").replace(/\s+/g, " ").trim(),
      sub: dd.querySelector("[data-sub]")?.textContent || "",
      warn: dd.querySelector("[data-warn]")?.textContent || "",
    }];
  });
}

// parts reads what an element draws in order: a run of text as its words,
// a chip as its tone and its word, a pill, a tag and code by their shape,
// a help icon as i and its label, and any other button by its name.
function parts(el: Element): string[] {
  const out: string[] = [];
  let text = "";
  const flush = () => { const t = text.replace(/\s+/g, " ").trim(); if (t) out.push(t); text = ""; };
  const walk = (n: Node) => {
    for (const c of n.childNodes) {
      if (c.nodeType === Node.TEXT_NODE) { text += c.textContent; continue; }
      if (!(c instanceof Element)) continue;
      const shape = c.matches("button[data-help]") ? "i " + c.getAttribute("data-help")
        : c.matches("button") ? "button " + c.textContent
          : c.matches("[data-tone]") ? c.getAttribute("data-tone") + " " + c.textContent
            : c.matches(".rounded-pill") ? "pill " + c.textContent
              : c.matches("code") ? "code " + c.textContent
                : c.querySelector(":scope > svg") ? "tag " + c.textContent : "";
      if (shape) { flush(); out.push(shape); } else walk(c);
    }
  };
  walk(el);
  flush();
  return out;
}

// Auth is the Server authentication card as it reads: each ruled row as
// the parts of its label and of its value, and the Per-role secrets block
// as the parts of its head and each table row's cells, or null where the
// card draws none.
type Auth = { rows: [string[], string[]][]; roles: { head: string[]; rows: string[][][] | null } | null };
function auth(): Auth {
  const card = screen.getByRole("region", { name: "Server authentication" });
  const box = card.querySelector("[data-role-secrets]");
  const table = box?.querySelector("table");
  return {
    rows: [...card.querySelectorAll("dt")].map((dt) => [parts(dt), parts(dt.nextElementSibling as Element)]),
    roles: box ? { head: parts(box.querySelector("[data-role-head]") as Element), rows: table ? [...table.querySelectorAll("tbody tr")].map((tr) => [...tr.querySelectorAll("td")].map(parts)) : null } : null,
  };
}

// tip opens a help icon, reads its sentence and closes it again.
async function tip(icon: HTMLElement): Promise<string> {
  fireEvent.click(icon);
  const text = (await screen.findByRole("tooltip")).textContent || "";
  fireEvent.click(icon);
  await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull());
  return text;
}

function expectFacts(name: string, want: Record<string, Want>) {
  const got = facts(name);
  expect(got.map(([label]) => label)).toEqual(Object.keys(want));
  for (const [label, row] of got) {
    const w = want[label];
    if (typeof w === "string") expect(row.value, label).toBe(w);
    else if (Array.isArray(w)) for (const part of w) expect(row.value, label).toContain(part);
    else {
      expect(row.value, label).toBe(w.value);
      expect(row.sub, label).toBe(w.sub || "");
      expect(row.warn, label).toBe(w.warn || "");
    }
  }
}

const onChange = vi.fn();
// mount renders the Overview with both defaults the config names, the
// per-call timeout and the remote rate limit, and with neither when
// upstreamTimeout is null, as when the config did not answer.
const mount = (app: AppRow, upstreamTimeout: number | null) => render(
  <TooltipProvider><ServerOverview app={app} upstreamTimeout={upstreamTimeout} remoteRps={upstreamTimeout === null ? null : 20} globalAdmin onChange={onChange} onRefused={vi.fn()} /></TooltipProvider>,
);
const settled = () => waitFor(() => expect(screen.getByRole("region", { name: "Server authentication" }).textContent).not.toContain("Reading the stored credential."));

const ONE_IDENTITY = "The server sees one identity. Straza's audit keeps the person or agent.";
const ONE_PROCESS = "This server is one process. It runs every call on its own secret, and on the first role's by name when it has none.";
const SHARED_TYPE: [string[], string[]] = [["Type", "i Type"], ["tag One shared secret", "pill one identity"]];
const stored = (date: string, fingerprint: string) => ["ok stored", "pill " + date, "code " + fingerprint + "…", "button Set it again", "button Remove"];

const cases: { name: string; app: AppRow; secrets: SecretRow[]; upstream: number | null; want: Record<"Connection" | "Tools and limits", Record<string, Want>> & { "Server authentication": Auth }; help: Record<string, string> }[] = [
  {
    name: "a remote sign-in server a file defines",
    app: midpoint, secrets: [], upstream: 30,
    want: {
      Connection: {
        Transport: "Streamable HTTP",
        Address: "http://mcp-midpoint-http:3001/mcp",
        Version: { value: "0.3.1-dev" },
      },
      "Server authentication": {
        rows: [
          [["Type"], ["tag Each person's own sign-in", "pill each person"]],
          [["Provider and scopes"], ["keycloak, scopes", "code openid"]],
          [["Sent as"], ["code Authorization: Bearer <the person's token>"]],
          [["Agents with nothing of their own"], ["Refused, because an agent cannot sign in through a browser."]],
          [["Secret for agents"], ["pill kept per person"]],
        ],
        roles: { head: ["Per-role secrets", "pill not used here", "i not used here"], rows: null },
      },
      "Tools and limits": {
        Description: "midPoint IGA operations, per-user identity (Switch-To-Principal) - reads allowed, writes approve-gated.",
        "Tools exposed": "All tools, including ones it adds later.",
        "Rate limit": "10 calls per second, per session.",
        "Per-call timeout": "30 s per call, the server-wide default.",
      },
    },
    help: { "not used here": "Each person's own sign-in is the credential." },
  },
  {
    name: "a remote static server added through the API, with a stored secret",
    app: scout, secrets: [shared("9f3a1c", "2026-09-11T15:02:00Z")], upstream: null,
    want: {
      Connection: {
        Transport: "Streamable HTTP",
        Address: "http://scout-tools.internal:8080/mcp",
        Version: { value: "1.4.0" },
      },
      "Server authentication": {
        rows: [
          SHARED_TYPE,
          [["Sent as"], ["code Authorization: Bearer <secret>"]],
          [["Secret"], stored("2026-09-11 15:02:00 UTC", "9f3a1c")],
        ],
        roles: { head: ["Per-role secrets", "i Per-role secrets", "button Add for a role"], rows: [[["None"]]] },
      },
      "Tools and limits": {
        Description: "Search and read the team's scouting notes.",
        "Tools exposed": "All tools, including ones it adds later.",
        "Rate limit": "The default for a remote server.",
        "Per-call timeout": "The server-wide default.",
      },
    },
    help: { Type: ONE_IDENTITY, "Per-role secrets": "A role's own secret replaces the shared one for that role's calls." },
  },
  {
    name: "a command server with its environment and a secret sent in it",
    app: echo, secrets: [shared("41be07", "2026-09-11T13:40:00Z")], upstream: 30,
    want: {
      Connection: {
        Transport: "stdio, a process Straza starts on the strazad host",
        Executable: "/var/lib/straza/u3-echo",
        Arguments: "--stdio",
        "Working directory": "Straza's own.",
        Environment: ["LOG_LEVEL=info", "ECHO_TOKEN = the stored secret"],
        Version: { value: "0.1.0" },
      },
      "Server authentication": {
        rows: [
          SHARED_TYPE,
          [["Sent as"], ["Variable ECHO_TOKEN"]],
          [["Secret"], stored("2026-09-11 13:40:00 UTC", "41be07")],
          [["Risk"], [ENV_WARNING_SHORT]],
        ],
        roles: { head: ["Per-role secrets", "i Per-role secrets"], rows: [[["None"]]] },
      },
      "Tools and limits": {
        Description: "None.",
        "Tools exposed": "All tools, including ones it adds later.",
        "Rate limit": "Not limited.",
        "Per-call timeout": "30 s per call, the server-wide default.",
      },
    },
    help: { Type: ONE_IDENTITY, "Per-role secrets": ONE_PROCESS },
  },
  {
    name: "a server whose manifest sets a rate, a timeout and picked tools, and a cpu and mem limit the card leaves out",
    app: limited, secrets: [], upstream: 30,
    want: {
      Connection: {
        Transport: "Streamable HTTP",
        Address: "http://notes.internal:8080/mcp",
        Version: { value: "2.0.0" },
        Authentication: "Straza adds no credential: auth passthrough is set in its manifest.",
      },
      "Server authentication": {
        rows: [
          [["Type", "i Type"], ["tag None", "pill no credential"]],
          [["Secret"], ["pill none"]],
        ],
        roles: null,
      },
      "Tools and limits": {
        Description: "None.",
        "Tools exposed": "Only search_notes, read_note.",
        "Rate limit": "5 calls per second, per session.",
        "Per-call timeout": "20 s per call.",
      },
    },
    help: { Type: "No credential is sent." },
  },
  {
    name: "an older row that carries no manifest",
    app: legacy, secrets: [], upstream: 30,
    want: {
      Connection: {
        Transport: "stdio, a process Straza starts on the strazad host",
        Version: { value: "1.0" },
      },
      "Server authentication": {
        rows: [
          [["Type"], ["Not known here: the console cannot read a stored manifest for this server. The rows below are what Straza holds."]],
          [["Secret"], ["warn not stored", "button Set one"]],
        ],
        roles: { head: ["Per-role secrets", "i Per-role secrets"], rows: [[["None"]]] },
      },
      "Tools and limits": { Manifest: "Not known here: the console cannot read a stored manifest for this server." },
    },
    help: { "Per-role secrets": ONE_PROCESS },
  },
];

describe("the Overview of a server", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it.each(cases)("reads $name as three cards of labeled rows", async ({ app, secrets, upstream, want, help }) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(app, upstream);
    await settled();
    expectFacts("Connection", want.Connection);
    expect(auth()).toEqual(want["Server authentication"]);
    const tips: Record<string, string> = {};
    for (const icon of screen.getByRole("region", { name: "Server authentication" }).querySelectorAll<HTMLElement>("button[data-help]")) tips[icon.getAttribute("data-help") || ""] = await tip(icon);
    expect(tips).toEqual(help);
    expectFacts("Tools and limits", want["Tools and limits"]);
    expect(listSecrets).toHaveBeenCalledWith(app.id);
  });

  // Every card of the tab is a ruled table with the one label column of
  // 200 px, so labels and values line up down each column of cards. Each
  // case is a card, the labels of its rows, and whether a rule stands
  // under its last row: only where more of the card follows the table, so
  // no rule stands right above the card's border. The holders keep the
  // line under their value.
  const LAST_RULE_OFF = "[&:last-child>div:last-child]:border-b-0";
  const admin = (app: AppRow): AppRow => ({ ...app, admin_role: "mcp-admin-" + app.name, admin_role_id: "r-9" });
  it.each([
    { name: "Connection", which: "connection", app: admin(scout), labels: ["Transport", "Address", "Version"], ruleUnderLast: false },
    { name: "Server authentication, which the Per-role secrets follow", which: "credential", app: admin(scout), labels: ["Type", "Sent as", "Secret"], ruleUnderLast: true },
    { name: "Server authentication with no Per-role secrets", which: "credential", app: admin(limited), labels: ["Type", "Secret"], ruleUnderLast: false },
    { name: "Tools and limits", which: "settings", app: admin(scout), labels: ["Description", "Tools exposed", "Rate limit", "Per-call timeout"], ruleUnderLast: false },
    { name: "Server administration, which its hint follows", which: "admin-role", app: admin(scout), labels: ["Admin role", "Holders", "Other administrator roles"], ruleUnderLast: true },
  ])("rules $name with the label column of every card", async ({ which, app, labels, ruleUnderLast }) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    vi.mocked(listUsers).mockResolvedValue({ items: [{ id: "u1", username: "erin", status: "active" }] as never, next_cursor: "" });
    mount(app, null);
    await settled();
    await screen.findByText("erin");
    const card = document.querySelector('[data-card="' + which + '"]') as HTMLElement;
    expect(card.querySelectorAll("dl").length).toBe(1);
    const dl = card.querySelector("dl[data-ruled]") as HTMLElement;
    const rows = [...dl.querySelectorAll(":scope > div")];
    expect(rows.map((r) => r.querySelector("dt")?.textContent)).toEqual(labels);
    for (const r of rows) {
      expect(r.className).toContain("border-b");
      expect(r.className).toContain("sm:grid-cols-[200px_minmax(0,1fr)]");
    }
    expect(dl.className).toContain(LAST_RULE_OFF);
    expect(!dl.matches(":last-child")).toBe(ruleUnderLast);
    const sub = [...dl.querySelectorAll("dd [data-sub]")].map((s) => s.textContent);
    expect(sub).toEqual(which === "admin-role" ? ["Takes effect within 5 minutes of an assignment."] : []);
  });

  it.each([
    ["with no rate", scout],
    ["with a rate of 0", { ...scout, manifest: { ...scout.manifest, straza: { ...scout.manifest!.straza, limits: { rps: 0 } } } }],
  ])("names the default a remote server %s gets, as the config answered it", async (_case, app) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(app, 30);
    await settled();
    expect(Object.fromEntries(facts("Tools and limits"))["Rate limit"].value).toBe("20 calls per second, per session, the default.");
  });

  it("gives a server a file names the origin line and Change on every card, and keeps its secret doors", async () => {
    const sharedFile: AppRow = { ...midpoint, file_differs: true, manifest: { ...midpoint.manifest, straza: { ...midpoint.manifest!.straza, credential: { kind: "oauth", agents: "shared", oauth: { provider: "keycloak" }, inject: BEARER } } } };
    vi.mocked(listSecrets).mockResolvedValue([shared("7c1e", "2026-09-10T09:12:00Z")]);
    mount(sharedFile, 30);
    await settled();
    const origin = document.querySelector("[data-origin-stub]") as HTMLElement;
    expect([origin.getAttribute("data-origin-stub"), origin.getAttribute("data-file"), origin.getAttribute("data-differs")]).toEqual(["App/midpoint", "/etc/straza/apps/midpoint.app.yaml", "true"]);
    expect(document.querySelector("[data-file-strip]")).toBeNull();
    for (const name of ["Change connection", "Change server authentication", "Change tools and limits"]) expect(screen.getByRole("button", { name })).toBeTruthy();
    const cred = screen.getByRole("region", { name: "Server authentication" });
    for (const door of ["Set it again", "Remove", "Add for a role"]) expect(within(cred).getByRole("button", { name: door })).toBeTruthy();
    expect(screen.queryByText(/Defined in/)).toBeNull();
  });

  it("puts one outline Change button on each card of a server the console may change", async () => {
    vi.mocked(listSecrets).mockResolvedValue([shared("9f3a1c", "2026-09-11T15:02:00Z")]);
    mount(scout, null);
    await settled();
    expect(document.querySelector("[data-origin-stub]")?.getAttribute("data-file")).toBe("");
    for (const [card, which] of [["Connection", "connection"], ["Server authentication", "credential"], ["Tools and limits", "settings"]] as const) {
      const button = within(screen.getByRole("region", { name: card })).getByRole("button", { name: "Change " + card.toLowerCase() });
      expect(button.textContent).toBe("Change");
      expect(button.getAttribute("data-variant")).toBe("outline");
      fireEvent.click(button);
      expect(onChange).toHaveBeenLastCalledWith(which);
    }
    expect(onChange).toHaveBeenCalledTimes(3);
  });

  // A REST API server runs each person's own credential too, so its agents
  // can fall back to a stored secret and its mark is the one of any server.
  const FALL_BACK = "This credential type does not read it. Remove it or let agents fall back to it.";
  const restNone: AppRow = {
    ...scout, id: "01a09140", name: "invoices", runtime: "rest", url: "https://api.invoicely.example/v2",
    manifest: { metadata: { name: "invoices" }, straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.invoicely.example/v2", tools: [] } }, credential: { kind: "none" } } },
  };
  it.each([
    { name: "a token server whose agents get nothing", app: withCredential(scout, { kind: "token", agents: "own", inject: BEARER }), label: "Secret for agents" },
    { name: "a server that takes no credential", app: withCredential(scout, { kind: "none" }), label: "Secret" },
    { name: "a command server that takes no credential", app: withCredential(echo, { kind: "none" }), label: "Secret" },
    { name: "a REST API server that takes no credential", app: restNone, label: "Secret" },
  ])("marks a shared secret stored on $name as unused", async ({ app, label }) => {
    vi.mocked(listSecrets).mockResolvedValue([shared("5d2a", "2026-09-11T12:00:00Z")]);
    mount(app, null);
    await settled();
    const row = auth().rows.find(([l]) => l[0] === label);
    expect(row?.[1]).toEqual(["pill not used", "i not used", "pill 2026-09-11 12:00:00 UTC", "code 5d2a…", "button Set it again", "button Remove"]);
    expect(await tip(screen.getByRole("button", { name: "Help: not used" }))).toBe(FALL_BACK);
    expect(document.querySelector("[data-warn]")).toBeNull();
  });

  const UNUSED_STATE = ["pill not used", "i not used"];
  it.each([
    { name: "a static server, which reads them", credential: { kind: "static", inject: BEARER }, head: ["Per-role secrets", "i Per-role secrets", "button Add for a role"], state: [] },
    { name: "a token server whose agents get nothing", credential: { kind: "token", agents: "own", inject: BEARER }, head: ["Per-role secrets"], state: UNUSED_STATE },
  ])("lists every stored per-role secret of $name, each with its Remove door", async ({ credential, head, state }) => {
    vi.mocked(listSecrets).mockResolvedValue([forRole("dev-tools", "b7e2", "2026-09-04T08:00:00Z"), forRole("scout-role", "3ac9", "2026-09-05T09:00:00Z")]);
    mount(withCredential(scout, credential), null);
    await settled();
    expect(auth().roles).toEqual({
      head,
      rows: [
        [["tag dev-tools"], ["code b7e2…"], state, ["button Remove"]],
        [["tag scout-role"], ["code 3ac9…"], state, ["button Remove"]],
      ],
    });
    // The fingerprint cell carries the full stamp of when the secret was
    // set as its title.
    expect([...document.querySelectorAll("[data-role-secrets] tbody tr")].map((tr) => tr.querySelectorAll("td")[1].getAttribute("title")))
      .toEqual(["2026-09-04 08:00:00 UTC", "2026-09-05 09:00:00 UTC"]);
    // The mark is said in each row, and no line stands under the table.
    expect(document.querySelectorAll("[data-warn]")).toHaveLength(0);
    for (const icon of document.querySelectorAll<HTMLElement>("[data-role-secrets] tbody button[data-help]")) expect(await tip(icon)).toBe(FALL_BACK);
  });

  it("marks a REST API server's unread per-role secrets as any server's", async () => {
    vi.mocked(listSecrets).mockResolvedValue([forRole("dev-tools", "b7e2", "2026-09-04T08:00:00Z")]);
    mount(restNone, null);
    await settled();
    expect(auth().roles?.rows?.[0][2]).toEqual(UNUSED_STATE);
    expect(await tip(screen.getByRole("button", { name: "Help: not used" }))).toBe(FALL_BACK);
  });

  // A call of a server with one shared secret and no secret for it is
  // refused (manager.go missingCredential) on a remote and a REST API server,
  // and stops a command server, which is one process. A token or sign-in
  // server reads the shared secret for its agents only, and an
  // agent with nothing of its own is refused. A server whose kind is not
  // known here may need no secret, so its sentence says that calls run with
  // no credential and that a server that needs one is degraded.
  const restApp: AppRow = {
    ...scout, id: "01a0913f", name: "invoices", runtime: "rest", url: "https://api.invoicely.example/v2",
    manifest: { metadata: { name: "invoices" }, straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.invoicely.example/v2", tools: [] } }, credential: { kind: "static", inject: BEARER } } },
  };
  const REFUSED = "Calls are refused until a secret is set again. Roles with their own secret keep working.";
  const AGENTS_REFUSED = "Agents with no token or sign-in of their own are refused until a secret is set again. Roles with their own secret keep working.";
  const removals: [string, AppRow, string][] = [
    ["one shared secret on a remote server", scout, REFUSED],
    ["one shared secret on a command server", echo, "The server stops until a secret is set again."],
    ["one shared secret on a REST API server", restApp, REFUSED],
    ["agents on the shared secret of a token server", withCredential(scout, { kind: "token", agents: "shared", inject: BEARER }), AGENTS_REFUSED],
    ["agents on the shared secret of a sign-in server", withCredential(scout, { kind: "oauth", agents: "shared", oauth: { provider: "keycloak" }, inject: BEARER }), AGENTS_REFUSED],
    ["agents on the shared secret of a token REST API server", withCredential(restApp, { kind: "token", agents: "shared", inject: BEARER }), AGENTS_REFUSED],
    ["a server whose manifest is not known here", legacy,
      "Calls and health checks run with no credential, except roles with their own. A server that needs one is degraded until a secret is set again."],
  ];
  it.each(removals)("says what removing the shared secret does to %s", async (_case, app, words) => {
    vi.mocked(listSecrets).mockResolvedValue([shared("3ac9", "2026-09-05T09:00:00Z")]);
    mount(app, 30);
    await settled();
    fireEvent.click(within(screen.getByRole("region", { name: "Server authentication" })).getAllByRole("button", { name: "Remove" })[0]);
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading").textContent).toBe("Remove the shared secret?");
    expect(dialog.querySelector("p")?.textContent).toBe(words);
  });

  // Each case is a server and what removing the secret of its role
  // dev-tools does. A caller kind reads a role's secret for its agents
  // only.
  const roleRemovals: [string, AppRow, string][] = [
    ["one shared secret on a remote server", scout, "Calls by dev-tools fall back to the shared secret."],
    ["agents on the shared secret of a token server", withCredential(scout, { kind: "token", agents: "shared", inject: BEARER }),
      "Agents in dev-tools fall back to the shared secret."],
    ["agents on the shared secret of a sign-in REST API server", withCredential(restApp, { kind: "oauth", agents: "shared", oauth: { provider: "keycloak" }, inject: BEARER }),
      "Agents in dev-tools fall back to the shared secret."],
    ["a server whose manifest is not known here", legacy, "Calls by dev-tools fall back to the shared secret. With none stored they run without one."],
  ];
  it.each(roleRemovals)("says what removing a role's own secret does to %s", async (_case, app, words) => {
    vi.mocked(listSecrets).mockResolvedValue([shared("3ac9", "2026-09-05T09:00:00Z"), forRole("dev-tools", "b7e2", "2026-09-04T08:00:00Z")]);
    mount(app, 30);
    await settled();
    fireEvent.click(within(document.querySelector("[data-role-secrets]") as HTMLElement).getByRole("button", { name: "Remove" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading").textContent).toBe("Remove the secret for dev-tools?");
    expect(dialog.querySelector("p")?.textContent).toBe(words);
  });

  it("says a removal changes no call when the credential type reads neither the shared secret nor a role's", async () => {
    vi.mocked(listSecrets).mockResolvedValue([forRole("dev-tools", "b7e2", "2026-09-04T08:00:00Z")]);
    mount(withCredential(scout, { kind: "token", agents: "own", inject: BEARER }), null);
    await settled();
    fireEvent.click(within(document.querySelector("[data-role-secrets]") as HTMLElement).getByRole("button", { name: "Remove" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain("Remove the secret for dev-tools?");
    expect(dialog.textContent).toContain("Nothing reads it while this credential type is set. Removing it changes no call. The stored value is deleted.");
  });

  it("quotes an argument that holds a space, as the Change sheet writes it", async () => {
    const titled: AppRow = { ...echo, manifest: { ...echo.manifest, straza: { ...echo.manifest!.straza, runtime: { kind: "command", command: { exec: "/var/lib/straza/u3-echo", args: ["--title", "My Server", "--stdio"] } } } } };
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(titled, null);
    await settled();
    expect(Object.fromEntries(facts("Connection"))["Arguments"].value).toBe('--title "My Server" --stdio');
  });

  it("leaves the unused mark off a secret the credential reads", async () => {
    vi.mocked(listSecrets).mockResolvedValue([shared("9f3a1c", "2026-09-11T15:02:00Z")]);
    mount(scout, null);
    await settled();
    expect(auth().rows.find(([l]) => l[0] === "Secret")?.[1]).toEqual(stored("2026-09-11 15:02:00 UTC", "9f3a1c"));
    expect(screen.queryByRole("button", { name: "Help: not used" })).toBeNull();
  });

  it("copies the address and says so, and says what to do when the browser refuses", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(window.navigator, "clipboard", { value: { writeText }, configurable: true, writable: true });
    mount(scout, null);
    await settled();
    fireEvent.click(screen.getByRole("button", { name: "Copy the address" }));
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith("Copied the address."));
    expect(writeText).toHaveBeenCalledWith("http://scout-tools.internal:8080/mcp");
    writeText.mockRejectedValueOnce(new Error("NotAllowedError"));
    fireEvent.click(screen.getByRole("button", { name: "Copy the address" }));
    await waitFor(() => expect(notify.failed).toHaveBeenCalledWith("The address could not be copied: the browser refused the clipboard. Select it and copy it by hand."));
  });

  it("reads the Administered by card: the minted role with its help, the holders, the roles above as tags, and no Change button", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    vi.mocked(listUsers).mockResolvedValue({ items: [{ id: "u1", username: "erin", status: "active" }, { id: "u2", username: "hana", status: "active", user_type: "agent" }] as never, next_cursor: "" });
    mount({ ...scout, admin_role: "mcp-admin-scout-tools", admin_role_id: "r-9" }, null);
    const card = within(document.querySelector('[data-card="admin-role"]') as HTMLElement);
    expect(card.getByRole("heading", { name: "Server administration" })).toBeTruthy();
    expect(card.getByText("mcp-admin-scout-tools").querySelector("svg")?.getAttribute("class")).toContain("lucide-server-cog");
    expect(card.queryByText("server admin role")).toBeNull();
    expect(card.getByRole("button", { name: "Help: admin role" })).toBeTruthy();
    await card.findByText("erin");
    expect(card.getByText("erin").querySelector('svg')?.getAttribute("class")).toContain("lucide-user-round");
    expect(card.getByText("hana").querySelector('svg')?.getAttribute("class")).toContain("lucide-bot");
    expect(card.getByText("hana").className).toContain("bg-teal-bg");
    expect(card.getByText("Takes effect within 5 minutes of an assignment.")).toBeTruthy();
    for (const role of ["straza-admin", "straza-global-mcp-admin"]) expect(card.getByText(role).querySelector("svg")?.getAttribute("class")).toContain("lucide-shield");
    expect(card.getByText("Assign it in your identity manager.")).toBeTruthy();
    expect(card.queryByRole("button", { name: /^Change/ })).toBeNull();
    expect(listUsers).toHaveBeenCalledWith("role=mcp-admin-scout-tools&sort=name&order=asc&limit=100");
  });

  it("says who holds the role is not readable when the session may not list users, and Nobody yet when nobody does", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    vi.mocked(listUsers).mockRejectedValueOnce(Object.assign(new Error("session lacks grant identity:read"), { status: 403 }));
    const { unmount } = mount({ ...scout, admin_role: "mcp-admin-scout-tools", admin_role_id: "r-9" }, null);
    await screen.findByText("The holders are not shown, because your role does not include Users and Roles.");
    unmount();
    vi.mocked(listUsers).mockResolvedValueOnce({ items: [], next_cursor: "" });
    mount({ ...scout, admin_role: "mcp-admin-scout-tools", admin_role_id: "r-9" }, null);
    await screen.findByText("Nobody yet.");
  });
});
