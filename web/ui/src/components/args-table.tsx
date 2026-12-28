import * as React from "react";
import { ESCAPE } from "@/lib/approval-model";
import { type ArgGroup, type ArgList, type ArgValue, type Step, apart, drawnName } from "@/lib/args-table";
import { CARD_PARAMS, EMPTY_VALUE, entriesWords, placeWords } from "@/lib/approval-words";
import { cn } from "@/lib/utils";

// The parameters of a call as one table: a heading with the whole path over
// the rows of each nested object, and a list of objects with one value each
// as one numbered list. The names and the values are the agent's, so each
// thing the table adds itself has a look no text in a cell can take: a count
// its own font and color, a literal the mono font, an empty object italics,
// the escape of a hidden character a warning color. White space is drawn as
// sent, since a line break can end a comment in a command. On a phone's
// width a value stands under its name.

const LINE = "border-t border-border [tbody:first-of-type>tr:first-child>&]:border-t-0";
const NAME = cn(LINE, "px-3.5 py-2 text-left align-top font-mono text-caption leading-5 font-normal wrap-anywhere text-text-2 max-sm:block max-sm:pb-0");
const VALUE = cn(LINE, "px-3.5 py-2 align-top wrap-anywhere whitespace-pre-wrap text-foreground max-sm:block max-sm:border-t-0 max-sm:pt-0.5");
const PATH = cn(LINE, "bg-secondary px-3.5 py-[7px] text-left font-mono text-caption leading-[18px] font-normal wrap-anywhere text-muted-foreground max-sm:block");
const BLOCK = "max-sm:block";

export function ArgsTable({ groups }: { groups: (ArgGroup | ArgList)[] }) {
  return (
    <table aria-label={CARD_PARAMS} className={cn("w-full table-fixed border-separate border-spacing-0 overflow-hidden rounded-md border border-border bg-card text-dense", BLOCK)} data-params>
      <colgroup className="max-sm:hidden"><col className="w-[170px]" /><col /></colgroup>
      {groups.map((g, i) => (
        <tbody key={i} className={BLOCK}>
          {g.path.length > 0 && (
            <tr className={BLOCK}>
              <th scope="rowgroup" colSpan={2} className={PATH} data-param-group>
                {g.path.map((s, n) => <React.Fragment key={n}>{n > 0 && <span className="opacity-80">{" › "}</span>}<StepName step={s} place="text-foreground" /></React.Fragment>)}
              </th>
            </tr>
          )}
          {"entries" in g
            ? <Row step={g.step}><List entries={g.entries} /></Row>
            : g.rows.map((r, n) => <Row key={n} step={r.step}><Values values={r.values} /></Row>)}
        </tbody>
      ))}
    </table>
  );
}

function Row({ step, children }: { step: Step; children: React.ReactNode }) {
  return (
    <tr className={BLOCK} data-param={step.name ?? ""}>
      <th scope="row" className={NAME}><StepName step={step} place="text-muted-foreground" /></th>
      <td className={VALUE}>{children}</td>
    </tr>
  );
}

// List is the values of a whole list, each with its number beside it. The
// room for the numbers grows with their digits.
function List({ entries }: { entries: ArgValue[] }) {
  return (
    <ol className="m-0 list-decimal max-sm:text-caption marker:text-caption marker:text-muted-foreground" style={{ paddingLeft: String(entries.length).length + 1.5 + "ch" }}>
      {entries.map((v, i) => <li key={i} className="min-h-5"><Value value={v} /></li>)}
    </ol>
  );
}

// StepName is a name with its place in a list, or the count of a list that
// is drawn as one and so has no place of its own. The name stands in an element
// of its own direction, so a right-to-left name turns nothing beside it.
function StepName({ step, place }: { step: Step; place: string }) {
  return (
    <>
      {step.name !== null && <bdi className="whitespace-pre-wrap">{drawnName(step.name)}</bdi>}
      {step.name !== null && step.of > 0 && " "}
      {step.of > 0 && <span className={"font-sans font-normal whitespace-nowrap " + place} data-place>{step.at ? placeWords(step.at, step.of) : entriesWords(step.of)}</span>}
    </>
  );
}

function Values({ values }: { values: ArgValue[] }) {
  if (values.length === 1) return <Value value={values[0]} />;
  const line = apart(values) ? "mt-1.5 border-t border-border pt-1.5" : "mt-[3px]";
  return values.map((v, i) => <div key={i} className={"min-h-5" + (i > 0 ? " " + line : "")}><Value value={v} /></div>);
}

function Value({ value }: { value: ArgValue }) {
  if (value.look === "empty") return <span className="text-muted-foreground italic" data-empty>{EMPTY_VALUE}</span>;
  if (value.look === "literal") return <span className="font-mono text-caption" data-literal>{value.text}</span>;
  let from = 0;
  const parts = value.hidden.map((at) => {
    const before = value.text.slice(from, at);
    from = at + ESCAPE;
    return <React.Fragment key={at}>{before}<span className="rounded-md bg-warn-bg px-1 font-mono text-caption text-warn" data-hidden>{value.text.slice(at, from)}</span></React.Fragment>;
  });
  return <>{parts}{value.text.slice(from)}</>;
}
