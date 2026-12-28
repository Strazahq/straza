import * as React from "react";
import { CalendarIcon, SearchIcon, XIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { nfmt } from "@/lib/config-words";
import type { Had, HadCounts } from "@/lib/conversations";
import {
  AGENTS_AND_PEOPLE, CLEAR, CLEAR_ALL, CONVERSATIONS, DAYS_WORD, FIND_NAME, FIND_TEXT, GROUP_BY, GROUP_CHOICES, HAD_WORD, S3_LINE, clearTag, groupedBy,
} from "@/lib/transcript-list-words";
import { type Days, type Rights, type View, clearFields, clearSearch, fieldsFor, pickField, setDays, setGroup, showTab, tagsOf } from "@/lib/transcript-lists";
import { cn } from "@/lib/utils";
import { FilterMenu } from "./lists-filter";
import { PickMenu } from "./lists-menu";

type Change = (change: (v: View) => View) => void;

// NAME_MS and TEXT_MS are how long the search field waits after the last
// key. A search of the turns reads much more than a search of the names.
const NAME_MS = 250;
const TEXT_MS = 600;

// ListTabs are the two lists with how many rows each has under the filters.
export function ListTabs({ view, people, conversations, onChange }: { view: View; people?: number; conversations?: number; onChange: Change }) {
  const tabs: [View["tab"], string, number | undefined][] = [["people", AGENTS_AND_PEOPLE, people], ["conversations", CONVERSATIONS, conversations]];
  return (
    <div
      role="tablist" className="-mx-6 flex gap-6 border-b border-border px-6"
      onKeyDown={(e) => {
        if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
        e.preventDefault();
        const other = view.tab === "people" ? "conversations" : "people";
        onChange((v) => showTab(v, other));
        e.currentTarget.querySelector<HTMLElement>("[data-tab=" + other + "]")?.focus();
      }}
    >
      {tabs.map(([tab, label, n]) => (
        <button
          key={tab} type="button" role="tab" data-tab={tab} aria-selected={view.tab === tab} tabIndex={view.tab === tab ? 0 : -1} onClick={() => onChange((v) => showTab(v, tab))}
          className={cn("-mb-px h-11 cursor-pointer border-b-2 border-transparent text-text-2 hover:text-foreground", view.tab === tab && "border-link font-semibold text-foreground")}
        >
          {label}
          {n !== undefined && <span className="ml-1 text-caption font-normal text-muted-foreground tabular-nums">{" " + nfmt(n)}</span>}
        </button>
      ))}
    </div>
  );
}

// SearchField asks on Enter, or on its own a moment after the last key. It
// is off while the texts are where a search cannot read them.
function SearchField({ view, off, onChange }: { view: View; off: boolean; onChange: Change }) {
  const names = view.tab === "people";
  const label = names ? FIND_NAME : FIND_TEXT;
  const want = view.typed.trim();
  const ask = () => onChange((v) => ({ ...v, text: v.typed.trim(), hash: "" }));
  React.useEffect(() => {
    if (off || want === view.text) return;
    const t = setTimeout(ask, names ? NAME_MS : TEXT_MS);
    return () => clearTimeout(t);
  }, [want, view.text, names, off]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <div className={cn("relative max-w-full shrink", off ? "basis-[440px]" : "basis-80 max-[1420px]:basis-52")}>
      <SearchIcon className="pointer-events-none absolute top-2.5 left-2.5 size-4 text-muted-foreground" aria-hidden="true" />
      <Input
        value={off ? "" : view.typed} disabled={off} placeholder={off ? S3_LINE : label} aria-label={label} autoComplete="off" spellCheck={false} data-list-search
        onChange={(e) => onChange((v) => ({ ...v, typed: e.target.value }))}
        onKeyDown={(e) => { if (e.key === "Enter" && want !== view.text) { e.preventDefault(); ask(); } }}
        className={cn("pl-[34px]", view.typed ? "pr-8" : "pr-2", off && "disabled:opacity-100")}
      />
      {view.typed && !off && (
        <button type="button" aria-label={CLEAR} onClick={(e) => { onChange(clearSearch); e.currentTarget.parentElement?.querySelector("input")?.focus(); }} className="absolute top-1.5 right-1 grid size-6 cursor-pointer place-items-center rounded-md text-muted-foreground hover:text-foreground">
          <XIcon className="size-3.5" aria-hidden="true" />
        </button>
      )}
    </div>
  );
}

const HAD_TONE: Record<Had, string> = { "": "", live: "text-ok", denied: "text-danger", approval: "text-warn" };

// Segments narrow the list to what is live, was denied or needed approval,
// each with how many rows it leaves.
function Segments({ view, counts, audit, onChange }: { view: View; counts?: HadCounts; audit: boolean; onChange: Change }) {
  const all: Had[] = audit ? ["", "live", "denied", "approval"] : ["", "live"];
  return (
    <div role="group" aria-label="Show" className="ml-auto flex rounded-md border border-border p-0.5">
      {all.map((had) => (
        <button
          key={had || "all"} type="button" data-had={had || "all"} aria-pressed={view.had === had} onClick={() => onChange((v) => ({ ...v, had }))}
          className={cn("h-[30px] cursor-pointer rounded-md px-3 whitespace-nowrap text-text-2 hover:text-foreground", view.had === had && "bg-accent-bg font-semibold text-foreground")}
        >
          {HAD_WORD[had]}
          {had && counts?.[had] !== undefined && <span className={cn("ml-0.5 text-caption font-normal tabular-nums", HAD_TONE[had])}>{" " + nfmt(counts[had])}</span>}
        </button>
      ))}
    </div>
  );
}

const DAY_CHOICES = ([1, 7, 30, 0] as Days[]).map((d) => ({ value: d, label: DAYS_WORD[d] }));

// ListBar is the controls over a list, and under them the filters that hold.
// since is the start of the days that the list was read with, and onClear is
// onChange for a tag, whose button leaves with it.
export function ListBar({ view, since, rights, counts, s3, onChange, onClear }: { view: View; since: () => string; rights: Rights; counts?: HadCounts; s3: boolean; onChange: Change; onClear: Change }) {
  const names = view.tab === "people";
  const fields = fieldsFor(rights, !!view.user);
  const tags = tagsOf(view);
  return (
    <>
      <div className="flex flex-wrap items-center gap-2 pt-4 pb-3" data-list-bar>
        <SearchField view={view} off={s3 && !names} onChange={onChange} />
        <PickMenu label="Days" text={DAYS_WORD[view.days]} icon={CalendarIcon} value={view.days} options={DAY_CHOICES} onPick={(d) => onChange((v) => setDays(v, d))} />
        {fields.length > 0 && <FilterMenu view={view} since={since} fields={fields} onChange={onChange} />}
        {names && rights.identity && <PickMenu label={GROUP_BY} text={view.by ? groupedBy(view.by) : GROUP_BY} value={view.by} options={GROUP_CHOICES} onPick={(by) => onChange((v) => setGroup(v, by))} />}
        {!(names && view.by) && <Segments view={view} counts={counts} audit={rights.audit} onChange={onChange} />}
      </div>
      {tags.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 pb-3" data-tags>
          {tags.map((t) => (
            <span key={t.key} className="inline-flex h-6 max-w-full items-center gap-1 rounded-pill bg-accent-bg pr-[3px] pl-[9px] text-caption" data-tag={t.key}>
              <span className="mr-1 text-muted-foreground">{t.label}</span>
              <span className="max-w-80 truncate" title={t.value}>{t.value}</span>
              <button
                type="button" aria-label={clearTag(t.label)} className="grid size-[18px] shrink-0 cursor-pointer place-items-center rounded-pill hover:bg-pill"
                onClick={() => onClear((v) => (t.key === "hash" ? { ...v, hash: "" } : pickField(v, t.key, v.fields[t.key] ?? null)))}
              >
                <XIcon className="size-3.5" aria-hidden="true" />
              </button>
            </span>
          ))}
          <Button variant="link" className="h-6 px-1 text-caption font-normal" onClick={() => onClear((v) => ({ ...clearFields(v), hash: "" }))}>{CLEAR_ALL}</Button>
        </div>
      )}
    </>
  );
}
