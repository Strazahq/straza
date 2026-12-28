import * as React from "react";
import { ArrowLeftIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dot, LiveMark } from "@/components/transcripts/reader-exchange";
import type { Conversation, ReaderList as List } from "@/lib/conversations";
import { Plain } from "@/lib/markdown";
import { LIST_NAME, LIVE, LOAD_MORE, clock, conversations, dayName, denied, titleOf } from "@/lib/reader-words";
import { cn } from "@/lib/utils";
import { absTime } from "@/lib/words";

// stampOf is the time a row stands under: that of its hit in a search, whose
// rows come by their hits, and that of its last turn in any other list.
const stampOf = (c: Conversation) => (c.hit ? c.hit.at : c.last_at);

// byDay cuts the rows into runs of one day, in the order the list has them.
function byDay(rows: Conversation[]): { day: string; rows: Conversation[] }[] {
  const out: { day: string; rows: Conversation[] }[] = [];
  for (const c of rows) {
    const day = dayName(stampOf(c));
    const last = out[out.length - 1];
    if (last && last.day === day) last.rows.push(c); else out.push({ day, rows: [c] });
  }
  return out;
}

// BackLink is the way back: to the list, or from a subagent to what it was
// opened from.
export function BackLink({ label, onClick, className }: { label: string; onClick: () => void; className?: string }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn("flex h-7 max-w-full items-center gap-1.5 rounded-md px-1.5 text-dense text-link hover:bg-pill", className)}
      data-reader-back
    >
      <ArrowLeftIcon className="size-4 shrink-0" aria-hidden="true" />
      <span className="min-w-0 truncate">{label}</span>
    </button>
  );
}

// Row is one conversation in two or three lines. who leaves the person out
// where the whole list is theirs.
function Row({ c, on, who, search, onOpen }: { c: Conversation; on: boolean; who: boolean; search: string; onOpen: (c: Conversation) => void }) {
  const title = titleOf(c);
  const line = "text-caption leading-5 text-muted-foreground";
  return (
    <button
      type="button"
      onClick={() => onOpen(c)}
      aria-current={on ? "true" : undefined}
      className={cn("grid w-full grid-cols-[minmax(0,1fr)_auto] gap-x-3 rounded-md px-2.5 py-[9px] text-left focus-visible:-outline-offset-2!", on ? "bg-accent-bg" : "hover:bg-pill")}
      data-reader-row={c.id}
    >
      <span className={cn("col-span-full truncate text-dense leading-[22px] text-foreground", on && "font-semibold")} title={title}>{title}</span>
      <span className={cn("flex min-w-0", line)}>
        {who && <span className={cn("truncate", c.folder ? "max-w-[60%] shrink-0" : "")}>{c.username}</span>}
        {who && c.username && c.folder && <Dot />}
        {/* The folder is cut at its start, so the end of the path shows. */}
        {c.folder && <span className="min-w-0 truncate text-left [direction:rtl]" title={c.folder}><span dir="ltr">{c.folder}</span></span>}
      </span>
      <span className={cn("tabular-nums", line)} title={absTime(stampOf(c))}>{c.live && !c.hit ? <LiveMark word={LIVE} /> : clock(stampOf(c))}</span>
      {!!c.hit?.text && <span className="col-span-full mt-0.5 truncate text-caption leading-5 text-text-2" data-reader-hit><Plain text={c.hit.text} search={search} /></span>}
      {!!c.denied && <span className="col-span-full text-caption leading-5 text-danger">{denied(c.denied)}</span>}
    </button>
  );
}

// ReaderList is the left column: the list the conversation was opened from,
// with the way back to it. The arrow keys move between its rows.
export function ReaderList({ list, current, search }: { list: List; current: string; search: string }) {
  const rows = React.useRef<HTMLDivElement>(null);
  React.useEffect(() => {
    const on = rows.current?.querySelector("[aria-current]");
    if (on instanceof HTMLElement) on.scrollIntoView({ block: "nearest" });
  }, [current]);
  const move = (e: React.KeyboardEvent) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const all = [...(rows.current?.querySelectorAll<HTMLElement>("[data-reader-row]") || [])];
    const at = all.indexOf(document.activeElement as HTMLElement);
    if (at < 0) return;
    e.preventDefault();
    all[at + (e.key === "ArrowDown" ? 1 : -1)]?.focus();
  };
  return (
    <section aria-label={LIST_NAME} className="flex w-72 flex-none flex-col border-r border-border bg-(--surface) max-[900px]:hidden min-[1300px]:w-80" data-reader-list>
      <div className="flex-none border-b border-border px-3 pt-3 pb-2">
        <BackLink label={list.title} onClick={list.onBack} className="-ml-0.5 mb-0.5 font-semibold" />
        {list.total !== null && <p className="m-0 pl-1 text-caption leading-5 text-muted-foreground tabular-nums" data-reader-total>{conversations(list.total)}</p>}
        {list.tags.length > 0 && (
          <div className="flex flex-wrap gap-1.5 pt-2 pb-0.5 pl-0.5">
            {list.tags.map((t) => <span key={t} className="inline-flex h-6 max-w-full items-center rounded-pill bg-accent-bg px-[9px] text-caption" data-reader-tag><span className="truncate">{t}</span></span>)}
          </div>
        )}
      </div>
      <div ref={rows} className="min-h-0 flex-1 overflow-y-auto px-2 pb-4" onKeyDown={move}>
        {byDay(list.rows).map((d, i) => (
          <section key={i}>
            <h3 className="sticky top-0 z-[1] m-0 bg-(--surface) px-2.5 pt-3 pb-1 text-caption leading-5 font-normal text-muted-foreground">{d.day}</h3>
            {d.rows.map((c) => <Row key={c.id} c={c} on={c.id === current} who={c.username !== list.title} search={search} onOpen={list.onOpen} />)}
          </section>
        ))}
        {list.more && <Button variant="outline" size="sm" disabled={list.busy} onClick={list.onMore} className="mx-2.5 my-3 border-border dark:border-border" data-reader-more>{LOAD_MORE}</Button>}
      </div>
    </section>
  );
}
