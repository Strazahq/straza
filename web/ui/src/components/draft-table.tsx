import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { Chip, Pill } from "@/components/chip";
import { Arrow } from "@/components/draft-parts";
import { ValueField } from "@/components/draft-signin";
import { RefusedError } from "@/components/error-state";
import { PATH_WRAP, PathText } from "@/components/path-text";
import { Button } from "@/components/ui/button";
import { type Filled, type SignIn, VALUE_LABEL, type ValueKey, changesOf, isOpen } from "@/lib/draft-values";
import { FILL_IN, SAVE, ofServer } from "@/lib/publish-words";
import { TOKEN_LABELS, TOKEN_SCOPES } from "@/lib/rest-wizard-words";
import { NOTHING_SAVED } from "@/lib/save-words";
import { cn } from "@/lib/utils";

// The facts of a card on a draft's page as a table: a line between the
// rows, the labels in a column of their own, and the values beside them.
// Below the sm width a label stands above its value inside the row.

export type FactRow = { key?: string; label: string; value: React.ReactNode; open?: boolean };

const CELL = "px-4 text-dense sm:min-h-[42px] sm:py-2.5";

export function FactTable({ rows }: { rows: FactRow[] }) {
  return (
    <dl className="m-0 [&>*+*]:border-t [&>*+*]:border-border" data-fact-table>
      {rows.map((r) => (
        <div key={r.key || r.label} className={cn("sm:grid sm:grid-cols-[190px_minmax(0,1fr)]", r.open && "bg-warn-bg")} data-fact={r.label} data-open-value={r.open || undefined}>
          <dt className={cn(CELL, PATH_WRAP, "pt-2.5 leading-5 sm:border-r sm:border-border", r.open ? "font-semibold text-foreground sm:py-3.5" : "text-muted-foreground sm:bg-secondary/40")}><PathText>{r.label}</PathText></dt>
          <dd className={cn(CELL, "m-0 flex min-w-0 flex-wrap items-center gap-2 pt-1 pb-2.5 leading-5 text-foreground", r.open && "sm:py-2")}>{r.value}</dd>
        </div>
      ))}
    </dl>
  );
}

const MONO = new Set(["Address", "Base address", ...TOKEN_LABELS.slice(1)]);
const PILLS = new Set(["Rate limit", "Per-call timeout"]);
// NO_SCOPES is the console's own word for a token asked with no scope.
const NO_SCOPES = "none";

// FactText draws one fact of a server the way its label asks: an address, a
// scope, a header and a value of its token in mono, a rate and a timeout as
// a pill, and everything else as text.
export function FactText({ label, text }: { label: string; text: string }) {
  if (PILLS.has(label)) return <Pill>{text.replace(/\.$/, "").replace(/^(\d+ s) per call/, "$1")}</Pill>;
  const mono = (MONO.has(label) && !(label === TOKEN_SCOPES.label && text === NO_SCOPES)) || (label === "Sent as" && /^[\w-]+: /.test(text));
  return <span className={cn("min-w-0 wrap-anywhere", mono && "font-mono text-caption leading-5")}>{text}</span>;
}

// Moved is a value the draft writes differently: the one now, the arrow, and
// the one after publishing.
export const Moved = ({ was, now }: { was: React.ReactNode; now: React.ReactNode }) => (
  <><span className="min-w-0 text-muted-foreground" data-was>{was}</span><Arrow /><span className="min-w-0" data-now>{now}</span></>
);

// Fill is what a card needs to fill in a value of its server: the text a
// person typed over each value, and the save, which answers what Straza
// refused, or nothing once the draft holds the value.
export type Fill = { typed: (s: SignIn) => Filled; type: (s: SignIn, key: ValueKey, text: string) => void; save: (server: string, filled: Filled) => Promise<string> };

// ValueCell is a value of a server's sign-in as a field with its Save, which
// shows while the value is open or typed over. A save of a value that is
// still open says what is wrong with it and sends nothing.
export function ValueCell({ sign, field, fill, was }: { sign: SignIn; field: ValueKey; fill: Fill; was?: string }) {
  const [tried, setTried] = React.useState(false);
  const [busy, setBusy] = React.useState(false);
  const [refused, setRefused] = React.useState("");
  const input = React.useRef<HTMLInputElement>(null);
  const typed = fill.typed(sign);
  const open = isOpen(sign, typed, field);
  const change = changesOf(sign, typed)[field];
  const save = async () => {
    if (busy) return;
    setTried(true);
    if (open || change === undefined) { input.current?.focus(); return; }
    setBusy(true);
    setRefused("");
    const said = await fill.save(sign.server, { [field]: change });
    setBusy(false);
    setRefused(said);
    setTried(false);
  };
  return (
    <>
      {was !== undefined && <><span className="min-w-0 text-muted-foreground" data-was><FactText label={VALUE_LABEL[field]} text={was} /></span><Arrow /></>}
      <span className="flex w-full max-w-[420px] min-w-0"><ValueField inputRef={input} sign={sign} typed={typed} name={ofServer(VALUE_LABEL[field], sign.server)} field={field} tried={tried} onType={(text) => { setRefused(""); fill.type(sign, field, text); }} onEnter={() => void save()} /></span>
      {(open || change !== undefined) && <Button variant="outline" size="sm" onClick={() => void save()} disabled={busy} data-save-value={field}>{busy && <Loader2Icon className="animate-spin" />}{SAVE}</Button>}
      {open && <Chip tone="warn" data-fill-in={field}>{FILL_IN}</Chip>}
      {refused && <span className="w-full"><RefusedError subject={SAVE} heading={NOTHING_SAVED} message={refused} /></span>}
    </>
  );
}
