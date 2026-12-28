// A small company of recorded conversations with the reads of
// lib/conversations.ts over it, for the suites of the Transcripts lists. It
// filters and counts as openapi 0.212.0 says, so a test compares what the
// screen shows with what the filter leaves.
import type { Conversation, ConversationFilter, ConversationGroup, ConversationUser, HadCounts, Hit, UserSort, ValueField } from "@/lib/conversations";

export type Row = Conversation & { sponsor?: string; swarm?: string; text?: string };

const MIN = 60000;
export const ago = (min: number) => new Date(Date.now() - min * MIN).toISOString();

// company makes n users and their conversations by rule: seven in eight are
// agents, every fifth agent has no sponsor, every third no swarm, one
// service has neither, and the rest are people.
export function company(n = 120): Row[] {
  const rows: Row[] = [];
  for (let i = 0; i < n; i++) {
    const kind = i === 3 ? "service" : i % 8 === 7 ? "person" : "agent";
    const agent = kind === "agent";
    const name = (agent ? "bot-" : kind === "person" ? "person-" : "service-") + String(i).padStart(3, "0");
    for (let k = 0; k <= i % 4; k++) {
      rows.push({
        id: "c-" + i + "-" + k, user_id: "u-" + i, username: name, kind,
        sponsor: agent && i % 5 ? ["carol", "joe", "nadia"][i % 3] : undefined, swarm: agent && i % 3 ? ["invoices", "claims"][i % 2] : undefined,
        harness: i % 2 ? "claude-code" : "codex", host: "runner-" + String((i + k) % 30).padStart(3, "0"), folder: "~/work/project-" + (i % 6),
        question: "Question " + i + "." + k, preview: "Preview " + i + "." + k, text: "The answer " + i + "." + k + (i % 10 ? "" : " names the bank details."),
        first_at: ago(i * 7 + k * 3 + 30), last_at: ago(i * 7 + k * 3), live: i % 20 === 0 && k === 0 ? true : undefined,
        calls: 3, denied: i % 6 === 0 && k === 0 ? 2 : 0, approvals: i % 9 === 0 && k === 0 ? 1 : 0,
      });
    }
  }
  return rows;
}

export type Asked = ConversationFilter & { name?: string; q?: string; hash?: string; sort?: UserSort; order?: string; limit?: number; cursor?: string };

const had = (r: { live?: boolean; denied?: number; approvals?: number }, h?: string) => !h || (h === "live" ? !!r.live : h === "denied" ? !!r.denied : !!r.approvals);
const keep = (rows: Row[], f: Asked) => rows.filter((r) =>
  (!f.since || r.last_at >= f.since) && (!f.user || r.user_id === f.user || r.username === f.user) && (!f.kind || r.kind === f.kind) && (!f.sponsor || r.sponsor === f.sponsor) && (!f.swarm || r.swarm === f.swarm) &&
  (!f.none || (r.kind !== "person" && f.none.split(",").every((w) => !r[w as "sponsor" | "swarm"]))) && (!f.harness || r.harness === f.harness) && (!f.host || r.host === f.host) && (!f.folder || r.folder === f.folder) && (!f.name || (r.username || "").includes(f.name.toLowerCase())));
const countHad = (rows: { live?: boolean; denied?: number; approvals?: number }[]): HadCounts =>
  ({ all: rows.length, live: rows.filter((r) => had(r, "live")).length, denied: rows.filter((r) => had(r, "denied")).length, approval: rows.filter((r) => had(r, "approval")).length });
const newest = (a: { last_at: string }, b: { last_at: string }) => (a.last_at < b.last_at ? 1 : a.last_at > b.last_at ? -1 : 0);

function usersOf(rows: Row[]): ConversationUser[] {
  const by = new Map<string, Row[]>();
  for (const r of rows) by.set(r.user_id, [...(by.get(r.user_id) || []), r]);
  return [...by.values()].map((l) => {
    const [top] = [...l].sort(newest);
    const sum = (k: "denied" | "approvals") => l.reduce((s, r) => s + (r[k] || 0), 0);
    return {
      user_id: top.user_id, username: top.username, kind: top.kind, sponsor: top.sponsor, swarm: top.swarm, host: top.host, hosts: new Set(l.map((r) => r.host)).size, latest: top.question,
      conversations: l.length, denied: sum("denied"), approvals: sum("approvals"), last_at: top.last_at, live: l.some((r) => r.live) || undefined,
    };
  });
}

// cut answers the page after a cursor, which here is the offset.
function cut<T>(rows: T[], f: Asked) {
  const from = Number(f.cursor || 0);
  const to = from + (f.limit || 50);
  return { items: rows.slice(from, to), next_cursor: to < rows.length ? String(to) : "" };
}

const hitOf = (r: Row): Hit => ({ turn: "t-" + r.id, at: r.last_at, kind: "reply", text: r.text || "" });

// recorded are the five list reads over rows.
export function recorded(rows: Row[]) {
  const bare = ({ sponsor: _s, swarm: _w, text: _t, ...c }: Row): Conversation => c;
  return {
    listRecorded: async (f: Asked) => {
      const all = keep(rows, f).sort(newest);
      if (f.order === "asc") all.reverse();
      const found = all.filter((r) => had(r, f.had) && (!f.q || (r.text || "").toLowerCase().includes(f.q.toLowerCase())) && (!f.hash || r.id === "c-10-0"));
      const page = cut(found, f);
      const search = !!(f.q || f.hash);
      return { ...page, items: page.items.map((r) => (search ? { ...bare(r), hit: hitOf(r) } : bare(r))), counts: f.cursor || search ? undefined : countHad(all), indexing: false };
    },
    listRecordedUsers: async (f: Asked) => {
      const all = usersOf(keep(rows, f));
      const s = f.order === "asc" ? 1 : -1;
      const v = (u: ConversationUser) => ({ last: u.last_at, name: u.username || "", sponsor: u.sponsor || "", conversations: u.conversations, denied: u.denied || 0, approvals: u.approvals || 0 })[f.sort || "last"];
      const sorted = all.filter((u) => had(u, f.had)).sort((a, b) => (v(a) < v(b) ? -s : v(a) > v(b) ? s : newest(a, b)));
      return { ...cut(sorted, f), counts: f.cursor ? undefined : countHad(all), conversations: f.cursor ? undefined : all.reduce((n, u) => n + u.conversations, 0), indexing: false };
    },
    listRecordedGroups: async (by: "sponsor" | "swarm", f: Asked) => {
      const groups = new Map<string, ConversationGroup>();
      for (const u of usersOf(keep(rows, f)).filter((x) => had(x, f.had))) {
        const key = u[by] || " " + u.kind;
        const g = groups.get(key) || { name: u[by] || "", kind: u[by] ? undefined : u.kind, users: 0, live: 0, conversations: 0, denied: 0, approvals: 0 };
        groups.set(key, { ...g, users: g.users + 1, live: g.live + (u.live ? 1 : 0), conversations: g.conversations + u.conversations, denied: (g.denied || 0) + (u.denied || 0), approvals: (g.approvals || 0) + (u.approvals || 0) });
      }
      return { items: [...groups.values()].sort((a, b) => b.conversations - a.conversations), total: groups.size };
    },
    listFilterValues: async (field: ValueField, find: string, f: Asked) => {
      const counts = new Map<string, number>();
      for (const r of keep(rows, f)) if (r[field] && (r[field] as string).toLowerCase().includes(find.toLowerCase())) counts.set(r[field] as string, (counts.get(r[field] as string) || 0) + 1);
      const items = [...counts].map(([value, count]) => ({ value, count })).sort((a, b) => b.count - a.count || (a.value < b.value ? -1 : 1));
      return { items: items.slice(0, f.limit || 8), total: items.length };
    },
  };
}
