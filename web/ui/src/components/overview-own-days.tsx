import * as React from "react";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { FIRST_DAY, LAST_DAY, OWN_TROUBLE, ZONE_WORD, ownKept } from "@/lib/config-words";
import { type OwnWindow, ownDays, ownRange, ownTrouble, ownWindow } from "@/lib/own-period";
import { useTimeZone } from "@/lib/timezone";
import { cn } from "@/lib/utils";

// OwnDays is the first and the last day of a period of the reader's own, in
// the zone the header shows. The panels take the period as soon as strazad
// can count it, and until then they keep the one before and the line under
// the fields says what is wrong with the days.
export function OwnDays({ win, onWindow }: { win: OwnWindow; onWindow: (w: OwnWindow) => void }) {
  const zone = useTimeZone();
  const id = React.useId();
  const [days, setDays] = React.useState(() => ownDays(win));
  React.useEffect(() => setDays(ownDays(win)), [win]);
  const { min, max } = ownRange(zone);
  const trouble = ownTrouble(days.first, days.last, zone);
  const change = (next: { first: string; last: string }) => {
    setDays(next);
    if (!ownTrouble(next.first, next.last, zone)) onWindow(ownWindow(next.first, next.last));
  };
  const field = (key: "first" | "last", label: string, wrong: boolean) => <span className="flex items-center gap-2">
    <Label htmlFor={id + key}>{label}</Label>
    <Input id={id + key} type="date" className="h-8 w-auto" value={days[key]} min={min} max={max} aria-describedby={id + "say"} aria-invalid={wrong || undefined}
      onChange={(e) => change({ ...days, [key]: e.target.value })} />
  </span>;
  return <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-dense" data-own-days>
    {field("first", FIRST_DAY, trouble === "old" || trouble === "reversed")}
    {field("last", LAST_DAY, trouble === "late")}
    <span className="text-muted-foreground">{ZONE_WORD[zone]}</span>
    <p id={id + "say"} role="status" className={cn("text-caption", trouble && trouble !== "empty" ? "text-danger" : "text-muted-foreground")} data-own-say>
      {trouble === "late" || trouble === "reversed" ? OWN_TROUBLE[trouble] : ownKept(min)}
    </p>
  </div>;
}
