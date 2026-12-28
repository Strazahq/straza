import * as React from "react";
import { FixedHeaders, fieldId } from "@/components/rest/fixed-headers";
import { OpenAPIDrop } from "@/components/rest/openapi-drop";
import { RestToolsTable } from "@/components/rest/rest-tools-table";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ERROR, Field } from "@/components/wizard/parts";
import type { ApiError } from "@/lib/api";
import { importOpenAPI } from "@/lib/rest-api";
import {
  type HeaderRow, type OpenAPIImport, type RestHeader, type RestRows, type RestToolDoc, type Selection, baseProblem, headerProblems, newerRows, tickedTools, ticksProblem, toolsReady, withUpdate,
} from "@/lib/rest-model";
import { BASE_HINT, BASE_LABEL, NEWER_FILE, NO_ANSWER, PICK_ONE } from "@/lib/rest-words";
import { cn } from "@/lib/utils";
import { type Miss, sayOf } from "./server-change-connection";

// The two Change sheets of a published REST API server: its base address
// and fixed headers from the Connection card, and its tools from the Tools
// tab.

// HEADERS_ID leads the ids of the fixed headers' fields.
const HEADERS_ID = "cs-fixed";

// restAddressMisses lists what the address sheet cannot save without: a
// base address strazad would refuse, then each fixed header the console
// refuses itself, in the console's own sentence. credential is the header
// the stored credential travels in.
export function restAddressMisses(url: string, rows: HeaderRow[], credential: string): Miss[] {
  const text = baseProblem(url.trim());
  const base = text ? [{ id: "cs-base", text }] : [];
  const says = headerProblems(rows, credential);
  return [...base, ...rows.flatMap((r, i) => { const s = says[i]; return s ? [{ id: fieldId(HEADERS_ID, r, s.field), text: s.text }] : []; })];
}

type AddressProps = {
  url: string;
  set: (url: string) => void;
  headers: HeaderRow[];
  setHeaders: (rows: HeaderRow[]) => void;
  credential: string;
  misses: Miss[];
  // tries counts the saves that could not go, so every header row shows its
  // sentence after the first.
  tries: number;
};

// RestAddressFields is the address sheet's base address, then the fixed
// headers every request carries.
export function RestAddressFields({ url, set, headers, setHeaders, credential, misses, tries }: AddressProps) {
  const error = sayOf(misses, "cs-base");
  return (
    <>
      <Field id="cs-base" label={BASE_LABEL} error={error} hint={BASE_HINT}>
        <Input id="cs-base" spellCheck={false} autoComplete="off" className="font-mono" aria-invalid={!!error || undefined}
          aria-describedby="cs-base-say" value={url} onChange={(e) => set(e.target.value)} />
      </Field>
      <FixedHeaders id={HEADERS_ID} rows={headers} says={headerProblems(headers, credential)} say={tries > 0} onRows={setHeaders} />
    </>
  );
}

// TOOLS_ID is the block of the tools table, which a save that cannot go
// focuses first.
const TOOLS_ID = "cs-rest-tools";

// restToolsMisses lists what the tools sheet cannot save without: the
// checks of the wizard's Tools step under the server's name. Its sentence
// is the count's, and "" when a field of a ticked tool holds the save.
export function restToolsMisses(rows: RestRows, server: string): Miss[] {
  if (toolsReady(rows.tools, rows.selection, server)) return [];
  return [{ id: TOOLS_ID, text: ticksProblem(tickedTools(rows.tools, rows.selection).length) }];
}

// Read is the newer file read last: its name and the import route's answer.
type Read = { name: string; answer: OpenAPIImport };

type ToolsProps = {
  name: string;
  stored: RestToolDoc[];
  // headers are the fixed headers of the server's document.
  headers: RestHeader[] | undefined;
  rows: RestRows;
  setRows: (update: (rows: RestRows) => RestRows) => void;
  misses: Miss[];
  // tries counts the saves that could not go, so every ticked tool shows
  // its sentences after the first and the first field with one takes the
  // focus.
  tries: number;
};

// RestToolsFields is the body of the Change tools sheet: the link that
// shows and hides the drop zone of a newer file, and the tools table
// without its line about a tool not ticked. A file is read by the import
// route under the server's name. Its answer adds the operations no stored
// tool has and offers each stored tool it holds otherwise its update
// (newerRows), and a refusal or no answer leaves the rows as they were.
export function RestToolsFields({ name, stored, headers, rows, setRows, misses, tries }: ToolsProps) {
  const [show, setShow] = React.useState(false);
  const [read, setRead] = React.useState<Read | null>(null);
  const [pending, setPending] = React.useState("");
  const [error, setError] = React.useState("");
  const box = React.useRef<HTMLDivElement>(null);
  const alive = React.useRef(true);
  React.useEffect(() => () => { alive.current = false; }, []);
  React.useEffect(() => {
    if (tries) box.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [tries]);

  const onFile = (file: string, bytes: ArrayBuffer) => {
    setPending(file);
    setError("");
    importOpenAPI(name, bytes).then(
      (answer) => {
        if (!alive.current) return;
        setPending("");
        setRead({ name: file, answer });
        setRows((was) => newerRows(stored, answer.tools, was));
      },
      (e) => {
        if (!alive.current) return;
        const err = e as ApiError;
        setPending("");
        setError(err.unreachable ? NO_ANSWER : err.message);
      },
    );
  };
  const onSelection = React.useCallback((update: (s: Selection) => Selection) => setRows((r) => ({ ...r, selection: update(r.selection) })), [setRows]);
  const onUpdate = React.useCallback((key: string, on: boolean) => setRows((r) => withUpdate(r, key, on)), [setRows]);
  const pick = tries > 0 && sayOf(misses, TOOLS_ID) === PICK_ONE;

  return (
    <div className="flex flex-col gap-3">
      <div className="flex justify-end">
        <Button variant="link" className="h-auto p-0 text-caption" aria-expanded={show} onClick={() => setShow((s) => !s)}>{NEWER_FILE}</Button>
      </div>
      {show && (
        <OpenAPIDrop id="cs-openapi" fileName={pending || read?.name || ""} answer={pending ? null : read?.answer ?? null} pending={!!pending} checked={false} error={error} onFile={onFile} />
      )}
      <div ref={box} id={TOOLS_ID} tabIndex={-1} className="flex flex-col gap-2 outline-none">
        {pick && <p className={cn(ERROR, "m-0")}>{PICK_ONE}</p>}
        <RestToolsTable
          tools={rows.tools}
          leftOut={read?.answer.left_out ?? []}
          incomplete={!!read?.answer.incomplete}
          selection={rows.selection}
          onSelection={onSelection}
          server={name}
          checked={tries > 0}
          notInFile={rows.notInFile}
          updates={rows.updates}
          updated={rows.updated}
          onUpdate={onUpdate}
          headers={headers}
          hideTickLine
          narrow
        />
      </div>
    </div>
  );
}
