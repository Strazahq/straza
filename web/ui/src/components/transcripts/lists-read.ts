import * as React from "react";
import type { ApiError } from "@/lib/api";
import type { HadCounts } from "@/lib/conversations";
import { readFailed } from "@/lib/say";

// Answer is one page of a list. counts comes with a first page.
export type Answer<R> = { rows: R[]; next: string; counts?: HadCounts; total?: number; indexing?: boolean };

// Ask is one question to strazad. key names it, and two asks with one key
// are the same question. since works out the start of the days, once for
// each read from the start. Every page after it repeats that time, because
// strazad refuses a cursor when any filter changed, and since is one.
export type Ask<R> = {
  key: string;
  subject: string;
  id: (row: R) => string;
  since: () => string;
  read: (since: string, cursor: string) => Promise<Answer<R>>;
};

export type Loaded<R> = Answer<R> & { key: string; since: string; at: Date };

// Slot is one list as it stands: the rows of the last answer, whether a read
// runs, and the sentence of the last read when it failed. The rows stay
// through a failed read and until the answer of a newer question is there.
export type Slot<R> = { loaded: Loaded<R> | null; busy: "" | "first" | "more"; problem: string | null };
const EMPTY: Slot<never> = { loaded: null, busy: "", problem: null };

// useSlots keeps lists by name and reads the one that is shown. A list whose
// question did not change is shown again as it was left, without a read. An
// answer counts only while its question is the newest one of its list.
export function useSlots<R>(name: string, ask: Ask<R> | null) {
  const [slots, setSlots] = React.useState<Record<string, Slot<R>>>({});
  const asked = React.useRef<Record<string, { key: string; turn: number; since: string }>>({});
  const slot: Slot<R> = slots[name] || EMPTY;

  // onScreen is the question of the list that is shown, null once the person
  // has left it for another list or another screen.
  const onScreen = React.useRef<string | null>(null);
  const place = ask && name + " " + ask.key;
  React.useEffect(() => {
    onScreen.current = place;
    return () => { onScreen.current = null; };
  }, [place]);

  const read = (more: boolean) => {
    const before = more ? slot.loaded : null;
    if (!ask || (more && (!before?.next || before.key !== ask.key || slot.busy))) return;
    const turn = (asked.current[name]?.turn || 0) + 1;
    const since = before ? before.since : ask.since();
    asked.current[name] = { key: ask.key, turn, since };
    const newest = () => asked.current[name].turn === turn;
    const put = (change: (s: Slot<R>) => Slot<R>) => {
      if (newest()) setSlots((all) => ({ ...all, [name]: change(all[name] || EMPTY) }));
    };
    // stop ends a read without rows. The rows that stand stay, and the next
    // Load more goes on at the cursor this one came to.
    const stop = (cursor: string, problem: string | null) =>
      put((s) => ({ loaded: more && s.loaded ? { ...s.loaded, next: cursor } : s.loaded, busy: "", problem: problem ?? s.problem }));
    const have = new Set(before?.rows.map(ask.id));
    // reached is the cursor the read has come to.
    let reached = before ? before.next : "";

    // A search answers after some seconds with what it found so far, so a
    // page can hold no row that is new and still name a next one. The read
    // then goes on until a row comes or no page is left, and only as long as
    // the person waits for it.
    const next = async (cursor: string): Promise<void> => {
      const a = await ask.read(since, cursor);
      if (!newest()) return;
      const fresh = a.rows.filter((r) => !have.has(ask.id(r)));
      if (fresh.length || !a.next) {
        const first = before || a;
        const rows = [...(before?.rows || []), ...fresh];
        put(() => ({ loaded: { rows, next: a.next, counts: first.counts, total: first.total, indexing: a.indexing, key: ask.key, since, at: new Date() }, busy: "", problem: null }));
        return;
      }
      reached = a.next;
      if (onScreen.current === place) return next(a.next);
      stop(a.next, null);
      // A first page that was left is read from the start when it is shown.
      if (!more) asked.current[name] = { key: "", turn: turn + 1, since: "" };
    };
    put((s) => ({ ...s, busy: more ? "more" : "first" }));
    next(reached).catch((e: ApiError) => stop(reached, e.status === 401 ? null : readFailed(ask.subject, e)));
  };

  React.useEffect(() => {
    if (ask && asked.current[name]?.key !== ask.key) read(false);
  }, [name, ask?.key]); // eslint-disable-line react-hooks/exhaustive-deps

  // forget drops a list, so that it is read again when it is shown next.
  const forget = (other: string) => {
    const was = asked.current[other];
    if (was) asked.current[other] = { key: "", turn: was.turn + 1, since: "" };
    setSlots((all) => ({ ...all, [other]: EMPTY }));
  };
  // since is the start of the days that the shown list was asked with. What is
  // counted beside a list is asked with the same one.
  const since = () => (ask && asked.current[name]?.key === ask.key ? asked.current[name].since : ask ? ask.since() : "");
  return { slot, reload: () => read(false), more: () => read(true), forget, since };
}

// NARROW is the window in which the tables leave a column out, because the
// text in the column that takes the rest would get too short.
const NARROW = "(max-width: 1420px)";

export function useNarrow(): boolean {
  const [narrow, setNarrow] = React.useState(() => window.matchMedia(NARROW).matches);
  React.useEffect(() => {
    const mq = window.matchMedia(NARROW);
    const on = () => setNarrow(mq.matches);
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, []);
  return narrow;
}
