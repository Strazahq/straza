// The one way this browser is removed on the page, from its row on Devices
// and from the setup dialog while it waits to be allowed.
import { selfUnenroll } from "./approver-api";
import { teardown } from "./push";
import { wipeEnrollment } from "./store";

// UNENROLL_MS is how long the removal waits for the server to forget this
// browser before it deletes the key anyway. The person's removal must never
// be held up by a slow server, and the sentence stays honest either way.
const UNENROLL_MS = 3000;

// forgetBrowser retires the server's row before the key dies, since the
// best-effort call may need the key-signed token refresh. It answers whether
// Straza confirmed that it forgot the device. The caller drops the record.
export async function forgetBrowser(): Promise<boolean> {
  const gone = await Promise.race([
    selfUnenroll(),
    new Promise<boolean>((res) => setTimeout(() => res(false), UNENROLL_MS)),
  ]);
  await teardown();
  await wipeEnrollment();
  return gone;
}
