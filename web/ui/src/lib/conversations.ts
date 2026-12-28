// The recorded conversations as the server lists and reads them (openapi
// 0.212.0): the rows of the Transcripts lists, one conversation with its
// sessions, its turns by the page, and the audit records of its calls.
import { type AuditRow, type Page, type TurnRow, get, query, request } from "./api";

// Had narrows a list to what has a live session, a denied call or a call
// that needed approval. "" keeps all.
export type Had = "" | "live" | "denied" | "approval";

// ConversationFilter is the filter every list route takes. since is an
// RFC3339 time, sponsor a username, and none, which is sponsor, swarm or
// both with a comma between, asks for the agents and services that have
// no sponsor or no swarm.
export type ConversationFilter = {
  since?: string;
  user?: string;
  kind?: string;
  sponsor?: string;
  swarm?: string;
  none?: string;
  harness?: string;
  host?: string;
  folder?: string;
  had?: Had;
};

// HadCounts says how many rows each value of Had would leave under the
// other filters. denied and approval are absent without the audit right.
export type HadCounts = { all: number; live: number; denied?: number; approval?: number };

// Hit is the newest turn of a conversation that holds the searched text.
// text is one line around the match, and turn the id the reader opens at.
export type Hit = { turn: string; at: string; kind: string; agent_type?: string; agent_id?: string; text: string };

// Conversation is one row. host and folder are absent without the sessions
// right, and calls, denied and approvals without the audit right.
export type Conversation = {
  id: string;
  user_id: string;
  username?: string;
  kind?: string;
  harness?: string;
  host?: string;
  folder?: string;
  question?: string;
  preview?: string;
  first_at: string;
  last_at: string;
  live?: boolean;
  calls?: number;
  denied?: number;
  approvals?: number;
  hit?: Hit;
};

// ConversationUser is one agent or person with what they did in the asked
// days. latest is the question of their newest conversation.
export type ConversationUser = {
  user_id: string;
  username?: string;
  kind?: string;
  sponsor?: string;
  swarm?: string;
  host?: string;
  hosts?: number;
  latest?: string;
  conversations: number;
  denied?: number;
  approvals?: number;
  last_at: string;
  live?: boolean;
};

// ConversationGroup is one sponsor or swarm. name is empty for the users
// that have none, and kind then says which users they are.
export type ConversationGroup = { name: string; kind?: string; users: number; live: number; conversations: number; denied?: number; approvals?: number };

// ConversationDetail is one conversation with its sessions, oldest first.
export type ConversationDetail = Conversation & {
  sponsor?: string;
  swarm?: string;
  sessions: { id: string; first_at: string; last_at: string; turns: number }[];
  indexing?: boolean;
};

// Turn is a recorded turn with its own id and its session's.
export type Turn = TurnRow & { id: string; session_id: string; agent_id?: string; answer_at?: number };

// Listed is what every list answers beside its rows. counts comes with the
// first page of a list that is not searched, and indexing says that the
// counts of calls can still grow.
export type Listed<T> = Page<T> & { counts?: HadCounts; indexing?: boolean };

export type ValueField = "sponsor" | "swarm" | "harness" | "host" | "folder";
export type UserSort = "last" | "name" | "sponsor" | "conversations" | "denied" | "approvals";
type Paged = { limit?: number; cursor?: string; order?: "asc" | "desc" };

const BASE = "/v1/admin/conversations";
const enc = encodeURIComponent;

// SEARCH_TIMEOUT_MS bounds a search by text, which reads every turn of the
// asked days.
const SEARCH_TIMEOUT_MS = 60000;

export const listRecorded = (f: ConversationFilter & Paged & { q?: string; hash?: string }) =>
  request<Listed<Conversation>>("GET", BASE + "?" + query(f), undefined, f.q ? { timeoutMs: SEARCH_TIMEOUT_MS } : {});
export const listRecordedUsers = (f: ConversationFilter & Paged & { name?: string; sort?: UserSort }) =>
  get<Listed<ConversationUser> & { conversations?: number }>(BASE + "/users?" + query(f));
export const listRecordedGroups = (by: "sponsor" | "swarm", f: ConversationFilter & { name?: string }) =>
  get<{ items: ConversationGroup[]; total: number }>(BASE + "/groups?" + query({ by, ...f }));
export const listFilterValues = (field: ValueField, find: string, f: ConversationFilter & { limit?: number }) =>
  get<{ items: { value: string; count: number }[]; total: number }>(BASE + "/values?" + query({ field, find, ...f }));
// getConversation takes a conversation's id or the id of any session of it.
export const getConversation = (id: string) => get<ConversationDetail>(BASE + "/" + enc(id));
export const conversationTurns = (id: string, page: { limit?: number; cursor?: string }) =>
  get<Page<Turn> & { until?: string }>(BASE + "/" + enc(id) + "/turns?" + query(page));

// CALL_PAGE is the most records one read of the audit log answers.
export const CALL_PAGE = 1000;

// conversationCalls reads the audit records of the calls made from <= time
// < to and recorded after the record after, and walks the pages until the
// server has no more.
export async function conversationCalls(id: string, from?: string, to?: string, after?: number): Promise<AuditRow[]> {
  const out: AuditRow[] = [];
  for (;;) {
    let cut = false;
    const rows = await request<AuditRow[]>("GET", "/v1/admin/audit?" + query({ conversation: id, from, to, after, limit: CALL_PAGE }), undefined, {
      headers: (h) => { cut = !!h && typeof h.get === "function" && h.get("X-Straza-Page-Cut") === "true"; },
    });
    out.push(...rows);
    if (rows.length === 0 || (rows.length < CALL_PAGE && !cut)) return out;
    after = rows[rows.length - 1].seq;
  }
}

// ReaderList is the left column of the reader: the rows of the list it was
// opened from. title is the way back, such as the agent's name, tags are
// the filters that hold, and total is null while it is not known.
export type ReaderList = {
  title: string;
  tags: string[];
  rows: Conversation[];
  total: number | null;
  more: boolean;
  busy: boolean;
  onMore: () => void;
  onBack: () => void;
  onOpen: (c: Conversation) => void;
};

// ReaderProps is what the Transcripts screen hands the reader. id is the id
// in the address, search the searched text that is marked in the turns, and
// hit the turn to open at, null when the reader was not opened from a search.
export type ReaderProps = { id: string; search: string; hit: Hit | null; list: ReaderList };
