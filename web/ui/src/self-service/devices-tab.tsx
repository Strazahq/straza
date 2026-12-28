// The Devices page of self-service: where the person's approvals come from.
// This browser's row is read from its own record, and the person's other
// devices come from the server's list. A browser that another person set up
// is a row with Remove alone, and a person with nothing to approve with sees
// one row that says so. Turning notifications on asks here before the
// browser's own prompt, because that prompt is answered once and remembered.
// Removing this browser deletes its key; removing another browser asks the
// server to forget it, and a phone is not removed here.
import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { DANGER_FILL } from "@/components/ui/button";
import { RefusedError } from "@/components/error-state";
import { HelpTip } from "@/components/help-tip";
import { type ApiError, type SelfDevice, removeSelfDevice } from "@/lib/api";
import { shortID } from "@/lib/approval-model";
import { CANCEL, deviceName } from "@/lib/approval-words";
import { notify } from "@/lib/notify";
import { deviceWork, standingOf, useSelf } from "./context";
import { NoDeviceRow, NoRoleRow, NotSetUpRow, OtherRow, OtherUserRow, type Push, RemoveButton, ThisBrowserRow } from "./device-rows";
import { forgetBrowser } from "./forget-browser";
import { List, Unread } from "./list";
import { disable, retireOldWorker, support, sync } from "./push";
import { turnOn as pushOn } from "./push-on";
import { phonesOf } from "./self-devices";
import type { Enrollment } from "./store";
import { WaitingHere } from "./waiting-here";
import * as W from "./words";

const IDLE: Push = { available: false, why: "", on: false };

type Ask = { kind: "push" } | { kind: "remove-here" } | { kind: "remove"; device: SelfDevice };

export function DevicesTab() {
  const ctx = useSelf();
  const { self, enrollment, pendingHere, othersHere, storage, devices, refreshSelf, setEnrollment, setSheet } = ctx;
  // here is this browser's record, whether it can approve, still waits or is
  // another person's.
  const here = enrollment || pendingHere || othersHere;

  const [ask, setAsk] = React.useState<Ask | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [push, setPush] = React.useState<Push>(IDLE);
  const [lost, setLost] = React.useState("");
  const [refusal, setRefusal] = React.useState("");

  // The worker of the replaced approvals page outlives that page, and its
  // notifications open an address that is no longer served.
  React.useEffect(() => { void retireOldWorker(); }, []);

  // What this browser can be told, read again whenever the record changes:
  // the deployment's key arrives with the setup, and the browser's own
  // permission moves under the page. A stored registration is only a claim,
  // so sync proves or disproves it against what the browser holds.
  const probe = React.useCallback(() => {
    const can = support(enrollment, storage.outlook);
    setPush({ available: can.available, why: can.why, on: can.available && !!(enrollment && enrollment.push) });
  }, [enrollment, storage.outlook]);

  React.useEffect(() => {
    probe();
    setLost("");
    if (!enrollment || !enrollment.push) return undefined;
    let alive = true;
    void sync(enrollment, storage.outlook).then((r) => {
      if (!alive) return;
      setPush((p) => ({ ...p, on: r.on }));
      setLost(r.on ? "" : r.why);
    });
    return () => { alive = false; };
  }, [enrollment, storage.outlook, probe]);

  const turnOn = async () => {
    if (!enrollment) return;
    setAsk(null);
    setBusy(true);
    if (await pushOn(enrollment)) {
      setPush((p) => ({ ...p, on: true }));
      setLost("");
    } else {
      // The prompt may have flipped the permission the row reads.
      probe();
    }
    setBusy(false);
  };

  const turnOff = async () => {
    if (!enrollment) return;
    setBusy(true);
    const problem = await disable(enrollment);
    setPush((p) => ({ ...p, on: false }));
    setLost("");
    setBusy(false);
    if (problem) notify.warn(W.notifyRemovedLocally(problem));
    else notify.ok(W.NOTIFY_OFF_TOAST);
  };

  const removeHere = async () => {
    setBusy(true);
    const gone = await forgetBrowser();
    setEnrollment(null);
    setAsk(null);
    setBusy(false);
    if (gone) notify.ok(W.REMOVED_TOAST);
    else notify.warn(W.REMOVE_UNCONFIRMED);
    devices.reread();
  };

  const removeOther = async (d: SelfDevice) => {
    setBusy(true);
    setRefusal("");
    try {
      await removeSelfDevice(d.id);
      setAsk(null);
      notify.ok(W.removedOtherToast(d.name));
      devices.reread();
    } catch (e) {
      const err = e as ApiError;
      // A 401 has already ended the session, and the page is the sign-in card.
      if (err.status !== 401) setRefusal(W.failedWhy(err));
    }
    setBusy(false);
  };

  const others = (devices.list || []).filter((d) => !here || d.id !== here.deviceId);
  const name = here ? nameOf(here) : "";
  const standing = standingOf({ self });
  const mayApprove = standing.kind !== "read" || standing.browser || standing.mobile;
  const removeThis = () => setAsk({ kind: "remove-here" });
  // The one row of a person with nothing to approve with stands in place of
  // this browser's own, since it offers the same setup.
  const bare = deviceWork(ctx) === "missing" && others.length === 0;
  const rows = [
    !mayApprove && <NoRoleRow key="no-role" />,
    bare && <NoDeviceRow key="no-device" {...ctx} />,
    pendingHere && <WaitingHere key="waiting" rec={pendingHere} devices={devices} act={<RemoveButton name={name} onRemove={removeThis} />} />,
    ...others.map((d) => (
      <OtherRow key={d.id} device={d} approves={mayApprove} phones={phonesOf(devices).map(deviceName)} onRemove={() => { setRefusal(""); setAsk({ kind: "remove", device: d }); }} />
    )),
    enrollment && (
      <ThisBrowserRow
        key="here"
        name={name}
        listed={(devices.list || []).find((d) => d.id === enrollment.deviceId)}
        approves={mayApprove}
        push={push}
        lost={lost}
        busy={busy}
        onTurnOn={() => setAsk({ kind: "push" })}
        onTurnOff={() => void turnOff()}
        onRemove={removeThis}
      />
    ),
    othersHere && <OtherUserRow key="other-user" name={name} onRemove={removeThis} />,
    !here && (others.length > 0 || devices.failed) && standing.kind === "read" && standing.browser && <NotSetUpRow key="not-set-up" keeps={storage.usable} onSetUp={() => setSheet("enable", true)} />,
  ].filter(Boolean);

  return (
    <div className="flex flex-col gap-4">
      {standing.kind === "error" && !here && <Unread text={W.ELIGIBILITY_UNREAD} onRetry={() => void refreshSelf()} />}
      {devices.failed && <Unread text={W.DEVICES_UNREAD} onRetry={devices.reread} />}
      {rows.length > 0 && <List data-devices>{rows}</List>}

      <AlertDialog open={ask?.kind === "push"} onOpenChange={(o) => { if (!o) setAsk(null); }}>
        <AlertDialogContent className="sm:max-w-[560px]" data-consent>
          <AlertDialogHeader>
            <AlertDialogTitle>{W.CONSENT_TITLE}</AlertDialogTitle>
            <AlertDialogDescription asChild>
              <span className="flex flex-wrap items-center gap-1 text-dense text-muted-foreground">
                {W.CONSENT_BODY}
                <HelpTip label={W.TURN_ON} text={W.CONSENT_HELP} />
              </span>
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{CANCEL}</AlertDialogCancel>
            <AlertDialogAction onClick={(e) => { e.preventDefault(); void turnOn(); }}>{W.CONTINUE}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <Confirm
        open={ask?.kind === "remove-here"}
        title={W.removeTitle(name)}
        body={W.REMOVE_BODY}
        busy={busy}
        onClose={() => setAsk(null)}
        onConfirm={() => void removeHere()}
      />
      <Confirm
        open={ask?.kind === "remove"}
        title={ask?.kind === "remove" ? W.removeTitle(ask.device.name) : ""}
        body={ask?.kind === "remove" ? W.removeOtherBody(ask.device.name) : ""}
        busy={busy}
        refusal={refusal}
        onClose={() => setAsk(null)}
        onConfirm={() => { if (ask?.kind === "remove") void removeOther(ask.device); }}
      />
    </div>
  );
}

// Confirm is the question before a device is removed, with a red Remove
// device and, after a failed removal, what went wrong.
function Confirm({ open, title, body, busy, refusal, onClose, onConfirm }: {
  open: boolean;
  title: string;
  body: string;
  busy: boolean;
  refusal?: string;
  onClose: () => void;
  onConfirm: () => void;
}) {
  return (
    <AlertDialog open={open} onOpenChange={(o) => { if (!o && !busy) onClose(); }}>
      <AlertDialogContent className="sm:max-w-[560px]" data-remove-confirm>
        <AlertDialogHeader>
          <AlertDialogTitle className="[overflow-wrap:anywhere]">{title}</AlertDialogTitle>
          <AlertDialogDescription>{body}</AlertDialogDescription>
        </AlertDialogHeader>
        {refusal && <RefusedError subject="" heading={W.DEVICE_NOT_REMOVED} message={refusal} />}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={busy}>{CANCEL}</AlertDialogCancel>
          <AlertDialogAction className={DANGER_FILL} aria-busy={busy || undefined} onClick={(e) => { e.preventDefault(); if (!busy) onConfirm(); }}>
            {busy && <Loader2Icon className="animate-spin" />} {W.REMOVE_DEVICE}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

const nameOf = (rec: Enrollment) => rec.deviceName || shortID(rec.deviceId);
