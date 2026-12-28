import * as React from "react";
import { ArrowDownIcon, ArrowUpIcon, UserRoundIcon, UsersIcon } from "lucide-react";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { KindIcon } from "@/components/kind-icon";
import type { Conversation, ConversationGroup, ConversationUser, Had, UserSort } from "@/lib/conversations";
import { nfmt } from "@/lib/config-words";
import { cutID, userKindOf } from "@/lib/session-words";
import { HEAD_WORD, LAST_ACTIVE, LAST_ACTIVITY, LIVE, agoShort, denied, groupName, harnessWord, lastWord, liveNow, moreMachines, neededApproval, resultOf } from "@/lib/transcript-list-words";
import { type Column, type GroupBy, hits } from "@/lib/transcript-lists";
import { cn } from "@/lib/utils";
import { absTime } from "@/lib/words";

// The tables of the Transcripts lists: one line for a row, numbers on the
// right, and a colour only on what was denied, needed approval or is live.

type Sorted = { by: string; order: "asc" | "desc" } | null;

type TableProps<R> = {
  columns: Column[];
  rows: R[];
  rowKey: (r: R) => string;
  rowName: (r: R) => string;
  head: (id: string) => string;
  cell: (id: string, r: R) => React.ReactNode;
  // sorts names the columns that sort, by the word that onSort takes.
  sorts: Record<string, string>;
  sorted: Sorted;
  onSort: (by: string) => void;
  onOpen: (r: R) => void;
};

// REST is the least width of the column that takes the rest. A window that
// leaves less scrolls the table sideways inside its place.
const REST = 150;

// ListTable is one table. A colgroup and a fixed layout keep every head box
// at its place, whatever the rows hold.
function ListTable<R>({ columns, rows, rowKey, rowName, head, cell, sorts, sorted, onSort, onOpen }: TableProps<R>) {
  const pad = (c: Column) => cn(c.gap ? "pr-3 pl-7" : "px-3", c.end ? "text-right" : "text-left");
  return (
    <table className="w-full table-fixed border-separate border-spacing-0 tabular-nums" style={{ minWidth: columns.reduce((sum, c) => sum + (c.width || REST), 0) }}>
      <colgroup>{columns.map((c) => <col key={c.id} style={{ width: c.width }} />)}</colgroup>
      <thead>
        <tr>
          {columns.map((c) => {
            const by = sorts[c.id];
            const on = !!by && sorted?.by === by;
            const Arrow = sorted?.order === "asc" ? ArrowUpIcon : ArrowDownIcon;
            return (
              <th key={c.id} scope="col" data-column={c.id} aria-sort={on ? (sorted?.order === "asc" ? "ascending" : "descending") : undefined} className={cn("sticky top-0 z-[2] h-9 border-b border-border bg-background text-caption font-normal whitespace-nowrap text-muted-foreground", pad(c), on && "text-foreground")}>
                {by ? (
                  <button type="button" onClick={() => onSort(by)} className="inline-flex h-7 cursor-pointer items-center gap-1 hover:text-foreground">
                    {head(c.id)}
                    {on && <Arrow className="size-3.5" aria-hidden="true" />}
                  </button>
                ) : head(c.id)}
              </th>
            );
          })}
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr
            key={rowKey(r)}
            data-row={rowKey(r)}
            tabIndex={0}
            aria-label={rowName(r)}
            className="scroll-mt-10 cursor-pointer -outline-offset-2! [&:hover>td]:bg-card"
            onClick={() => onOpen(r)}
            onKeyDown={(e) => { if (e.target === e.currentTarget && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); onOpen(r); } }}
          >
            {columns.map((c) => (
              <td key={c.id} data-column={c.id} className={cn("h-[42px] overflow-hidden border-b border-border py-2.5 align-top leading-[21px] text-ellipsis whitespace-nowrap", pad(c))}>{cell(c.id, r)}</td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const MUTED = "text-muted-foreground";
const Cut = ({ text, className }: { text?: string; className?: string }) => (text ? <span className={cn("block truncate", className)} title={text}>{text}</span> : null);

// StartCut is a value that is cut at its start, so that the end of a long
// path shows. The line runs right to left around a left-to-right box, which
// keeps the text whole and in order.
const StartCut = ({ text }: { text?: string }) => (text ? <span className={cn("block truncate text-left [direction:rtl]", MUTED)} title={text}><span dir="ltr">{text}</span></span> : null);

// Num is a count, muted at zero. One with onOpen is a button that opens what
// it counts.
function Num({ n = 0, className, label, onOpen }: { n?: number; className?: string; label?: string; onOpen?: () => void }) {
  if (!n) return <span className="text-muted-foreground/70">0</span>;
  if (!onOpen) return <span className={className}>{nfmt(n)}</span>;
  return (
    <button type="button" aria-label={label} onClick={(e) => { e.stopPropagation(); onOpen(); }} className={cn("-mx-1.5 cursor-pointer rounded-md px-1.5 underline-offset-3 hover:bg-pill hover:underline", className)}>{nfmt(n)}</button>
  );
}

function When({ iso, live, read }: { iso: string; live?: boolean; read: (iso: string) => string }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        {live
          ? <span className="text-ok" data-live><span className="mr-1.5 inline-block size-[7px] rounded-pill bg-current align-[1px]" aria-hidden="true" />{LIVE}</span>
          : <span className={MUTED}>{read(iso)}</span>}
      </TooltipTrigger>
      <TooltipContent>{absTime(iso)}</TooltipContent>
    </Tooltip>
  );
}

// Who is a user with the icon of the kind. A user whose name is not known
// shows the first characters of the id.
export function Who({ name, id, kind, strong }: { name?: string; id: string; kind?: string; strong?: boolean }) {
  const k = userKindOf(kind) || "person";
  return (
    <span className="flex min-w-0 items-center gap-2.5">
      <KindIcon kind={k} className={cn("shrink-0", k === "agent" ? "text-teal" : MUTED)} />
      <span className={cn("truncate", strong && "font-semibold")} title={name || id}>{name || cutID(id)}</span>
    </span>
  );
}

// Marked is a line with the searched text marked in it.
export function Marked({ line, q }: { line: string; q: string }) {
  return <>{hits(line, q).map(([part, on], i) => (on ? <mark key={i} className="bg-accent-bg text-inherit shadow-[inset_0_-2px_var(--accent)]">{part}</mark> : part))}</>;
}

type Common = { columns: Column[]; now: number };

const PEOPLE_SORTS: Record<string, UserSort> = { name: "name", sponsor: "sponsor", conversations: "conversations", denied: "denied", approvals: "approvals", last: "last" };

export const PeopleTable = React.memo(function PeopleTable({ columns, rows, sort, order, onSort, onOpen }: Common & {
  rows: ConversationUser[]; sort: UserSort; order: "asc" | "desc"; onSort: (by: UserSort) => void; onOpen: (u: ConversationUser, had?: Had) => void;
}) {
  const cell = (id: string, u: ConversationUser) => {
    switch (id) {
      case "name": return <Who name={u.username} id={u.user_id} kind={u.kind} strong />;
      case "sponsor": return <Cut text={u.sponsor} className={MUTED} />;
      case "machine": return (
        <span className={cn("flex min-w-0 items-baseline", MUTED)}>
          <Cut text={u.host} />
          {(u.hosts || 0) > 1 && (
            <Tooltip>
              <TooltipTrigger asChild><span className="ml-2 shrink-0 text-caption text-text-2" data-more-machines>{"+" + nfmt((u.hosts || 0) - 1)}</span></TooltipTrigger>
              <TooltipContent>{moreMachines((u.hosts || 0) - 1)}</TooltipContent>
            </Tooltip>
          )}
        </span>
      );
      case "latest": return <Cut text={u.latest} className="text-text-2" />;
      case "conversations": return <Num n={u.conversations} />;
      case "denied": return <Num n={u.denied} className="font-semibold text-danger" label={denied(u.denied || 0)} onOpen={() => onOpen(u, "denied")} />;
      case "approvals": return <Num n={u.approvals} className="font-semibold text-warn" label={neededApproval(u.approvals || 0)} onOpen={() => onOpen(u, "approval")} />;
      default: return <When iso={u.last_at} live={u.live} read={agoShort} />;
    }
  };
  return (
    <ListTable
      columns={columns} rows={rows} rowKey={(u) => u.user_id} rowName={(u) => u.username || u.user_id} cell={cell}
      head={(id) => HEAD_WORD[id] || LAST_ACTIVE} sorts={PEOPLE_SORTS} sorted={{ by: sort, order }} onSort={(by) => onSort(by as UserSort)} onOpen={(u) => onOpen(u)}
    />
  );
});

const TURN_SORTS = { last: "last" };

// TalkTable lists conversations. q is the searched text, which is marked in
// the line of the hit, and searched says that the rows stand in the order of
// their hits, which has no sort.
export const TalkTable = React.memo(function TalkTable({ columns, rows, q, searched, order, onSort, onOpen }: Common & {
  rows: Conversation[]; q: string; searched: boolean; order: "asc" | "desc"; onSort: () => void; onOpen: (c: Conversation) => void;
}) {
  const cell = (id: string, c: Conversation) => {
    switch (id) {
      case "question": {
        const line = c.question || c.preview || "";
        const hit = c.hit && c.hit.text !== line ? c.hit.text : "";
        return (
          <>
            <span className={cn("block truncate", !line && "font-mono text-muted-foreground")} title={line || c.id}>{line ? <Marked line={line} q={hit ? "" : q} /> : cutID(c.id)}</span>
            {hit && <span className="block truncate text-caption leading-5 text-muted-foreground" data-hit><Marked line={hit} q={q} /></span>}
          </>
        );
      }
      case "who": return <Who name={c.username} id={c.user_id} kind={c.kind} />;
      case "machine": return <Cut text={c.host} className={MUTED} />;
      case "folder": return <StartCut text={c.folder} />;
      case "harness": return <Cut text={c.harness && harnessWord(c.harness)} className={MUTED} />;
      case "calls": return <Num n={c.calls} />;
      case "result": {
        const r = resultOf(c);
        return r && <span className={r[0] === "denied" ? "text-danger" : "text-warn"}>{r[1]}</span>;
      }
      default: return <When iso={c.last_at} live={c.live} read={lastWord} />;
    }
  };
  return (
    <ListTable
      columns={columns} rows={rows} rowKey={(c) => c.id} rowName={(c) => c.question || c.preview || c.id} cell={cell}
      head={(id) => HEAD_WORD[id] || LAST_ACTIVITY} sorts={searched ? {} : TURN_SORTS} sorted={searched ? null : { by: "last", order }} onSort={onSort} onOpen={onOpen}
    />
  );
});

const GROUP_SORTS = { group: "group", conversations: "conversations", denied: "denied", approvals: "approvals" };
const groupKey = (g: ConversationGroup) => g.name || " " + (g.kind || "");

// GroupTable lists the sponsors or the swarms. strazad answers them with the
// most conversations first and has no other order, so a click on a head
// sorts here, and only while every group is loaded.
export const GroupTable = React.memo(function GroupTable({ columns, rows, by, whole, onOpen }: Common & { rows: ConversationGroup[]; by: GroupBy; whole: boolean; onOpen: (g: ConversationGroup, had: Had) => void }) {
  const [sorted, setSorted] = React.useState<{ by: string; order: "asc" | "desc" }>({ by: "conversations", order: "desc" });
  const shown = React.useMemo(() => {
    if (!whole) return rows;
    const s = sorted.order === "asc" ? 1 : -1;
    const n = (g: ConversationGroup) => g[sorted.by as "conversations" | "denied" | "approvals"] || 0;
    return [...rows].sort((a, b) => (sorted.by === "group" ? groupName(a, by).localeCompare(groupName(b, by)) : n(a) - n(b)) * s || b.conversations - a.conversations);
  }, [rows, whole, sorted, by]);
  const cell = (id: string, g: ConversationGroup) => {
    switch (id) {
      case "group": {
        const Icon = !g.name && g.kind === "person" ? UsersIcon : UserRoundIcon;
        const kind = by === "swarm" && (g.name || g.kind === "agent") ? "agent" : !g.name && g.kind === "service" ? "service" : null;
        return (
          <span className="flex min-w-0 items-center gap-2.5">
            {kind ? <KindIcon kind={kind} className={cn("shrink-0", kind === "agent" ? "text-teal" : MUTED)} /> : <Icon className={cn("size-4 shrink-0", MUTED)} aria-hidden="true" />}
            <span className="truncate font-semibold" title={groupName(g, by)}>{groupName(g, by)}</span>
          </span>
        );
      }
      case "users": return <Num n={g.users} />;
      case "live": return <Num n={g.live} className="text-ok" label={liveNow(g.live)} onOpen={() => onOpen(g, "live")} />;
      case "denied": return <Num n={g.denied} className="font-semibold text-danger" label={denied(g.denied || 0)} onOpen={() => onOpen(g, "denied")} />;
      case "approvals": return <Num n={g.approvals} className="font-semibold text-warn" label={neededApproval(g.approvals || 0)} onOpen={() => onOpen(g, "approval")} />;
      default: return <Num n={g.conversations} />;
    }
  };
  const onSort = (next: string) => setSorted((s) => (s.by === next ? { by: next, order: s.order === "desc" ? "asc" : "desc" } : { by: next, order: next === "group" ? "asc" : "desc" }));
  return (
    <ListTable
      columns={columns} rows={shown} rowKey={groupKey} rowName={(g) => groupName(g, by)} cell={cell}
      head={(id) => (id === "group" ? HEAD_WORD[by] : HEAD_WORD[id])} sorts={whole ? GROUP_SORTS : {}} sorted={whole ? sorted : null} onSort={onSort} onOpen={(g) => onOpen(g, "")}
    />
  );
});
