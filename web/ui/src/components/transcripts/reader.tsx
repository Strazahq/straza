import * as React from "react";
import { ChevronDownIcon, ChevronUpIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { FetchError } from "@/components/error-state";
import { RecordSheet } from "@/components/record-sheet";
import { ExchangeView, type Stage } from "@/components/transcripts/reader-exchange";
import { ReaderHead } from "@/components/transcripts/reader-head";
import { BackLink, ReaderList } from "@/components/transcripts/reader-list";
import { type Row, ceRow } from "@/lib/audit-words";
import type { ReaderProps } from "@/lib/conversations";
import { type Spot, buildReader, hitsIn, spotOf } from "@/lib/reader-model";
import { useReading } from "@/lib/reader-read";
import { CALLS_ARE, INDEXING, NEXT, PREVIOUS, READING_CALLS, READING_CONVERSATION, SUBJECT_CONVERSATION, harnessName, hits, ofHits, userOf } from "@/lib/reader-words";
import { RELOAD_NOW } from "@/lib/role-words";
import { needsArea } from "@/lib/say";
import { adminAreas } from "@/lib/session";
import { useTimeZone } from "@/lib/timezone";
import { speaker } from "@/lib/transcript-words";

// NEAR is how close to its end, in pixels, the page reads the next turns.
const NEAR = 1200;

// Reader is one recorded conversation beside the list it was opened from.
// Its two columns scroll on their own, and a narrow window shows the
// conversation alone.
export function Reader(props: ReaderProps) {
  const { id, list, search, hit } = props;
  // The address can hold the id of a session. The row that is marked is the
  // one of the conversation.
  const [known, setKnown] = React.useState({ asked: "", id: "" });
  const onKnown = React.useCallback((conversation: string) => setKnown((k) => (k.asked === id && k.id === conversation ? k : { asked: id, id: conversation })), [id]);
  return (
    <div className="flex h-full min-h-0 flex-1" data-reader={id}>
      <ReaderList list={list} search={search} current={known.asked === id ? known.id : id} />
      <ConversationPane key={id + "/" + (hit ? hit.turn : "")} {...props} onKnown={onKnown} />
    </div>
  );
}

function ConversationPane({ id, search, hit, list, onKnown }: ReaderProps & { onKnown: (conversation: string) => void }) {
  const areas = adminAreas();
  const may = (area: string) => areas === null || !!areas[area];
  const audit = may("audit");
  const zone = useTimeZone();
  const { state, open: reading } = useReading(id, { audit, hit });
  const ready = state.kind === "ready" ? state : null;
  const detail = ready ? ready.detail : null;
  const c = detail || list.rows.find((r) => r.id === id) || null;

  const [sub, setSub] = React.useState("");
  const [folds, setFolds] = React.useState<ReadonlySet<string>>(new Set());
  const [current, setCurrent] = React.useState(hit ? hit.turn : "");
  const [record, setRecord] = React.useState<Row | null>(null);
  const pane = React.useRef<HTMLElement>(null);
  const title = React.useRef<HTMLHeadingElement>(null);

  const [turns, records, live, whole] = [ready?.turns, ready?.records, !!detail?.live, !!ready?.whole];
  // The day of a line depends on the zone the console shows.
  const model = React.useMemo(() => buildReader({ turns: turns || [], records: records || [], live, whole }), [turns, records, live, whole, zone]); // eslint-disable-line react-hooks/exhaustive-deps
  const spots = React.useMemo(() => hitsIn(model, search), [model, search]);
  const opened = sub ? model.subs.get(sub) || null : null;

  // ---- the scroll and the focus ----

  // from is the subagent that was opened and where the page stood then, and
  // moved the click that waits for its drawing: into a subagent, or back to
  // the row of one.
  const from = React.useRef({ key: "", top: 0 });
  const moved = React.useRef<{ to: "subagent" } | { to: "row"; key: string } | null>(null);
  const aim = React.useRef<Spot | null>(null);
  const goTo = React.useCallback((spot: Spot) => {
    aim.current = spot;
    setCurrent(spot.turn);
    setSub(spot.sub);
    if (spot.notes) setFolds((f) => (f.has(spot.exchange) ? f : new Set(f).add(spot.exchange)));
  }, []);
  const enter = (key: string) => {
    from.current = { key, top: pane.current ? pane.current.scrollTop : 0 };
    moved.current = { to: "subagent" };
    setSub(key);
  };
  const leave = () => {
    moved.current = { to: "row", key: sub };
    setSub("");
  };

  // The first turns are there: the title takes the focus, and the page
  // stands at the hit it was opened at.
  const first = React.useRef(true);
  const conversation = detail ? detail.id : "";
  React.useLayoutEffect(() => {
    if (!conversation || !first.current) return;
    first.current = false;
    onKnown(conversation);
    title.current?.focus({ preventScroll: true });
    const spot = hit && (spots.find((s) => s.turn === hit.turn) || spotOf(model, hit.turn));
    if (spot) goTo(spot);
  }, [conversation]); // eslint-disable-line react-hooks/exhaustive-deps

  React.useLayoutEffect(() => {
    const m = moved.current;
    const box = pane.current;
    moved.current = null;
    if (!m || !box) return;
    if (m.to === "subagent") {
      box.scrollTop = 0;
      title.current?.focus({ preventScroll: true });
      return;
    }
    const row = [...box.querySelectorAll<HTMLElement>("[data-sub]")].find((e) => e.dataset.sub === m.key);
    // A subagent that a hit opened has no place to go back to but its row.
    if (from.current.key === m.key) box.scrollTop = from.current.top; else row?.scrollIntoView({ block: "center" });
    row?.focus({ preventScroll: true });
  }, [sub]);

  React.useLayoutEffect(() => {
    const spot = aim.current;
    const box = pane.current;
    if (!spot || !box) return;
    const at = spot.notes ? "notes" : "turn";
    const turn = [...box.querySelectorAll<HTMLElement>("[data-" + at + "]")].find((e) => e.dataset[at] === spot.turn);
    if (!turn) return;
    aim.current = null;
    const mark = turn.querySelector("mark") || turn;
    const [r, v] = [mark.getBoundingClientRect(), box.getBoundingClientRect()];
    if (r.top < v.top + 40 || r.bottom > v.bottom - 80) mark.scrollIntoView({ block: turn === mark ? "start" : "center" });
  });

  // The next page is read when the end comes near, also when the turns so
  // far do not fill the pane.
  const near = () => { const b = pane.current; if (b && b.scrollHeight - b.scrollTop - b.clientHeight < NEAR) reading?.more(); };
  React.useEffect(near, [state, sub, reading]); // eslint-disable-line react-hooks/exhaustive-deps

  // Escape leaves the subagent, then the conversation. What has closed
  // something else already, such as a menu, has prevented the default.
  const escape = React.useRef<() => void>(() => undefined);
  React.useEffect(() => { escape.current = opened ? leave : list.onBack; });
  React.useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      if (e.target instanceof HTMLElement && e.target.closest("input, textarea, select, [role=dialog], [role=menu]")) return;
      e.preventDefault();
      escape.current();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  // ---- the search ----

  const at = spots.findIndex((s) => s.turn === current);
  const step = (d: 1 | -1) => goTo(spots[at < 0 ? (d > 0 ? 0 : spots.length - 1) : (at + d + spots.length) % spots.length]);

  const harness = harnessName(c?.harness) || speaker({ kind: "reply" }, "");
  const stage: Stage = {
    asker: opened ? harness : c ? userOf(c) : "",
    askerIsAgent: !opened && c?.kind === "agent",
    answerer: opened ? opened.name : harness,
    search, current, open: folds,
    onFold: (key) => setFolds((f) => { const next = new Set(f); if (!next.delete(key)) next.add(key); return next; }),
    onRecord: (r) => setRecord(ceRow(r)),
    onSub: enter,
    hitsOf: (key) => spots.filter((s) => s.sub === key).length,
  };

  return (
    <section ref={pane} onScroll={near} className="relative min-w-0 flex-1 overflow-y-auto bg-background" data-reader-pane>
      <div className="mx-auto w-[min(680px,100%-64px)] pt-7 pb-[140px]">
        {!opened && <BackLink label={list.title} onClick={list.onBack} className="-mt-2 mb-2.5 -ml-1.5 min-[900px]:hidden" />}
        <ReaderHead c={state.kind === "missing" ? null : c} detail={detail} turns={turns || []} sub={opened} onBack={leave} title={title} sessions={may("sessions")} audit={audit} all={() => (reading ? reading.all() : Promise.resolve([]))} />
        {ready && !audit && <p className="m-0 mt-2 text-dense text-muted-foreground" data-needs-area>{needsArea(CALLS_ARE, "audit")}</p>}
        {ready && audit && detail?.indexing && <p className="m-0 mt-2 text-dense text-muted-foreground" role="status" data-indexing>{INDEXING}</p>}
        {ready?.behind && <p className="m-0 mt-2 text-dense text-muted-foreground" role="status" data-behind>{READING_CALLS}</p>}
        {state.kind === "loading" && <p className="m-0 mt-9 text-dense text-muted-foreground" role="status">{READING_CONVERSATION}</p>}
        {state.kind === "missing" && <p className="m-0 text-dense text-text-2" role="status" data-reader-missing>{state.message}</p>}
        {(state.kind === "error" || !!ready?.problem) && (
          <div className="mt-6 flex flex-col items-start gap-3" data-reader-problem>
            <FetchError subject={SUBJECT_CONVERSATION} detail={state.kind === "error" ? state.message : ready!.problem} />
            <Button variant="outline" size="sm" onClick={() => reading?.retry()}>{RELOAD_NOW}</Button>
          </div>
        )}
        {(opened ? opened.exchanges : model.exchanges).map((e) => <ExchangeView key={e.key} e={e} stage={stage} />)}
        {ready && !whole && !ready.problem && <p className="m-0 mt-9 text-dense text-muted-foreground" role="status">{READING_CONVERSATION}</p>}
      </div>
      {spots.length > 0 && (
        <div role="group" className="sticky bottom-5 z-[4] -mt-9 mr-5 ml-auto flex h-9 w-max items-center gap-0.5 rounded-md border border-border bg-background pr-1 pl-3.5 text-caption text-text-2 tabular-nums shadow-[0_4px_16px_rgba(0,0,0,.24)] dark:bg-secondary" data-reader-find>
          <span className="mr-2" aria-live="polite">{at < 0 ? hits(spots.length) : ofHits(at, spots.length)}</span>
          <Button variant="ghost" size="icon-sm" className="size-7" aria-label={PREVIOUS} title={PREVIOUS} onClick={() => step(-1)}><ChevronUpIcon /></Button>
          <Button variant="ghost" size="icon-sm" className="size-7" aria-label={NEXT} title={NEXT} onClick={() => step(1)}><ChevronDownIcon /></Button>
        </div>
      )}
      {record && <RecordSheet row={record} open onOpenChange={(o) => { if (!o) setRecord(null); }} revoked={false} verified={false} />}
    </section>
  );
}
