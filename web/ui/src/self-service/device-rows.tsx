// The rows of the Devices page: this browser, read from its own record, or
// that another person set it up, or that it is not set up, and each other
// device of the person, read from the server's list. A row is an icon, the
// name with the last use under it, whether the device can approve, its
// notifications and its quiet buttons. NoDeviceRow is the one row of a person
// with nothing to approve with, on Home and here.
import { AppWindowIcon, BellIcon, BellOffIcon, SmartphoneIcon } from "lucide-react";
import { Chip } from "@/components/chip";
import { DeviceState } from "@/components/device-state";
import { HelpTip } from "@/components/help-tip";
import { Button } from "@/components/ui/button";
import type { SelfDevice } from "@/lib/api";
import { canApprove } from "@/lib/approval-model";
import { USE_BROWSER, allowIt, isPhone } from "@/lib/approval-words";
import { agoWord } from "@/lib/words";
import { type SelfState, standingOf } from "./context";
import { NAME, Row, SUB, Tile } from "./list";
import * as W from "./words";

const BROWSER = <Tile icon={AppWindowIcon} tone="plain" />;
const PHONE = <Tile icon={SmartphoneIcon} tone="plain" />;

// Push is what this browser can be told: whether notifications can be
// offered at all and why not, and whether they are on.
export type Push = { available: boolean; why: string; on: boolean };

const seen = (d: SelfDevice) => W.seenLine(d.last_seen ? agoWord(d.last_seen) : "");
const Named = ({ children }: { children: string }) => <span className={NAME} title={children}>{children}</span>;
// Here is the name of this browser's row, with the mark that tells it from
// the person's other browsers.
export const Here = ({ name }: { name: string }) => (
  <span className="flex max-w-full flex-wrap items-center gap-x-2 gap-y-1">
    <Named>{name}</Named>
    <Chip tone="accent">{W.THIS_BROWSER_BADGE}</Chip>
  </span>
);
export const RemoveButton = ({ name, onRemove }: { name: string; onRemove: () => void }) => (
  <Button variant="ghost" size="sm" aria-label={W.removeName(name)} onClick={onRemove}>{W.REMOVE}</Button>
);
const Notifies = ({ on }: { on: boolean }) => <span data-notifies={on}>{on ? W.NOTIFICATIONS_ON : W.NOTIFICATIONS_OFF}</span>;

// ThisBrowserRow is this browser once it is set up. listed is its own row
// of the server's list, which knows the last use. Why notifications cannot be
// offered, or stopped, sits behind a help icon. The chip is left out for an
// account whose devices approve nothing, as on the other rows.
export function ThisBrowserRow({ name, listed, approves, push, lost, busy, onTurnOn, onTurnOff, onRemove }: {
  name: string;
  listed: SelfDevice | undefined;
  approves: boolean;
  push: Push;
  lost: string;
  busy: boolean;
  onTurnOn: () => void;
  onTurnOff: () => void;
  onRemove: () => void;
}) {
  const why = push.available ? lost : push.why;
  return (
    <Row
      data-this-browser
      wide={push.available}
      tile={BROWSER}
      name={<Here name={name} />}
      sub={listed && <span className={SUB} data-seen>{seen(listed)}</span>}
      who={approves && <DeviceState />}
      state={<><Notifies on={push.available && push.on} />{why && <HelpTip label={W.ABOUT_NOTIFICATIONS} text={why} />}</>}
      act={
        <>
          {push.available && (push.on
            ? <Button variant="ghost" size="sm" disabled={busy} onClick={onTurnOff} data-turn-off><BellOffIcon /> {W.TURN_OFF}</Button>
            : <Button variant="ghost" size="sm" disabled={busy} onClick={onTurnOn} data-turn-on><BellIcon /> {W.TURN_ON}</Button>)}
          <RemoveButton name={name} onRemove={onRemove} />
        </>
      }
    />
  );
}

// OtherUserRow is this browser when another person set it up. It names the
// browser and never the person, and Remove is all it offers.
export function OtherUserRow({ name, onRemove }: { name: string; onRemove: () => void }) {
  return (
    <Row
      data-other-user
      tile={BROWSER}
      name={<Here name={name} />}
      sub={<span className={SUB} data-device-line>{W.OTHER_USER}</span>}
      act={<RemoveButton name={name} onRemove={onRemove} />}
    />
  );
}

// NotSetUpRow is this browser while nobody set it up. A browser that keeps no
// key says so behind the help icon and offers no setup.
export function NotSetUpRow({ keeps, onSetUp }: { keeps: boolean; onSetUp: () => void }) {
  return (
    <Row
      data-not-set-up
      tile={BROWSER}
      name={<Named>{W.THIS_BROWSER_NAME}</Named>}
      who={<span className="flex items-center gap-1.5"><Chip tone="plain">{W.NOT_SET_UP}</Chip>{!keeps && <HelpTip label={W.THIS_BROWSER_NAME} text={W.NO_STORAGE} />}</span>}
      act={keeps && <Button variant="outline" size="sm" onClick={onSetUp} data-setup-browser>{W.SET_UP}</Button>}
    />
  );
}

// OtherRow is a device of the person that is not this browser. Its chip
// says whether it can approve or waits to be allowed, and is left out for an
// account whose devices approve nothing, unless the device waits. One that
// waits says where to allow or deny it, and phones are the names of the phones
// that can. A phone has no Remove: it is removed in the app on the phone, or
// by an admin.
export function OtherRow({ device, approves, phones, onRemove }: { device: SelfDevice; approves: boolean; phones: string[]; onRemove: () => void }) {
  const waits = !canApprove(device);
  return (
    <Row
      data-device={device.id}
      tile={isPhone(device) ? PHONE : BROWSER}
      name={<Named>{device.name}</Named>}
      sub={waits ? <span className="text-caption leading-snug text-text-2">{allowIt(phones)}</span> : <span className={SUB} data-seen>{seen(device)}</span>}
      who={(approves || waits) && <DeviceState state={device.state} until={device.pending_until} />}
      state={!waits && <Notifies on={device.notifies} />}
      act={!isPhone(device)
        ? <RemoveButton name={device.name} onRemove={onRemove} />
        : !waits && <HelpTip label={W.removeName(device.name)} text={W.REMOVE_ON_PHONE} />}
    />
  );
}

// NoRoleRow is what an account that may set nothing up sees.
export const NoRoleRow = () => (
  <Row data-no-role tile={PHONE} name={<Named>{W.NO_ROLE}</Named>} act={<HelpTip label={W.NO_ROLE} text={W.NO_ROLE_HELP} />} />
);

// NoDeviceRow is a person with nothing to approve with, and offers what the
// account may set up here. Where this browser cannot be set up, the reason
// sits behind a help icon.
export function NoDeviceRow({ self, storage, othersHere, setSheet }: Pick<SelfState, "self" | "storage" | "othersHere" | "setSheet">) {
  const standing = standingOf({ self });
  if (standing.kind !== "read") return null;
  const why = !standing.browser ? "" : othersHere ? W.SET_UP_FOR_OTHER : storage.usable ? "" : W.NO_STORAGE;
  const browser = standing.browser && !why;
  return (
    <Row
      data-no-device
      wide
      tile={<Tile icon={SmartphoneIcon} tone="warn" />}
      name={<Named>{W.NO_DEVICE}</Named>}
      act={
        <>
          {why && <HelpTip label={W.NO_DEVICE} text={why} />}
          {browser && <Button variant={standing.mobile ? "outline" : "default"} size="sm" onClick={() => setSheet("enable", true)} data-setup-browser>{USE_BROWSER}</Button>}
          {standing.mobile && <Button size="sm" onClick={() => setSheet("phone", true)} data-use-phone>{W.ADD_PHONE}</Button>}
        </>
      }
    />
  );
}
