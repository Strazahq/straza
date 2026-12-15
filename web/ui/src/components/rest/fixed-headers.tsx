import * as React from "react";
import { PlusIcon } from "lucide-react";
import { Pill } from "@/components/chip";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { CAPS, ERROR, HINT } from "@/components/wizard/parts";
import { type HeaderRow, type HeaderSay, MAX_HEADERS, type RestHeader, headerRow } from "@/lib/rest-model";
import {
  ADD_HEADER, HEADERS_HINT, HEADERS_LABEL, HEADERS_LIMIT, HEADER_NAME_PH, HEADER_VALUE_PH, HIDDEN, REMOVE_HEADER, headerNameLabel, headerValueLabel,
} from "@/lib/rest-words";
import { cn } from "@/lib/utils";

// CODE is the code chip of a server's facts, as the Overview draws one.
const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";

// HeaderList is a REST API server's fixed headers as its Overview and the
// wizard's Review show them: each as name: value, a masked value as
// Straza answered it, or None.
export function HeaderList({ headers }: { headers: RestHeader[] | undefined }) {
  if (!headers || headers.length === 0) return <>None.</>;
  return (
    <span className="flex flex-col items-start gap-1">
      {headers.map((h, i) => <code key={i} className={CODE} data-fixed-header>{h.name + ": " + h.value}</code>)}
    </span>
  );
}

// fieldId is the id of a row's name or value field.
export const fieldId = (id: string, row: HeaderRow, field: HeaderSay["field"]) => id + "-" + row.id + "-" + field;

type Props = {
  // id leads the ids of the fields, so a caller focuses the one a sentence
  // is about.
  id: string;
  rows: HeaderRow[];
  // says holds the sentence of each row, or null.
  says: (HeaderSay | null)[];
  // say shows every sentence, once the step was checked or a save tried.
  say: boolean;
  onRows: (rows: HeaderRow[]) => void;
};

// FixedHeaders is the list of a REST API server's fixed headers, a group
// under its label: a name and a value in each row with its Remove, and Add
// a header, off at the limit. A stored value Straza hid shows as an empty
// field marked hidden.
// A row's sentence shows under it once the field it is about was left, or
// once say holds.
export function FixedHeaders({ id, rows, says, say, onRows }: Props) {
  const [left, setLeft] = React.useState<ReadonlySet<string>>(() => new Set());
  const leave = (key: string) => setLeft((l) => (l.has(key) ? l : new Set(l).add(key)));
  const patch = (i: number, p: Partial<HeaderRow>) => onRows(rows.map((r, j) => (j === i ? { ...r, ...p } : r)));
  const full = rows.length >= MAX_HEADERS;
  return (
    <div role="group" aria-labelledby={id + "-label"} className="flex flex-col gap-1.5" data-fixed-headers>
      <span id={id + "-label"} className={CAPS}>{HEADERS_LABEL}</span>
      <p className={cn(HINT, "m-0")}>{HEADERS_HINT}</p>
      {rows.map((r, i) => {
        const s = says[i];
        const shown = s && (say || left.has(fieldId(id, r, s.field))) ? s : null;
        const hidden = r.hidden !== "" && r.value === "" && r.name.trim() === r.hidden;
        const field = (f: HeaderSay["field"]) => ({
          id: fieldId(id, r, f),
          "aria-label": f === "name" ? headerNameLabel(i + 1) : headerValueLabel(i + 1),
          "aria-invalid": shown?.field === f || undefined,
          "aria-describedby": shown ? fieldId(id, r, f) + "-say" : undefined,
          spellCheck: false,
          autoComplete: "off",
          onBlur: () => leave(fieldId(id, r, f)),
        });
        return (
          <div key={r.id} className="flex flex-col gap-0.5" data-header-row>
            <div className="flex items-center gap-2">
              <Input {...field("name")} placeholder={HEADER_NAME_PH} className="w-[40%] font-mono" value={r.name} onChange={(e) => patch(i, { name: e.target.value })} />
              <Input {...field("value")} placeholder={HEADER_VALUE_PH} className="min-w-0 flex-1 font-mono" value={r.value} onChange={(e) => patch(i, { value: e.target.value })} />
              {hidden && <Pill data-hidden>{HIDDEN}</Pill>}
              <Button variant="ghost" size="sm" onClick={() => onRows(rows.filter((_, j) => j !== i))}>{REMOVE_HEADER}</Button>
            </div>
            {shown && <p id={fieldId(id, r, shown.field) + "-say"} className={cn(ERROR, "m-0")} data-header-say>{shown.text}</p>}
          </div>
        );
      })}
      <Button variant="ghost" size="sm" className="self-start" disabled={full} onClick={() => onRows([...rows, headerRow()])}><PlusIcon />{ADD_HEADER}</Button>
      {full && <p className={cn(HINT, "m-0")}>{HEADERS_LIMIT}</p>}
    </div>
  );
}
