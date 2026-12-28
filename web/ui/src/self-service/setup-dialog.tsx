// SetupDialog sets this browser up to approve. It names the browser and
// runs the setup: check that no record stands here, read what the account
// may set up, mint a one-time code, make the key here, register its public
// half, keep the record. The key is made only after the code is in hand, so
// a cooldown leaves no orphan keys, and a cancelled run never sets anything
// up: every step re-checks the generation the Cancel bumped. A session that
// ends takes the whole page with it, this dialog included. A ticked notify
// box is the consent to notifications, which are turned on once the setup has
// landed. When the person has a phone that confirms new devices, the setup
// lands as a browser that waits, and the dialog shows its code until the
// shell hears that the phone allowed it.
import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { Tag } from "@/components/chip";
import { DeviceState } from "@/components/device-state";
import { KIND_ICON } from "@/components/kind-icon";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RefusedError } from "@/components/error-state";
import { ApiError, type SelfAnswer, readSelf, selfEnrollToken } from "@/lib/api";
import { CANCEL, CLOSE, deviceName, freesAt } from "@/lib/approval-words";
import { notify } from "@/lib/notify";
import { type ApproverError, dropDevice, enrollDevice } from "./approver-api";
import { useSelf } from "./context";
import { forgetBrowser } from "./forget-browser";
import { support } from "./push";
import { couldNotify, turnOn } from "./push-on";
import { phonesOf, useDevices } from "./self-devices";
import { exportPublicKeyB64, generateDeviceKey } from "./sign";
import { type Enrollment, type StorageOutlook, requestDurable, saveEnrollment } from "./store";
import { DeviceCode } from "./waiting-here";
import * as W from "./words";

const HINT = "text-caption leading-snug text-muted-foreground";

// COOLDOWN_S is the wait this page assumes when the server rate limits the
// mint without saying how long.
const COOLDOWN_S = 10;

// OVER_MS allows for the clocks of this browser and of strazad to differ. A
// browser that stops waiting this close to its deadline ran out of time, so
// it is never told that somebody denied it.
const OVER_MS = 30000;

// Step is where the dialog stands. held is a setup that Straza refused
// because another new device waits, waiting is this browser until a phone
// allows it, and denied and expired are the two ways it stops waiting.
type Step = "name" | "working" | "cooldown" | "held" | "waiting" | "denied" | "expired";

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  // onCloseAutoFocus places the focus once the dialog has closed, by any
  // way. Without it the dialog's own default stands.
  onCloseAutoFocus?: (e: Event) => void;
};

export function SetupDialog({ open, onOpenChange, onCloseAutoFocus }: Props) {
  const ctx = useSelf();
  // The run outlives the render that started it, so the shared state it
  // touches is read through a ref and never captured.
  const shared = React.useRef(ctx);
  shared.current = ctx;

  const [step, setStep] = React.useState<Step>("name");
  const [name, setName] = React.useState("");
  const [nameMissing, setNameMissing] = React.useState(false);
  const [notifyMe, setNotifyMe] = React.useState(true);
  const [problem, setProblem] = React.useState("");
  const [left, setLeft] = React.useState(0);
  const [removing, setRemoving] = React.useState(false);

  // gen is the cancellation token: Cancel, and every fresh open, bumps it,
  // and each step of the run stops when it no longer holds the live value.
  const gen = React.useRef(0);
  // shown is the record whose code the dialog shows, kept while the dialog
  // closes, and watching says that its answer is still to come.
  const shown = React.useRef<Enrollment | null>(null);
  if (ctx.pendingHere) shown.current = ctx.pendingHere;
  const watching = React.useRef(false);

  // Every open starts from the browser's own name and an empty run, so a
  // dialog opened again never continues the last one, and a browser that
  // waits opens on its code. A closing dialog keeps what it shows until it is
  // gone.
  React.useEffect(() => {
    gen.current++;
    if (!open) return;
    setProblem("");
    if (ctx.pendingHere) {
      setStep("waiting");
      return;
    }
    setStep("name");
    setNameMissing(false);
    setNotifyMe(true);
    setName(defaultDeviceName());
  }, [open]); // eslint-disable-line react-hooks/exhaustive-deps

  // The cooldown runs off its deadline rather than a counter, so a tick the
  // browser skipped while the tab slept does not slow the clock.
  React.useEffect(() => {
    if (step !== "cooldown") return undefined;
    const t = setInterval(() => setLeft((s) => (s > 0 ? s - 1 : 0)), 1000);
    return () => clearInterval(t);
  }, [step]);

  // The shell asks for the answer of the phone and moves the record. An
  // allowed browser closes the dialog, and the shell says that it approves.
  const { pendingHere, enrollment } = ctx;
  React.useEffect(() => {
    if (step !== "waiting") return;
    if (pendingHere) {
      watching.current = true;
      return;
    }
    if (!watching.current) return;
    watching.current = false;
    const until = Date.parse(shown.current?.pendingUntil || "");
    if (enrollment) onOpenChange(false);
    else setStep(Date.now() >= until - OVER_MS ? "expired" : "denied");
  }, [step, pendingHere, enrollment]); // eslint-disable-line react-hooks/exhaustive-deps

  const { storage } = ctx;
  const canNotify = couldNotify(storage.outlook);

  // advance runs the setup from the stored record onwards. asked is the
  // browser's answer to the notification prompt the press raised, or null
  // when the box was not ticked.
  const advance = async (runName: string, asked: Promise<NotificationPermission> | null) => {
    const mine = gen.current;
    const stop = () => mine !== gen.current;
    const trimmed = runName.trim();
    setProblem("");
    setStep("working");

    // Another tab may have set this browser up meanwhile, for this person or
    // for another one. That record stands, and the page shows it.
    let stands: boolean;
    try {
      stands = await shared.current.takeStored();
    } catch (e) {
      if (stop()) return;
      setProblem(W.STORAGE_BROKEN(messageOf(e)));
      setStep("name");
      return;
    }
    if (stop()) return;
    if (stands) {
      onOpenChange(false);
      return;
    }

    let who: SelfAnswer;
    try {
      who = await readSelf();
    } catch (e) {
      if (stop()) return;
      setProblem(unreachable(e) ? W.NO_ANSWER : W.ELIGIBILITY_FAILED);
      setStep("name");
      return;
    }
    if (stop()) return;
    // The gate is read before anything is minted: an account that may not
    // set up a browser leaves the dialog for the page's resting state, never
    // a refusal.
    if (!(who.enroll_channels || []).includes("browser")) {
      void shared.current.refreshSelf();
      onOpenChange(false);
      return;
    }

    let mint;
    try {
      mint = await selfEnrollToken();
    } catch (e) {
      if (stop()) return;
      if (isStatus(e, 429)) {
        setLeft(retryAfter(e) || COOLDOWN_S);
        setStep("cooldown");
        return;
      }
      failed(e as ApiError);
      return;
    }
    if (stop()) return;

    await requestDurable();
    let keys: CryptoKeyPair;
    let publicKey: string;
    try {
      keys = await generateDeviceKey();
      publicKey = await exportPublicKeyB64(keys.publicKey);
    } catch {
      if (stop()) return;
      setProblem(W.KEY_FAILED);
      setStep("name");
      return;
    }
    // The one-time code dies unspent here, and nothing is registered.
    if (stop()) return;

    let answer;
    try {
      answer = await enrollDevice({
        enroll_token: mint.enroll_token,
        device: {
          name: trimmed,
          platform: "browser",
          key_alg: "ES256",
          public_key: publicKey,
          // The honest posture: a WebCrypto key cannot be exported but it is
          // not hardware backed, and a browser has no attestation to offer.
          key_security_level: "software",
          attestation: { kind: "none", blob: "" },
        },
      });
    } catch (e) {
      if (stop()) return;
      failed(e as ApproverError);
      return;
    }
    if (stop()) return;

    const rec: Enrollment = {
      deviceId: answer.approver_device_id,
      deviceToken: answer.device_token,
      tokenExpiresAt: Date.now() + (answer.expires_in || 0) * 1000,
      project: answer.project || mint.project || null,
      user: answer.user || mint.user || null,
      webpush: answer.webpush || null,
      keys,
      deviceName: trimmed,
      enrolledAt: new Date().toISOString(),
      pendingUntil: answer.state === "pending" ? answer.pending_until : undefined,
    };
    let kept: boolean;
    try {
      kept = await saveEnrollment(rec);
    } catch (e) {
      // Straza now holds a device this browser cannot use, so the sentence
      // names it for the person to remove under Devices.
      setProblem(W.storeRefused(messageOf(e), trimmed, freesAt(rec.pendingUntil)));
      setStep("name");
      return;
    }
    if (!kept) {
      // Another tab stored its record while this setup ran. That one stands,
      // so Straza forgets the device this one enrolled. A record that cannot
      // be read now leaves the page as it is, and the next setup reads it.
      await dropDevice(rec.deviceToken);
      if (stop()) return;
      await shared.current.takeStored().catch(() => false);
      onOpenChange(false);
      return;
    }
    if (stop()) return;

    shared.current.setEnrollment(rec);
    if (rec.pendingUntil) {
      setStep("waiting");
    } else {
      onOpenChange(false);
      notify.ok(W.setUpToast((rec.user && rec.user.username) || who.username));
    }
    if (asked) void notifyAfter(rec, asked, shared.current.storage.outlook);
  };

  // notifyAfter turns notifications on once the setup has landed. Neither a
  // no at the browser's prompt nor a failure undoes the setup. strazad takes
  // the registration of a browser that waits too. A fresh copy of the record
  // goes to the shell, so a page that shows this browser reads the
  // subscription, and it is the shell's own record, which a phone may have
  // allowed meanwhile.
  const notifyAfter = async (rec: Enrollment, asked: Promise<NotificationPermission>, outlook: StorageOutlook) => {
    if ((await asked.catch(() => "default")) !== "granted") {
      notify.warn(W.NOTIFY_DECLINED);
      return;
    }
    const can = support(rec, outlook);
    if (!can.available) {
      notify.warn(can.why);
      return;
    }
    if (!(await turnOn(rec))) return;
    const now = shared.current.enrollment || shared.current.pendingHere;
    if (now && now.deviceId === rec.deviceId) shared.current.setEnrollment({ ...now, push: rec.push });
  };

  // failed is a refused code or a refused setup. A person whose other new
  // device waits reads Straza's own sentence, and the dialog has nothing to
  // try again.
  const failed = (e: ApiError | ApproverError) => {
    const waits = codeOf(e) === "device_waiting";
    setProblem(waits ? e.message : W.failedWhy(e));
    setStep(waits ? "held" : "name");
  };

  // remove takes this browser back while it waits, so the end of its wait is
  // no answer of a phone.
  const remove = async () => {
    watching.current = false;
    setRemoving(true);
    const gone = await forgetBrowser();
    setRemoving(false);
    onOpenChange(false);
    shared.current.setEnrollment(null);
    if (gone) notify.ok(W.REMOVED_TOAST);
    else notify.warn(W.REMOVE_UNCONFIRMED);
  };

  // begin is the primary's run: the name is checked here, since an empty one
  // is this dialog's own refusal and never reaches the server. A ticked box
  // asks the browser for permission inside the press, the one moment a
  // browser lets a page ask, and the answer is used once the setup lands.
  const begin = () => {
    if (!name.trim()) {
      setNameMissing(true);
      return;
    }
    setNameMissing(false);
    const asked = canNotify && notifyMe ? Notification.requestPermission() : null;
    void advance(name, asked);
  };

  const cancel = () => {
    gen.current++;
    onOpenChange(false);
  };

  const primary = step === "name"
    ? <Button onClick={begin} data-setup-run>{W.SET_UP}</Button>
    : step === "cooldown"
      ? <Button disabled={left > 0} onClick={() => void advance(name, null)}>{W.TRY_AGAIN}</Button>
      : null;
  // The steps after the setup was sent have nothing to cancel.
  const over = step === "held" || step === "waiting" || step === "denied" || step === "expired";
  const phones = phonesOf(useDevices(open && step === "waiting")).map(deviceName);

  return (
    <Dialog open={open} onOpenChange={(o) => { if (!o) gen.current++; onOpenChange(o); }}>
      <DialogContent className="flex max-h-[90vh] flex-col gap-0 p-0 sm:max-w-[520px]" data-setup-dialog={step} onCloseAutoFocus={onCloseAutoFocus} {...(step === "held" ? { "aria-describedby": undefined } : {})}>
        <DialogHeader className="border-b border-border px-5 py-4 pr-12 text-left">
          <DialogTitle className="text-section leading-snug">{W.SETUP_BROWSER}</DialogTitle>
          {!over && <DialogDescription className="leading-relaxed text-text-2">{W.SETUP_SUB}</DialogDescription>}
        </DialogHeader>

        <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-5 py-4">
          {step === "name" && (
            <>
              {storage.outlook === "ephemeral" && <Warning text={W.PRIVATE_WINDOW} />}
              {storage.outlook === "unknown" && <Warning text={W.OUTLOOK_UNKNOWN} />}
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="device-name">{W.DEVICE_NAME_LABEL}</Label>
                <Input
                  id="device-name"
                  value={name}
                  maxLength={60}
                  spellCheck={false}
                  aria-invalid={nameMissing || undefined}
                  aria-describedby={nameMissing ? "device-name-missing" : "device-name-hint"}
                  onChange={(e) => { setName(e.target.value); if (e.target.value.trim()) setNameMissing(false); }}
                />
                {nameMissing
                  ? <span id="device-name-missing" className="text-caption leading-snug text-danger" role="alert" data-name-required>{W.DEVICE_NAME_REQUIRED}</span>
                  : <span id="device-name-hint" className={HINT}>{W.DEVICE_NAME_HINT}</span>}
              </div>
              {canNotify && (
                <label className="flex min-h-11 cursor-pointer items-start gap-2.5" data-notify-me>
                  <input type="checkbox" className="mt-1 size-4 shrink-0 accent-link" checked={notifyMe} onChange={(e) => setNotifyMe(e.target.checked)} />
                  <span className="flex flex-col gap-0.5">
                    <span className="text-dense text-foreground">{W.NOTIFY_ME}</span>
                    <span className={HINT}>{W.NOTIFY_HINT}</span>
                  </span>
                </label>
              )}
            </>
          )}

          {step === "working" && (
            <p className="m-0 flex items-center gap-2 text-dense text-text-2" role="status" data-setup-step>
              <Loader2Icon className="size-4 animate-spin text-link" aria-hidden="true" />
              {W.SETTING_UP}
            </p>
          )}

          {step === "cooldown" && <Warning text={W.cooldownLine(left)} />}

          {step === "waiting" && shown.current && (
            <>
              <DialogDescription className="text-body leading-relaxed text-foreground">{phones.length > 1 ? W.ALLOW_HERE_ON : W.allowHere(phones)}</DialogDescription>
              {phones.length > 1 && (
                <div className="flex flex-wrap gap-2">
                  {phones.map((n, i) => <Tag key={i} icon={KIND_ICON.phone} data-allowing-phone>{n}</Tag>)}
                </div>
              )}
              <DeviceCode rec={shown.current} large />
              <DeviceState state="pending" until={shown.current.pendingUntil} />
            </>
          )}
          {(step === "denied" || step === "expired") && (
            <DialogDescription className="text-dense leading-relaxed text-text-2">{step === "denied" ? W.deniedHere(freesAt(shown.current?.pendingUntil)) : W.NOT_ALLOWED_IN_TIME}</DialogDescription>
          )}

          {problem && <RefusedError subject="" heading={W.SETUP_FAILED} message={problem} />}
        </div>

        <DialogFooter className="border-t border-border px-5 py-3">
          {step === "waiting" && (
            <Button variant="outline" aria-busy={removing || undefined} onClick={() => { if (!removing) void remove(); }}>
              {removing && <Loader2Icon className="animate-spin" />} {W.REMOVE_THIS_BROWSER}
            </Button>
          )}
          {over
            ? <Button onClick={() => onOpenChange(false)}>{CLOSE}</Button>
            : <><Button variant="outline" onClick={cancel}>{CANCEL}</Button>{primary}</>}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// Warning is the amber line of this dialog: the storage outlook before the
// key is made, and the cooldown the server asked for.
function Warning({ text }: { text: string }) {
  return (
    <p className="m-0 border-l-[3px] border-warn bg-card px-3 py-2 text-caption leading-relaxed text-text-2" role="status" data-setup-warning>{text}</p>
  );
}

// defaultDeviceName guesses a name the person will recognise on Devices:
// the brand the browser declares, on the platform it declares, and a plain
// word rather than a wrong guess.
export function defaultDeviceName(): string {
  const nav = typeof navigator !== "undefined" ? navigator : ({} as Navigator);
  const ua = nav.userAgent || "";
  const uad = (nav as { userAgentData?: { brands?: { brand: string }[]; platform?: string } }).userAgentData;
  let brand = "";
  if (uad && Array.isArray(uad.brands)) {
    const real = uad.brands.map((b) => b.brand).filter((b) => b && !/not.?a.?brand/i.test(b));
    brand = real[real.length - 1] || "";
  }
  if (!brand) {
    brand = /Edg\//.test(ua) ? "Edge"
      : /OPR\//.test(ua) ? "Opera"
        : /Firefox\//.test(ua) ? "Firefox"
          : /Chrome\//.test(ua) ? "Chrome"
            : /Safari\//.test(ua) ? "Safari" : "Browser";
  }
  const platform = (uad && uad.platform) || (
    /Windows/.test(ua) ? "Windows"
      : /Macintosh|Mac OS X/.test(ua) ? "macOS"
        : /Android/.test(ua) ? "Android"
          : /iPhone|iPad/.test(ua) ? "iOS"
            : /Linux/.test(ua) ? "Linux" : "");
  return platform ? brand + " on " + platform : brand;
}

// The two lanes this dialog calls throw different classes: the login-session
// calls answer ApiError and the setup call answers ApproverError. Both carry
// the status, the server's own sentence and whether it answered at all.
function codeOf(e: ApiError | ApproverError): string {
  return e instanceof ApiError ? (e.body as { code?: string } | undefined)?.code || "" : e.code;
}

function isStatus(e: unknown, status: number): boolean {
  return (e as ApiError | ApproverError).status === status;
}

function unreachable(e: unknown): boolean {
  return !!(e as ApiError | ApproverError).unreachable;
}

function retryAfter(e: unknown): number {
  return e instanceof ApiError ? e.retryAfter || 0 : 0;
}

function messageOf(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
