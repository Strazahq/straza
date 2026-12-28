// The parts that Home, Approvals and Devices draw their rows with: a
// section with its count, a list, a row and its icon, the line that nothing
// waits, and the line of a read that failed. Every list has the same columns,
// so the rows of two lists on one page stand under each other: the icon, the
// name with a line under it, who or what state, the time or the
// notifications, and what to press.
import type * as React from "react";
import { CircleCheckIcon, type LucideIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import { TRY_AGAIN } from "./words";

// ROW is one line in a list that has the room, and folds the third and the
// fourth column under the name in a narrower one.
const ROW = "grid min-h-[52px] grid-cols-[28px_minmax(0,1fr)_auto] items-center gap-x-3.5 gap-y-1.5 border-t border-border px-3.5 py-2 first:border-t-0 @4xl:grid-cols-[28px_minmax(0,1fr)_190px_190px_270px]";
const UNDER = "col-start-2 -col-end-1 min-w-0 @4xl:col-auto";

export const NAME = "min-w-0 max-w-full truncate text-dense font-semibold text-foreground";
export const SUB = "max-w-full truncate text-caption text-muted-foreground";

// Tile is the square of a row's icon, amber for what waits for the person.
export function Tile({ icon: Icon, tone }: { icon: LucideIcon; tone: "warn" | "plain" }) {
  return (
    <span className={cn("inline-grid size-7 shrink-0 place-items-center rounded-md", tone === "warn" ? "bg-warn-bg text-warn" : "bg-secondary text-foreground")} data-tile={tone}>
      <Icon className="size-4" aria-hidden="true" />
    </span>
  );
}

export function List({ children, ...data }: { children: React.ReactNode; [key: `data-${string}`]: boolean }) {
  return (
    <div className="@container">
      <ul className="m-0 list-none overflow-hidden rounded-md border border-border bg-card p-0" {...data}>{children}</ul>
    </div>
  );
}

type RowProps = {
  [key: `data-${string}`]: string | boolean | undefined;
  tile: React.ReactNode;
  // name is the first line, and sub what stands under it.
  name: React.ReactNode;
  sub?: React.ReactNode;
  who?: React.ReactNode;
  state?: React.ReactNode;
  act?: React.ReactNode;
  // wide puts the buttons on a line of their own in a narrow list, for a row
  // with more than one.
  wide?: boolean;
};

export function Row({ tile, name, sub, who, state, act, wide, ...data }: RowProps) {
  return (
    <li className={ROW} {...data}>
      <span className="flex self-start @4xl:self-center">{tile}</span>
      <span className="flex min-w-0 flex-col items-start">{name}{sub}</span>
      <span className={cn(UNDER, !who && "hidden @4xl:block")}>{who}</span>
      <span className={cn(UNDER, "flex flex-wrap items-center gap-x-2 gap-y-1 text-caption text-muted-foreground", !state && "hidden @4xl:flex")}>{state}</span>
      {act && (
        <span className={cn("flex flex-wrap items-center gap-2 @4xl:col-start-5 @4xl:row-start-1 @4xl:justify-end", wide ? UNDER : "col-start-3 row-start-1 justify-end")}>{act}</span>
      )}
    </li>
  );
}

// Section is one part of a page under its head, with the count of what waits
// in it.
export function Section({ title, count, children, ...data }: { title: string; count?: number; children: React.ReactNode; [key: `data-${string}`]: string }) {
  return (
    <section className="flex flex-col gap-2.5" {...data}>
      <h2 className="m-0 flex min-h-8 items-center gap-2 text-body font-semibold text-foreground">
        {title}{" "}
        {count ? <span className="font-mono text-caption font-normal text-muted-foreground" data-section-count>{count}</span> : null}
      </h2>
      {children}
    </section>
  );
}

// Calm is the line of a page or a section with nothing in it.
export function Calm({ children }: { children: React.ReactNode }) {
  return (
    <p className="m-0 flex items-center gap-3 rounded-md border border-border bg-card px-4 py-4.5 text-dense text-text-2" data-calm>
      <CircleCheckIcon className="size-[18px] shrink-0 text-ok" aria-hidden="true" />
      {children}
    </p>
  );
}

// Unread is what stands where a read failed, with a way to read it again.
export function Unread({ text, onRetry }: { text: string; onRetry: () => void }) {
  return (
    <div role="alert" className="flex flex-wrap items-center gap-3 rounded-md border border-input bg-secondary px-4 py-2.5" data-unread>
      <p className="m-0 min-w-0 flex-1 text-dense leading-relaxed text-text-2">{text}</p>
      <Button variant="outline" size="sm" onClick={onRetry}>{TRY_AGAIN}</Button>
    </div>
  );
}
