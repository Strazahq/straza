import * as React from "react";
import { Pill } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import type { Draft } from "@/lib/api";
import { type Act, filesOf, hostUses, uploadHosts } from "@/lib/draft-acts";
import { limitWords, typesShown } from "@/lib/file-words";
import { GOES_TO, more, shortType } from "@/lib/publish-words";
import { cn } from "@/lib/utils";

// The rows of a draft's addresses and files, which the publish dialog and
// the Checks of the draft page draw alike. A row says in a few words what
// several of strazad's lines say, and holds their full sentences behind the
// (i) beside it.

export const BOX = "overflow-hidden rounded-md border border-border bg-card [&>*+*]:border-t [&>*+*]:border-border";
const MONO = "min-w-0 font-mono text-caption leading-5 wrap-anywhere text-foreground";
// GRID is the one column template of both kinds of row, so what goes to an
// address and what a tool may send stand under each other.
const GRID = "grid grid-cols-[minmax(0,1fr)] items-center gap-x-4 gap-y-2 px-3.5 py-2.5 sm:grid-cols-[minmax(0,1.12fr)_minmax(0,1fr)_190px]";
const WIDE = "sm:col-span-2";

export const sentencesOf = (a: Act) => a.lines.map((f) => f.sentence).join(" ");

// AddressRow is one host a server sends to: the host as strazad writes it,
// what goes there, and the control that confirms it, where the caller has
// one. A line the few words leave something out of keeps its sentence.
export function AddressRow({ d, a, id, control }: { d: Pick<Draft, "items">; a: Act; id?: string; control?: React.ReactNode }) {
  const { words, said } = hostUses(d, a);
  return (
    <div className={GRID} data-address={a.host}>
      <span id={id} className={MONO} data-host>{a.host}</span>
      <span className={cn("flex min-w-0 items-center gap-1.5 text-dense text-foreground", !control && WIDE)}>
        <span className="min-w-0">{words.map((w) => <span key={w} className="block" data-goes>{w}</span>)}</span>
        <HelpTip label={a.host} text={sentencesOf(a)} />
      </span>
      {control}
      {said.map((f) => <p key={f.key} className="m-0 text-dense leading-relaxed text-text-2 sm:col-span-full" data-said={f.code}>{f.sentence}</p>)}
    </div>
  );
}

// Types are the types a file of one limit may have, three as pills and the
// rest counted, with all of them behind the count.
function Types({ types }: { types: string[] }) {
  const { shown, rest } = typesShown(types);
  return (
    <>
      {shown.map((t) => <Pill key={t} title={t} className="max-w-full" data-file-type><span className="min-w-0 truncate">{shortType(t)}</span></Pill>)}
      {rest.length > 0 && <HelpTip label={more(rest.length)} text={[...shown, ...rest].map(shortType).join(", ")}>{more(rest.length)}</HelpTip>}
    </>
  );
}

// FileRows are the tools of a server that may send files, each with its
// types and its largest file, then the hosts the files go to besides the
// server's own, and what Straza does not check of them.
export function FileRows({ d, a }: { d: Pick<Draft, "items">; a: Act }) {
  const hosts = uploadHosts(d, a);
  return (
    <>
      <div className={BOX} data-files>
        {filesOf(a).map((u) => (
          <div key={u.tool} className={GRID} data-file-row={u.tool}>
            <span className={MONO}>{u.tool}</span>
            <span className={cn("flex min-w-0 flex-col gap-1.5", WIDE)}>
              {u.limits.map((l, i) => (
                <span key={i} className="flex min-w-0 flex-wrap items-center gap-1.5"><Types types={l.types} /><Pill data-file-size>{limitWords(l.maxBytes)}</Pill></span>
              ))}
            </span>
          </div>
        ))}
        {hosts.length > 0 && (
          <div className={GRID} data-goes-to>
            <span className="text-dense text-muted-foreground">{GOES_TO}</span>
            <span className={cn("flex min-w-0 flex-col gap-0.5", WIDE)}>{hosts.map((h) => <span key={h} className={MONO}>{h}</span>)}</span>
          </div>
        )}
      </div>
      {a.lines.map((f) => f.note && <p key={f.key} className="m-0 text-dense leading-relaxed text-text-2" data-files-note>{f.note}</p>)}
    </>
  );
}
