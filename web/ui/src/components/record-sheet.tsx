import * as React from "react";
import { CheckIcon, ChevronRightIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Chip, Pill, Tag } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import { Facts } from "@/components/sheet-parts";
import { type PolicyDoor, openNewPolicy } from "@/components/policies-by-role";
import { PolicyTest, type PolicyTestPrefill } from "@/components/policy-test";
import { EngineFields } from "@/components/why-card";
import { WhatRan } from "@/components/what-ran";
import { CALL_FACT, COPIED, COPY_REFUSED, NOT_REHASHED, REHASHED, SENTINEL, type CallEnd, type Row, callOutcomeOf, callOutcomeTone, callOutcomeWord, errorClassHelp, errorClassWord, objectLabel, objectNote, objectOf, parseCE, rowLabel, rowType, sevTone, whyOf } from "@/lib/audit-words";
import { type Fact, recordDetail, recordFacts } from "@/lib/record-facts";
import { WRITE_RULE_FOR_CALL } from "@/lib/harness-words";
import { TEST_THIS_CALL } from "@/lib/policy-words";
import { notify } from "@/lib/notify";
import { mayWrite } from "@/lib/session";
import { absTime, NONE } from "@/lib/words";
import { cn } from "@/lib/utils";

// The record sheet of the Audit screen: the one
// door on a chain record. It leads with the verdict, then what ran, laid
// out and as recorded, then the hash the record is signed by and whether
// this browser checked it, then the record as it is stored, folded. It
// explains nothing the record does not say: every sentence on it comes
// from a reader in audit-words.ts or what-ran-words.ts. The verdict card
// is neutral; only the outcome word and its dot carry the trust hue.

// Tone is the trust vocabulary of this screen: allowed, waiting, refused,
// and a state the browser could not establish.
export type Tone = "ok" | "warn" | "danger" | "unknown";

export const TONE_TEXT: Record<Tone | "plain", string> = {
  ok: "text-ok",
  warn: "text-warn",
  danger: "text-danger",
  unknown: "text-unknown",
  plain: "text-muted-foreground",
};

const TONE_STRIP: Record<Tone, string> = {
  ok: "border-ok/40 bg-ok-bg",
  warn: "border-warn/40 bg-warn-bg",
  danger: "border-danger/40 bg-danger-bg",
  unknown: "border-unknown/40 bg-unknown-bg",
};

// idPrefix shortens a session id to the length an operator reads, and says
// "none" where a record carries no session.
const idPrefix = (id: string) => (id ? id.slice(0, 13) + "…" : NONE);

// LANE_OF reads which lane a decision record belongs to from the tool it
// names, so Test this call opens on the lane the call was made on.
const LANE_OF: Record<string, PolicyTestPrefill["lane"]> = { "mcp.call": "mcp", "shell.exec": "shell", "net.fetch": "net" };

// NOT_A_CALL are the events of a decision record that decided no call to a
// tool: a served tool or view list, a view read, a request refused before
// its message was read, and the second record of a withheld reply.
const NOT_A_CALL = ["tools.list", "resources.list", "resources.read", "request", "tool.post"];

// testPrefill is the call a decision record holds, with the object it
// named, ready for the Test a call sheet. It answers null for a record that
// decided no call, such as an approval or a sentinel verdict, which have
// nothing to test.
function testPrefill(row: Row, ce: ReturnType<typeof parseCE>): PolicyTestPrefill | null {
  if (!ce || !whyOf(ce) || NOT_A_CALL.includes(String(ce.data?.event || ""))) return null;
  const d = ce.data || {};
  const tool = String(d.tool || "");
  const lane = LANE_OF[tool] || (tool.startsWith("file.") ? "files" : ce.type === "straza.audit.mcp" ? "mcp" : null);
  if (!lane) return null;
  const paths = Array.isArray(d.paths) ? d.paths.map(String) : [];
  const prefill: PolicyTestPrefill = {
    user: row.username || String(d.user || ""),
    lane,
    app: String(d.app || ""),
    tool: String(d.toolName || ""),
    command: String(d.command || ""),
    path: paths[0] || "",
  };
  // A value the record cut is not the value the call named, so the test
  // asks for the object instead.
  const obj = objectOf(ce);
  if (obj && !obj.sha256) prefill.object = { value: obj.value, id: obj.id };
  return prefill;
}

// pretty prints the record the way it is stored, indented. A record that
// does not parse is shown as the chain holds it, since that text is what
// the hash covers.
function pretty(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

// FACT_WRAP lets a long value wrap inside its pill or tag.
const FACT_WRAP = "max-w-full whitespace-normal [overflow-wrap:anywhere]";

// factRows draws a record's facts as the card's rows: a name, an id or a
// count as a pill, an enum value as a tag, somebody's own words as text,
// and each item of a list on a line of its own.
function factRows(facts: Fact[]): [string, React.ReactNode][] {
  return facts.map(({ label, values, draw }): [string, React.ReactNode] => {
    if (draw === "words") return [label, <span className="whitespace-pre-wrap text-text-2" data-fact-value="words">{values.join("\n")}</span>];
    if (draw === "lines") return [label, <span className="flex flex-col gap-1">{values.map((v, i) => <span key={i} className="[overflow-wrap:anywhere]" data-fact-value="lines">{v}</span>)}</span>];
    return [label, <span className="flex flex-wrap gap-1.5">{values.map((v, i) => (draw === "tag" ? <Tag key={i} className={FACT_WRAP} data-fact-value="tag">{v}</Tag> : <Pill key={i} className={FACT_WRAP} data-fact-value="pill">{v}</Pill>))}</span>];
  });
}

// ruleDoor is the call of a record that no rule decided and only a rule
// can let run: a tool of an MCP server the harness runs itself, which the
// hook denies, or a harness tool Straza does not classify. It answers what
// the New policy wizard needs to open on that call, and null for any other
// record.
function ruleDoor(ce: ReturnType<typeof parseCE>): PolicyDoor | null {
  const d = (ce && ce.data) || {};
  const name = String(d.toolName || "");
  if (!ce || ce.type !== "straza.audit.tool" || d.effect !== "deny" || d.ruleId || !name) return null;
  if (d.tool === "mcp.call" && d.app) return { lane: "mcp", app: String(d.app), tools: [name] };
  return d.tool === "other" ? { lane: "harness", tools: [name] } : null;
}

// endFacts are the rows of a call's end: the outcome as its chip, the HTTP
// status of the answer and the wait as pills, the error class as a
// tag, and last the row that names the call's other record. A row whose
// value the record does not carry is left out.
function endFacts(end: CallEnd | null, other: [string, React.ReactNode]): [string, React.ReactNode][] {
  if (!end) return [];
  const rows: [string, React.ReactNode][] = [
    [CALL_FACT.outcome, <Chip tone={callOutcomeTone(end.outcome)} data-call-outcome={end.outcome}>{callOutcomeWord(end.outcome)}</Chip>],
    [CALL_FACT.httpStatus, end.httpStatus && <Pill data-http-status>{end.httpStatus}</Pill>],
    [CALL_FACT.duration, end.duration && <Pill data-duration>{end.duration}</Pill>],
    [CALL_FACT.error, end.errorClass && <span className="inline-flex items-center gap-1"><Tag data-error-class>{errorClassWord(end.errorClass)}</Tag>{errorClassHelp(end.errorClass) && <HelpTip label={errorClassWord(end.errorClass)} text={errorClassHelp(end.errorClass)} />}</span>],
    other,
  ];
  return rows.filter(([, value]) => value);
}

// SeqLink is a loaded record's seq as a link that opens its sheet.
function SeqLink({ row, title, onOpen }: { row: Row; title?: string; onOpen?: (row: Row) => void }) {
  return <Button variant="link" size="sm" className="h-auto p-0 font-mono text-link" title={title} onClick={() => onOpen?.(row)}>{String(row.seq)}</Button>;
}

type Props = {
  row: Row;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  // onRevoke opens the screen's confirm. The sheet never writes.
  onRevoke?: (row: Row) => void;
  revoked: boolean;
  // verified says whether the loaded chain passed verification in this browser.
  // A search result alone does not establish a chain.
  verified: boolean;
  // callRecord is the loaded allow record of the call a call's end names,
  // and onOpen opens another loaded record in this sheet: that allow record,
  // or the end an allow row took over.
  callRecord?: Row;
  onOpen?: (row: Row) => void;
};

// RecordSheet is the door on one audit record.
export function RecordSheet({ row, open, onOpenChange, onRevoke, revoked, verified, callRecord, onOpen }: Props) {
  const ce = parseCE(row.raw);
  const why = whyOf(ce);
  const obj = objectOf(ce);
  const facts = recordFacts(ce, row);
  const detail = recordDetail(ce);
  const end = callOutcomeOf(ce);
  const call: [string, React.ReactNode] = [CALL_FACT.call, end?.call && (callRecord
    ? <SeqLink row={callRecord} title={end.call} onOpen={onOpen} />
    : <Pill className="max-w-full whitespace-normal [overflow-wrap:anywhere]">{end.call}</Pill>)];
  // An allow row that took over the ok end of its call shows that end under
  // its own facts, with the end's record one click away.
  const tookOver = row.end ? endFacts(callOutcomeOf(parseCE(row.end.raw)), [CALL_FACT.end, <SeqLink row={row.end} onOpen={onOpen} />]) : [];
  const objFact: [string, React.ReactNode][] = obj ? [[objectLabel(obj), <><span className="font-mono [overflow-wrap:anywhere]">{obj.value}</span>{" "}<span className="text-caption text-muted-foreground">{objectNote(obj)}</span></>]] : [];
  // The verdict card's facts: the object, what the record says of the decision, and last the end the call took over.
  const whyFacts = [...objFact, ...factRows(facts), ...tookOver];
  const prefill = testPrefill(row, ce);
  const door = ruleDoor(ce);
  const [testing, setTesting] = React.useState(false);
  const tone = sevTone(row.severity);
  const clipboard = typeof navigator === "undefined" ? undefined : navigator.clipboard;
  const copy = () => {
    if (!clipboard) return;
    void clipboard.writeText(row.raw).then(() => notify.ok(COPIED), () => notify.failed(COPY_REFUSED));
  };
  const copyHash = () => {
    if (!clipboard) return;
    void clipboard.writeText(row.hash).then(() => notify.ok(COPIED), () => notify.failed(COPY_REFUSED));
  };
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="w-full gap-0 overflow-y-auto p-0 sm:max-w-2xl" data-record-sheet={row.seq}>
        <SheetHeader className="border-b border-border">
          <SheetTitle className="flex flex-wrap items-baseline gap-2 text-body leading-6">
            {"Record " + row.seq}{" "}
            <span className="font-mono text-caption font-normal text-muted-foreground">{rowType(row)}</span>
          </SheetTitle>
          <SheetDescription>
            {(row.user || NONE) + ", " + absTime(row.time) + ", session "}
            <span className="font-mono">{idPrefix(row.session)}</span>
          </SheetDescription>
        </SheetHeader>

        <div className="flex flex-col gap-5 p-4">
          {row.sentinel && (
            <div className={cn("flex flex-wrap items-center gap-2 rounded-md border px-3 py-2.5 text-dense", TONE_STRIP[tone])} data-sentinel-strip>
              <Chip tone={tone}>{row.severity}</Chip>
              <b className="font-mono font-semibold text-foreground">{row.detector}</b>
              <span className="font-mono text-caption text-muted-foreground">{idPrefix(row.session)}</span>
              <span className="text-text-2">{SENTINEL}</span>
              {row.severity === "critical" && (revoked
                ? <Chip tone="danger" className="ml-auto">session revoked</Chip>
                : onRevoke && <Button variant="outline" size="sm" className="ml-auto border-danger/40 text-danger hover:bg-danger-bg" onClick={() => onRevoke(row)}>Revoke session</Button>)}
            </div>
          )}

          {/* A sentinel verdict's card: its reason, then its window and its evidence. */}
          {row.sentinel && ce && (
            <div className="rounded-md border border-border bg-card p-4" data-record-card>
              {row.reason && <p className="text-dense leading-relaxed text-text-2" data-record-reason>{row.reason}</p>}
              {facts.length > 0 && (
                <div className={cn(row.reason && "mt-2")}>
                  <Facts rows={factRows(facts)} />
                </div>
              )}
            </div>
          )}

          {why && (
            <div className="rounded-md border border-border bg-card p-4" data-why data-tone={why.tone}>
              <div className={cn("flex items-center gap-2 text-section leading-tight font-semibold", TONE_TEXT[why.tone])} data-outcome>
                <span className="size-2.5 shrink-0 rounded-full bg-current" aria-hidden="true" />
                {why.outcome}
              </div>
              {whyFacts.length > 0 && (
                <div className="mt-2">
                  <Facts rows={whyFacts} />
                </div>
              )}
              <p className="mt-2 text-dense leading-relaxed text-text-2">{why.basis}</p>
              {why.context && <p className="mt-1 text-caption leading-relaxed text-muted-foreground">{why.context}</p>}
              <EngineFields line={why.wire} />
            </div>
          )}

          {/* Every other record, an admin change, a revocation or a call's end among them, leads with what happened, its facts and its reason. */}
          {ce && !why && !row.sentinel && (
            <div className="rounded-md border border-border bg-card p-4" data-record-card>
              <div className="text-section leading-tight font-semibold text-foreground" data-record-label>{rowLabel(row)}</div>
              {(end || facts.length > 0) && (
                <div className="mt-2">
                  <Facts rows={[...endFacts(end, call), ...factRows(facts)]} />
                </div>
              )}
              {row.reason && <p className="mt-2 text-dense leading-relaxed text-text-2" data-record-reason>{row.reason}</p>}
              {detail && <p className="mt-2 text-dense leading-relaxed text-text-2" data-record-detail>{detail}</p>}
            </div>
          )}

          {/* A call's end holds no arguments. The allow record of the call holds what ran. */}
          {!row.sentinel && !end && ce?.data && <WhatRan data={ce.data} />}

          {/* The chain check is one quiet line: only a check this browser ran wears the verified hue, on its mark and its words. */}
          <section className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-t border-border pt-3 text-caption" data-section="Chain">
            <h3 className="text-caption font-semibold uppercase tracking-[.06em] text-muted-foreground">Chain</h3>
            <span className="font-mono break-all text-text-2" title={row.hash || undefined} data-hash>{row.hash ? row.hash.slice(0, 16) + "…" : NONE}</span>
            {clipboard && row.hash && <Button variant="ghost" size="sm" className="h-7 px-2" onClick={copyHash}>Copy hash</Button>}
            {verified
              ? <span className="flex items-center gap-1.5 text-text-2" data-chain-check="ok"><CheckIcon className="size-4 shrink-0 text-ok" aria-hidden="true" />{REHASHED}</span>
              : <span className="text-unknown" data-chain-check="unknown">{NOT_REHASHED}</span>}
          </section>

          <Collapsible data-section="The record as stored">
            <CollapsibleTrigger className="group inline-flex items-center gap-1 rounded-md text-caption font-semibold uppercase tracking-[.06em] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50">
              <ChevronRightIcon className="size-3.5 transition-transform group-data-[state=open]:rotate-90" aria-hidden="true" />
              The record as stored
            </CollapsibleTrigger>
            <CollapsibleContent>
              <pre className="mt-2 max-h-[40vh] overflow-auto rounded-md border border-border bg-card p-3 font-mono text-caption leading-relaxed break-all whitespace-pre-wrap">{pretty(row.raw)}</pre>
            </CollapsibleContent>
          </Collapsible>
        </div>

        <SheetFooter className="flex-row items-center border-t border-border">
          {prefill && <Button variant="outline" size="sm" onClick={() => setTesting(true)}>{TEST_THIS_CALL}</Button>}
          {door && mayWrite("policy") && <Button variant="outline" size="sm" onClick={() => openNewPolicy(door)} data-write-rule>{WRITE_RULE_FOR_CALL}</Button>}
          {clipboard && <Button variant="ghost" size="sm" onClick={copy}>Copy as JSON</Button>}
          <Button variant="outline" size="sm" className="ml-auto" onClick={() => onOpenChange(false)}>Close</Button>
        </SheetFooter>

        {prefill && <PolicyTest open={testing} onOpenChange={setTesting} prefill={prefill} />}
      </SheetContent>
    </Sheet>
  );
}
