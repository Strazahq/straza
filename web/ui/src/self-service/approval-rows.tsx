// The approval rows of Home and of the Approvals page: what waits for an
// answer, and what was decided. A waiting row says what the agent wants and
// why, who asks and how long is left, and its Review opens the request. A
// request that somebody else answers says who, and its call opens it. A
// decided row says what came of it and when, and its call opens the record.
import * as React from "react";
import { CircleCheckIcon, CircleXIcon, HourglassIcon, InboxIcon } from "lucide-react";
import { Chip } from "@/components/chip";
import { RequesterPill } from "@/components/requester-pill";
import { Button } from "@/components/ui/button";
import type { ApprovalRow } from "@/lib/api";
import { callOf, closedEarly, decidersOf, kindOf, phaseOf, timeLeft } from "@/lib/approval-model";
import { REVIEW, ROW_OUTCOME, TIME_RAN_OUT, deciderWords, decidesWord, outcomeOf, requestTitle, reviewAction } from "@/lib/approval-words";
import { cn } from "@/lib/utils";
import { absTime, agoWord } from "@/lib/words";
import { List, NAME, Row, SUB, Tile } from "./list";

const TICK_MS = 1000;

type Props = {
  rows: ApprovalRow[];
  // isMine says whether the reader answers a waiting request.
  isMine: (row: ApprovalRow) => boolean;
  onOpen: (row: ApprovalRow) => void;
};

// ApprovalRows draws the rows in the order it is given, each by its own
// state. onOpen opens the request of a row.
export function ApprovalRows({ rows, isMine, onOpen }: Props) {
  const [now, setNow] = React.useState(() => Date.now());
  const waits = rows.some((r) => r.state === "pending");
  React.useEffect(() => {
    if (!waits) return undefined;
    const t = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(t);
  }, [waits]);
  return <List data-approval-rows>{rows.map((r) => <Request key={r.id} row={r} now={now} mine={isMine(r)} onOpen={onOpen} />)}</List>;
}

function Request({ row, now, mine, onOpen }: { row: ApprovalRow; now: number; mine: boolean; onOpen: (row: ApprovalRow) => void }) {
  const phase = phaseOf(row, now);
  const waiting = phase === "waiting";
  const hold = kindOf(row) === "hold";
  const call = callOf(row.summary);
  // The row has no box for a command, so the command is its name.
  const name = call.whereKind === "shell" ? call.call : requestTitle(row);
  const allowed = outcomeOf(phase) === "allowed";
  const ranOut = phase === "expired" && !closedEarly(row);
  const when = row.decidedAt || row.expiresAt;
  const deciders = decidersOf(row);
  return (
    <Row
      data-request={row.id}
      wide={!mine}
      tile={waiting ? <Tile icon={hold ? HourglassIcon : InboxIcon} tone={hold ? "warn" : "plain"} /> : <Tile icon={allowed ? CircleCheckIcon : CircleXIcon} tone="plain" />}
      name={waiting && mine
        ? <span className={NAME} title={name} data-row-call>{name}</span>
        : (
          // The line is short for a finger, so the button takes the room above and below it too.
          <button type="button" className="relative flex max-w-full cursor-pointer rounded-md text-left outline-none after:absolute after:-inset-y-2.5 after:inset-x-0 hover:underline focus-visible:ring-2 focus-visible:ring-ring/50" title={name} onClick={() => onOpen(row)} data-row-call><span className={NAME}>{name}</span></button>
        )}
      sub={waiting && row.justification && <span className={SUB} title={row.justification} data-row-reason>{row.justification}</span>}
      who={<RequesterPill row={row} />}
      state={
        <>
          {ranOut
            ? <Chip tone="danger">{TIME_RAN_OUT}</Chip>
            : waiting
              ? <span className={cn("tabular-nums", hold ? "font-semibold text-warn" : "text-muted-foreground")} data-row-left>{timeLeft(row, now)}</span>
              : <Chip tone={allowed ? "ok" : "danger"}>{ROW_OUTCOME[allowed ? "allowed" : "denied"]}</Chip>}
          {!waiting && <span title={absTime(when)} data-row-when>{agoWord(when)}</span>}
        </>
      }
      act={waiting && (mine
        ? <Button size="sm" aria-label={reviewAction(row)} onClick={() => onOpen(row)}>{REVIEW}</Button>
        : <span className="text-caption text-muted-foreground" data-row-decides>{decidesWord([...deciders.users, ...deciders.roles][0] || deciderWords(deciders))}</span>)}
    />
  );
}
