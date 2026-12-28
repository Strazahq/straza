// The reading of the MCP servers page's rows: which owner a row belongs to,
// whether it waits for the person, and when an agent with nothing of its own
// calls a server as the person who sponsors it. rank is the one place the
// page asks what a row needs, and blocksOf is the page's order.
import type { ServerRow } from "@/lib/api";

// CredentialRow is one server for one owner: the server's row as
// GET /v1/self/servers answered it, with the owner it was read for. The
// owner is "" for the signed-in person and the agent's username for a
// sponsored agent. read is when the page read the row.
export type CredentialRow = ServerRow & { who: string; read?: number };

// oneProcess says the server runs as one process under one identity, so no
// caller's own credential can be injected into it.
export const oneProcess = (r: CredentialRow) => r.runtime === "command" || r.runtime === "oci";

// expired says a pasted token is past the day it was recorded to stop
// working, or a sign-in is past its expiry. Straza renews a sign-in ahead of
// its expiry, so one past it was not renewed. Each renewal moves the expiry
// on, so a sign-in is held against the time its row was read: a page that
// stays open does not know of the renewals since.
export const expired = (r: CredentialRow) =>
  !!r.expires_at && Date.parse(r.expires_at) < ((r.kind === "oauth" && r.read) || Date.now());

// OWN_CLIENT is the agents value of a server whose provider knows each agent
// as a client of its own, which strazad signs in for the agent's calls.
export const OWN_CLIENT = "client_credentials";

// rank is what a row needs: 0 waits for the person, 1 is set or runs on
// something that works, 2 cannot call and has nothing the person can do on
// it, 3 is out of the owner's reach. rows are every owner's rows, since an
// agent's row with nothing of its own runs on the person's own row for the
// server.
export function rank(r: CredentialRow, rows: CredentialRow[]): number {
  if (!r.reached) return 3;
  // Any other kind is the server's own to hold, as the Account cell reads it.
  if ((r.kind !== "token" && r.kind !== "oauth") || oneProcess(r)) return 1;
  if (r.connected) return expired(r) ? 0 : 1;
  if (!r.who) return 0;
  if (viaSponsor(r, ownOf(rows, r.app)) || r.agents === "shared" || r.agents === OWN_CLIENT) return 1;
  // An agent can never sign in at a provider by itself, so a sign-in it
  // lacks is not the person's to set; a token it lacks is.
  return r.kind === "oauth" ? 2 : 0;
}

// ownOf is the person's own row for the same server, which is what decides
// whether an agent's calls run on the person's credential.
export const ownOf = (rows: CredentialRow[], app: string) => rows.find((r) => !r.who && r.app === app);

// viaSponsor says an agent with nothing of its own calls the server as the
// person who sponsors it: the server allows it, the person's credential
// works, and the person's switch is on.
export function viaSponsor(r: CredentialRow, own: CredentialRow | undefined): boolean {
  return !!own && r.agents === "sponsor" && !!own.connected && !!own.allow_agents && !expired(own);
}

// lent says an agent's row has nothing of its own and runs on the person's
// own row for the same server.
export const lent = (r: CredentialRow, rows: CredentialRow[]) => !!r.who && !r.connected && viaSponsor(r, ownOf(rows, r.app));

// onYours is the agents that call the server on the person's own row r. An
// agent's row carries nobody else.
export const onYours = (r: CredentialRow, rows: CredentialRow[]): string[] =>
  r.who ? [] : rows.filter((a) => a.app === r.app && a.reached && lent(a, rows)).map((a) => a.who);

// keyOf names one row across every owner's list.
export const keyOf = (r: CredentialRow) => r.who + "/" + r.app;

// Block is one server with its rows, the person's own first.
export type Block = { app: string; rows: CredentialRow[] };

// WORST orders the servers by their worst row: one that waits for the person,
// one that somebody cannot call, one that works, and one that is only left
// over from an earlier role.
const WORST: Record<number, number> = { 0: 0, 2: 1, 1: 2, 3: 3 };

// blocksOf puts the rows into one block for each server, the servers with a
// problem first and each group by name.
export function blocksOf(rows: CredentialRow[]): Block[] {
  const apps = new Map<string, CredentialRow[]>();
  for (const r of rows) apps.set(r.app, [...(apps.get(r.app) || []), r]);
  const worst = (b: Block) => Math.min(...b.rows.map((r) => WORST[rank(r, rows)]));
  return [...apps]
    .map(([app, own]) => ({ app, rows: own.sort((a, b) => a.who.localeCompare(b.who)) }))
    .sort((a, b) => worst(a) - worst(b) || a.app.localeCompare(b.app));
}

// needing is the servers that wait for the person, in the page's order.
export const needing = (rows: CredentialRow[]): Block[] => blocksOf(rows).filter((b) => b.rows.some((r) => rank(r, rows) === 0));

// cannotCall is the rows of a server whose owner cannot call it.
export const cannotCall = (b: Block, rows: CredentialRow[]): CredentialRow[] => b.rows.filter((r) => [0, 2].includes(rank(r, rows)));

// thingOf is the word a sentence uses for what the row holds.
export const thingOf = (r: CredentialRow) => (r.kind === "oauth" ? "sign-in" : "token");
