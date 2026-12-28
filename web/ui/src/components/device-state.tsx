import * as React from "react";
import { Chip, Pill } from "@/components/chip";
import { CAN_APPROVE, NOT_ALLOWED, WAITING_TO_BE_ALLOWED, freeAgain, minLeft, minutesLeft } from "@/lib/approval-words";

// The state of an approver device as the console and the self-service page
// draw it: whether it can approve, waits to be allowed on its person's
// phone, or was not allowed, with the time that goes with the last two.

type State = "allowed" | "pending" | "ended";

const STATE = {
  allowed: { tone: "ok", word: CAN_APPROVE },
  pending: { tone: "warn", word: WAITING_TO_BE_ALLOWED },
  ended: { tone: "danger", word: NOT_ALLOWED },
} as const;

const TICK_MS = 1000;

// DeviceState is the chip of the state and, for a device that waits or was
// not allowed, the pill of its time. A device with no state comes from an
// older strazad and can approve.
export function DeviceState({ state = "allowed", until }: { state?: State; until?: string }) {
  const s = STATE[state];
  return (
    <span className="flex flex-wrap items-center gap-1.5">
      <Chip tone={s.tone} data-device-state={state}>{s.word}</Chip>
      {state === "pending" && until && <TimeLeft until={until} />}
      {state === "ended" && until && <Pill data-free-again>{freeAgain(until)}</Pill>}
    </span>
  );
}

// TimeLeft is the pill of the whole minutes a device still waits, and it
// follows the clock.
function TimeLeft({ until }: { until: string }) {
  const [left, setLeft] = React.useState(() => minutesLeft(until));
  React.useEffect(() => {
    const tick = () => setLeft(minutesLeft(until));
    tick();
    const t = setInterval(tick, TICK_MS);
    return () => clearInterval(t);
  }, [until]);
  return <Pill data-time-left>{minLeft(left)}</Pill>;
}
