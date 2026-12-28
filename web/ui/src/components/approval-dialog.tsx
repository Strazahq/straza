import * as React from "react";
import { Loader2Icon, XIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { ArgsTable } from "@/components/args-table";
import { HelpTip } from "@/components/help-tip";
import { Chip, Pill } from "@/components/chip";
import { RefusedError } from "@/components/error-state";
import { useDecide } from "@/components/approval-decide";
import { RequesterPill } from "@/components/requester-pill";
import { type ApprovalRow, getPolicy } from "@/lib/api";
import { argsTable, foldLists } from "@/lib/args-table";
import { type Seat, callOf, closedEarly, decidersOf, durationWords, holdShare, kindOf, phaseOf, secondsLeft, shortID, timeLeft, visible } from "@/lib/approval-model";
import {
  ANY_PARAMETERS,
  APPROVE,
  CLOSE,
  COVERS,
  CUT_MARK,
  DECIDE_BY_HELP_HOLD,
  DECIDE_BY_HELP_HOOK,
  DECIDE_BY_HELP_TICKET,
  DENY,
  DETAILS,
  ENDED,
  FACT_DECIDED_BY,
  FACT_DECIDE_BY,
  FACT_GRANT,
  FACT_LANE,
  FACT_REQUESTED,
  FACT_RULE,
  FACT_SESSION,
  FACT_SIGNED,
  FACT_WHEN,
  FACT_WHO,
  IF_APPROVE,
  IF_DENY,
  IN_POLICY,
  KIND_WORD,
  NONE_GIVEN,
  ONCE,
  OPEN_RULE,
  OPEN_SELF_SERVICE,
  OPEN_SESSION,
  OPEN_TRANSCRIPT,
  OWN_REQUEST,
  OWN_REQUEST_WHERE,
  PARAMS_EMPTY,
  PARAMS_HELP,
  PARAMS_HELP_PATHS,
  PARAMS_HELP_TOOL,
  PARAMS_NONE,
  PATHS_LINE,
  PHASE_WORD,
  REASON_GOES,
  REASON_LABEL,
  REASON_MAX,
  SAYS_NONE,
  SAYS_OWN,
  SELF_SERVICE_PAGE,
  SHOW_JSON,
  THEIR_REASON,
  TIME_RAN_OUT,
  UNVERIFIED,
  USE_BROWSER,
  type Verdict,
  WHO_HELP,
  answerOn,
  approveDoes,
  coversWords,
  cutLine,
  decideByRest,
  decideHelp,
  decidedWhere,
  denyDoes,
  doesLine,
  expiredLine,
  grantWords,
  hashLine,
  kindSays,
  laneWord,
  openRole,
  paramsCut,
  phaseTone,
  requestName,
  requestTitle,
  runsElsewhere,
  runsWhereAlone,
  signedWords,
  sponsoredWords,
  srStateLine,
  verdictVerb,
  whoLine,
} from "@/lib/approval-words";
import { navigate } from "@/lib/router";
import { cn } from "@/lib/utils";
import { absTime, agoWord } from "@/lib/words";

// The detail of one request as a dialog in the middle of the screen, and
// the one place a request is decided. The title says what is asked. Under
// it stand who asks, what the agent does meanwhile and how long is left. The
// body holds what the person decides by, in the open: the agent's reason,
// then the parameters or the command. The record is one fold under them. The
// foot stays in view and says what a yes covers over the reason field and
// the two buttons. Deny and Approve decide at once, so no second question
// follows. The focus lands on the close button of the head, so Enter answers
// nothing and no tooltip opens on its own. On a phone the dialog fills the
// screen.

const TICK_MS = 1000;
const WINDOW = "top-0 left-0 flex h-dvh max-w-none translate-x-0 translate-y-0 flex-col gap-0 overflow-hidden rounded-none border-0 p-0 " +
  "sm:top-[50%] sm:left-[50%] sm:h-auto sm:max-h-[min(760px,calc(100dvh-3rem))] sm:max-w-[min(720px,calc(100%-2rem))] sm:translate-x-[-50%] sm:translate-y-[-50%] sm:rounded-md sm:border";
// The body gives each part its whole height and scrolls. A column that
// shrinks its parts would cut the table off on a phone, without a word.
const BODY = "grid min-h-0 flex-1 auto-rows-max grid-cols-[minmax(0,1fr)] content-start gap-4 overflow-y-auto px-5 py-4";
const LINK_BUTTON = "h-auto p-0 align-baseline text-link";
// A box holds a text as it was sent, with its line breaks, and wraps a long
// line.
const BOX = "m-0 rounded-md border border-border bg-card px-4 py-3.5 font-mono text-dense leading-relaxed whitespace-pre-wrap wrap-anywhere text-foreground";
const QUIET = "m-0 text-dense text-muted-foreground";
const DANGER_BUTTON = "border-danger text-danger hover:bg-danger-bg hover:text-danger";

// DoorArea is a console area a fact of this dialog can open.
export type DoorArea = "sessions" | "transcripts" | "roles" | "policies";

// DoorOpener opens one of those areas for an identifier. The console opens
// its own areas; a page with no console behind it passes null, and every
// door is then left out, since a link the reader may not follow is worse
// than no link at all.
export type DoorOpener = (area: DoorArea, id: string) => void;

export const consoleDoors: DoorOpener = (area, id) => navigate(area, [id]);

// BeforeSetup is a page's hook for the requests it reads before any device
// of the reader is set up. A request the reader may decide then cannot be
// answered there: the foot of its dialog names the device that can answer and
// offers the setup in place of Deny and Approve.
export type BeforeSetup = {
  // onSetUp opens the page's setup. The dialog closes first.
  onSetUp: () => void;
  // device is the name of a device of the reader that can answer, or
  // undefined where the page knows none and line stands.
  device?: string;
  // line is the page's own sentence, and canSetUp says whether the dialog
  // offers the setup, which it does not where the reader may set up no
  // browser here.
  line: string;
  canSetUp: boolean;
};

export type ApprovalDialogProps = {
  row: ApprovalRow;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  seat: Seat;
  // holders maps a role name to its holder count, for the Who can decide
  // sentence; a role missing from it leaves the number out.
  holders: Record<string, number>;
  isMine: boolean;
  // needsDevice says the request is the seat's own and this lane cannot
  // sign it: the foot says where to confirm it in place of the buttons.
  needsDevice?: boolean;
  isStuck: boolean;
  // decide records the verdict with the reason typed and answers the fresh
  // record, through the queue's lane.
  decide: (row: ApprovalRow, verdict: Verdict, reason: string) => Promise<ApprovalRow>;
  // get re-reads one record after a 409, or null where the lane cannot.
  get: ((id: string) => Promise<ApprovalRow | null>) | null;
  // onDecided hands the fresh record back, both after a decision of ours
  // and after a decision someone else made first.
  onDecided: (row: ApprovalRow) => void;
  // reread reads the record again, and row then follows. The dialog asks for
  // it when the time is up by the browser's clock.
  reread: () => void;
  // doors opens a console area for a fact of the dialog, or null to leave
  // every door out. The console's own doors stand where a caller names none.
  doors?: DoorOpener | null;
  // beforeSetup is the page's hook while no device of the reader is set up,
  // or undefined where the reader answers here.
  beforeSetup?: BeforeSetup;
};

export function ApprovalDialog({ row, open, onOpenChange, seat, holders, isMine, needsDevice = false, isStuck, decide: send, get, onDecided, reread, doors = consoleDoors, beforeSetup }: ApprovalDialogProps) {
  const closeRef = React.useRef<HTMLButtonElement>(null);
  const { reason, setReason, busy, problem, final, decide } = useDecide(row, { decide: send, get, onDecided, onLanded: () => onOpenChange(false) });
  const [now, setNow] = React.useState(() => Date.now());
  // grant is the standing approval's grant window in words, read from the
  // rule that held the call; null until read, or when the read failed.
  const [grant, setGrant] = React.useState<string | null>(null);

  // One clock in the dialog, so the countdown moves while it is open.
  React.useEffect(() => {
    if (!open) return;
    const t = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(t);
  }, [open]);

  // The record carries no grant window until it is approved, so the
  // approve sentence reads it from the rule. The policy model loads on
  // first use, since it carries the YAML parser. It loads beside the policy
  // and not after it: strazad answers a page of an older version with a
  // module that reloads it, which must not come while the person types a
  // reason. Reading a policy is a console read, so it rides the same
  // standing as the doors: without them the sentence falls back to the
  // words for an unread window.
  React.useEffect(() => {
    if (!open || !doors || row.state !== "pending" || kindOf(row) !== "ticket") return;
    let alive = true;
    setGrant(null);
    Promise.all([getPolicy(row.set), import("@/lib/policy-model")])
      .then(([doc, m]) => {
        const rule = m.rulesOf(m.openDoc(doc.yaml || "")).find((x) => x.id === row.rule);
        if (alive && rule) setGrant(durationWords(rule.grantTTLSeconds));
      })
      .catch(() => undefined);
    return () => { alive = false; };
  }, [open, doors, row.id, row.state, row.set, row.rule]); // eslint-disable-line react-hooks/exhaustive-deps

  const call = callOf(row.summary);
  const phase = phaseOf(row, now);
  const kind = kindOf(row);
  const deciders = decidersOf(row);
  const sponsor = deciders.kind === "sponsor" || deciders.kind === "both" ? deciders.users[0] : "";
  // ended says that the call was denied without an answer. Only the server
  // says so, in the record or by refusing a verdict, because a browser whose
  // clock runs ahead would take the buttons from a person who has time left.
  const ended = phase === "expired" || !!final?.ended;
  const waiting = row.state === "pending" && !ended;
  // answerable says that a yes can still be given, here or elsewhere.
  const answerable = waiting && !final;

  // At zero, and after a refusal that says the request ended, the record is
  // read again and not only at the next poll. The stamp of the end has whole
  // seconds, so the end can come up to a second after it.
  const up = row.state === "pending" && secondsLeft(row.expiresAt, now) <= 0;
  const refusedEnded = !!final?.ended;
  React.useEffect(() => {
    if (!open || !(up || refusedEnded)) return;
    const t = setTimeout(reread, refusedEnded ? 0 : Math.max(0, Date.parse(row.expiresAt) + 1000 - Date.now()));
    return () => clearTimeout(t);
  }, [open, up, refusedEnded, row.id]); // eslint-disable-line react-hooks/exhaustive-deps

  // stored is the preview as text, with the escapes that the table draws. A
  // command is the whole of it, since the summary joins its lines and is cut
  // at 160 characters. params is null for a preview the table does not draw:
  // a command, a bare value or arguments it could not show whole, which
  // stand as text.
  const stored = visible(row.argsPreview || "");
  const command = call.whereKind === "shell" ? stored || call.call : "";
  const params = argsTable(row.argsPreview, !!row.argsTruncated);
  const hasTable = !command && !!params && params.length > 0;
  // isCut says the preview leaves a part of the call out.
  const isCut = !!stored && !!row.argsTruncated;
  const cut = cutLine(row);
  const covers = coversWords(row);

  const close = <Button variant="outline" disabled={!!busy} onClick={() => onOpenChange(false)}>{CLOSE}</Button>;
  const who = whoLine(row, seat, holders, isMine, isStuck, needsDevice);

  // answer is the foot's last line: the reason field and the two buttons
  // where the reader decides here, or else what became of the request or
  // why it is not answered here.
  let answer: React.ReactNode;
  if (final) answer = <Line button={close} role="status" data-final>{final.message}</Line>;
  else if (ended) answer = <Line button={close} data-ended>{ENDED}</Line>;
  else if (!waiting) answer = <Line button={close} data-decided-line>{srStateLine(row, phase, now)}</Line>;
  else if (!isMine) {
    answer = (
      <Line button={close} data-not-yours>
        {who}
        {isStuck && doors && (
          <>
            {" "}
            <Button variant="link" size="sm" className={LINK_BUTTON} onClick={() => doors("roles", deciders.roles[0] || "")}>{openRole(deciders.roles[0] || "")}</Button>
            {" · "}
            <Button variant="link" size="sm" className={LINK_BUTTON} onClick={() => doors("policies", row.set)}>{OPEN_RULE}</Button>
          </>
        )}
      </Line>
    );
  } else if (needsDevice) {
    answer = (
      <Line button={close} data-own-request>
        {OWN_REQUEST} {OWN_REQUEST_WHERE} <a href={SELF_SERVICE_PAGE} className="text-link underline-offset-4 hover:underline">{OPEN_SELF_SERVICE}</a>
      </Line>
    );
  } else if (beforeSetup) {
    const use = <Button variant="outline" onClick={() => { onOpenChange(false); beforeSetup.onSetUp(); }} data-before-setup>{USE_BROWSER}</Button>;
    answer = <Line button={beforeSetup.canSetUp ? use : close} data-needs-device>{beforeSetup.device ? answerOn(beforeSetup.device) : beforeSetup.line}</Line>;
  } else {
    answer = (
      <div className="flex flex-wrap items-center gap-2.5 sm:flex-nowrap" data-reason-field>
        <Input value={reason} onChange={(e) => setReason(e.target.value)} placeholder={REASON_LABEL} aria-label={REASON_LABEL} title={REASON_GOES} maxLength={REASON_MAX} className="basis-full sm:flex-1 sm:basis-0" />
        <Button variant="outline" className={cn(DANGER_BUTTON, "flex-1 sm:flex-none")} disabled={!!busy} aria-busy={busy === "deny" || undefined} onClick={() => void decide("deny")}>
          {busy === "deny" && <Loader2Icon className="animate-spin" data-spinner />}{DENY}
        </Button>
        <Button className="flex-1 sm:flex-none" disabled={!!busy} aria-busy={busy === "approve" || undefined} onClick={() => void decide("approve")}>
          {busy === "approve" && <Loader2Icon className="animate-spin" data-spinner />}{APPROVE}
        </Button>
      </div>
    );
  }

  return (
    <Dialog open={open} onOpenChange={(o) => { if (o || !busy) onOpenChange(o); }}>
      <DialogContent
        className={WINDOW}
        showCloseButton={false}
        data-request-dialog={row.id}
        onOpenAutoFocus={(e) => { e.preventDefault(); closeRef.current?.focus(); }}
      >
        <DialogHeader className="gap-2.5 border-b border-border bg-card px-5 pt-4 pb-3.5 text-left">
          <div className="flex items-start gap-2.5">
            {/* A command has its own box, and the pill says who asks. Both stay in the dialog's name for a screen reader. */}
            <DialogTitle className="min-w-0 flex-1 text-title leading-snug wrap-anywhere">
              {requestTitle(row)}{" "}<span className="sr-only">{command ? requestName(row) : "for " + (row.username || row.user)}</span>
            </DialogTitle>
            <Button ref={closeRef} variant="ghost" size="icon-sm" className="-mr-1.5 text-muted-foreground" disabled={!!busy} onClick={() => onOpenChange(false)}>
              <XIcon aria-hidden="true" /><span className="sr-only">{CLOSE}</span>
            </Button>
          </div>
          <DialogDescription className="sr-only">{ended ? expiredLine(row, isStuck) : waiting ? doesLine(row, grant) : srStateLine(row, phase, now)}</DialogDescription>
          <div className="flex flex-wrap items-center gap-2.5" data-strip>
            <RequesterPill row={row} />
            {ended && !closedEarly(row)
              ? <Chip tone="danger" data-phase="expired">{TIME_RAN_OUT}</Chip>
              : waiting
                ? <Chip tone={kind === "hold" ? "warn" : "plain"} title={kindSays(row)} data-kind={kind}>{KIND_WORD[kind]}</Chip>
                : <Chip tone={phaseTone(phase)} data-phase={phase}>{PHASE_WORD[phase]}</Chip>}
            {waiting && <span className={cn("text-body font-semibold tabular-nums sm:ml-auto", kind === "hold" ? "text-warn" : "text-foreground")} data-time-left>{timeLeft(row, now)}</span>}
          </div>
        </DialogHeader>
        {waiting && kind === "hold" && (
          // The bar repeats the time left above it, so it is hidden from
          // assistive technology. It steps with the dialog's clock.
          <span className="block h-1 shrink-0 bg-border" aria-hidden="true" data-drain>
            <span className="block h-full bg-warn" style={{ width: holdShare(row, now) + "%" }} />
          </span>
        )}

        <div className={BODY}>
          {row.justification ? (
            <div className="flex items-start justify-between gap-3" data-says>
              <p className="m-0 min-w-0 text-read leading-normal whitespace-pre-wrap wrap-anywhere text-foreground" data-justification>{"“" + row.justification + "”"}</p>
              <Chip tone="plain" title={SAYS_OWN} data-unverified>{UNVERIFIED}</Chip>
            </div>
          ) : <p className={QUIET} data-justification-none>{SAYS_NONE}</p>}

          {/* What the approval is about stands in the open, with what is cut from it beside it, and never in the fold. */}
          {isCut && <Chip tone="warn" className="-mb-2 justify-self-start" data-cut-mark>{CUT_MARK}</Chip>}
          {command ? <p className={BOX} data-command>{command}</p>
            : hasTable ? <ArgsTable groups={foldLists(params)} />
              : stored && !params && <p className={BOX} data-stored>{stored}</p>}
          {(!stored || (!command && !!params && !hasTable)) && <p className={QUIET} data-params-none>{stored && !isCut ? PARAMS_EMPTY : PARAMS_NONE}</p>}
          {isCut && <p className={QUIET} data-params-cut-size>{paramsCut(row.argsBytes || 0)}</p>}
          {cut && <p className="m-0 text-dense text-text-2" data-params-cut>{cut}</p>}

          <details data-details>
            <summary className="cursor-pointer text-dense text-link">{DETAILS}</summary>
            <dl className="m-0 mt-2.5 grid grid-cols-[130px_minmax(0,1fr)] gap-x-3.5 gap-y-2 text-dense">
              {ended && <Fact label={FACT_DECIDED_BY}>{expiredLine(row, isStuck)}</Fact>}
              {!waiting && !ended && (
                <>
                  <Fact label={FACT_DECIDED_BY}>{decidedWhere(row)}<Muted>{" · " + absTime(row.decidedAt ?? undefined) + " · " + agoWord(row.decidedAt ?? undefined)}</Muted></Fact>
                  <Fact label={THEIR_REASON}>{row.decidedReason ? "“" + row.decidedReason + "”" : <Muted>{NONE_GIVEN}</Muted>}</Fact>
                  <Fact label={FACT_SIGNED}>{signedWords(row)}</Fact>
                  {kind === "ticket" && row.state === "approved" && <Fact label={FACT_GRANT}>{grantWords(row, phase, now)}</Fact>}
                </>
              )}
              <Fact label={FACT_WHO} help={WHO_HELP}><span data-who>{who}</span></Fact>
              {answerable && (
                <>
                  <Fact label={IF_APPROVE} help={decideHelp("approve", row)}><div data-if="approve"><p className="m-0">{approveDoes(row, grant)}</p></div></Fact>
                  <Fact label={IF_DENY} help={decideHelp("deny", row)}><div data-if="deny"><p className="m-0">{denyDoes(row)}</p></div></Fact>
                </>
              )}
              <Fact label={FACT_WHEN}>{agoWord(row.createdAt)}<Muted>{" · " + absTime(row.createdAt)}</Muted></Fact>
              <Fact label={FACT_LANE}>{laneWord(row.lane)}{runsElsewhere(row) && <Muted>{" · " + runsWhereAlone(row)}</Muted>}</Fact>
              {waiting && (
                <Fact label={FACT_DECIDE_BY} help={kind === "ticket" ? DECIDE_BY_HELP_TICKET : row.lane === "hook" ? DECIDE_BY_HELP_HOOK : DECIDE_BY_HELP_HOLD}>
                  <span data-decide-by>{timeLeft(row, now)}<Muted>{" · " + decideByRest(row)}</Muted></span>
                </Fact>
              )}
              <Fact label={FACT_RULE}>
                <span className="font-mono">{row.rule}</span>
                <Muted>{" " + IN_POLICY + " "}</Muted>
                {doors
                  ? <Button variant="link" size="sm" className={LINK_BUTTON} onClick={() => doors("policies", row.set)}>{row.set}</Button>
                  : <span className="font-mono">{row.set}</span>}
              </Fact>
              <Fact label={FACT_SESSION}>
                <span className="font-mono">{shortID(row.session)}</span>
                {doors && (
                  <>
                    {" · "}
                    <Button variant="link" size="sm" className={LINK_BUTTON} onClick={() => doors("sessions", row.session)}>{OPEN_SESSION}</Button>
                    {" · "}
                    <Button variant="link" size="sm" className={LINK_BUTTON} onClick={() => doors("transcripts", row.session)}>{OPEN_TRANSCRIPT}</Button>
                  </>
                )}
              </Fact>
              <Fact label={FACT_REQUESTED}>{row.username || row.user}{sponsor && <Muted>{" · " + sponsoredWords(sponsor)}</Muted>}</Fact>
              {stored && (
                <Fact label={SHOW_JSON} help={row.bindingScope === "tool_identity" ? PARAMS_HELP_TOOL : row.bindingScope === "paths" ? PARAMS_HELP_PATHS : PARAMS_HELP}>
                  <pre className="m-0 overflow-x-auto rounded-md border border-border bg-card px-3 py-2 font-mono text-caption leading-relaxed" data-args>{stored}</pre>
                  <p className="m-0 mt-1 font-mono text-caption text-muted-foreground" data-hash>{hashLine(row.argvHashPrefix)}</p>
                </Fact>
              )}
            </dl>
          </details>
        </div>

        {problem && !final && waiting && (
          <div className="border-t border-border px-5 py-3">
            <RefusedError subject={verdictVerb(problem.verdict)} message={problem.message} />
          </div>
        )}

        <DialogFooter className="flex-col gap-3 border-t border-border bg-card px-5 py-3.5 sm:flex-col sm:justify-start">
          {answerable && (
            <div className="flex flex-wrap items-center gap-2 text-dense" data-covers>
              <span className="text-muted-foreground">{COVERS}</span>
              {covers && (covers === ANY_PARAMETERS ? <Chip tone="warn" data-covers-chip>{covers}</Chip> : <Pill data-covers-chip>{covers}</Pill>)}
              <Pill data-covers-chip>{ONCE}</Pill>
              <HelpTip label={COVERS} text={approveDoes(row, grant)} />
              {row.bindingScope === "paths" && <span className="text-text-2" data-paths-line>{PATHS_LINE}</span>}
            </div>
          )}
          {answer}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type LineProps = { [key: `data-${string}`]: boolean } & { button: React.ReactNode; role?: "status"; children: React.ReactNode };

// Line is a sentence in the foot with the one button beside it.
function Line({ button, children, ...rest }: LineProps) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2.5">
      <p className="m-0 min-w-0 flex-1 basis-52 text-dense leading-snug wrap-anywhere text-foreground" {...rest}>{children}</p>
      {button}
    </div>
  );
}

// Fact is one row of Details: the label, its help icon when the label alone
// could still leave a question, and the value.
function Fact({ label, help, children }: { label: string; help?: string; children: React.ReactNode }) {
  return (
    <div className="contents" data-fact={label}>
      <dt className="text-muted-foreground"><span className="inline-flex items-center gap-1">{label}{help && <HelpTip label={label} text={help} />}</span></dt>
      <dd className="m-0 min-w-0 wrap-anywhere text-foreground">{children}</dd>
    </div>
  );
}

function Muted({ children }: { children: React.ReactNode }) {
  return <span className="text-muted-foreground">{children}</span>;
}
