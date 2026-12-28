import * as React from "react";
import { BanIcon, ChevronRightIcon, CopyIcon, FileIcon, GlobeIcon, HandIcon, type LucideIcon, TerminalIcon } from "lucide-react";
import { KIND_ICON, KindIcon } from "@/components/kind-icon";
import { copyText } from "@/lib/clipboard";
import { COPIED } from "@/lib/audit-words";
import type { AuditRow } from "@/lib/api";
import type { Turn } from "@/lib/conversations";
import { Markdown, Plain } from "@/lib/markdown";
import type { Act, Exchange, Reply, SessionStart, Subagent } from "@/lib/reader-model";
import { COPY, DENIED, NEEDED_APPROVAL, NOTES, RUNNING, WORKING, actions, clock, clocks, denied, firstSentence, hits, neededApproval, newSession, subagents, waited } from "@/lib/reader-words";
import type { ActivityCall } from "@/lib/session-activity";
import { DENIED_BY_DEFAULT } from "@/lib/session-words";
import { BODY_MISSING, truncatedLine } from "@/lib/transcript-words";
import { cn } from "@/lib/utils";
import { absTime } from "@/lib/words";

// The parts of one exchange: the question in its box, one line for the
// work, and the answer.

// Stage is what every exchange on the page shares. asker and answerer name
// the two sides, and current is the turn the search stands at.
export type Stage = {
  asker: string;
  askerIsAgent: boolean;
  answerer: string;
  search: string;
  current: string;
  open: ReadonlySet<string>;
  onFold: (exchange: string) => void;
  onRecord: (r: AuditRow) => void;
  onSub: (key: string) => void;
  hitsOf: (sub: string) => number;
};

// CURRENT makes the marks of the turn the search stands at the strong ones.
const CURRENT = "data-current:[&_mark]:bg-primary data-current:[&_mark]:text-background data-current:[&_mark]:shadow-none";
// INSIDE draws the focus line inside a row, whose neighbours leave no room
// around it.
const INSIDE = "focus-visible:-outline-offset-2!";

// Dot stands between two facts of one line. It is text, so that the line
// reads and copies as words apart.
export const Dot = () => <span className="mx-1 whitespace-pre"> · </span>;

export function LiveMark({ word }: { word: string }) {
  return <span className="whitespace-nowrap text-ok"><span className="mr-1.5 inline-block size-[7px] rounded-full bg-current align-[1px]" aria-hidden="true" />{word}</span>;
}

export const Time = ({ iso, words }: { iso: string; words?: string }) => <time dateTime={iso} title={absTime(iso)} className="text-caption text-muted-foreground tabular-nums">{words || clock(iso)}</time>;

// Lost says that the store no longer holds a text, with the hash the audit
// chain keeps of it, and Cut that a text was longer than what is stored.
function Rest({ turn }: { turn: Turn }) {
  return (
    <>
      {turn.body_missing && <p className="m-0 text-dense text-danger" data-body-missing>{BODY_MISSING + " Hash "}<span className="font-mono text-caption [overflow-wrap:anywhere]">{turn.content_hash}</span></p>}
      {turn.truncated && <p className="m-0 mt-3 text-caption text-muted-foreground [overflow-wrap:anywhere]" data-truncated>{truncatedLine(turn.content_hash)}</p>}
    </>
  );
}

function Question({ e, turn, stage }: { e: Exchange; turn: Turn; stage: Stage }) {
  return (
    <div className={cn("rounded-md bg-secondary px-[18px] pt-3.5 pb-4", CURRENT)} data-turn={turn.id} data-current={turn.id === stage.current || undefined}>
      <header className="mb-1 flex min-h-6 items-center gap-2 text-dense">
        {stage.askerIsAgent && <KindIcon kind="agent" className="text-teal" />}
        <b className="font-semibold">{stage.asker}</b>
        <Time iso={e.at} />
      </header>
      {!turn.body_missing && <p className="m-0 text-read leading-[26px] whitespace-pre-wrap [overflow-wrap:anywhere]"><Plain text={turn.content} search={stage.search} /></p>}
      <Rest turn={turn} />
    </div>
  );
}

// callIcon is the icon a call leads with.
function callIcon(call: ActivityCall): LucideIcon {
  if (call.kind === "mcp") return KIND_ICON.server;
  if (call.kind === "shell") return TerminalIcon;
  if (call.kind === "file") return FileIcon;
  return call.kind === "net" ? GlobeIcon : KIND_ICON.tool;
}

// callWords is a call as its word and what it names: the server and the
// tool, the tool's word and its path or host, or a command alone.
const callWords = (call: ActivityCall): [string, string] =>
  call.kind === "mcp" ? [call.server, call.tool] : call.kind === "shell" ? ["", call.command] : [call.word, call.target];

// ActLine is one tool call, which opens its audit record. A call that was
// stopped or held says so under it, with the reason or who decided.
function ActLine({ act, onRecord }: { act: Act; onRecord: Stage["onRecord"] }) {
  const stopped = act.outcome === "denied";
  const quiet = act.outcome === "allowed";
  const Icon = stopped ? BanIcon : quiet ? callIcon(act.call) : HandIcon;
  const [word, what] = callWords(act.call);
  const tone = stopped ? "text-danger" : "text-warn";
  const byDefault = stopped && !act.line && act.note === DENIED_BY_DEFAULT;
  const line = byDefault ? act.note.slice(DENIED.length + 1) : act.line;
  return (
    <button
      type="button"
      onClick={() => onRecord(act.record)}
      title={act.note && !byDefault ? act.note : undefined}
      className={cn("-mx-2 grid w-[calc(100%+16px)] grid-cols-[20px_minmax(0,1fr)_auto] gap-x-2.5 rounded-md px-2 py-[5px] text-left leading-[22px] hover:bg-pill", INSIDE)}
      data-act={act.outcome}
    >
      <Icon className={cn("mt-[3px] size-4", !quiet && tone)} aria-hidden="true" />
      <span className="min-w-0">
        <span className={cn("block [overflow-wrap:anywhere]", !quiet && "text-foreground")}>
          {word && <>{word} </>}<span className="font-mono text-caption whitespace-pre-wrap">{what}</span>
        </span>
        {!quiet && (
          <span className="block text-text-2 [overflow-wrap:anywhere]" data-act-line>
            <b className={cn("font-semibold", tone)}>{stopped ? DENIED : NEEDED_APPROVAL}</b>
            {line && " " + line}{act.waited !== null && " " + waited(act.waited)}
          </span>
        )}
      </span>
      <Time iso={act.time} />
    </button>
  );
}

// SubagentRow names a subagent with its task, or with how its last answer
// starts when no task is recorded, as for Codex.
function SubagentRow({ sub, stage }: { sub: Subagent; stage: Stage }) {
  const found = stage.hitsOf(sub.key);
  const about = sub.order || sub.exchanges.flatMap((e) => e.replies).pop()?.answer || "";
  return (
    <button
      type="button"
      onClick={() => stage.onSub(sub.key)}
      className={cn("-mx-3 grid w-[calc(100%+24px)] grid-cols-[20px_minmax(0,1fr)_auto_16px] items-center gap-2.5 border-t border-border px-3 py-[9px] text-left last:border-b hover:bg-pill", INSIDE)}
      data-sub={sub.key}
    >
      <KindIcon kind="agent" className="text-teal" />
      <span className="flex min-w-0 gap-2.5">
        <b className="max-w-full flex-none truncate font-semibold text-foreground">{sub.name}</b>
        <span className="min-w-0 truncate text-text-2" title={about.slice(0, 500)}>{firstSentence(about).slice(0, 300)}</span>
      </span>
      <span className="flex gap-3 text-caption tabular-nums">
        {found > 0 && <span className="text-link">{hits(found)}</span>}
        {sub.denied > 0 && <span className="text-danger">{denied(sub.denied)}</span>}
        {sub.held > 0 && <span className="text-warn">{neededApproval(sub.held)}</span>}
        {sub.running ? <LiveMark word={RUNNING} /> : <span title={absTime(sub.from)}>{clocks(sub.from, sub.to)}</span>}
      </span>
      <ChevronRightIcon className="size-4" aria-hidden="true" />
    </button>
  );
}

// Work is one line for what the agent did between the question and the
// answer. Under it stand the calls that were stopped or held. Opened, it
// shows what the agent wrote meanwhile and then every call. A reader without
// the audit right gets no calls, so the line then holds the written part.
function Work({ e, stage }: { e: Exchange; stage: Stage }) {
  const { acts } = e;
  const notes = e.replies.filter((r) => r.notes);
  if (!acts.length && !notes.length && !e.subs.length) return null;
  const open = stage.open.has(e.key);
  const stopped = acts.filter((a) => a.outcome === "denied").length;
  const held = acts.filter((a) => a.outcome === "approval").length;
  const parts = [
    <span key="n">{acts.length ? actions(acts.length) : NOTES}</span>,
    stopped > 0 && <span key="d" className="text-danger">{denied(stopped)}</span>,
    held > 0 && <span key="h" className="text-warn">{neededApproval(held)}</span>,
  ].filter(Boolean);
  return (
    <div className="mt-3.5 px-[18px] text-dense text-muted-foreground" data-work>
      {(acts.length > 0 || notes.length > 0) && (
        <button type="button" aria-expanded={open} onClick={() => stage.onFold(e.key)} className={cn("-ml-6 flex h-8 items-center rounded-md pr-2.5 pl-1 hover:bg-pill hover:text-foreground", INSIDE)} data-work-line>
          <ChevronRightIcon className={cn("mr-1 size-4 transition-transform duration-150 motion-reduce:transition-none", open && "rotate-90")} aria-hidden="true" />
          {parts.map((p, i) => <React.Fragment key={i}>{i > 0 && <Dot />}{p}</React.Fragment>)}
        </button>
      )}
      {open && notes.map((r) => (
        <div key={r.turn.id} className={cn("mt-1 mb-2 text-text-2", CURRENT)} data-notes={r.turn.id} data-current={r.turn.id === stage.current || undefined}>
          <Markdown text={r.notes} search={stage.search} quiet />
        </div>
      ))}
      {(open ? acts : acts.filter((a) => a.outcome !== "allowed")).map((a) => <ActLine key={a.seq} act={a} onRecord={stage.onRecord} />)}
      {e.subs.length > 0 && (
        <div className="mt-2">
          {e.subs.length > 1 && <p className="m-0 mb-1 leading-6">{subagents(e.subs.length)}</p>}
          {e.subs.map((s) => <SubagentRow key={s.key} sub={s} stage={stage} />)}
        </div>
      )}
    </div>
  );
}

function Answer({ replies, stage }: { replies: Reply[]; stage: Stage }) {
  const text = replies.map((r) => r.answer).filter(Boolean).join("\n\n");
  return (
    <div className="group mt-[22px] px-[18px]" data-answer>
      <header className="mb-1 flex min-h-6 items-center gap-2 text-dense">
        <b className="font-semibold">{stage.answerer}</b>
        <Time iso={replies[replies.length - 1].turn.at} />
        {text && (
          <button type="button" aria-label={COPY} title={COPY} onClick={() => copyText(text, COPIED)} className="ml-auto grid size-6 place-items-center rounded-md text-muted-foreground opacity-0 group-hover:opacity-100 hover:bg-pill hover:text-foreground focus-visible:opacity-100">
            <CopyIcon className="size-3.5" aria-hidden="true" />
          </button>
        )}
      </header>
      {replies.map((r) => (
        <div key={r.turn.id} className={cn("[&+&]:mt-3.5", CURRENT)} data-turn={r.turn.id} data-current={r.turn.id === stage.current || undefined}>
          {!r.turn.body_missing && <Markdown text={r.answer} search={stage.search} />}
          <Rest turn={r.turn} />
        </div>
      ))}
    </div>
  );
}

function SessionLine({ start }: { start: SessionStart }) {
  return (
    <p className="m-0 mt-9 flex items-center gap-3 text-caption text-muted-foreground tabular-nums" title={absTime(start.at)} data-new-session={start.id}>
      <span className="h-px flex-1 bg-border" aria-hidden="true" />{newSession(start.at, start.dayChanged)}<span className="h-px flex-1 bg-border" aria-hidden="true" />
    </p>
  );
}

// ExchangeView is one question with its work and its answer, and the thin
// line where a session of the conversation starts.
export function ExchangeView({ e, stage }: { e: Exchange; stage: Stage }) {
  return (
    <section className="mt-9 [&+&]:mt-12" data-exchange={e.key}>
      {e.opens.map((s) => <div key={s.id} className="-mt-3 mb-9"><SessionLine start={s} /></div>)}
      {e.question && <Question e={e} turn={e.question} stage={stage} />}
      <Work e={e} stage={stage} />
      {e.within.map((s) => <SessionLine key={s.id} start={s} />)}
      {e.replies.length > 0 && <Answer replies={e.replies} stage={stage} />}
      {e.working && <div className="mt-[22px] flex min-h-6 items-center gap-2 px-[18px] text-dense" data-working><b className="font-semibold">{stage.answerer}</b><span className="text-caption"><LiveMark word={WORKING} /></span></div>}
    </section>
  );
}
