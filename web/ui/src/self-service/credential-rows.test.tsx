import { describe, expect, it } from "vitest";
import { type CredentialRow, blocksOf, cannotCall, needing, onYours, rank } from "./credential-rows";

// What the rows of the MCP servers page need: every kind of row and its rank,
// the servers that wait for the person, who cannot call them, and the order of
// the page.

const AGENT = "altair";
const PAST = new Date(Date.now() - 9 * 86400000).toISOString();
const FUTURE = new Date(Date.now() + 9 * 86400000).toISOString();

const row = (over: Partial<CredentialRow>): CredentialRow => ({
  app: "github", runtime: "remote", kind: "token", reached: true, connected: false, who: "", ...over,
});
const own = (over: Partial<CredentialRow>) => row({ agents: "sponsor", ...over });
const agent = (over: Partial<CredentialRow>) => row({ who: AGENT, ...over });

// lending is the person's own row whose credential an agent may run on.
const lending = (kind: string) => own({ kind, connected: true, allow_agents: true });

type Case = { name: string; r: CredentialRow; rows?: CredentialRow[]; band: number };

const CASES: Case[] = [
  { name: "the person's own token, no longer reached", r: own({ reached: false, connected: true }), band: 3 },
  { name: "an agent's sign-in, no longer reached", r: agent({ kind: "oauth", reached: false, connected: true }), band: 3 },
  { name: "a shared secret", r: row({ kind: "static" }), band: 1 },
  { name: "a server with no credential kind", r: row({ kind: "none" }), band: 1 },
  { name: "a server that gets its own token", r: row({ kind: "service_token", runtime: "rest" }), band: 1 },
  { name: "an agent's row on a server that gets its own token", r: agent({ kind: "service_token", runtime: "rest" }), band: 1 },
  { name: "a server that gets its own token, no longer reached", r: row({ kind: "service_token", runtime: "rest", reached: false }), band: 3 },
  { name: "a shared kind this page does not know yet", r: row({ kind: "later_kind" }), band: 1 },
  { name: "a command server", r: row({ kind: "static", runtime: "command" }), band: 1 },
  { name: "a container server", r: row({ kind: "static", runtime: "oci" }), band: 1 },
  { name: "an agent's row on a command server", r: agent({ kind: "static", runtime: "command" }), band: 1 },
  { name: "the person's own token, working", r: own({ connected: true }), band: 1 },
  { name: "the person's own token, working until a later day", r: own({ connected: true, expires_at: FUTURE }), band: 1 },
  { name: "the person's own sign-in, working", r: own({ kind: "oauth", connected: true }), band: 1 },
  { name: "the person's own sign-in, working until a later time", r: own({ kind: "oauth", connected: true, expires_at: FUTURE }), band: 1 },
  { name: "the person's own sign-in, not renewed before it expired", r: own({ kind: "oauth", connected: true, expires_at: PAST }), band: 0 },
  { name: "the person's own sign-in, expired since it was read", r: own({ kind: "oauth", connected: true, expires_at: PAST, read: Date.parse(PAST) - 1 }), band: 1 },
  { name: "the person's own token, expired since it was read", r: own({ connected: true, expires_at: PAST, read: Date.parse(PAST) - 1 }), band: 0 },
  { name: "the person's own token, not set", r: own({}), band: 0 },
  { name: "the person's own sign-in, not signed in", r: own({ kind: "oauth" }), band: 0 },
  { name: "the person's own token, expired", r: own({ connected: true, expires_at: PAST }), band: 0 },
  { name: "an agent's own token, set", r: agent({ agents: "own", connected: true }), band: 1 },
  { name: "an agent's own token, set until a later day", r: agent({ agents: "own", connected: true, expires_at: FUTURE }), band: 1 },
  { name: "an agent's own token, expired", r: agent({ agents: "own", connected: true, expires_at: PAST }), band: 0 },
  { name: "an agent's token, running on the person's", r: agent({ agents: "sponsor" }), rows: [lending("token")], band: 1 },
  { name: "an agent's sign-in, running on the person's", r: agent({ kind: "oauth", agents: "sponsor" }), rows: [lending("oauth")], band: 1 },
  { name: "an agent's token, on a shared account", r: agent({ agents: "shared" }), band: 1 },
  { name: "an agent's sign-in, on a shared account", r: agent({ kind: "oauth", agents: "shared" }), band: 1 },
  { name: "an agent's token, not set, each caller its own", r: agent({ agents: "own" }), band: 0 },
  { name: "an agent's token, not set, the person's switch off", r: agent({ agents: "sponsor" }), rows: [own({ connected: true, allow_agents: false })], band: 0 },
  { name: "an agent's token, not set, the person's token expired", r: agent({ agents: "sponsor" }), rows: [own({ connected: true, allow_agents: true, expires_at: PAST })], band: 0 },
  { name: "an agent's token, not set, the person has none", r: agent({ agents: "sponsor" }), rows: [own({ allow_agents: true })], band: 0 },
  { name: "an agent's token, not set, no row of the person's", r: agent({ agents: "sponsor" }), rows: [], band: 0 },
  { name: "an agent's token, not set, the person's switch on another server", r: agent({ agents: "sponsor" }), rows: [{ ...lending("token"), app: "gitlab" }], band: 0 },
  { name: "an agent's sign-in, with an account of its own", r: agent({ kind: "oauth", agents: "client_credentials" }), band: 1 },
  { name: "the person's own sign-in, not signed in, where agents have accounts of their own", r: own({ kind: "oauth", agents: "client_credentials" }), band: 0 },
  { name: "an agent's sign-in, not connected, each caller its own", r: agent({ kind: "oauth", agents: "own" }), band: 2 },
  { name: "an agent's sign-in, not connected, the person's switch off", r: agent({ kind: "oauth", agents: "sponsor" }), rows: [own({ kind: "oauth", connected: true, allow_agents: false })], band: 2 },
  { name: "an agent's sign-in, not connected, the person's sign-in expired", r: agent({ kind: "oauth", agents: "sponsor" }), rows: [{ ...lending("oauth"), expires_at: PAST }], band: 2 },
  { name: "an agent's sign-in, not connected, the person not signed in", r: agent({ kind: "oauth", agents: "sponsor" }), rows: [own({ kind: "oauth", allow_agents: true })], band: 2 },
];

describe("what a row of the MCP servers page needs", () => {
  it.each(CASES)("ranks $name as $band", ({ r, rows, band }) => {
    expect(rank(r, [...(rows || []), r])).toBe(band);
  });

  it("leaves an agent with an account of its own out of who cannot call the server", () => {
    const rows = [own({ kind: "oauth", agents: "client_credentials" }), agent({ kind: "oauth", agents: "client_credentials" })];
    expect(needing(rows).map((b) => cannotCall(b, rows).map((r) => r.who))).toEqual([[""]]);
  });

  type Rider = { name: string; mine?: Partial<CredentialRow>; theirs: Partial<CredentialRow>[]; want: string[] };
  const RIDERS: Rider[] = [
    { name: "an agent with nothing of its own", theirs: [{}], want: ["altair"] },
    { name: "several agents", theirs: [{}, { who: "otto" }], want: ["altair", "otto"] },
    { name: "an agent with a token of its own", theirs: [{ connected: true }], want: [] },
    { name: "an agent whose roles do not reach the server either", theirs: [{ reached: false }], want: [] },
    { name: "an agent, the switch off", mine: { allow_agents: false }, theirs: [{}], want: [] },
    { name: "an agent, the person's token expired", mine: { expires_at: PAST }, theirs: [{}], want: [] },
    { name: "an agent on another server", theirs: [{ app: "gitlab" }], want: [] },
  ];
  it.each(RIDERS)("names who runs on the person's own: $name", ({ mine, theirs, want }) => {
    const r = { ...lending("token"), reached: false, ...mine };
    expect(onYours(r, [r, ...theirs.map((t) => agent({ agents: "sponsor", ...t }))])).toEqual(want);
  });
  it("names nobody who runs on an agent's own", () => {
    const r = agent({ agents: "sponsor", connected: true, allow_agents: true, reached: false });
    expect(onYours(r, [lending("token"), r, agent({ who: "otto", agents: "sponsor" })])).toEqual([]);
  });

  const named = (rows: CredentialRow[]) => blocksOf(rows).map((b) => b.app + ": " + b.rows.map((r) => r.who || "you").join(", "));

  it("names the servers that wait for the person once each, the agents' rows included", () => {
    const rows = (lends: boolean) => [
      own({}),
      own({ app: "jira", connected: true, expires_at: PAST }),
      own({ app: "slack", connected: true, allow_agents: lends }),
      agent({ agents: "own" }),
      agent({ app: "slack", agents: "sponsor" }),
      agent({ app: "midpoint", kind: "oauth", agents: "own" }),
      row({ app: "sentry", kind: "static" }),
      row({ app: "invoices", kind: "service_token", runtime: "rest" }),
      agent({ app: "invoices", kind: "service_token", runtime: "rest" }),
    ];
    // github waits twice and counts once. While the person's slack token does
    // not lend, the agent's slack waits. An agent that cannot sign in waits
    // for nobody.
    expect(needing(rows(false)).map((b) => b.app)).toEqual(["github", "jira", "slack"]);
    expect(needing(rows(true)).map((b) => b.app)).toEqual(["github", "jira"]);
    expect(needing([])).toEqual([]);
  });

  it.each<[string, CredentialRow[], string[]]>([
    ["the person and the agent, with no token each", [own({}), agent({ agents: "own" })], ["", AGENT]],
    ["the agent alone, whose token expired", [own({ connected: true }), agent({ agents: "own", connected: true, expires_at: PAST })], [AGENT]],
    ["an agent that cannot sign in beside the person's missing sign-in", [own({ kind: "oauth" }), agent({ kind: "oauth", agents: "sponsor" })], ["", AGENT]],
    ["nobody, where everything is set", [own({ connected: true, allow_agents: true }), agent({ agents: "sponsor" })], []],
    ["nobody, for what is only left over", [own({ reached: false, connected: true })], []],
  ])("says that %s cannot call the server", (_what, rows, who) => {
    expect(cannotCall(blocksOf(rows)[0], rows).map((r) => r.who)).toEqual(who);
  });

  it("puts a server that waits first, then one an agent cannot call, then the rest, then what is left over, each by name and the person first", () => {
    expect(named([
      own({ app: "gitlab", reached: false, connected: true }),
      agent({ app: "midpoint", kind: "oauth", agents: "own" }),
      own({ app: "midpoint", kind: "oauth", connected: true }),
      row({ app: "sentry", kind: "static" }),
      agent({ app: "slack", agents: "sponsor" }),
      own({ app: "slack", connected: true, allow_agents: true }),
      row({ app: "demo-tools", kind: "none" }),
      agent({ app: "github", agents: "own" }),
      own({ app: "github" }),
      agent({ app: "azure", agents: "own" }),
    ])).toEqual([
      "azure: " + AGENT, "github: you, " + AGENT,
      "midpoint: you, " + AGENT,
      "demo-tools: you", "sentry: you", "slack: you, " + AGENT,
      "gitlab: you",
    ]);
  });
});
