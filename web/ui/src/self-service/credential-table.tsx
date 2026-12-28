// The table of the MCP servers page: one block for each server, with a line
// for the person and one for each of their agents that says which account the
// server is called with and what one press does about it. The one sentence a
// line needs sits behind a help icon beside its account. In a box too narrow
// for the columns each line folds under the server's name.
import * as React from "react";
import { Loader2Icon, ServerIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { Chip, Pill, type Tone } from "@/components/chip";
import { RefusedError } from "@/components/error-state";
import { HelpTip } from "@/components/help-tip";
import { KIND_ICON } from "@/components/kind-icon";
import { cn } from "@/lib/utils";
import { dayWord } from "@/lib/words";
import type { Ask } from "./credential-dialogs";
import { type Block, type CredentialRow, OWN_CLIENT, expired, keyOf, lent, onYours, oneProcess, thingOf } from "./credential-rows";
import * as W from "./credential-words";

const HEAD = "bg-secondary px-4 py-2 text-left text-caption font-semibold text-muted-foreground";
const CELL = "@4xl:table-cell @4xl:border-t @4xl:border-border @4xl:px-4 @4xl:py-2.5 @4xl:align-middle";

// RowNote is one error block under one row, for an action that failed
// without a dialog of its own to say it in: which row, the heading that
// says what did not happen, and why.
export type RowNote = { key: string; heading: string; text: string };

// Cells is what every cell needs beyond its own row: the other rows, so an
// agent's row can read the person's, who is signed in, which row is busy,
// and the doors each action opens.
export type Cells = {
  rows: CredentialRow[];
  me: string;
  sponsored: string[];
  busy: string | null;
  note: RowNote | null;
  paste: (row: CredentialRow) => void;
  ask: (ask: Ask) => void;
  signIn: (row: CredentialRow) => void;
  toggle: (row: CredentialRow) => void;
};

// CredentialTable draws the blocks in the order it is given.
export function CredentialTable({ blocks, cells }: { blocks: Block[]; cells: Cells }) {
  return (
    <div className="@container">
      <div className="overflow-hidden rounded-md border border-border bg-card">
        <table className="block w-full border-separate border-spacing-0 text-dense @4xl:table @4xl:table-fixed" data-servers>
          <colgroup className="hidden @4xl:table-column-group">
            <col style={{ width: "19%" }} />
            <col style={{ width: "18%" }} />
            <col style={{ width: "19%" }} />
            <col />
          </colgroup>
          <thead className="hidden @4xl:table-header-group">
            <tr>
              <th scope="col" className={HEAD}>{W.COL_SERVER}</th>
              <th scope="col" className={HEAD}>{W.COL_CALLER}</th>
              <th scope="col" className={HEAD}>{W.COL_ACCOUNT}</th>
              <th scope="col" className={HEAD}><span className="sr-only">{W.COL_ACTIONS}</span></th>
            </tr>
          </thead>
          {blocks.map((b) => (
            <tbody key={b.app} className="block border-t border-border pt-3 pb-1.5 first-of-type:border-t-0 @4xl:table-row-group" data-server={b.app}>
              {b.rows.map((r, i) => (
                <tr key={keyOf(r)} className="flex flex-wrap items-center gap-x-2 gap-y-2 px-4 pb-2.5 @4xl:table-row" data-credential={nameOf(r)}>
                  {i === 0 && (
                    <th scope="rowgroup" rowSpan={b.rows.length} className={cn("w-full min-w-0 text-left text-body font-semibold @4xl:w-auto", CELL, "@4xl:align-top")}>
                      <span className="flex min-w-0 items-center gap-2.5 @4xl:min-h-8">
                        <ServerIcon className="size-[18px] shrink-0 text-muted-foreground" aria-hidden="true" />
                        <span className="min-w-0 truncate" title={b.app}>{b.app}</span>
                      </span>
                    </th>
                  )}
                  <td className={cn("min-w-0", CELL)} data-column="caller"><span className="flex min-w-0 items-center @4xl:min-h-8"><Caller who={r.who} /></span></td>
                  <td className={cn("min-w-0", CELL)} data-column="account"><Account row={r} c={cells} /></td>
                  <td className={cn("w-full empty:hidden @4xl:w-auto @4xl:empty:table-cell", CELL)} data-column="actions"><Actions row={r} c={cells} /></td>
                </tr>
              ))}
            </tbody>
          ))}
        </table>
      </div>
    </div>
  );
}

// nameOf is how the table names one row: the server, and the agent when
// the row is not the person's own.
export const nameOf = (r: CredentialRow) => (r.who ? r.app + " for " + r.who : r.app);

// Caller is who calls the server on this row. A long name wraps, since it is
// never cut.
function Caller({ who }: { who: string }) {
  return who
    ? <Pill agent icon={KIND_ICON.agent} className="max-w-full whitespace-normal wrap-anywhere" data-caller={who}>{who}</Pill>
    : <Pill data-caller="">{W.YOU}</Pill>;
}

// setterOf reads who set a credential the way the person reads it: their
// own username is "you".
function setterOf(row: CredentialRow, me: string): string {
  const who = row.set_by || row.who || me;
  return who === me ? "you" : who;
}

// Said is the Account cell: the word, its tone and the sentence behind its
// help icon, empty where the word says it all. The tone only repeats the
// word: green for an account that works, amber for one that is missing, and
// plain where the person has nothing to do with it.
type Said = { word: string; tone: Tone; help: string };

function accountOf(row: CredentialRow, c: Cells): Said {
  const { app, who } = row;
  const said = (word: string, tone: Tone, help = ""): Said => ({ word, tone, help });
  const oauth = row.kind === "oauth";
  if (!row.reached) return said(W.OUT_OF_REACH, "plain", W.leftover(app, who, thingOf(row), onYours(row, c.rows)));
  if (row.kind === "none") return said(W.NO_ACCOUNT, "plain");
  if (oneProcess(row) || (row.kind !== "token" && !oauth)) return said(W.SHARED_ACCOUNT, "plain");
  if (row.connected && expired(row)) {
    const day = dayWord(row.expires_at);
    return said(W.EXPIRED, "warn", oauth ? W.signInExpired(day) : W.expiredSentence(app, day, who));
  }
  if (row.connected) {
    if (oauth) return said(who ? W.ITS_SIGN_IN : W.YOUR_SIGN_IN, "ok");
    const since = row.updated_at ? dayWord(row.updated_at) : "";
    const until = row.expires_at ? dayWord(row.expires_at) : "";
    return said(who ? W.ITS_TOKEN : W.YOUR_TOKEN, "ok", W.setSentence(who, since, setterOf(row, c.me), until));
  }
  if (!who) return oauth ? said(W.NOT_SIGNED_IN, "warn", W.ownNotSignedIn(app, row.provider || "")) : said(W.NO_TOKEN, "warn", W.ownNotSet(app));
  if (lent(row, c.rows)) return said(oauth ? W.YOUR_SIGN_IN : W.YOUR_TOKEN, "ok", W.lentSentence(who, app));
  if (row.agents === "shared") return said(W.SHARED_ACCOUNT, "plain", W.sharedAccountSentence(who, app));
  if (row.agents === OWN_CLIENT) return said(W.ITS_ACCOUNT, "ok", W.ownAccountSentence(who, app));
  const sponsor = row.agents === "sponsor";
  return oauth ? said(W.CANNOT_SIGN_IN, "warn", W.cannotSignIn(who, app, sponsor)) : said(W.NO_TOKEN, "warn", W.agentNotSet(who, app, sponsor));
}

// AccountChip is the word alone, for the row of a server on Home.
export function AccountChip({ row, rows }: { row: CredentialRow; rows: CredentialRow[] }) {
  const said = accountOf(row, { rows, me: "" } as Cells);
  return <Chip tone={said.tone} data-account={said.word}>{said.word}</Chip>;
}

function Account({ row, c }: { row: CredentialRow; c: Cells }) {
  const said = accountOf(row, c);
  return (
    <span className="flex items-center gap-1.5 whitespace-nowrap">
      <Chip tone={said.tone} data-account={said.word}>{said.word}</Chip>
      {said.help && <HelpTip label={W.whyName(nameOf(row))} text={said.help} />}
    </span>
  );
}

// AgentSwitch is the person's opt-in for the agents they sponsor, offered
// only on their own row where the server lets an agent run on its
// sponsor's credential. The help names those agents and says how their
// calls are recorded, since that is the whole consequence of turning it on.
function AgentSwitch({ row, c }: { row: CredentialRow; c: Cells }) {
  const on = !!row.allow_agents;
  const thing = thingOf(row);
  return (
    <span className="flex items-center gap-2">
      <Switch
        checked={on}
        disabled={c.busy === keyOf(row)}
        onCheckedChange={() => c.toggle(row)}
        aria-label={W.SWITCH_LABEL}
        data-agents-switch={row.app}
      />
      <span className="text-dense text-foreground">{W.SWITCH_LABEL}</span>
      <HelpTip
        label={W.actionName(W.SWITCH_LABEL, nameOf(row))}
        text={on ? W.switchOn(c.sponsored, row.app, thing) : W.switchOff(c.sponsored, row.app, thing)}
      />
    </span>
  );
}

type Variant = "outline" | "ghost";

// Actions is what one press does to the row. A button with an edge is one the
// row waits for, and a quiet one is not. None of them is red: the confirm a
// removal opens carries the red.
function Actions({ row, c }: { row: CredentialRow; c: Cells }) {
  const key = keyOf(row);
  const busy = c.busy === key;
  const out: React.ReactNode[] = [];
  const button = (label: string, variant: Variant, onClick: () => void, spins = false) => (
    <Button key={label} variant={variant} size="sm" disabled={busy} aria-label={W.actionName(label, nameOf(row))} onClick={onClick}>
      {spins && busy && <Loader2Icon className="animate-spin" />}{label}
    </Button>
  );
  const paste = () => c.paste(row);
  const remove = () => c.ask({ row, kind: "remove" });
  const sponsorSwitch = !row.who && row.agents === "sponsor" ? <AgentSwitch key="switch" row={row} c={c} /> : null;

  if (!row.reached) {
    if (row.connected) out.push(button(W.DISCONNECT, "ghost", () => c.ask({ row, kind: "leftover", on: onYours(row, c.rows) })));
  } else if (row.kind === "token" && !oneProcess(row)) {
    // An agent that runs on something else may still get a token of its own.
    const runs = lent(row, c.rows) || (!!row.who && row.agents === "shared");
    if (!row.connected) out.push(button(W.PASTE, runs ? "ghost" : "outline", paste));
    else if (expired(row)) out.push(button(W.PASTE, "outline", paste), button(W.REMOVE, "ghost", remove));
    else out.push(sponsorSwitch, button(W.REPLACE, "ghost", paste), button(W.REMOVE, "ghost", remove));
  } else if (row.kind === "oauth" && !row.who) {
    const signIn = (label: string) => button(label, "outline", () => c.signIn(row), true);
    const disconnect = () => button(W.DISCONNECT, "ghost", () => c.ask({ row, kind: "disconnect" }));
    if (!row.connected) out.push(signIn(W.SIGN_IN));
    else if (expired(row)) out.push(signIn(W.SIGN_IN_AGAIN), disconnect());
    else out.push(sponsorSwitch, disconnect());
  }
  const note = c.note && c.note.key === key ? c.note : null;
  if (!out.some(Boolean) && !note) return null;
  return (
    <span className="flex flex-col gap-2 @4xl:items-end">
      {out.some(Boolean) && <span className="flex flex-wrap items-center gap-x-1.5 gap-y-2 @4xl:justify-end">{out}</span>}
      {note && <RefusedError subject="" heading={note.heading} message={note.text} />}
    </span>
  );
}
