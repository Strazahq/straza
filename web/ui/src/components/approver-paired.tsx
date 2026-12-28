import * as React from "react";
import { DeviceState } from "@/components/device-state";
import { Pill } from "@/components/chip";
import { KindTile } from "@/components/kind-icon";
import { Section } from "@/components/sheet-parts";
import { type SelfDevice, selfDevices } from "@/lib/api";
import { DEVICE_POLL_MS, canApprove, canConfirm } from "@/lib/approval-model";
import { NOTHING_PAIRED, NOT_YOURS_ASK_ADMIN, PAIRED_TITLE, allowIt, approvesAtOnce, deviceName, isPhone, kindBadge } from "@/lib/approval-words";

// The devices that paired while a code of Add a phone is on screen, read
// from the person's own list, so a device that spent the code shows up with
// its state, whoever holds it.

// AFTER_MS is how long the sheet goes on reading once the code expired. A
// device that paired with the last second of the code waits that long.
const AFTER_MS = 15 * 60000;

// AT_ONCE_MS is the longest time between two reads after which a phone that
// the second one names as allowed cannot have waited: nobody types a code on
// another phone in it. After a longer gap the sheet does not know.
const AT_ONCE_MS = 6000;

const LINE = "m-0 text-caption leading-snug text-text-2";

// readDevices is the person's devices, or null when they cannot be read.
export const readDevices = (): Promise<SelfDevice[] | null> => selfDevices().then((a) => a.devices || [], () => null);

// Paired is what the sheet knows: every device of the person as last read,
// the ones that were not there before the code, and the ids of those that
// were allowed the moment they paired.
export type Paired = { all: SelfDevice[]; fresh: SelfDevice[]; atOnce: Set<string> };

// usePaired reads the devices while a code is on screen and for AFTER_MS
// after it. before is the read that started before the code was made, which
// says what the person had. When it failed, the next read stands in for it.
// The answer is null until a read answered, and a failed read keeps it.
export function usePaired(before: Promise<SelfDevice[] | null> | null, codeSeconds: number): Paired | null {
  const [paired, setPaired] = React.useState<Paired | null>(null);
  React.useEffect(() => {
    setPaired(null);
    if (!before) return undefined;
    const stop = Date.now() + codeSeconds * 1000 + AFTER_MS;
    const seen = new Set<string>();
    const atOnce = new Set<string>();
    let known: Set<string> | null = null;
    let last = 0;
    let alive = true;
    let busy = true;
    const take = (all: SelfDevice[] | null) => {
      busy = false;
      if (!alive || !all) return;
      const had = known ?? new Set(all.map((d) => d.id));
      known = had;
      const fresh = all.filter((d) => !had.has(d.id));
      for (const d of fresh) {
        if (!seen.has(d.id) && canApprove(d) && Date.now() - last <= AT_ONCE_MS) atOnce.add(d.id);
        seen.add(d.id);
      }
      last = Date.now();
      setPaired({ all, fresh, atOnce });
    };
    void before.then(take);
    const t = setInterval(() => {
      if (Date.now() > stop) clearInterval(t);
      else if (!busy && document.visibilityState !== "hidden") {
        busy = true;
        void readDevices().then(take);
      }
    }, DEVICE_POLL_MS);
    return () => { alive = false; clearInterval(t); };
  }, [before, codeSeconds]);
  return paired;
}

// PairedSection lists what paired, each device with where to act when the
// person does not know it: on the phone that would allow it, or with the
// admin once it can approve. No row offers to remove a phone, because a
// phone is removed on itself or by an admin.
export function PairedSection({ paired, username }: { paired: Paired; username: string }) {
  const confirming = paired.all.filter(canConfirm);
  // A new phone went unconfirmed when the person has another phone and none
  // of the others can confirm a device.
  const unconfirmed = paired.fresh.some((d) => {
    const others = paired.all.filter((o) => o.id !== d.id && isPhone(o) && canApprove(o));
    return paired.atOnce.has(d.id) && isPhone(d) && others.length > 0 && !others.some(canConfirm);
  });
  return (
    <Section title={PAIRED_TITLE}>
      {paired.fresh.length === 0 && <p className="m-0 text-caption leading-snug text-muted-foreground">{NOTHING_PAIRED}</p>}
      {paired.fresh.map((d) => (
        <div key={d.id} className="flex flex-col gap-2 rounded-md border border-border px-3 py-2.5" data-paired={d.id}>
          <div className="flex flex-wrap items-center gap-2.5">
            <KindTile kind={isPhone(d) ? "phone" : "browser"} size="md" />
            <span className="min-w-0 font-semibold text-foreground [overflow-wrap:anywhere]">{deviceName(d)}</span>
            <Pill>{kindBadge(d)}</Pill>
            <span className="ml-auto"><DeviceState state={d.state} until={d.pending_until} /></span>
          </div>
          <p className={LINE}>{canApprove(d) ? NOT_YOURS_ASK_ADMIN : allowIt(confirming.map(deviceName))}</p>
        </div>
      ))}
      {unconfirmed && <p className={LINE} data-approves-at-once>{approvesAtOnce(username)}</p>}
    </Section>
  );
}
