import * as React from "react";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Door } from "@/components/overview-parts";
import type { DecisionBucket } from "@/lib/api";
import { DAY_TITLE, DECIDED_ALT, HOUR_TITLE, MINUTES_ALT, MINUTE_TITLE, OPEN_AUDIT, PER_BUCKET, SO_FAR, TOTAL_LABEL, UNKNOWN_HOUR, ZONE_WORD, barTitle, bucketTitle, hourSpan, nfmt } from "@/lib/config-words";
import type { Zone } from "@/lib/timezone";
import { MONTHS } from "@/lib/words";

// The two bucket lengths the chart draws, in milliseconds.
export const HOUR_MS = 3600000;
export const MINUTE_MS = 60000;

// ChartKind is what one bar is: a minute of the hour, an hour of the 24
// hours or of one day, an hour of up to 7 days, or a day of a longer period.
export type ChartKind = "minute" | "hour" | "week" | "day";

// decisionHour prints a bucket boundary in UTC, including a midnight
// rollover. offset counts buckets of step milliseconds.
export function decisionHour(iso: string, offset = 0, step = HOUR_MS): string {
  const time = Date.parse(iso);
  return Number.isFinite(time) ? new Date(time + offset * step).toISOString().slice(11, 16) : UNKNOWN_HOUR;
}

// chartCeiling rounds the largest stack up to a readable integer scale.
export function chartCeiling(max: number): number {
  if (max <= 2) return 2;
  const scale = 10 ** Math.floor(Math.log10(max));
  return ([1, 2, 5, 10].find((step) => step * scale >= max) || 10) * scale;
}

const axisNumber = (n: number) => new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 }).format(n);

// dayStart is the midnight that starts the day of t in zone.
export function dayStart(t: number, zone: Zone): number {
  const d = new Date(t);
  return zone === "utc" ? Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate()) : new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

// dayMonth prints the day of t in zone: "21 Nov".
export function dayMonth(t: number, zone: Zone): string {
  const d = new Date(t);
  return zone === "utc" ? d.getUTCDate() + " " + MONTHS[d.getUTCMonth()] : d.getDate() + " " + MONTHS[d.getMonth()];
}

const pad = (n: number) => String(n).padStart(2, "0");

// dayDate prints the date of t in zone: "2026-11-21".
function dayDate(t: number, zone: Zone): string {
  const d = new Date(t);
  const [y, m, day] = zone === "utc" ? [d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate()] : [d.getFullYear(), d.getMonth(), d.getDate()];
  return y + "-" + pad(m + 1) + "-" + pad(day);
}

// dayBuckets sums hourly buckets into the calendar days of zone, oldest
// first, one for every day the hours touch. A day's start is its midnight
// in zone. The oldest and the newest day hold only the hours of the window,
// so the days add up to every hour the server sent.
export function dayBuckets(hours: DecisionBucket[], zone: Zone): DecisionBucket[] {
  const by = new Map<number, DecisionBucket>();
  for (const h of hours) {
    const t = Date.parse(h.start);
    if (!Number.isFinite(t)) continue;
    const key = dayStart(t, zone);
    const d = by.get(key) || { start: new Date(key).toISOString(), allowed: 0, approval: 0, denied: 0 };
    d.allowed += h.allowed || 0;
    d.approval += h.approval || 0;
    d.denied += h.denied || 0;
    if (h.catalog !== undefined) d.catalog = (d.catalog || 0) + h.catalog;
    by.set(key, d);
  }
  return [...by.keys()].sort((a, b) => a - b).map((k) => by.get(k) as DecisionBucket);
}

// countedBars is how many bars, from the oldest, hold only hours the server
// has counted while it counts older records up to through. An hour is
// counted when it ends by through, and a day when all its hours are.
export function countedBars(bars: DecisionBucket[], hours: DecisionBucket[], through: string, kind: ChartKind, zone: Zone): number {
  const end = Date.parse(through);
  const cut = hours.find((h) => Date.parse(h.start) + HOUR_MS > end);
  if (!cut) return bars.length;
  const at = kind === "day" ? dayStart(Date.parse(cut.start), zone) : Date.parse(cut.start);
  const i = bars.findIndex((b) => Date.parse(b.start) >= at);
  return i < 0 ? bars.length : i;
}

type ChartProps = {
  buckets: DecisionBucket[];
  kind: ChartKind;
  // zone is the zone of a day bar, the one the header shows.
  zone: Zone;
  // counted is how many bars from the oldest are drawn. The bars after it
  // are hatched while the server counts older records.
  counted?: number;
  // own says the hours are a day the reader chose and not the last 24.
  own?: boolean;
};

// DecisionChart shows the actual buckets, the minutes of the last hour, the
// hours of the 24 hours or the 7 days, or the days of the 30 days, and keeps
// their exact counts keyboard accessible. The last minute is still running,
// and its counts say so. The focused bar and the open sheet are held by
// their start, so they stay with their bucket when a refresh moves the
// window on.
export function DecisionChart({ buckets, kind, zone, counted, own }: ChartProps) {
  const byMinute = kind === "minute";
  const step = byMinute ? MINUTE_MS : HOUR_MS;
  const n = buckets.length;
  const live = Math.min(counted ?? n, n);
  const [hovered, setHovered] = React.useState<number | null>(null);
  const [focused, setFocused] = React.useState<string | null>(null);
  const [tabStop, setTabStop] = React.useState(0);
  const [selected, setSelected] = React.useState<DecisionBucket | null>(null);
  const trigger = React.useRef<HTMLButtonElement | null>(null);
  const tipID = React.useId();
  const focusedAt = focused === null ? -1 : buckets.findIndex((b) => b.start === focused);
  const active = hovered ?? (focusedAt < 0 || focusedAt >= live ? null : focusedAt);
  const point = active === null ? null : buckets[active];
  const shown = selected && (buckets.find((b) => b.start === selected.start) || selected);
  const running = (b: DecisionBucket) => byMinute && b.start === buckets[n - 1]?.start;
  const ceiling = chartCeiling(Math.max(0, ...buckets.slice(0, live).map((b) => b.allowed + b.approval + b.denied)));
  const middle = Math.floor(ceiling / 2);
  const middleTop = (1 - middle / ceiling) * 100 + "%";
  const caption = PER_BUCKET[byMinute ? "minute" : kind === "day" ? "day" : "hour"];

  // spanOf is a bar's time words: the tooltip's head and the zone after it,
  // the bar's name for a screen reader and the sheet's line.
  const spanOf = (b: DecisionBucket) => {
    const t = Date.parse(b.start);
    if (kind === "day") {
      const head = dayMonth(t, zone);
      return { head, unit: "", label: barTitle(head, b.allowed, b.approval, b.denied), line: dayDate(t, zone) };
    }
    const from = decisionHour(b.start);
    const to = decisionHour(b.start, 1, step);
    const soFar = running(b) ? SO_FAR : "";
    const head = (kind === "week" && Number.isFinite(t) ? dayMonth(t, "utc") + " " : "") + from + " to " + to;
    return {
      head, unit: ZONE_WORD.utc + soFar,
      label: kind === "week" ? barTitle(head + " " + ZONE_WORD.utc, b.allowed, b.approval, b.denied) : bucketTitle(from, to, b.allowed, b.approval, b.denied, running(b)),
      line: b.start.slice(0, 10) + " · " + hourSpan(from, to) + soFar,
    };
  };

  React.useEffect(() => { if (tabStop >= live) setTabStop(0); }, [tabStop, live]);

  const move = (event: React.KeyboardEvent<HTMLButtonElement>, at: number) => {
    let next: number;
    if (event.key === "ArrowRight") next = (at + 1) % live;
    else if (event.key === "ArrowLeft") next = (at + live - 1) % live;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = live - 1;
    else if (event.key === "Escape") { setHovered(null); setFocused(null); return; }
    else return;
    event.preventDefault();
    setTabStop(next);
    setHovered(null);
    event.currentTarget.parentElement?.querySelector<HTMLButtonElement>(`[data-bucket="${next}"]`)?.focus();
  };

  // The x axis: five times spread over an hour or a day of bars, the
  // midnights of the 7 days, or five of the 30 or 31 days under their own
  // bars, from the oldest day, which the window holds in part, to today.
  let axis: React.ReactNode;
  if (kind === "week") {
    axis = <div className="chart-x" data-ticks aria-hidden="true">{buckets.map((b, i) => {
      const t = Date.parse(b.start);
      return Number.isFinite(t) && new Date(t).getUTCHours() === 0 ? <span key={b.start} style={{ left: (i / n) * 100 + "%" }}>{dayMonth(t, "utc")}</span> : null;
    })}</div>;
  } else if (kind === "day") {
    const at = [...new Set([0, Math.floor(n / 4), Math.floor(n / 2), Math.floor((n * 3) / 4), n - 1])];
    axis = <div className="chart-x" data-ticks aria-hidden="true">{at.map((i) => <span key={i} data-edge={i === 0 ? "first" : i === n - 1 ? "last" : undefined} style={{ left: (i === 0 ? 0 : i === n - 1 ? 100 : ((i + 0.5) / n) * 100) + "%" }}>{dayMonth(Date.parse(buckets[i].start), zone)}</span>)}</div>;
  } else {
    const ticks = [...new Set([0, Math.floor(n / 4), Math.floor(n / 2), Math.floor((n * 3) / 4), n])];
    axis = <div className="chart-x" aria-hidden="true">{ticks.map((i) => <span key={i}>{i === n ? decisionHour(buckets[i - 1].start, 1, step) : decisionHour(buckets[i].start)}</span>)}</div>;
  }

  const tip = point && spanOf(point);
  const sheet = shown && spanOf(shown);
  return <>
    <div className="overview-chart" data-minutes={byMinute || undefined} data-dense={kind === "week" || undefined} role="group" aria-label={byMinute ? MINUTES_ALT : kind === "hour" && !own ? DECIDED_ALT : caption}>
      <div className="chart-caption"><span>{caption}</span><span>{kind === "day" ? ZONE_WORD[zone] : ZONE_WORD.utc}</span></div>
      <div className="chart-plot">
        <div className="chart-y" aria-hidden="true"><span>{axisNumber(ceiling)}</span><span style={{ top: middleTop }}>{axisNumber(middle)}</span><span>0</span></div>
        <div className="chart-field" onPointerLeave={() => setHovered(null)}>
          <div className="chart-grid" aria-hidden="true"><i /><i style={{ top: middleTop }} /><i /></div>
          {live < n && <div className="chart-hatch" data-hatch aria-hidden="true" style={{ left: (live / n) * 100 + "%" }} />}
          <div className="chart-columns" style={{ gridTemplateColumns: `repeat(${n}, minmax(0, 1fr))` }} onBlur={(event) => { if (!event.currentTarget.contains(event.relatedTarget)) setFocused(null); }}>
            {buckets.map((b, i) => i >= live ? <span key={b.start || i} data-bucket={i} data-off aria-hidden="true" /> : <button key={b.start || i} type="button" data-bucket={i} className={active === i ? "is-active" : ""} tabIndex={tabStop === i ? 0 : -1}
              aria-label={spanOf(b).label} aria-describedby={active === i ? tipID : undefined}
              onPointerEnter={(e) => { if (e.pointerType !== "touch") setHovered(i); }} onFocus={() => { setFocused(b.start); setTabStop(i); }} onKeyDown={(e) => move(e, i)}
              onClick={(e) => { trigger.current = e.currentTarget; setHovered(null); setFocused(null); setSelected(b); }}>
              <span className="chart-stack" style={{ height: `${(b.allowed + b.approval + b.denied) / ceiling * 100}%` }} aria-hidden="true">
                {b.denied > 0 && <span className="chart-denied" style={{ flex: b.denied }} />}
                {b.approval > 0 && <span className="chart-approval" style={{ flex: b.approval }} />}
                {b.allowed > 0 && <span className="chart-allowed" style={{ flex: b.allowed }} />}
              </span>
            </button>)}
          </div>
          {point && tip && active !== null && <div id={tipID} role="tooltip" className="chart-tooltip" style={{ left: `clamp(0px, calc(${(active + .5) / n * 100}% - 98px), calc(100% - 196px))` }}>
            <strong>{tip.head}{tip.unit && <> <span>{tip.unit}</span></>}</strong>
            <dl><dt><i className="chart-swatch chart-allowed" />{TOTAL_LABEL.allowed}</dt><dd>{nfmt(point.allowed)}</dd><dt><i className="chart-swatch chart-denied" />{TOTAL_LABEL.denied}</dt><dd>{nfmt(point.denied)}</dd><dt><i className="chart-swatch chart-approval" />{TOTAL_LABEL.approval}</dt><dd>{nfmt(point.approval)}</dd></dl>
          </div>}
        </div>
      </div>
      {axis}
    </div>
    <Sheet open={!!selected} onOpenChange={(open) => { if (!open) setSelected(null); }}>
      <SheetContent onCloseAutoFocus={(e) => { e.preventDefault(); trigger.current?.focus(); }}>
        <SheetHeader><SheetTitle>{byMinute ? MINUTE_TITLE : kind === "day" ? DAY_TITLE : HOUR_TITLE}</SheetTitle><SheetDescription>{sheet ? sheet.line : ""}</SheetDescription></SheetHeader>
        {shown && <div className="overview-evidence"><dl><dt>{TOTAL_LABEL.allowed}</dt><dd>{nfmt(shown.allowed)}</dd><dt>{TOTAL_LABEL.denied}</dt><dd>{nfmt(shown.denied)}</dd><dt>{TOTAL_LABEL.approval}</dt><dd>{nfmt(shown.approval)}</dd></dl><Door to="audit" label={OPEN_AUDIT} /></div>}
      </SheetContent>
    </Sheet>
  </>;
}
