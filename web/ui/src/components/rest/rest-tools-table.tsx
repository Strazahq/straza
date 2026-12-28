import * as React from "react";
import { ChevronRightIcon, PencilIcon } from "lucide-react";
import { Chip, Pill, Tag, ToolChip } from "@/components/chip";
import { FilePills } from "@/components/file-pills";
import { HelpTip } from "@/components/help-tip";
import { PATH_WRAP, PathText } from "@/components/path-text";
import { Segmented } from "@/components/segmented";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Code, ERROR, Fold } from "@/components/wizard/parts";
import { FILE, fileLimits, requestWords } from "@/lib/file-words";
import {
  type AddressFrom, type FileUpdate, type ImportTool, type KeyChange, type LeftOutOp, type Member, type RestHeader, type Selection, type ToolEdit, addressFrom, addressProblem, applied, changesData, keysOf, membersOf, ticksProblem, toolProblems, withEdit,
  withTick,
} from "@/lib/rest-model";
import {
  ACCESS_FILTER, ACCESS_GROUP, ADDRESS, AT_MOST, CHANGED_IN_FILE, DESC_INPUT, FILTER_PH, FIXED_DROPPED, FIXED_KEPT, HEAD, INCOMPLETE, INCOMPLETE_COMMAND, KEY_CHANGE, KEY_HEAD, NAME_INPUT, NOT_IN_FILE,
  NO_FIXED, OVER_LIMIT, PARAMS_BUTTON, PARAM_DESC_INPUT, READ_OFF, REQUIRED, TAG_ANY, TOOLS_LINE, UPDATED, USE, USE_WORDS, accessOf, leftOutFold, noteHelp, noteWord, tickedWords,
} from "@/lib/rest-words";
import { EDITOR_HEAD, NO_DESCRIPTION, NO_TOOL_MATCHES, toolTick } from "@/lib/role-words";
import { cn } from "@/lib/utils";

export type RestToolsTableProps = {
  // tools are the operations that can be tools, and leftOut the ones a REST
  // API server cannot take, both as the import route answered them.
  tools: ImportTool[];
  leftOut: LeftOutOp[];
  // incomplete says the route stopped before the end of the file.
  incomplete: boolean;
  // selection is held by the caller, and every change goes through
  // onSelection.
  selection: Selection;
  onSelection: (update: (s: Selection) => Selection) => void;
  // server is the server's name, for the length of a served tool name.
  server: string;
  // checked says the step was checked, so every ticked tool shows the
  // sentences of its fields.
  checked: boolean;
  // notInFile are the keys of the stored tools a newer file does not hold,
  // and hideTickLine leaves out the line about a tool not ticked, both on
  // the Change tools sheet of a published server.
  notInFile?: ReadonlySet<string>;
  hideTickLine?: boolean;
  // narrow says the table stands in the 920 px Change tools sheet, where
  // the Request column is 150 px so What it does keeps its room.
  narrow?: boolean;
  // headers are the server's fixed headers. Straza sends them with every
  // call, so no note says that one of them is not sent.
  headers?: RestHeader[];
  // updates holds the update a newer file offers each stored tool it holds
  // otherwise, updated the keys the admin updated, and onUpdate asks for
  // an update or its undo, all on the Change tools sheet.
  updates?: ReadonlyMap<string, FileUpdate>;
  updated?: ReadonlySet<string>;
  onUpdate?: (key: string, on: boolean) => void;
};

type AccessFilter = "all" | "read" | "write" | "destructive";
const ACCESSES = ["read", "write", "destructive"];
// The tag filter's value is "*" for any tag, and "t:" and the tag's text
// for one tag, so no tag of the file can be taken for any.
const ANY_TAG = "*";

// An input in a cell looks like the cell's text until the pointer or the
// focus is on it.
const CELL_IN = "h-auto rounded-md border-transparent bg-transparent px-1.5 py-[3px] shadow-none hover:border-border hover:bg-background dark:bg-transparent aria-invalid:border-danger";

// The line that a file was read only in part, before the table, in the
// form of a warning that stays.
const [INCOMPLETE_LEAD] = INCOMPLETE.split(INCOMPLETE_COMMAND);

// RestToolsTable is the body of the Tools step and of the Change tools
// sheet: the operations of an OpenAPI file as rows that are ticked, named,
// described and given their access in place, each with its parameters
// under it, and the operations left out. Text from the file is a stranger's
// text and is only ever drawn as text. Each row is memoized with callbacks
// that never change, so a tick or a keystroke renders its own row and none
// of the others. A name two ticked tools share renders both.
export function RestToolsTable({ tools, leftOut, incomplete, selection, onSelection, server, checked, notInFile, hideTickLine, narrow, headers, updates, updated, onUpdate }: RestToolsTableProps) {
  const id = React.useId();
  const keys = React.useMemo(() => keysOf(tools), [tools]);
  const tags = React.useMemo(() => [...new Set(tools.flatMap((t) => t.tags))], [tools]);
  const [filter, setFilter] = React.useState("");
  const [access, setAccess] = React.useState<AccessFilter>("all");
  const [tag, setTag] = React.useState(ANY_TAG);
  // touched are the rows whose name or description was edited, which show
  // their sentences before the step is checked.
  const [touched, setTouched] = React.useState<ReadonlySet<string>>(() => new Set());
  const latest = React.useRef(onSelection);
  const latestUpdate = React.useRef(onUpdate);
  React.useLayoutEffect(() => {
    latest.current = onSelection;
    latestUpdate.current = onUpdate;
  });
  const onTick = React.useCallback((key: string, on: boolean) => latest.current((s) => withTick(s, key, on)), []);
  const onUpdateRow = React.useCallback((key: string, on: boolean) => latestUpdate.current?.(key, on), []);
  const onEdit = React.useCallback((key: string, edit: ToolEdit) => {
    if (edit.name !== undefined || edit.description !== undefined) setTouched((t) => (t.has(key) ? t : new Set(t).add(key)));
    latest.current((s) => withEdit(s, key, edit));
  }, []);

  const counts: Record<AccessFilter, number> = { all: tools.length, read: 0, write: 0, destructive: 0 };
  const shown: number[] = [];
  const words = filter.trim().toLowerCase();
  // A newer file may not hold the tag picked, and then every tag is shown.
  const wanted = tag.startsWith("t:") && tags.includes(tag.slice(2)) ? tag.slice(2) : null;
  // names are the names of the tools with their edits, and named counts
  // the ticked tools of each name.
  const names = tools.map((t, i) => selection.edits.get(keys[i])?.name ?? t.tool.name);
  const named = new Map<string, number>();
  let ticked = 0;
  tools.forEach((t, i) => {
    const name = names[i];
    const acc = selection.edits.get(keys[i])?.access ?? t.tool.access;
    if (selection.ticked.has(keys[i])) {
      ticked++;
      named.set(name, (named.get(name) ?? 0) + 1);
    }
    if (acc === "read" || acc === "write" || acc === "destructive") counts[acc]++;
    if (words && !name.toLowerCase().includes(words) && !requestWords(t.tool.request).toLowerCase().includes(words)) return;
    if (access !== "all" && acc !== access) return;
    if (wanted !== null && !t.tags.includes(wanted)) return;
    shown.push(i);
  });
  const over = ticksProblem(ticked) === OVER_LIMIT;
  // One text, so a row that is memoized sees no change where there is none.
  const sent = (headers ?? []).map((h) => h.name.toLowerCase()).join(" ");
  const fromOf = (tool: ImportTool["tool"]) => (tool.request.address ? JSON.stringify(addressFrom(tool, tools, selection)) : "");

  return (
    <div className="flex flex-col gap-3">
      {!hideTickLine && <p className="m-0 max-w-[80ch] text-dense text-muted-foreground">{TOOLS_LINE}</p>}
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-2">
        <Input aria-label={FILTER_PH} placeholder={FILTER_PH} value={filter} onChange={(e) => setFilter(e.target.value)} className="h-8 w-[220px]" />
        <Segmented<AccessFilter>
          label={ACCESS_GROUP}
          value={access}
          onChange={setAccess}
          options={(["all", "read", "write", "destructive"] as const).map((k) => ({ value: k, label: ACCESS_FILTER[k], count: counts[k] }))}
        />
        {tags.length > 0 && (
          <Select value={wanted === null ? ANY_TAG : tag} onValueChange={setTag}>
            <SelectTrigger size="sm" aria-label={TAG_ANY} className="h-8 w-[150px]"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value={ANY_TAG}>{TAG_ANY}</SelectItem>
              {tags.map((t) => <SelectItem key={t} value={"t:" + t}>{t}</SelectItem>)}
            </SelectContent>
          </Select>
        )}
        <Pill data-tools-pill>{tickedWords(ticked, tools.length)}</Pill>
        <Pill data-tools-pill>{AT_MOST}</Pill>
      </div>
      {over && <p className={cn(ERROR, "m-0")}>{OVER_LIMIT}</p>}
      {incomplete && (
        <div className="flex flex-col gap-2 rounded-md border border-warn/40 bg-warn-bg px-3 py-2 text-caption leading-snug text-foreground" data-incomplete>
          <p className="m-0">{INCOMPLETE_LEAD}</p>
          <Code>{INCOMPLETE_COMMAND}</Code>
        </div>
      )}

      <div className="overflow-hidden rounded-md border border-border">
        <Table className="min-w-[760px] table-fixed">
          <colgroup>
            <col className="w-[34px]" />
            {/* The Tool column holds a name and its widest chip, changed in the file, at its indent. */}
            <col className="w-[204px]" />
            <col />
            <col className="w-[186px]" />
            <col className={narrow ? "w-[150px]" : "w-[22%]"} />
          </colgroup>
          <TableHeader>
            <TableRow>
              <TableHead className="px-2" />
              <TableHead>{EDITOR_HEAD.tool}</TableHead>
              <TableHead>{EDITOR_HEAD.what}</TableHead>
              <TableHead>{HEAD.access}</TableHead>
              <TableHead>{HEAD.request}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {shown.length === 0 && (
              <TableRow>
                <TableCell colSpan={5} className="text-muted-foreground">{NO_TOOL_MATCHES}</TableCell>
              </TableRow>
            )}
            {shown.map((i) => (
              <ToolRow
                key={keys[i]}
                id={id + i}
                rowKey={keys[i]}
                item={tools[i]}
                edit={selection.edits.get(keys[i])}
                on={selection.ticked.has(keys[i])}
                twin={selection.ticked.has(keys[i]) && (named.get(names[i]) ?? 0) > 1}
                say={checked || touched.has(keys[i])}
                absent={!!notInFile?.has(keys[i])}
                update={updates?.get(keys[i])}
                updated={!!updated?.has(keys[i])}
                server={server}
                sent={sent}
                from={fromOf(tools[i].tool)}
                exists={!!narrow}
                onTick={onTick}
                onEdit={onEdit}
                onUpdate={onUpdateRow}
              />
            ))}
          </TableBody>
        </Table>
      </div>

      {leftOut.length > 0 && (
        <Fold title={leftOutFold(leftOut.length)}>
          <div className="flex flex-col gap-2 px-3 py-2.5">
            {leftOut.map((l, i) => (
              <div key={i} data-left-out className="flex flex-wrap items-center gap-1.5">
                <Tag className={PATH_WRAP}><PathText>{(l.method ? l.method + " " : "") + l.path}</PathText></Tag>
                <span className="text-dense text-text-2">{l.reason}</span>
              </div>
            ))}
          </div>
        </Fold>
      )}
    </div>
  );
}

type RowProps = {
  id: string;
  rowKey: string;
  item: ImportTool;
  edit: ToolEdit | undefined;
  on: boolean;
  // twin says another ticked tool has this tool's name.
  twin: boolean;
  // say lets a ticked row show the sentences of its fields.
  say: boolean;
  // absent says the row is a stored tool a newer file does not hold.
  absent: boolean;
  // update is what a newer file offers the stored tool, and updated says
  // the admin took it.
  update: FileUpdate | undefined;
  updated: boolean;
  server: string;
  // sent are the names of the server's fixed headers, and exists says the
  // server is published, for the help of a note.
  sent: string;
  exists: boolean;
  // from is the tools whose answers hold the address this tool sends a file
  // to, an AddressFrom list as JSON, and "" for a tool with a path.
  from: string;
  onTick: (key: string, on: boolean) => void;
  onEdit: (key: string, edit: ToolEdit) => void;
  onUpdate: (key: string, on: boolean) => void;
};

// MEMBER is the grid of one parameter: its name, its pills and its words.
// ADDRESS_LABEL is the label of a line under the parameter address.
const MEMBER = "grid grid-cols-[minmax(120px,max-content)_auto_minmax(0,1fr)] items-center gap-2";
const ADDRESS_LABEL = "text-caption leading-6 font-semibold text-muted-foreground";

// memberEdit is the edit of the description of one parameter or body
// member.
const memberEdit = (m: Member, description: string): ToolEdit =>
  m.place === "params" ? { params: { [m.name]: description } } : { body: { [m.name]: description } };

// ToolRow is one tool, and under it, when it is open, its parameters and
// body members with their descriptions. Its sentences show under its
// fields once it is ticked and the step is checked or the row edited. A
// stored tool a newer file changes carries one chip under its name, and
// under its row, open without a click, the switch between the stored
// request and the file's, the keys the file adds and removes, and its
// parameters when it is open. A tool that sends a file to an address opens
// to the argument address too, with where it may be, and says under
// its request when one of those is not ticked.
const ToolRow = React.memo(function ToolRow({ id, rowKey, item, edit, on, twin, say, absent, update, updated, server, sent, exists, from, onTick, onEdit, onUpdate }: RowProps) {
  const [open, setOpen] = React.useState(false);
  const tool = applied(item.tool, edit);
  const problems = toolProblems(tool, server, twin);
  const members = membersOf(tool);
  const address = tool.request.address;
  const sources: AddressFrom[] = from ? JSON.parse(from) : [];
  // What is missing for the address comes from a tick of another row, so it
  // is said at once.
  const addressSay = on ? addressProblem(sources) : "";
  const shown = (s: string) => (on && say ? s : "");
  const nameSay = shown(problems.name), descSay = shown(problems.description), accessSay = shown(problems.access);
  const label = tool.name || item.tool.name;
  const method = tool.request.method;
  // The headers a note names stay out once the server sends them.
  const about = (note: string) => (item.names?.[note] ?? []).filter((n) => note !== "header-not-sent" || !sent.split(" ").includes(n.toLowerCase()));
  const notes = item.notes.filter((n) => n !== "header-not-sent" || about(n).length > 0);
  const list = open && (
    <div className="flex flex-col gap-1.5" data-members-of={rowKey}>
      {address && (
        <div className={MEMBER} data-member={ADDRESS.name} data-address>
          <span className="flex min-w-0 items-center"><Tag>{ADDRESS.name}</Tag></span>
          <span className="flex items-center gap-1.5"><Pill data-member-pill>{REQUIRED}</Pill></span>
          <span data-member-text className="px-1.5 text-dense text-text-2">{ADDRESS.says}</span>
          <dl className="col-span-2 col-start-2 m-0 grid grid-cols-[max-content_minmax(0,1fr)] items-start gap-x-3 gap-y-1.5">
            <dt className={ADDRESS_LABEL}>{ADDRESS.at}</dt>
            <dd className="m-0 flex flex-wrap gap-1.5">{(address.hosts || []).map((h) => <Tag key={h} className="whitespace-normal break-all" data-address-host>{h}</Tag>)}</dd>
            {sources.length > 0 && <dt className={ADDRESS_LABEL}>{ADDRESS.from}</dt>}
            {sources.length > 0 && (
              <dd className="m-0 flex flex-col gap-1.5">
                {sources.map((f, i) => (
                  <span key={i} className="flex min-h-6 flex-wrap items-center gap-1.5" data-address-from>
                    <ToolChip>{f.name}</ToolChip>
                    <code className={cn(CODE, "break-all")}>{f.place}</code>
                  </span>
                ))}
              </dd>
            )}
          </dl>
        </div>
      )}
      {members.map((m) => (
        <div key={m.place + ":" + m.name} data-member={m.name} className={MEMBER}>
          <span className="flex min-w-0 items-center"><Tag className="whitespace-normal break-all">{m.name}</Tag></span>
          <span className="flex items-center gap-1.5">
            <Pill data-member-pill>{m.where}</Pill>
            {m.required && <Pill data-member-pill>{REQUIRED}</Pill>}
          </span>
          {m.description === null ? (
            <span data-member-text className="px-1.5 text-dense text-muted-foreground">{NO_DESCRIPTION}</span>
          ) : (
            <Input
              aria-label={PARAM_DESC_INPUT}
              value={m.description}
              title={m.description || undefined}
              placeholder={NO_DESCRIPTION}
              onChange={(e) => onEdit(rowKey, memberEdit(m, e.target.value))}
              className={cn(CELL_IN, "text-dense text-ellipsis text-text-2 md:text-dense")}
            />
          )}
          <FilePills limits={m.files} word={FILE} className="col-span-2 col-start-2" />
        </div>
      ))}
    </div>
  );
  return (
    <>
      <TableRow data-rest-tool={rowKey} data-on={on || undefined} className={cn(on ? "bg-accent-bg" : "opacity-70")}>
        <TableCell className="px-2 pt-2.5 align-top">
          <input type="checkbox" aria-label={toolTick(label)} checked={on} onChange={(e) => onTick(rowKey, e.target.checked)}
            aria-invalid={addressSay ? true : undefined} aria-describedby={addressSay ? id + "-address" : undefined} className="size-3.5 align-middle accent-[var(--link)]" />
        </TableCell>
        <TableCell className="align-top whitespace-normal">
          <div className="flex min-w-0 flex-col items-start gap-[3px]">
            <div className="flex w-full min-w-0 items-center gap-0.5">
              {members.length > 0 || address ? (
                <button
                  type="button"
                  aria-expanded={open}
                  aria-label={PARAMS_BUTTON}
                  onClick={() => setOpen((o) => !o)}
                  className="inline-grid h-6 w-5 shrink-0 place-items-center rounded-md text-muted-foreground outline-none hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50"
                >
                  <ChevronRightIcon className={cn("size-3.5 transition-transform", open && "rotate-90")} aria-hidden="true" />
                </button>
              ) : (
                <span className="w-5 shrink-0" aria-hidden="true" />
              )}
              <Input
                aria-label={NAME_INPUT}
                value={tool.name}
                maxLength={61}
                spellCheck={false}
                aria-invalid={nameSay ? true : undefined}
                aria-describedby={nameSay ? id + "-name" : undefined}
                onChange={(e) => onEdit(rowKey, { name: e.target.value.trim() })}
                className={cn(CELL_IN, "font-mono text-caption text-foreground md:text-caption")}
              />
            </div>
            {nameSay && <p id={id + "-name"} data-say="name" className={cn(ERROR, "m-0 pl-[22px]")}>{nameSay}</p>}
            {notes.map((n, i) => {
              const help = noteHelp(n, { names: about(n), encoding: (update?.tool ?? tool).request.encoding, exists });
              return (
                <span key={i} className="ml-[22px] flex items-center gap-1">
                  <Chip tone="plain" icon={PencilIcon} data-note>{noteWord(n)}</Chip>
                  {help && <HelpTip label={noteWord(n)} text={help} />}
                </span>
              );
            })}
            {absent && <Chip tone="plain" className="ml-[22px]" data-not-in-file>{NOT_IN_FILE}</Chip>}
            {update && <Chip tone={updated ? "accent" : "plain"} className="ml-[22px]" data-update-chip>{updated ? UPDATED : CHANGED_IN_FILE}</Chip>}
          </div>
        </TableCell>
        <TableCell className="align-top whitespace-normal">
          {/* A description that does not fit ends in an ellipsis until the
              field is focused, and its full text is the field's title. */}
          <Input
            aria-label={DESC_INPUT}
            value={tool.description}
            title={tool.description || undefined}
            placeholder={NO_DESCRIPTION}
            aria-invalid={descSay ? true : undefined}
            aria-describedby={descSay ? id + "-desc" : undefined}
            onChange={(e) => onEdit(rowKey, { description: e.target.value })}
            className={cn(CELL_IN, "text-dense text-ellipsis text-text-2 md:text-dense")}
          />
          {descSay && <p id={id + "-desc"} data-say="description" className={cn(ERROR, "m-0")}>{descSay}</p>}
        </TableCell>
        <TableCell className="align-top whitespace-normal">
          <Segmented
            label={accessOf(label)}
            value={ACCESSES.includes(tool.access) ? tool.access : null}
            onChange={(v) => onEdit(rowKey, { access: v })}
            options={ACCESSES.map((a) => (a === "read" && changesData(method) ? { value: a, label: a, disabled: true, title: READ_OFF } : { value: a, label: a }))}
            className="max-w-none [&>button]:px-1.5 [&>button]:py-0.5 [&>button]:text-caption"
          />
          {accessSay && <p data-say="access" className={cn(ERROR, "m-0")}>{accessSay}</p>}
        </TableCell>
        <TableCell className="align-top whitespace-normal">
          <Tag className={PATH_WRAP}><PathText>{requestWords(tool.request)}</PathText></Tag>
          {addressSay && <p id={id + "-address"} data-say="address" className={cn(ERROR, "m-0")}>{addressSay}</p>}
          <FilePills limits={fileLimits(tool.body)} className="mt-1.5" />
        </TableCell>
      </TableRow>
      {update && (
        <TableRow data-file-update={rowKey} className={cn("even:bg-transparent hover:bg-transparent", on ? "bg-accent-bg even:bg-accent-bg hover:bg-accent-bg" : "opacity-70")}>
          <TableCell colSpan={5} className="pt-1 pr-3 pb-3 pl-[42px] whitespace-normal">
            <div className="flex flex-col gap-2">
              <div className="flex items-center gap-2.5">
                <span className="text-caption font-semibold text-muted-foreground">{USE}</span>
                <Segmented
                  label={USE}
                  value={updated ? "file" : "stored"}
                  onChange={(v) => { if ((v === "file") !== updated) onUpdate(rowKey, v === "file"); }}
                  options={[{ value: "stored", label: USE_WORDS.stored }, { value: "file", label: USE_WORDS.file }]}
                />
              </div>
              {update.keys.length > 0 && <KeyTable keys={update.keys} updated={updated} />}
              {list}
            </div>
          </TableCell>
        </TableRow>
      )}
      {!update && list && (
        <TableRow className="bg-card even:bg-card hover:bg-card">
          <TableCell />
          <TableCell colSpan={4} className="px-2.5 pt-2 pb-2.5 whitespace-normal">{list}</TableCell>
        </TableRow>
      )}
    </>
  );
});

// CODE is a value as the server page's facts draw it.
const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";

// valueText is a fixed value as written in the document: a text as it is,
// any other value as JSON.
const valueText = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v));

// KeyTable is the table of the keys a newer file adds to a stored tool and
// removes from it, each with where it travels. A removed key's fixed values
// are dropped with the file's request and kept with the stored one.
function KeyTable({ keys, updated }: { keys: KeyChange[]; updated: boolean }) {
  return (
    <div className="overflow-hidden rounded-md border border-border bg-background">
      <Table className="table-fixed">
        <colgroup>
          <col className="w-[28%]" />
          <col className="w-[20%]" />
          <col className="w-[22%]" />
          <col />
        </colgroup>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead>{KEY_HEAD.key}</TableHead>
            <TableHead>{KEY_HEAD.where}</TableHead>
            <TableHead>{KEY_HEAD.file}</TableHead>
            <TableHead>{KEY_HEAD.fixed}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {keys.map((k, i) => (
            <TableRow key={i} data-key-change={k.change} className="even:bg-transparent hover:bg-transparent">
              <TableCell className="whitespace-normal"><Tag className="whitespace-normal break-all" data-key>{k.name}</Tag><FilePills limits={k.files} word={FILE} className="mt-1" /></TableCell>
              <TableCell className="whitespace-normal"><Pill data-where>{k.where}</Pill></TableCell>
              <TableCell><Chip tone={k.change === "added" ? "accent" : "warn"}>{KEY_CHANGE[k.change]}</Chip></TableCell>
              <TableCell className="whitespace-normal">
                {k.fixed.length === 0 ? <span className="text-text-2">{NO_FIXED}</span> : (
                  <span className="flex flex-wrap items-center gap-1.5">
                    {k.fixed.map((v, j) => <code key={j} className={cn(CODE, "break-all")} data-fixed>{valueText(v)}</code>)}
                    {updated ? <Chip tone="warn">{FIXED_DROPPED}</Chip> : <Pill data-kept>{FIXED_KEPT}</Pill>}
                  </span>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}
