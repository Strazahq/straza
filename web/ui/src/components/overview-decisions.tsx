import * as React from "react";
import { ArrowDownIcon, ArrowUpIcon } from "lucide-react";
import { Chip, OutcomeChip, Pill } from "@/components/chip";
import { Segmented } from "@/components/segmented";
import { Door, Panel, PanelNote } from "@/components/overview-parts";
import { type ChartKind, DecisionChart, countedBars, dayBuckets, dayMonth } from "@/components/overview-decision-chart";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import type { DecisionBucket, DecisionsBlock, StoppedRow } from "@/lib/api";
import {
  CATALOG_APART, COUNTING_CHIP, DECIDED_ALLOWED, DECIDED_APPROVAL, DECIDED_DENIED, DECIDED_PANEL, DECIDED_UNREAD, type DecisionWindow, LAST_HOUR_READING, LAST_HOUR_UNREAD, LAST_HOUR_UNSUPPORTED,
  NAMES_CUT, OPEN_AUDIT, STOPPED_COLUMN, STOPPED_TITLE, STOPPED_UNREAD, TOTAL_LABEL, WINDOWS, WINDOW_LABEL, WINDOW_WORD, beforeLine, countedUpTo, decidedHelp, decidedNone, nfmt,
  outcomeWord, reasonLine, seatLine, stoppedHelp, stoppedNone, stoppedRowLabel, toolWords,
} from "@/lib/config-words";
import { put } from "@/lib/handoff";
import { navigate } from "@/lib/router";
import { useTimeZone } from "@/lib/timezone";

// Shown is what the statistics panels show for the window on the switch:
// the block the server counted for it, or why there is none. why is
// reading while the window's first read is on its way, unread when that
// read failed or carried no block, denied when the role may not read the
// counts, and unsupported when this Straza does not count the window.
export type Shown = { win: DecisionWindow; block: DecisionsBlock | null; why: "" | "reading" | "unread" | "denied" | "unsupported" };

// WindowPill names the window a panel counts. A pill in a panel heading
// keeps its own weight, not the heading's.
export function WindowPill({ win }: { win: DecisionWindow }) {
  return <Pill data-window-pill className="font-normal">{WINDOW_WORD[win].label}</Pill>;
}

// NamesCut says an hour of the window held more names than the server
// counts, on a panel that lists names.
export function NamesCut({ block }: { block: DecisionsBlock | null }) {
  return block?.namesCut ? <Pill data-names-cut className="font-normal">{NAMES_CUT}</Pill> : null;
}

// countingThrough is the date older records are counted up to, which only
// the 7 and 30 day views show: null once every record is counted, and ""
// while the count has stored no position yet, which counts nothing.
const countingThrough = (shown: Shown): string | null => (shown.win === "7d" || shown.win === "30d") && shown.block?.counting ? shown.block.counting.through || "" : null;

// seriesOf is what the chart draws for the window: its bars, what a bar is,
// and how many bars from the oldest the server has counted.
function seriesOf(shown: Shown, zone: "utc" | "local"): { bars: DecisionBucket[]; kind: ChartKind; counted: number } {
  const b = shown.block;
  if (!b) return { bars: [], kind: "hour", counted: 0 };
  const kind: ChartKind = shown.win === "hour" ? "minute" : shown.win === "7d" ? "week" : shown.win === "30d" ? "day" : "hour";
  const bars = kind === "minute" ? b.minutes || [] : kind === "day" ? dayBuckets(b.buckets, zone) : b.buckets;
  const through = countingThrough(shown);
  return { bars, kind, counted: through === null ? bars.length : through ? countedBars(bars, b.buckets, through, kind, zone) : 0 };
}

// whyNot is the sentence the decisions panel prints in place of its chart.
function whyNot(shown: Shown): string {
  const hour = shown.win === "hour";
  switch (shown.why) {
    case "reading": return hour ? LAST_HOUR_READING : "";
    case "denied": return seatLine(DECIDED_PANEL, "config");
    case "unsupported": return hour ? LAST_HOUR_UNSUPPORTED : DECIDED_UNREAD;
    default: return hour ? LAST_HOUR_UNREAD : DECIDED_UNREAD;
  }
}

// BeforePill is the count of the period of the same length before, with an
// arrow that says which way the window went from it.
export function BeforePill({ now, before, win }: { now: number; before: number; win: DecisionWindow }) {
  const trend = now > before ? "up" : now < before ? "down" : "same";
  return <Pill data-before data-trend={trend} icon={trend === "up" ? ArrowUpIcon : trend === "down" ? ArrowDownIcon : undefined}>{beforeLine(before, win)}</Pill>;
}

// useFitted marks the totals row compact when its one line does not fit,
// so Tool list reads drops under the totals as one line.
function useFitted() {
  const ref = React.useRef<HTMLDivElement>(null);
  React.useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const fit = () => {
      delete el.dataset.compact;
      if (el.scrollWidth > el.clientWidth + 1) el.dataset.compact = "";
    };
    fit();
    const watch = new ResizeObserver(fit);
    watch.observe(el);
    return () => watch.disconnect();
  });
  return ref;
}

// Decisions keeps all three outcomes and the graph together. Catalog reads
// are no outcome: their sum sits apart from the totals and off the graph,
// and is left out when it is zero or the server sent none. The totals are
// the sums of the bars on screen. The switch in the header picks the window
// every statistics panel follows: the minutes of the last hour, the hours
// of the 24 hours and the 7 days, or the days of the 30 days in the zone
// the header shows.
export function Decisions({ shown, onWindow }: { shown: Shown; onWindow: (w: DecisionWindow) => void }) {
  const zone = useTimeZone();
  const fitted = useFitted();
  const { win, block } = shown;
  const { bars, kind, counted } = seriesOf(shown, zone);
  const drawn = bars.slice(0, counted);
  const totals = drawn.reduce((t, b) => ({ allowed: t.allowed + (b.allowed || 0), approval: t.approval + (b.approval || 0), denied: t.denied + (b.denied || 0), catalog: t.catalog + (b.catalog || 0) }), { allowed: 0, approval: 0, denied: 0, catalog: 0 });
  const through = countingThrough(shown);
  const before = block?.before;
  const lead = through === null ? undefined : <><Chip tone="unknown" data-counting className="font-normal">{COUNTING_CHIP}</Chip>{through && <Pill data-counted-to className="font-normal">{countedUpTo(dayMonth(Date.parse(through), zone))}</Pill>}</>;
  // A window is empty only when every bar is counted: while some are not,
  // the chart stands with them hatched.
  const none = !bars.length || (counted === bars.length && totals.allowed + totals.approval + totals.denied === 0);
  return <Panel name="decisions" title={DECIDED_PANEL} lead={lead} help={decidedHelp(win)} right={<Segmented label={WINDOW_LABEL} value={win} onChange={onWindow} options={WINDOWS.map((w) => ({ value: w, label: WINDOW_WORD[w].label }))} />}>
    {!block ? whyNot(shown) && <PanelNote>{whyNot(shown)}</PanelNote> : none ? <PanelNote>{decidedNone(win)}</PanelNote> : <div className="overview-decisions">
      {/* No total is claimed while no bar of the window is counted: before the count has stored a position, or while it has not reached the window. */}
      {(through === null || counted > 0) && <div ref={fitted} className="overview-decision-totals" data-decided-totals>
        {([
          [DECIDED_ALLOWED, TOTAL_LABEL.allowed, totals.allowed, "chart-allowed", before?.allowed],
          [DECIDED_DENIED, TOTAL_LABEL.denied, totals.denied, "chart-denied", before?.denied],
          [DECIDED_APPROVAL, TOTAL_LABEL.approval, totals.approval, "chart-approval", undefined],
        ] as const).map(([word, label, count, tone, then]) => <div key={word} data-total={word}>
          <b>{nfmt(count)}</b><span className="total-label"><i className={"chart-swatch " + tone} aria-hidden="true" />{label}</span>
          {then !== undefined && <BeforePill now={count} before={then} win={win} />}
        </div>)}
        {totals.catalog > 0 && <div data-total="catalog"><b>{nfmt(totals.catalog)}</b>{CATALOG_APART}</div>}
      </div>}
      <DecisionChart key={win} buckets={bars} kind={kind} zone={zone} counted={counted} />
      <div className="overview-decision-footer"><Door to="audit" label={OPEN_AUDIT} /></div>
    </div>}
  </Panel>;
}

// STOPPED_FLOOR is the stopped table's floor: a quarter of it, less the
// cell's padding, holds the widest outcome chip.
const STOPPED_FLOOR = "640px";

// Stopped lists each outcome with its newest reason behind View reason. The
// table keeps its heads in every state, and the sentence of an empty one
// sits in its body.
export function Stopped({ shown }: { shown: Shown }) {
  const { win, block, why } = shown;
  const [record, setRecord] = React.useState<StoppedRow | null>(null);
  const trigger = React.useRef<HTMLButtonElement | null>(null);
  const rows = block?.stopped || [];
  React.useEffect(() => { if (!block) setRecord(null); }, [block]);
  React.useEffect(() => setRecord(null), [win]);
  const openAudit = (seq: number) => { put("audit", { seq }); navigate("audit"); };
  const note = block ? stoppedNone(win) : why === "denied" ? seatLine(STOPPED_TITLE, "config") : why === "reading" ? "" : STOPPED_UNREAD;
  return <>
    <Panel name="stopped" title={STOPPED_TITLE} lead={<><WindowPill win={win} /><NamesCut block={block} /></>} help={stoppedHelp(win)} right={<Door to="audit" />} flush>
      <div className="overflow-x-auto">
        {/* The floor keeps the Outcome column wide enough for the needs approval chip, so a narrow window scrolls the table in its box. */}
        <table className="w-full table-fixed text-dense" style={{ minWidth: STOPPED_FLOOR }}><colgroup><col style={{ width: "37%" }} /><col style={{ width: "12%" }} /><col style={{ width: "25%" }} /><col style={{ width: "26%" }} /></colgroup>
          <thead><tr className="border-b border-border"><th className="text-left">{STOPPED_COLUMN.tool}</th><th className="text-right">{STOPPED_COLUMN.times}</th><th className="text-left">{STOPPED_COLUMN.outcome}</th><th className="text-left">Evidence</th></tr></thead>
          <tbody>{rows.length ? rows.map((r) => {
            const tool = toolWords(r.app, r.tool);
            return <tr key={tool + r.outcome} data-stopped={tool} className="border-b border-border last:border-b-0">
              <td className="font-mono text-caption">{tool}</td><td className="text-right tabular-nums">{nfmt(r.count)}</td>
              <td><OutcomeChip outcome={r.outcome} /></td>
              <td><Button variant="link" size="sm" className="overview-text-button" aria-label={stoppedRowLabel(tool)} onClick={(e) => { trigger.current = e.currentTarget; setRecord(r); }}>View reason</Button></td>
            </tr>;
          }) : <tr><td colSpan={4} className="overview-table-empty">{note && <PanelNote>{note}</PanelNote>}</td></tr>}</tbody>
        </table>
      </div>
    </Panel>
    <Sheet open={!!record} onOpenChange={(open) => { if (!open) setRecord(null); }}>
      <SheetContent className="overflow-y-auto" onCloseAutoFocus={(e) => { e.preventDefault(); trigger.current?.focus(); }}>
        <SheetHeader><SheetTitle>Tool decision evidence</SheetTitle><SheetDescription>{reasonLine(win)}</SheetDescription></SheetHeader>
        {record && <div className="overview-evidence"><h3 className="font-mono break-words">{toolWords(record.app, record.tool)}</h3><dl><dt>Outcome</dt><dd>{outcomeWord(record.outcome)}</dd><dt>{STOPPED_COLUMN.times}</dt><dd>{nfmt(record.count)}</dd></dl><pre>{record.reason}</pre><Button variant="outline" onClick={() => openAudit(record.seq)}>Open in Audit</Button></div>}
      </SheetContent>
    </Sheet>
  </>;
}
