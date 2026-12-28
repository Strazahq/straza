// The reading of one recorded conversation: its head, its turns by the page
// and the audit records of the calls between them, and, while it is live,
// its end again and again.
import * as React from "react";
import type { ApiError, AuditRow } from "./api";
import { type ConversationDetail, type Hit, type Turn, conversationCalls, conversationTurns, getConversation } from "./conversations";
import { SUBJECT_CALLS, SUBJECT_CONVERSATION } from "./reader-words";
import { readFailed } from "./say";

// TURN_PAGE is how many turns one read asks for, and LIVE_MS how often a
// live conversation is read again.
const TURN_PAGE = 100;
export const LIVE_MS = 10000;
// ENDED is how often one that ended is still read again, because strazad
// files its last calls some seconds after they were made.
export const ENDED = 6;
// SLOW_MS is how long the text of a page waits for its calls. As a rule both
// show at once, so nothing moves while it is read.
const SLOW_MS = 1000;

// Reading is what the reader shows. whole says that no later page is left,
// behind that the calls of the last page are still being read, and problem
// is the sentence of a read that failed after the first one.
export type Reading =
  | { kind: "loading" }
  | { kind: "missing"; message: string }
  | { kind: "error"; message: string }
  | { kind: "ready"; detail: ConversationDetail; turns: Turn[]; records: AuditRow[]; whole: boolean; behind: boolean; problem: string };

// OpenReading is a reading under way. more reads the next page, retry what
// failed, tick a live conversation's end and the calls that are missing,
// and all answers every turn without showing one that is not shown yet.
export type OpenReading = { more: () => void; retry: () => void; tick: () => void; all: () => Promise<Turn[]>; close: () => void };

type Options = { audit: boolean; hit: Pick<Hit, "turn" | "at"> | null };
type Range = { from?: string; to?: string; after?: number };

const later = (iso: string | undefined, than: string) => !!iso && Date.parse(iso) > Date.parse(than);

// mergeTurns adds the turns that are new, or whose text was found or lost
// since, and answers the same list when none is.
function mergeTurns(have: Turn[], read: Turn[]): Turn[] {
  const at = new Map(have.map((t, i) => [t.id, i]));
  const changed = read.filter((t) => { const i = at.get(t.id); return i === undefined || have[i].body_missing !== t.body_missing || have[i].content !== t.content; });
  if (changed.length === 0) return have;
  const out = [...have];
  for (const t of changed) { const i = at.get(t.id); if (i === undefined) out.push(t); else out[i] = t; }
  return out;
}

function mergeRecords(have: AuditRow[], read: AuditRow[]): AuditRow[] {
  const seqs = new Set(have.map((r) => r.seq));
  const added = read.filter((r) => !seqs.has(r.seq));
  return added.length ? [...have, ...added].sort((a, b) => a.seq - b.seq) : have;
}

// openReading reads the conversation of id and hands every new state to
// emit. The reads run one after another, and nothing is emitted once it is
// closed, so an answer for another conversation is dropped.
export function openReading(id: string, { audit, hit }: Options, emit: (s: Reading) => void): OpenReading {
  let closed = false;
  let detail: ConversationDetail | null = null;
  let turns: Turn[] = [];
  let records: AuditRow[] = [];
  // next is the cursor of the next page, null when there is none, and from
  // the time its calls begin at. last is the cursor of the page before it.
  let next: string | null = "";
  let from: string | undefined;
  let last = "";
  // floor is the newest record that was known when the calls were last read
  // up to the end. A live read asks for what was recorded after it, whatever
  // the time of the call, because a client sends its records in batches and
  // a call can arrive after the turn that followed it.
  let floor: number | undefined;
  const newest = () => (records.length ? records[records.length - 1].seq : floor);
  // gaps are the times whose calls could not be read, and lost is the
  // sentence that says so, "" when none is missing.
  let gaps: Range[] = [];
  let lost = "";
  // rest is how often a conversation that ended is still read again, and
  // ticking says that such a read, or that of a live one, is under way.
  let rest = 0;
  let ticking = false;
  let shown: Extract<Reading, { kind: "ready" }> | null = null;
  let loading = false;
  // stuck says that the last read of turns failed. No scroll repeats it. The
  // next one is the person's, or that of a live conversation.
  let stuck = false;
  let queue: Promise<void> = Promise.resolve();

  const show = (problem: string, behind = false) => {
    if (closed || !detail) return;
    const whole = next === null;
    if (shown && shown.turns === turns && shown.records === records && shown.whole === whole && shown.behind === behind && shown.problem === problem && JSON.stringify(shown.detail) === JSON.stringify(detail)) return;
    shown = { kind: "ready", detail, turns, records, whole, behind, problem };
    emit(shown);
  };

  // run adds a read to the queue. A failure before the first page is the
  // whole answer, and one after it leaves what is shown.
  const run = (job: () => Promise<void>) => {
    queue = queue.then(async () => {
      if (closed) return;
      try {
        await job();
        stuck = false;
        show(lost);
      } catch (e) {
        const err = e as ApiError;
        if (closed || err.status === 401) return;
        if (err.status === 404) { emit({ kind: "missing", message: err.message }); return; }
        const message = readFailed(SUBJECT_CONVERSATION, err);
        stuck = true;
        if (turns.length) show(message); else emit({ kind: "error", message });
      }
    });
  };

  // calls reads the records of a span of time and answers whether it could.
  // A failure is no end of the job, since the text is worth reading without
  // them.
  const calls = async (range: Range): Promise<boolean> => {
    if (!audit) return true;
    const same = (g: Range) => g.from === range.from && g.to === range.to && g.after === range.after;
    try {
      records = mergeRecords(records, await conversationCalls(detail!.id, range.from, range.to, range.after));
    } catch (e) {
      if ((e as ApiError).status === 401) throw e;
      if (!gaps.some(same)) gaps.push(range);
      lost = readFailed(SUBJECT_CALLS, e as ApiError);
      return false;
    }
    gaps = gaps.filter((g) => !same(g));
    if (!gaps.length) lost = "";
    return true;
  };

  // there says that the turns read so far hold the hit that the reader opens
  // at, or passed its time.
  const there = () => !hit || next === null || turns.some((t) => t.id === hit.turn) || later(from, hit.at);

  const nextTurns = async () => {
    const cursor = next || "";
    const read = await conversationTurns(detail!.id, { limit: TURN_PAGE, cursor: cursor || undefined });
    if (closed) return;
    turns = mergeTurns(turns, read.items || []);
    last = cursor;
    next = read.next_cursor || null;
    from = read.until;
  };

  // page reads the next turns, on to the hit that the reader opens at, and
  // then the calls between them. When a later one of these reads fails, the
  // turns before it stay, with their calls.
  const page = async () => {
    if (next === null) return;
    const before = { turns, last, next, from };
    let failed: unknown = null;
    try {
      do await nextTurns(); while (!closed && !there());
    } catch (e) {
      if (next === before.next) throw e;
      failed = e;
    }
    if (closed) return;
    const slow = setTimeout(() => show(lost, true), SLOW_MS);
    try {
      await calls({ from: before.from, to: from });
    } catch (e) {
      // The sign-in ended, so these turns are read again with their calls.
      ({ turns, last, next, from } = before);
      throw e;
    } finally {
      clearTimeout(slow);
    }
    if (failed) throw failed;
  };

  const first = async () => {
    const read = await getConversation(id);
    if (closed) return;
    detail = read;
    await page();
    floor = newest();
  };

  // fill reads the missing calls again and stops at the first failure, since
  // a read that hangs takes ten seconds and the next page waits behind it.
  const fill = async () => { for (const g of [...gaps]) if (!(await calls(g))) return; };

  const end = async () => {
    const read = await getConversation(detail!.id);
    if (closed) return;
    // The calls of a session that joined since can be older than floor.
    if (read.sessions.some((s) => !detail!.sessions.some((o) => o.id === s.id))) floor = undefined;
    detail = read;
    await fill();
    if (next !== null) return;
    const again = await conversationTurns(read.id, { limit: TURN_PAGE, cursor: last || undefined });
    if ((await calls({ to: again.until, after: floor })) && !again.until) floor = newest();
    turns = mergeTurns(turns, again.items || []);
    next = again.next_cursor || null;
    from = again.until;
  };

  run(first);
  return {
    more: () => {
      if (loading || stuck || !shown || next === null) return;
      loading = true;
      run(async () => { try { await page(); } finally { loading = false; } });
    },
    retry: () => {
      if (!shown) { emit({ kind: "loading" }); run(first); return; }
      run(async () => {
        const unread = stuck;
        await fill();
        if (unread) await (next === null ? end() : page());
      });
    },
    tick: () => {
      if (!shown || ticking) return;
      if (shown.detail.live) rest = ENDED; else if (rest > 0 && shown.whole) rest--; else return;
      ticking = true;
      run(async () => { try { await end(); } finally { ticking = false; } });
    },
    all: async () => {
      let out = turns;
      for (let cursor = next; cursor !== null;) {
        const read = await conversationTurns(detail!.id, { limit: TURN_PAGE, cursor: cursor || undefined });
        out = mergeTurns(out, read.items || []);
        cursor = read.next_cursor || null;
      }
      return out;
    },
    close: () => { closed = true; },
  };
}

// useReading is the reading of a conversation for as long as its reader is
// on the page. A live one is read again every ten seconds while the tab is
// seen.
export function useReading(id: string, options: Options): { state: Reading; open: OpenReading | null } {
  const [state, setState] = React.useState<Reading>({ kind: "loading" });
  const [open, setOpen] = React.useState<OpenReading | null>(null);
  React.useEffect(() => {
    setState({ kind: "loading" });
    const reading = openReading(id, options, setState);
    setOpen(reading);
    const timer = setInterval(() => { if (document.visibilityState !== "hidden") reading.tick(); }, LIVE_MS);
    return () => { reading.close(); clearInterval(timer); };
  }, [id, options.audit, options.hit?.turn]); // eslint-disable-line react-hooks/exhaustive-deps
  return { state, open };
}
