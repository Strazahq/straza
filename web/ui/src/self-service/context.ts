// The state the four pages share with the shell: the session as the pages
// may show it, the /v1/self answer, the enrolment record and the storage
// outlook, the person's devices, the waiting requests and the credentials
// the shell counts, plus the shell's doors for a page to replace the
// enrolment, hand over its rows and post a page-level notice.
import * as React from "react";
import type { ApprovalRow, SelfAnswer } from "@/lib/api";
import { canApprove } from "@/lib/approval-model";
import type { CheckinResponse } from "@/lib/session";
import type { CredentialRow } from "./credential-rows";
import type { Devices } from "./self-devices";
import type { Enrollment, StorageOutlook } from "./store";

// Notice is the page-level notice. signedOut says that it is about the
// sign-in, so the signed-out card shows it too. The card leaves out every
// other notice, because those speak of this browser.
export type Notice = { tone: "ok" | "warn" | "danger" | "unknown"; text: string; signedOut?: boolean };

// SessionInfo is the signed-in person. The pages exist only while there is
// one.
export type SessionInfo = { user: string; grants: string; servers: number };

export type SelfState = {
  session: SessionInfo;
  // self is the /v1/self answer for the signed-in person: null while not
  // read yet, "error" when the read failed.
  self: SelfAnswer | null | "error";
  refreshSelf: () => Promise<void>;
  // enrollment is this browser's record once it can approve, and
  // pendingHere the record while it waits to be allowed on the person's
  // phone. othersHere is the record of a browser that another person set up,
  // as Straza answered it. At most one of the three is set, and the pages take
  // a browser that waits or is another person's for one that is not set up.
  enrollment: Enrollment | null;
  pendingHere: Enrollment | null;
  othersHere: Enrollment | null;
  // setEnrollment binds a fresh record into the approver lane, or drops it.
  setEnrollment: (rec: Enrollment | null) => void;
  // takeStored takes the record this browser stores into the page and
  // answers whether one stands, as another tab may have stored it since this
  // page read it.
  takeStored: () => Promise<boolean>;
  storage: { usable: boolean; outlook: StorageOutlook };
  // signedIn hands the shell a check-in a page completed itself, so the
  // header and the head follow it without a reload.
  signedIn: (resp: CheckinResponse) => void;
  notice: Notice | null;
  setNotice: (n: Notice | null) => void;
  // sheets is whether the setup dialog, under the key enable, and the Add a
  // phone sheet are open. Home and Devices open them and the shell draws
  // them, so a press before a page has loaded is not lost.
  sheets: { enable: boolean; phone: boolean };
  setSheet: (which: "enable" | "phone", open: boolean) => void;
  // devices is the person's devices as the shell last read them.
  devices: Devices;
  // waiting is what the queue last read as the reader's to decide: the
  // requests this browser can sign, or before setup the ones a device of
  // the reader could decide. null while unread, "error" after a failed read
  // the queue shows.
  waiting: ApprovalRow[] | null | "error";
  setWaiting: (rows: ApprovalRow[] | null | "error") => void;
  // servers is the person's credentials and each sponsored agent's, as the
  // shell read them or as the MCP servers page last held them: null while not
  // read, "error" when the shell's read failed. readServers reads them again,
  // and setServers takes the page's rows, which follow every act on it.
  servers: CredentialRow[] | null | "error";
  readServers: () => void;
  setServers: (rows: CredentialRow[]) => void;
};

export const SelfContext = React.createContext<SelfState | null>(null);

// useSelf answers the shared state; every page renders inside the shell.
export function useSelf(): SelfState {
  const s = React.useContext(SelfContext);
  if (!s) throw new Error("useSelf outside the self-service shell");
  return s;
}

// Standing is what the person's account may set up, as the page knows it:
// the /v1/self read in flight, that read failed, or its two answers.
export type Standing =
  | { kind: "reading" }
  | { kind: "error" }
  | { kind: "read"; browser: boolean; mobile: boolean };

// standingOf reads the standing off the shared state.
export function standingOf({ self }: Pick<SelfState, "self">): Standing {
  if (self === null) return { kind: "reading" };
  if (self === "error") return { kind: "error" };
  const channels = self.enroll_channels || [];
  return { kind: "read", browser: channels.includes("browser"), mobile: channels.includes("mobile") };
}

// DeviceWork says whether the person has something left to do before they can
// approve. missing is a person with nothing to approve with, and waiting is
// this browser until it is allowed. unread is a read that failed, so the page
// cannot tell. none is a person who approves already, or whose account may
// set nothing up.
export type DeviceWork = "reading" | "unread" | "none" | "missing" | "waiting";

export function deviceWork({ self, enrollment, pendingHere, devices }: Pick<SelfState, "self" | "enrollment" | "pendingHere" | "devices">): DeviceWork {
  if (enrollment) return "none";
  if (pendingHere) return "waiting";
  if (devices.list && devices.list.some(canApprove)) return "none";
  const standing = standingOf({ self });
  if (standing.kind === "reading") return "reading";
  if (standing.kind === "error") return "unread";
  if (!standing.browser && !standing.mobile) return "none";
  if (devices.failed) return "unread";
  return devices.list ? "missing" : "reading";
}
