// The read of the person's own devices, with the sign-in session, which the
// shell makes for every page.
import * as React from "react";
import { type ApiError, type SelfDevice, selfDevices } from "@/lib/api";
import { DEVICE_POLL_MS, canApprove, canConfirm } from "@/lib/approval-model";

// Devices is the list as last read: null while it is not read or cannot be
// read, and failed after a read that went wrong. reread reads it again.
export type Devices = { list: SelfDevice[] | null; failed: boolean; reread: () => void };

// useDevices reads the list while on is true, and again when changed holds
// another value, which the shell makes of what can change the list under it.
// While a device on the list waits to be allowed, it reads the list every
// DEVICE_POLL_MS, and a read of these that fails keeps the list that is there.
export function useDevices(on: boolean, changed = ""): Devices {
  const [list, setList] = React.useState<SelfDevice[] | null>(null);
  const [failed, setFailed] = React.useState(false);
  const [reads, setReads] = React.useState(0);

  React.useEffect(() => {
    if (!on) {
      setList(null);
      setFailed(false);
      return undefined;
    }
    let alive = true;
    selfDevices().then(
      (a) => {
        if (!alive) return;
        setList((a && a.devices) || []);
        setFailed(false);
      },
      (e: ApiError) => {
        if (!alive) return;
        setList(null);
        // A 401 has already ended the session, which is no failure to show.
        setFailed(e.status !== 401);
      },
    );
    return () => { alive = false; };
  }, [on, reads, changed]);

  const waits = !!list && list.some((d) => !canApprove(d));
  React.useEffect(() => {
    if (!waits) return undefined;
    let alive = true;
    const t = setInterval(() => {
      if (document.visibilityState === "hidden") return;
      selfDevices().then((a) => { if (alive) setList((a && a.devices) || []); }, () => undefined);
    }, DEVICE_POLL_MS);
    return () => { alive = false; clearInterval(t); };
  }, [waits]);

  const reread = React.useCallback(() => setReads((n) => n + 1), []);
  return { list, failed, reread };
}

// phonesOf is the person's phones that can confirm a device, the ones a new
// device is allowed on.
export const phonesOf = (devices: Devices): SelfDevice[] => (devices.list || []).filter(canConfirm);
