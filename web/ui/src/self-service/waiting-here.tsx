// This browser while it waits to be allowed on the person's phone: the row
// that Home and Devices show, and the code, which the setup dialog shows too. The code is this browser's own, worked out from its own
// key. No list of the person's devices shows one, so a code on the screen is
// always the one of the device in front of the person.
import * as React from "react";
import { AppWindowIcon } from "lucide-react";
import { DeviceState } from "@/components/device-state";
import { shortID } from "@/lib/approval-model";
import { deviceName } from "@/lib/approval-words";
import { cn } from "@/lib/utils";
import { deviceCode } from "./device-code";
import { Here } from "./device-rows";
import { Row, Tile } from "./list";
import { type Devices, phonesOf } from "./self-devices";
import { exportPublicKeyB64 } from "./sign";
import type { Enrollment } from "./store";
import * as W from "./words";

// useDeviceCode is the code of the record's key, and "" until it is worked
// out.
function useDeviceCode(rec: Enrollment): string {
  const [code, setCode] = React.useState("");
  const key = rec.keys.publicKey;
  React.useEffect(() => {
    let alive = true;
    exportPublicKeyB64(key).then(deviceCode).then((c) => { if (alive) setCode(c); }, () => undefined);
    return () => { alive = false; };
  }, [key]);
  return code;
}

// DeviceCode is this browser's code in a box of its own, large in the setup
// dialog. The box keeps its height while the code is worked out.
export function DeviceCode({ rec, large }: { rec: Enrollment; large?: boolean }) {
  const code = useDeviceCode(rec);
  return (
    <span
      className={cn("m-0 grid place-items-center rounded-md border border-input bg-secondary/40 leading-none font-semibold tracking-wide text-foreground tabular-nums", large ? "h-18 text-stat" : "h-11 w-fit px-4 text-title")}
      data-device-code
    >
      {code}
    </span>
  );
}

// WaitingHere is the row, with the next step and the code under the name.
// act is its button on Devices.
export function WaitingHere({ rec, devices, act }: { rec: Enrollment; devices: Devices; act?: React.ReactNode }) {
  return (
    <Row
      data-waiting-here
      tile={<Tile icon={AppWindowIcon} tone="warn" />}
      name={<Here name={rec.deviceName || shortID(rec.deviceId)} />}
      sub={
        <span className="mt-1 mb-1.5 flex flex-col gap-2 text-dense leading-snug text-text-2">
          <span>{W.allowHere(phonesOf(devices).map(deviceName))}</span>
          <DeviceCode rec={rec} />
        </span>
      }
      who={<DeviceState state="pending" until={rec.pendingUntil} />}
      act={act}
    />
  );
}
