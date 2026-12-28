import * as React from "react";
import { CheckIcon, ChevronRightIcon, ListFilterIcon, SearchIcon } from "lucide-react";
import { Popover } from "radix-ui";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { ApiError } from "@/lib/api";
import { nfmt } from "@/lib/config-words";
import { type ValueField, listFilterValues } from "@/lib/conversations";
import { readFailed } from "@/lib/say";
import { FIELD_WORD, FILTER, KINDS, NO_VALUE, SUBJECT_VALUES, findIn, harnessWord, moreValues, noneWord } from "@/lib/transcript-list-words";
import { type FieldKey, type View, lacks, pickField, valuesFilter } from "@/lib/transcript-lists";
import { cn } from "@/lib/utils";
import { BAR_BUTTON } from "./lists-menu";

// SHOWN is how many values the menu lists, and FIND_MS how long it waits
// after a key before it asks strazad.
const SHOWN = 8;
const FIND_MS = 250;
// HARNESSES is the most harnesses one read answers. strazad finds a harness
// by its own name, such as claude-code, and the menu shows Claude Code, so
// the harnesses are read whole and found here.
const HARNESSES = 50;

// Values are what the right side lists. field is the field they belong to,
// which trails the chosen one until its first answer is there.
type Values = { field: FieldKey; items: { value: string; label?: string; count?: number }[]; total: number; problem: string };
const NONE: Values = { field: "kind", items: [], total: 0, problem: "" };

// useValues reads the values of the chosen field under the other filters of
// the list, since included.
function useValues(view: View, since: () => string, field: FieldKey, find: string): Values {
  const [values, setValues] = React.useState(NONE);
  const last = React.useRef({ field: "" as string, turn: 0 });
  const harness = field === "harness";
  const needle = harness ? "" : find.trim();
  React.useEffect(() => {
    if (field === "kind") return;
    const turn = ++last.current.turn;
    const wait = last.current.field === field ? FIND_MS : 0;
    last.current.field = field;
    const done = (v: Omit<Values, "field">) => { if (turn === last.current.turn) setValues({ field, ...v }); };
    const read = () => {
      listFilterValues(field as ValueField, needle, { ...valuesFilter(view, field, since()), limit: harness ? HARNESSES : SHOWN }).then(
        (a) => done({ items: a.items, total: a.total, problem: "" }),
        (e: ApiError) => { if (e.status !== 401) done({ items: [], total: 0, problem: readFailed(SUBJECT_VALUES, e) }); },
      );
    };
    if (!wait) { read(); return; }
    const t = setTimeout(read, wait);
    return () => clearTimeout(t);
  }, [field, needle]); // eslint-disable-line react-hooks/exhaustive-deps
  if (field === "kind") return { ...NONE, items: KINDS };
  if (values.field !== field) return NONE;
  if (!harness) return values;
  const named = values.items.map((i) => ({ ...i, label: harnessWord(i.value) }));
  const found = named.filter((i) => (i.label + " " + i.value).toLowerCase().includes(find.trim().toLowerCase()));
  return { ...values, items: found.slice(0, SHOWN), total: found.length };
}

const ROW = "flex h-8 w-full cursor-pointer items-center gap-2 rounded-md px-2 text-left whitespace-nowrap -outline-offset-2! hover:bg-pill focus-visible:bg-pill";

function Panel({ view, since, fields, onPick }: { view: View; since: () => string; fields: FieldKey[]; onPick: (field: FieldKey, value: string | null) => void }) {
  const [field, setField] = React.useState<FieldKey>(fields.includes("sponsor") ? "sponsor" : fields[0]);
  const [find, setFind] = React.useState("");
  const values = useValues(view, since, field, find);
  const side = React.useRef<HTMLDivElement>(null);
  // answered says that the values of the chosen field are there.
  const answered = field !== "kind" && values.field === field && !values.problem;

  // A change of the field puts the focus where the person goes on: into the
  // find field, or on the first value of the one field that has none.
  const focusSide = () => side.current?.querySelector<HTMLElement>("input, button")?.focus();
  React.useEffect(focusSide, [field]);

  const none = field === "sponsor" || field === "swarm" ? noneWord(field) : "";
  const showNone = !!none && answered && none.toLowerCase().includes(find.trim().toLowerCase());
  const option = (value: string | null, label: string, count?: number) => {
    const on = value === null ? lacks(view.fields, field) : view.fields[field] === value;
    return (
      <button key={value ?? " none"} type="button" className={ROW} aria-pressed={on} data-value={value ?? ""} onClick={() => onPick(field, value)}>
        <span className="flex-1 truncate" title={label}>{label}</span>
        {count !== undefined && <span className="text-caption text-muted-foreground tabular-nums">{nfmt(count)}</span>}
        <span className="flex size-3.5 shrink-0 text-link">{on && <CheckIcon className="size-3.5" aria-hidden="true" />}</span>
      </button>
    );
  };

  // The arrow keys walk the column that has the focus.
  const onKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const column = (e.target as HTMLElement).closest("[data-walk]");
    if (!column) return;
    e.preventDefault();
    const stops = [...column.querySelectorAll<HTMLElement>("input, button")];
    stops[Math.min(stops.length - 1, Math.max(0, stops.indexOf(e.target as HTMLElement) + (e.key === "ArrowDown" ? 1 : -1)))]?.focus();
  };

  return (
    <div className="grid grid-cols-[150px_270px]" onKeyDown={onKeyDown}>
      <div className="border-r border-border p-1.5" data-walk>
        {fields.map((f) => (
          <button key={f} type="button" className={cn(ROW, f === field && "bg-accent-bg")} aria-pressed={f === field} data-field={f} onClick={() => { setField(f); setFind(""); if (f === field) focusSide(); }}>
            <span className="flex-1 truncate">{FIELD_WORD[f]}</span>
            {(view.fields[f] || lacks(view.fields, f)) && <span className="size-[7px] rounded-pill bg-link" data-set aria-hidden="true" />}
            <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
          </button>
        ))}
      </div>
      <div ref={side} className="min-h-[356px] p-2" data-walk>
        {field !== "kind" && (
          <div className="relative mb-1">
            <SearchIcon className="pointer-events-none absolute top-2 left-2.5 size-4 text-muted-foreground" aria-hidden="true" />
            <Input value={find} onChange={(e) => setFind(e.target.value)} placeholder={findIn(field)} aria-label={findIn(field)} autoComplete="off" spellCheck={false} className="h-8 pl-[34px]" />
          </div>
        )}
        {values.items.map((i) => option(i.value, i.label ?? i.value, i.count))}
        {showNone && option(null, none)}
        {values.total > values.items.length && <p className="p-2 text-caption text-muted-foreground">{moreValues(values.total - values.items.length)}</p>}
        {answered && !values.items.length && !showNone && <p className="p-2 text-caption text-muted-foreground">{NO_VALUE}</p>}
        {values.problem && <p className="p-2 text-caption text-unknown" role="status">{values.problem}</p>}
      </div>
    </div>
  );
}

// FilterMenu is the button Filter and its menu: the fields on the left, the
// values of the chosen one on the right. A pick closes it. since is the start
// of the days that the list was read with.
export function FilterMenu({ view, since, fields, onChange }: { view: View; since: () => string; fields: FieldKey[]; onChange: (change: (v: View) => View) => void }) {
  const [open, setOpen] = React.useState(false);
  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      <Popover.Trigger asChild>
        <Button variant="outline" className={BAR_BUTTON}><ListFilterIcon />{FILTER}</Button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          align="start" sideOffset={4} collisionPadding={8} aria-label={FILTER} onOpenAutoFocus={(e) => e.preventDefault()}
          className="z-50 overflow-hidden rounded-md border border-border bg-background text-dense text-foreground shadow-lg outline-none dark:bg-secondary" data-filter-menu
        >
          <Panel view={view} since={since} fields={fields} onPick={(field, value) => { onChange((v) => pickField(v, field, value)); setOpen(false); }} />
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
}
