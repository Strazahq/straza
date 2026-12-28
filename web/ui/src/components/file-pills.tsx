import * as React from "react";
import { FileUpIcon } from "lucide-react";
import { Pill, ToolChip } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import type { DraftFileRow } from "@/lib/api";
import { FILE_COLUMN, FILE_HELP, type FileLimit, SENDS_FILE, alsoTakes, atMost, moreTypes, typesShown } from "@/lib/file-words";
import { cn } from "@/lib/utils";

// TypePills is one pill for each of the first types a file may have, and
// one that counts the rest. No pill wraps inside: a type wider than its box
// ends in an ellipsis and stands whole in its title. help adds the rest
// behind an (i).
function TypePills({ types, help }: { types: string[]; help?: boolean }) {
  const { shown, rest } = typesShown(types);
  return (
    <>
      {shown.map((t) => <Pill key={t} title={t} className="max-w-full" data-file-type><span className="min-w-0 truncate">{t}</span></Pill>)}
      {rest.length > 0 && (
        <span className="inline-flex items-center gap-1 whitespace-nowrap">
          <Pill data-more-types>{moreTypes(rest.length)}</Pill>
          {help && <HelpTip label={moreTypes(rest.length)} text={alsoTakes(rest)} />}
        </span>
      )}
    </>
  );
}

// FilePills says that a tool of a REST API server, or one argument of it,
// sends a file: word with its icon, and for each different limit its types
// and its largest file. The (i) stands on the line of the last pill and
// names the types that no pill does. Without a limit it draws nothing.
export function FilePills({ limits, word = SENDS_FILE, className }: { limits: FileLimit[] | undefined; word?: string; className?: string }) {
  if (!limits?.length) return null;
  const rest = [...new Set(limits.flatMap((l) => typesShown(l.types).rest))];
  return (
    <span className={cn("flex min-w-0 flex-wrap items-center gap-1", className)} data-file-pills>
      <Pill icon={FileUpIcon} data-sends-file>{word}</Pill>
      {limits.map((l, i) => (
        <React.Fragment key={i}>
          <TypePills types={l.types} />
          <span className="inline-flex items-center gap-1 whitespace-nowrap">
            <Pill data-file-size>{atMost(l.maxBytes)}</Pill>
            {i === limits.length - 1 && <HelpTip label={word} text={[FILE_HELP, rest.length ? alsoTakes(rest) : ""].filter(Boolean).join(" ")} />}
          </span>
        </React.Fragment>
      ))}
    </span>
  );
}

const CELL = "flex min-w-0 flex-wrap items-center gap-1 border-b border-border px-2.5 py-1.5 group-last/file:border-b-0";
const HEAD = "sticky top-0 border-b border-border bg-secondary px-2.5 py-1.5 text-caption font-semibold text-muted-foreground";

// FilesTable lists the tools that newly send files, under the line that
// says where to: the name, the types and the largest file of each, and then
// the line's note. It is drawn with spans, because the publish dialog holds
// it in the label of a tick.
export function FilesTable({ files, note }: { files: DraftFileRow[]; note?: string }) {
  return (
    <>
      <span role="table" className="grid max-h-[400px] min-w-0 grid-cols-[minmax(0,1fr)_minmax(0,1.5fr)_max-content] overflow-y-auto rounded-md border border-border bg-background" data-files-table>
        <span role="row" className="contents">
          {[FILE_COLUMN.tool, FILE_COLUMN.types, FILE_COLUMN.size].map((h) => <span key={h} role="columnheader" className={HEAD}>{h}</span>)}
        </span>
        {files.map((f, i) => (
          <span key={i} role="row" className="group/file contents" data-file-row={f.tool}>
            <span role="cell" className={CELL}><ToolChip>{f.tool}</ToolChip></span>
            <span role="cell" className={CELL}><TypePills types={f.types} help /></span>
            <span role="cell" className={CELL}><Pill data-file-size>{atMost(f.max_bytes)}</Pill></span>
          </span>
        ))}
      </span>
      {note && <span className="block" data-files-note>{note}</span>}
    </>
  );
}
