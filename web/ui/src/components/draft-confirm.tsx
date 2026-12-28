import * as React from "react";
import { CheckIcon, UserRoundIcon, WrenchIcon } from "lucide-react";
import { ChangeChip, Chip, OutcomeChip, Pill, ToolChip } from "@/components/chip";
import { ChipDiff } from "@/components/draft-chips";
import { RuleTags, Sentence } from "@/components/draft-checks";
import { Arrow, Muted, ObjectTag } from "@/components/draft-parts";
import { AddressRow, BOX, FileRows, sentencesOf } from "@/components/draft-rows";
import { GatePills, RuleOutcome } from "@/components/draft-set-card";
import { FilesTable } from "@/components/file-pills";
import { HelpTip } from "@/components/help-tip";
import { Input } from "@/components/ui/input";
import type { Draft, DraftDetail, DraftFinding } from "@/lib/api";
import type { Act } from "@/lib/draft-acts";
import { coverageNouns, objectsMove } from "@/lib/drafts-access";
import { type Acks, acknowledged, agentAccepts, iconKind, objectOf, roleOf, typedWrongly, whatOf } from "@/lib/drafts-model";
import { GAIN_OUTCOME, type Marked, namesMove, outcomeOf, ruleAspects } from "@/lib/drafts-rules";
import { type Side, type Widens, widensOf } from "@/lib/drafts-widens";
import {
  ACCEPT, BLOCKED, CONFIRM, MATCHED, NOT_REGISTERED, ON, OUTCOME, SAME_AS_NOW,
  agentTitle, agentWrote, appliesTo, blockTitle, doesOf, everyType, objectsLabel, toolCount, typePrompt, typedWrong,
} from "@/lib/drafts-words";
import { EVERY_WORD } from "@/lib/policy-words";
import { FILES, OK, TYPE_ADDRESS, typeAddress } from "@/lib/publish-words";
import { cn } from "@/lib/utils";

// What a person confirms in the publish dialog, row by row: the addresses a
// server sends to, the files it may send, and every other line under the
// name of its object, each with the one control that confirms it.

// REMOVAL_CODE is the risk of a server removal, shown loud like an agent's
// self-loosening, because publishing the old state cannot bring back the
// server's secrets and connections.
const REMOVAL_CODE = "server.removal";
const FACT = "flex flex-wrap items-center gap-1.5";

// proposerAgent is the first agent among the draft's authors, or null when
// only people or a file wrote it. The server reads a draft any agent
// revised as an agent's draft.
export function proposerAgent(draft: Draft): string | null {
  return draft.authors.find((p) => p.agent)?.username || null;
}

const loosens = (a: Act) => a.lines.some(agentAccepts);
const loud = (a: Act) => loosens(a) || a.lines.some((f) => f.code === REMOVAL_CODE);
export const objectsOf = (a: Act) => [...new Set(a.lines.map((f) => f.object || ""))];

// ---- the controls ----

// Tick is the box of a row or a section, named OK and by what it confirms.
function Tick({ on, by, onTick }: { on: boolean; by: string; onTick: (on: boolean) => void }) {
  const id = React.useId();
  return (
    <label className="flex w-fit shrink-0 cursor-pointer items-center gap-2 text-dense text-foreground">
      <input type="checkbox" checked={on} onChange={(e) => onTick(e.target.checked)} aria-labelledby={id + " " + by} className="size-4 shrink-0 accent-primary" />
      <span id={id}>{OK}</span>
    </label>
  );
}

// Match says a typed text is the one asked for.
const Match = () => <span data-matched><CheckIcon className="size-4 text-ok" aria-hidden="true" /><span className="sr-only">{MATCHED}</span></span>;

// Control is what the person did so far and the two ways to do more.
export type Control = { acks: Acks; onTick: (id: string, on: boolean) => void; onType: (id: string, text: string) => void };

// Address is one address with its field, or its tick where no line of it
// asks for typing, and a plain line when the text can no longer match.
export function Address({ d, a, c }: { d: Draft; a: Act; c: Control }) {
  const id = React.useId();
  const wrong = typedWrongly(a, c.acks);
  const control = a.kind === "tick" ? <Tick on={!!c.acks.ticked[a.id]} by={id} onTick={(on) => c.onTick(a.id, on)} /> : (
    <span className="flex min-w-0 flex-col gap-1">
      <span className="relative flex items-center">
        <Input
          value={c.acks.typed[a.id] || ""}
          placeholder={TYPE_ADDRESS}
          onChange={(e) => c.onType(a.id, e.target.value)}
          autoComplete="off"
          spellCheck={false}
          aria-label={typeAddress(a.expect)}
          aria-invalid={wrong || undefined}
          className={cn("h-8 pr-8 placeholder:font-sans", c.acks.typed[a.id] && "font-mono")}
        />
        <span aria-live="polite" className="pointer-events-none absolute right-2.5">{acknowledged(a, c.acks) && <Match />}</span>
      </span>
    </span>
  );
  return (
    <div data-act={a.id}>
      <AddressRow d={d} a={a} id={id} control={control} />
      {wrong && <p className="m-0 px-3.5 pb-2.5 text-caption text-danger" data-typed-wrong>{typedWrong(a.expect, CONFIRM)}</p>}
    </div>
  );
}

// Typed is the field of a typed act that is no address: what to type, set
// as code and as the placeholder, a check mark once it matches, and a plain
// line when the text can no longer match.
function Typed({ a, c, verb }: { a: Act; c: Control; verb: string }) {
  const id = React.useId();
  const [pre, post] = typePrompt(verb);
  const wrong = typedWrongly(a, c.acks);
  return (
    <>
      <div className="flex flex-wrap items-center gap-2.5 text-dense">
        <label htmlFor={id}>
          {pre} <code className="rounded-md border border-border bg-secondary px-1 font-mono text-caption font-semibold text-foreground">{a.expect}</code> {post}
        </label>
        <Input
          id={id}
          value={c.acks.typed[a.id] || ""}
          placeholder={a.expect}
          onChange={(e) => c.onType(a.id, e.target.value)}
          autoComplete="off"
          spellCheck={false}
          aria-invalid={wrong || undefined}
          className="h-8 w-56 max-w-full font-mono"
        />
        <span aria-live="polite">{acknowledged(a, c.acks) && <Match />}</span>
      </div>
      {wrong && <p className="m-0 text-caption text-danger" data-typed-wrong>{typedWrong(a.expect, verb)}</p>}
    </>
  );
}

// ---- what a line does ----

// SideFacts is one side of a tools row as the Checks table draws it: the
// outcome, then the facts of its gate, or its words as the hover where the
// server sent no gate.
function SideFacts({ side }: { side: Side }) {
  const o = GAIN_OUTCOME[side.outcome];
  return (
    <>
      {o ? <OutcomeChip outcome={o} title={side.words} /> : <Chip tone="unknown" title={side.words}>{OUTCOME[side.outcome] || side.outcome}</Chip>}
      {side.gate && <GatePills gate={side.gate} />}
    </>
  );
}

// RuleFact is a loosened policy rule: its name, the names it adds and
// drops, and its outcome now and after publishing.
function RuleFact({ m }: { m: Marked }) {
  const was = m.was || m.rule;
  const aspects = m.was ? ruleAspects(m.was, m.rule).map((a) => a.aspect) : [];
  const moved = m.was && aspects.includes("names") ? namesMove(m.was, m.rule, (r) => EVERY_WORD[r.lane]) : null;
  let after: React.ReactNode = <ChangeChip change="removed" />;
  if (m.mark !== "removed" && m.was) after = aspects.includes("outcome") ? <RuleOutcome rule={m.rule} /> : <><OutcomeChip outcome={outcomeOf(m.rule)} /><Muted>{SAME_AS_NOW}</Muted></>;
  return (
    <span className={FACT} data-block-fact={m.rule.id}>
      <span className="font-mono text-caption font-semibold break-all text-foreground">{m.rule.id}</span>
      {moved && <ChipDiff added={moved.join} removed={moved.leave} same={[]} />}
      <RuleOutcome rule={was} /><Arrow />{after}
    </span>
  );
}

// Facts says what one line does with the facts the Checks table draws for
// it: a tools row per tool and change, the objects a role comes to cover,
// the loosened policy rules, and the server's sentence for a line no row
// says, with the tags of the rules it names.
function Facts({ f, detail }: { f: DraftFinding; detail: DraftDetail }) {
  const w: Widens = widensOf(detail, [f]);
  const none = !w.tools.length && !w.covers.length && !w.rules.length && !w.lines.length;
  return (
    <>
      {w.tools.map((r) => (
        <span key={JSON.stringify([r.server, r.tools, r.now, r.after])} className={FACT} data-block-fact={r.server + "/" + r.tools.join(",")}>
          {r.tools.length === 1 ? <ToolChip>{r.tools[0]}</ToolChip> : <Pill icon={WrenchIcon}>{toolCount(r.tools.length)}</Pill>}
          <Muted>{ON}</Muted>
          <ObjectTag kind={r.local ? "local-server" : "server"} name={r.server} />
          {r.local && <Pill>{NOT_REGISTERED}</Pill>}
          <SideFacts side={r.now} /><Arrow /><SideFacts side={r.after} />
        </span>
      ))}
      {w.covers.map((c) => {
        const m = objectsMove(c);
        return (
          <span key={c.role + "/" + c.server} className={FACT} data-block-fact={c.role + "/" + c.server}>
            <Pill>{objectsLabel(coverageNouns(c))}</Pill><Muted>{ON}</Muted><ObjectTag kind="server" name={c.server} />
            {c.every_after ? <Chip tone="accent">{everyType(coverageNouns(c))}</Chip> : <ChipDiff added={m.added.map((o) => o.value)} removed={m.dropped.map((o) => o.value)} same={[]} />}
          </span>
        );
      })}
      {w.rules.map((m) => <RuleFact key={m.rule.id} m={m} />)}
      {(w.lines.length > 0 || none) && (
        <>
          <span className="block" data-block-fact={f.code}><Sentence f={f} /></span>
          {!!f.files?.length && <FilesTable files={f.files} note={f.note} />}
          <RuleTags detail={detail} line={f} />
        </>
      )}
    </>
  );
}

// ObjectName is an object of a line as its tag, a policy the draft turns
// off or an object it removes with its change, and a changed policy that
// applies to the proposer with that pill. me is the reader's username.
export function ObjectName({ object, lines, detail, me }: { object: string; lines: DraftFinding[]; detail: DraftDetail; me: string }) {
  const kind = object.split("/")[0];
  const it = detail.draft.items.find((x) => objectOf(x) === object);
  const what = it ? whatOf({ op: it.op, existed: it.existed, was: detail.live[object]?.op }) : null;
  const proposer = detail.draft.authors[0]?.username || "";
  return (
    <span className={FACT} data-object={object}>
      <ObjectTag kind={kind === "Role" && it ? iconKind(kind, roleOf(it.doc)) : iconKind(kind)} name={object.slice(kind.length + 1)} />
      {(what === "off" || what === "removed") && <ChangeChip change={what} />}
      {lines.some((l) => l.object === object && l.binds_proposer) && <Pill icon={UserRoundIcon} data-applies>{appliesTo(proposer === me ? null : proposer)}</Pill>}
    </span>
  );
}

// ActRow is one act of an object: a row for each of its lines, then the
// one control that confirms them, or why this reader cannot. The lines of
// an act over several objects stand under the name of each.
function ActRow({ a, c, detail, me, named }: { a: Act; c: Control; detail: DraftDetail; me: string; named: boolean }) {
  const id = React.useId();
  const agent = loosens(a);
  const line = (f: DraftFinding) => <div key={f.key} className="flex min-w-0 flex-col gap-2 text-dense leading-relaxed text-text-2" data-line-of={f.object || ""}><Facts f={f} detail={detail} /></div>;
  const tick = a.kind === "tick";
  return (
    <div className={cn("flex flex-col gap-2.5 px-3.5 py-2.5", loud(a) && "bg-danger-bg", tick && "sm:flex-row sm:items-center sm:justify-between sm:gap-4")} data-act={a.id}>
      <div id={id} className="flex min-w-0 flex-col gap-2.5">
        {agent && <span className="text-dense font-semibold text-danger" data-act-title>{agentTitle(a.lines)}</span>}
        {agent && <span className="text-dense text-text-2">{agentWrote(proposerAgent(detail.draft), a.lines)}</span>}
        {named ? objectsOf(a).map((o) => (
          <div key={o} className="flex min-w-0 flex-col gap-1.5">
            {o && <ObjectName object={o} lines={a.lines} detail={detail} me={me} />}
            {a.lines.filter((f) => (f.object || "") === o).map(line)}
          </div>
        )) : a.lines.map(line)}
      </div>
      {tick ? <Tick on={!!c.acks.ticked[a.id]} by={id} onTick={(on) => c.onTick(a.id, on)} />
        : a.blocked ? <p className="m-0 text-dense text-muted-foreground" data-blocked>{BLOCKED}</p> : <Typed a={a} c={c} verb={agent ? ACCEPT : CONFIRM} />}
    </div>
  );
}

// Others are the acts about no host and no file: each object once with a
// row per line under it, then the acts that several objects share, each
// headed by what publishing does to them. plainName leaves out the name of
// a server that stands above its section already.
export function Others({ acts, c, detail, me, plainName }: { acts: Act[]; c: Control; detail: DraftDetail; me: string; plainName?: boolean }) {
  const single = acts.filter((a) => objectsOf(a).length === 1);
  const box = (list: Act[]) => cn(BOX, list.some(loud) && "border-danger/40");
  return (
    <>
      {[...new Set(single.map((a) => a.lines[0].object || ""))].map((o) => {
        const mine = single.filter((a) => (a.lines[0].object || "") === o);
        return (
          <section key={o} className="flex flex-col gap-2" data-other={o}>
            {o && !plainName && <ObjectName object={o} lines={mine.flatMap((a) => a.lines)} detail={detail} me={me} />}
            <div className={box(mine)}>{mine.map((a) => <ActRow key={a.id} a={a} c={c} detail={detail} me={me} named={false} />)}</div>
          </section>
        );
      })}
      {acts.filter((a) => !single.includes(a)).map((a) => (
        <section key={a.id} className="flex flex-col gap-2" data-other={a.id}>
          <h3 className="m-0 text-dense font-semibold text-foreground" data-act-title>{blockTitle(doesOf(a.lines[0].code, a.lines[0].object), objectsOf(a).length)}</h3>
          <div className={box([a])}><ActRow a={a} c={c} detail={detail} me={me} named /></div>
        </section>
      ))}
    </>
  );
}

// Section is one headed part of the dialog.
export function Section({ title, id, help, aside, children }: { title: string; id?: string; help?: string; aside?: React.ReactNode; children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-2.5" aria-label={title}>
      <div className="flex items-center justify-between gap-3 pr-3.5">
        <span className="flex items-center gap-1.5"><h3 id={id} className="m-0 text-dense font-semibold text-foreground">{title}</h3>{help && <HelpTip label={title} text={help} />}</span>
        {aside}
      </div>
      {children}
    </section>
  );
}

// FilesSection is what a server may send, with the one tick of the section
// beside its heading.
export function FilesSection({ d, a, c }: { d: Draft; a: Act; c: Control }) {
  const id = React.useId();
  return (
    <div data-act={a.id}>
      <Section title={FILES} id={id} help={sentencesOf(a)} aside={<Tick on={!!c.acks.ticked[a.id]} by={id} onTick={(on) => c.onTick(a.id, on)} />}>
        <FileRows d={d} a={a} />
      </Section>
    </div>
  );
}
