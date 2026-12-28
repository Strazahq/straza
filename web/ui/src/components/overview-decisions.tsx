import * as React from "react";
import { ArrowDownIcon, ArrowUpIcon, CheckIcon } from "lucide-react";
import { Chip, OutcomeChip, Pill } from "@/components/chip";
import { Segmented } from "@/components/segmented";
import { Door, Panel, PanelNote } from "@/components/overview-parts";
import { type ChartKind, DecisionChart, countedBars, dayBuckets, dayMonth } from "@/components/overview-decision-chart";
import { OwnDays } from "@/components/overview-own-days";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import type { ApprovedRow, DecisionBucket, DecisionsBlock, StoppedRow } from "@/lib/api";
import { FACT_DECIDED_BY, NONE_GIVEN, PHASE_WORD, THEIR_REASON, phaseTone } from "@/lib/approval-words";
import {
  CATALOG_APART, COUNTING_CHIP, DECIDED_ALLOWED, DECIDED_APPROVAL, DECIDED_DENIED, DECIDED_PANEL, DECIDED_UNREAD, type DecisionWindow, LAST_HOUR_READING, LAST_HOUR_UNREAD, LAST_HOUR_UNSUPPORTED,
  NAMES_CUT, OPEN_AUDIT, OTHER_TOOLS, OWN_PERIOD, STOPPED_COLUMN, STOPPED_TITLE, STOPPED_UNREAD, TOTAL_LABEL, WINDOWS, WINDOW_LABEL, WINDOW_WORD, beforeLine, countedUpTo, decidedHelp, decidedNone,
  hourly, nfmt, outcomeWord, reasonLine, seatLine, stoppedHelp, stoppedNone, stoppedRowLabel, toolWords, windowWord,
} from "@/lib/config-words";
import { type FixedWindow, isOwn, lastDays, ownLength } from "@/lib/own-period";
import { put } from "@/lib/handoff";
import { navigate } from "@/lib/router";
import { useTimeZone } from "@/lib/timezone";
import { absTime, agoWord } from "@/lib/words";

// Shown is what the statistics panels show for the window on the switch:
// the block the server counted for it, or why there is none. why is
// reading while the window's first read is on its way, unread when that
// read failed or carried no block, denied when the role may not read the
// counts, and unsupported when this Straza does not count the window.
export type Shown = { win: DecisionWindow; block: DecisionsBlock | null; why: "" | "reading" | "unread" | "denied" | "unsupported" };

// WindowPill names the window a panel counts. A pill in a panel heading
// keeps its own weight, not the heading's.
export function WindowPill({ win }: { win: DecisionWindow }) {
  return <Pill data-window-pill className="font-normal">{windowWord(win).label}</Pill>;
}

// NamesCut says an hour of the window held more names than the server
// counts, on a panel that lists names.
export function NamesCut({ block }: { block: DecisionsBlock | null }) {
  return block?.namesCut ? <Pill data-names-cut className="font-normal">{NAMES_CUT}</Pill> : null;
}

// countingThrough is the date older records are counted up to, which only
// the 7 and 30 day views and a period of the reader's own show: null once
// every record is counted, and "" while the count has stored no position
// yet, which counts nothing.
const countingThrough = (shown: Shown): string | null => shown.win !== "hour" && shown.win !== "day" && shown.block?.counting ? shown.block.counting.through || "" : null;

// kindOf is what one bar of the window is. A period of the reader's own
// draws hours up to 7 days and days above, and one day alone has the clock
// under its hours as the 24 hours do.
function kindOf(win: DecisionWindow): ChartKind {
  if (isOwn(win)) return ownLength(win) === 1 ? "hour" : hourly(win) ? "week" : "day";
  return win === "hour" ? "minute" : win === "7d" ? "week" : win === "30d" ? "day" : "hour";
}

// seriesOf is what the chart draws for the window: its bars, what a bar is,
// and how many bars from the oldest the server has counted.
function seriesOf(shown: Shown, zone: "utc" | "local"): { bars: DecisionBucket[]; kind: ChartKind; counted: number } {
  const b = shown.block;
  if (!b) return { bars: [], kind: "hour", counted: 0 };
  const kind = kindOf(shown.win);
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
// of the 24 hours and the 7 days, the days of the 30 days in the zone the
// header shows, or a period of the reader's own, whose days stand in two
// fields above the totals.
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
  return <Panel name="decisions" title={DECIDED_PANEL} lead={lead} help={decidedHelp(win)} right={<Segmented<FixedWindow | "own"> label={WINDOW_LABEL} className="max-sm:[&>button]:px-2" value={isOwn(win) ? "own" : win} options={[...WINDOWS.map((w) => ({ value: w, label: WINDOW_WORD[w].label })), { value: "own", label: OWN_PERIOD }]}
    onChange={(w) => { if (w !== "own") onWindow(w); else if (!isOwn(win)) onWindow(lastDays(7, zone)); }} />}>
    {isOwn(win) && <OwnDays win={win} onWindow={onWindow} />}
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
      <DecisionChart key={win} buckets={bars} kind={kind} zone={zone} counted={counted} own={isOwn(win)} />
      <div className="overview-decision-footer"><Door to="audit" label={OPEN_AUDIT} /></div>
    </div>}
  </Panel>;
}

// Listed is a row of the stopped table: a tool with its denied calls, with
// those that wait, or with its approved requests, whose row names the
// newest approval.
type Listed = StoppedRow | (ApprovedRow & { outcome: "approved" });

// ApprovedChip has the check of the allowed chip, since the chips beside it
// in the Outcome column have an icon each.
const ApprovedChip = () => <Chip tone={phaseTone("approved")} icon={CheckIcon} data-outcome="approved">{PHASE_WORD.approved}</Chip>;

// Evidence is the sheet's facts of one row: the newest reason of a stopped
// one, and who approved the newest request of an approved one, when and
// with which reason, as the request's own dialog says it. Without the time
// this reader may not read the reason either, so its line is left out.
function Evidence({ row }: { row: Listed }) {
  const approved = row.outcome === "approved" ? row : null;
  return <>
    <h3 className="font-mono break-words">{toolWords(row.app, row.tool)}</h3>
    <dl>
      <dt>Outcome</dt><dd>{approved ? PHASE_WORD.approved : outcomeWord(row.outcome)}</dd><dt>{STOPPED_COLUMN.times}</dt><dd>{nfmt(row.count)}</dd>
      {approved && <><dt>{FACT_DECIDED_BY}</dt><dd data-approved-by>{approved.by || NONE_GIVEN}{approved.at && <span className="text-muted-foreground">{" · "}<span className="inline-block">{absTime(approved.at) + " · "}<span className="whitespace-nowrap">{agoWord(approved.at)}</span></span></span>}</dd>
        {approved.at && <><dt>{THEIR_REASON}</dt><dd data-approved-reason>{approved.reason ? "“" + approved.reason + "”" : NONE_GIVEN}</dd></>}</>}
    </dl>
    {!approved && <pre>{row.reason}</pre>}
  </>;
}

// Stopped lists each outcome with its newest reason behind View reason: the
// tools with denied and waiting calls first, then those with approved
// requests, which have places of their own. The other tools of the approved
// ones share the last row, so the approved rows add up to the count beside
// them. The table keeps its heads in every state, and the sentence of an
// empty one sits in its body.
export function Stopped({ shown }: { shown: Shown }) {
  const { win, block, why } = shown;
  const [record, setRecord] = React.useState<Listed | null>(null);
  const trigger = React.useRef<HTMLButtonElement | null>(null);
  const rows: Listed[] = [...(block?.stopped || []), ...(block?.approved || []).map((r) => ({ ...r, outcome: "approved" as const }))];
  const other = block?.approvedOther || 0;
  React.useEffect(() => { if (!block) setRecord(null); }, [block]);
  React.useEffect(() => setRecord(null), [win]);
  const openAudit = (seq: number) => { put("audit", { seq }); navigate("audit"); };
  const note = block ? stoppedNone(win) : why === "denied" ? seatLine(STOPPED_TITLE, "config") : why === "reading" ? "" : STOPPED_UNREAD;
  return <>
    <Panel name="stopped" title={STOPPED_TITLE} lead={<><WindowPill win={win} /><NamesCut block={block} /></>} help={stoppedHelp(win)} right={<Door to="audit" />} flush>
      {/* A panel too narrow for the four columns draws each row in two lines, in overview.css. */}
      <table className="w-full table-fixed text-dense"><colgroup><col style={{ width: "37%" }} /><col style={{ width: "12%" }} /><col style={{ width: "25%" }} /><col style={{ width: "26%" }} /></colgroup>
        <thead><tr className="border-b border-border"><th className="text-left">{STOPPED_COLUMN.tool}</th><th className="text-right">{STOPPED_COLUMN.times}</th><th className="text-left">{STOPPED_COLUMN.outcome}</th><th className="text-left">Evidence</th></tr></thead>
        <tbody>{rows.length || other ? <>{rows.map((r) => {
          const tool = toolWords(r.app, r.tool);
          return <tr key={tool + r.outcome} data-stopped={tool} className="border-b border-border last:border-b-0">
            <td className="font-mono text-caption">{tool}</td><td className="text-right tabular-nums">{nfmt(r.count)}</td>
            <td>{r.outcome === "approved" ? <ApprovedChip /> : <OutcomeChip outcome={r.outcome} />}</td>
            <td><Button variant="link" size="sm" className="overview-text-button" aria-label={stoppedRowLabel(tool)} onClick={(e) => { trigger.current = e.currentTarget; setRecord(r); }}>View reason</Button></td>
          </tr>;
        })}{other > 0 && <tr data-stopped-other className="border-b border-border last:border-b-0"><td className="text-muted-foreground">{OTHER_TOOLS}</td><td className="text-right tabular-nums">{nfmt(other)}</td><td><ApprovedChip /></td><td /></tr>}</> : <tr><td colSpan={4} className="overview-table-empty">{note && <PanelNote>{note}</PanelNote>}</td></tr>}</tbody>
      </table>
    </Panel>
    <Sheet open={!!record} onOpenChange={(open) => { if (!open) setRecord(null); }}>
      <SheetContent className="overflow-y-auto" onCloseAutoFocus={(e) => { e.preventDefault(); trigger.current?.focus(); }}>
        <SheetHeader><SheetTitle>Tool decision evidence</SheetTitle><SheetDescription>{reasonLine(win)}</SheetDescription></SheetHeader>
        {record && <div className="overview-evidence"><Evidence row={record} /><Button variant="outline" onClick={() => openAudit(record.seq)}>Open in Audit</Button></div>}
      </SheetContent>
    </Sheet>
  </>;
}
