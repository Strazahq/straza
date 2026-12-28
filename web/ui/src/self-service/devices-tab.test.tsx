import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import vectors from "../../../../pkg/api/testdata/approver-device-v1.json";
import { ApiError, type SelfDevice, removeSelfDevice, selfDevices } from "@/lib/api";
import { CAN_APPROVE, WAITING_TO_BE_ALLOWED, allowIt } from "@/lib/approval-words";
import { notify } from "@/lib/notify";
import { pending, selfUnenroll } from "./approver-api";
import { DevicesTab } from "./devices-tab";
import { SelfContext, type SelfState } from "./context";
import { useDevices } from "./self-devices";
import { disable, enable, retireOldWorker, support, sync, teardown } from "./push";
import { exportPublicKeyB64 } from "./sign";
import type { Enrollment } from "./store";
import { wipeEnrollment } from "./store";
import * as W from "./words";

// The page's servers are the sign-in lane's device list, the approver lane's
// own removal and the push lane, so all three are the seam.
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  selfDevices: vi.fn(),
  removeSelfDevice: vi.fn(),
}));
vi.mock("./approver-api", async (orig) => ({
  ...(await orig<typeof import("./approver-api")>()),
  pending: vi.fn(),
  selfUnenroll: vi.fn(),
}));
vi.mock("./push", () => ({
  support: vi.fn(),
  enable: vi.fn(),
  disable: vi.fn(),
  sync: vi.fn(),
  teardown: vi.fn(async () => undefined),
  retireOldWorker: vi.fn(async () => undefined),
}));
vi.mock("./store", async (orig) => ({
  ...(await orig<typeof import("./store")>()),
  wipeEnrollment: vi.fn(async () => undefined),
}));
vi.mock("./sign", async (orig) => ({
  ...(await orig<typeof import("./sign")>()),
  exportPublicKeyB64: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const enrollment = {
  deviceId: "apd_0199c1a27e3f", deviceToken: "dt-live", tokenExpiresAt: Date.now() + 86400000,
  project: { id: "prj_01", name: "acme-prod" }, user: { id: "u-alice", username: "alice" },
  webpush: { vapid_public_key: "BFxc" }, keys: {} as CryptoKeyPair,
  deviceName: "Firefox on Windows", enrolledAt: new Date(Date.now() - 4 * 86400000).toISOString(),
} as Enrollment;

const PUSHED = { kind: "webpush" as const, token_or_endpoint: "https://push.example/wp/s", p256dh: "p", auth: "a" };

const here: SelfDevice = { id: enrollment.deviceId, name: "Firefox on Windows", platform: "browser", key_security_level: "software", created_at: enrollment.enrolledAt, notifies: false };
const iphone: SelfDevice = { id: "apd_iphone", name: "iPhone", platform: "ios", key_security_level: "hardware", attestation: "apple_app_attest", created_at: new Date(Date.now() - 20 * 86400000).toISOString(), last_seen: new Date(Date.now() - 2 * 3600000).toISOString(), notifies: true, can_confirm: true };
const pixel: SelfDevice = { id: "apd_pixel", name: "Pixel", platform: "android", key_security_level: "software", created_at: new Date(Date.now() - 9 * 86400000).toISOString(), notifies: false };
const laptop: SelfDevice = { id: "apd_laptop", name: "Chrome on macOS", platform: "browser", key_security_level: "software", attestation: "none", created_at: new Date(Date.now() - 3 * 86400000).toISOString(), last_seen: new Date(Date.now() - 600000).toISOString(), notifies: true };

const browserKey = vectors.keys.find((k) => k.name.startsWith("a new browser"))!;
const inMinutes = (n: number) => new Date(Date.now() + n * 60000).toISOString();

const setEnrollment = vi.fn();
const refreshSelf = vi.fn(async () => undefined);
const setSheet = vi.fn();

function shared(over: Partial<SelfState> = {}): Omit<SelfState, "devices"> {
  return {
    session: { user: "alice", grants: "", servers: 0 },
    self: { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: [] },
    refreshSelf,
    enrollment,
    pendingHere: null,
    othersHere: null,
    takeStored: async () => false,
    setEnrollment,
    storage: { usable: true, outlook: "durable" },
    signedIn: vi.fn(),
    notice: null,
    setNotice: () => undefined,
    sheets: { enable: false, phone: false },
    setSheet,
    waiting: null,
    setWaiting: () => undefined,
    servers: null,
    readServers: () => undefined,
    setServers: () => undefined,
    ...over,
  };
}

// Page reads the devices as the shell does and hands them to the page.
function Page({ over = {} }: { over?: Partial<SelfState> }) {
  const state = shared(over);
  const devices = useDevices(true, String(state.sheets.phone));
  return <SelfContext.Provider value={{ ...state, devices }}><DevicesTab /></SelfContext.Provider>;
}
const mount = (over: Partial<SelfState> = {}) => render(<TooltipProvider><Page over={over} /></TooltipProvider>);

const account = (...enroll_channels: string[]): SelfState["self"] => ({ username: "alice", user_kind: "human", enroll_channels, sponsored: [] });
// helpOf presses a help icon and reads what it says.
const helpOf = async (label: string) => {
  const help = await screen.findByRole("button", { name: "Help: " + label });
  await userEvent.click(help);
  return waitFor(() => {
    const said = document.getElementById(help.getAttribute("aria-describedby") || "")?.textContent;
    if (!said) throw new Error("the help is not open yet");
    return said;
  });
};

const part = (attr: string) => document.querySelector("[" + attr + "]") as HTMLElement | null;
const row = () => waitFor(() => {
  const el = part("data-this-browser");
  if (!el) throw new Error("this browser's row is not drawn yet");
  return el;
});
const seenOf = (el: HTMLElement) => el.querySelector("[data-seen]")?.textContent;
const notifiesOf = (el: HTMLElement) => el.querySelector("[data-notifies]")?.textContent;
const rows = () => [...document.querySelectorAll<HTMLElement>("[data-devices] > li")];
const listed = (devices: SelfDevice[]) => vi.mocked(selfDevices).mockResolvedValue({ devices });

describe("the Devices page", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    listed([here]);
    vi.mocked(removeSelfDevice).mockResolvedValue(undefined);
    vi.mocked(selfUnenroll).mockResolvedValue(true);
    vi.mocked(sync).mockResolvedValue({ on: true, why: "" });
    vi.mocked(support).mockReturnValue({ available: true, why: "" });
    vi.mocked(disable).mockResolvedValue("");
    vi.mocked(exportPublicKeyB64).mockResolvedValue(browserKey.public_key);
  });

  it.each<[string, string[], string[]]>([
    ["either", ["browser", "mobile"], ["Use this browser:outline", "Add a phone:default"]],
    ["a browser only", ["browser"], ["Use this browser:default"]],
    ["a phone only", ["mobile"], ["Add a phone:default"]],
  ])("shows a person with nothing to approve with one row, whose account may set up %s", async (_what, channels, buttons) => {
    listed([]);
    mount({ enrollment: null, self: account(...channels) });
    await waitFor(() => expect(rows()).toHaveLength(1));
    const el = rows()[0];
    expect(within(el).getByText("No device to approve with")).toBeTruthy();
    expect(el.querySelector("[data-tile]")!.getAttribute("data-tile")).toBe("warn");
    expect(within(el).getAllByRole("button").map((b) => b.textContent + ":" + b.getAttribute("data-variant"))).toEqual(buttons);
    for (const b of within(el).getAllByRole("button")) await userEvent.click(b);
    expect(setSheet.mock.calls).toEqual(channels.map((c) => [c === "browser" ? "enable" : "phone", true]));
  });

  it("says behind a help icon why a browser that keeps no key cannot be used, and still offers the phone", async () => {
    listed([]);
    mount({ enrollment: null, self: account("browser", "mobile"), storage: { usable: false, outlook: "unknown" } });
    expect(await helpOf("No device to approve with")).toBe(W.NO_STORAGE);
    expect(part("data-setup-browser")).toBeNull();
    expect(part("data-use-phone")).not.toBeNull();
  });

  it("offers the read of the account again when it failed", async () => {
    mount({ enrollment: null, self: "error" });
    expect(screen.getByText(W.ELIGIBILITY_UNREAD)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: W.TRY_AGAIN }));
    expect(refreshSelf).toHaveBeenCalledTimes(1);
  });

  it("draws this browser's row: its name, the badge, the last use, what it can do and its notifications", async () => {
    listed([{ ...here, last_seen: new Date(Date.now() - 600000).toISOString() }]);
    mount();
    const el = await row();
    expect(within(el).getByText("Firefox on Windows").className).toContain("font-semibold");
    expect(within(el).getByText(W.THIS_BROWSER_BADGE).getAttribute("data-tone")).toBe("accent");
    await waitFor(() => expect(seenOf(el)).toBe("seen 10 m ago"));
    expect(within(el).getByText(CAN_APPROVE).getAttribute("data-tone")).toBe("ok");
    expect(notifiesOf(el)).toBe("Notifications off");
    expect(within(el).getAllByRole("button").map((b) => b.textContent)).toEqual([" " + W.TURN_ON, W.REMOVE]);
    expect(rows()).toHaveLength(1);
  });

  it("makes no read of the queue", async () => {
    mount();
    await row();
    await waitFor(() => expect(vi.mocked(selfDevices)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(pending)).not.toHaveBeenCalled();
  });

  it("retires the worker the replaced approvals page left behind", async () => {
    mount();
    await waitFor(() => expect(vi.mocked(retireOldWorker)).toHaveBeenCalledTimes(1));
  });

  it.each([
    ["the deployment sends none", W.PUSH_OFF_DEPLOYMENT],
    ["the browser cannot receive them", W.PUSH_OFF_PLATFORM],
    ["the window is private", W.PUSH_OFF_PRIVATE],
    ["they are blocked for the site", W.PUSH_OFF_BLOCKED],
  ])("says behind the help icon why notifications cannot be offered when %s, and offers no button", async (_what, why) => {
    vi.mocked(support).mockReturnValue({ available: false, why });
    mount();
    const el = await row();
    expect(notifiesOf(el)).toBe("Notifications off");
    expect(await helpOf(W.ABOUT_NOTIFICATIONS)).toBe(why);
    expect(screen.queryByRole("button", { name: W.TURN_ON })).toBeNull();
    expect(screen.queryByRole("button", { name: W.TURN_OFF })).toBeNull();
  });

  it("reads a stored subscription the sync proved as on, with Turn off notifications", async () => {
    mount({ enrollment: { ...enrollment, push: PUSHED } });
    const el = await row();
    await waitFor(() => expect(notifiesOf(el)).toBe("Notifications on"));
    expect(screen.getByRole("button", { name: W.TURN_OFF })).toBeTruthy();
  });

  it("says when a subscription could not be renewed", async () => {
    vi.mocked(sync).mockResolvedValue({ on: false, why: W.pushLost("the push service refused") });
    mount({ enrollment: { ...enrollment, push: PUSHED } });
    expect(await helpOf(W.ABOUT_NOTIFICATIONS)).toBe(W.pushLost("the push service refused"));
    expect(screen.getByRole("button", { name: W.TURN_ON })).toBeTruthy();
  });

  it("asks in the page before the browser is ever prompted, then says notifications are on", async () => {
    mount();
    await row();
    await userEvent.click(screen.getByRole("button", { name: W.TURN_ON }));
    expect(screen.getByText(W.CONSENT_TITLE)).toBeTruthy();
    expect(screen.getByText(W.CONSENT_BODY)).toBeTruthy();
    expect(vi.mocked(enable)).not.toHaveBeenCalled();

    vi.mocked(enable).mockResolvedValue(PUSHED);
    await userEvent.click(screen.getByRole("button", { name: W.CONTINUE }));
    await waitFor(() => expect(vi.mocked(enable)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.NOTIFY_ON_TOAST);
    await waitFor(() => expect(screen.getByRole("button", { name: W.TURN_OFF })).toBeTruthy());
  });

  it("reads a declined browser prompt as an outcome, not a failure", async () => {
    vi.mocked(enable).mockResolvedValue(null);
    mount();
    await row();
    await userEvent.click(screen.getByRole("button", { name: W.TURN_ON }));
    await userEvent.click(screen.getByRole("button", { name: W.CONTINUE }));
    await waitFor(() => expect(vi.mocked(notify.warn)).toHaveBeenCalledWith(W.NOTIFY_DECLINED));
    expect(vi.mocked(notify.failed)).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: W.TURN_ON })).toBeTruthy();
  });

  it("says why notifications could not be turned on", async () => {
    vi.mocked(enable).mockRejectedValue(new Error(W.WORKER_SLOW));
    mount();
    await row();
    await userEvent.click(screen.getByRole("button", { name: W.TURN_ON }));
    await userEvent.click(screen.getByRole("button", { name: W.CONTINUE }));
    await waitFor(() => expect(vi.mocked(notify.failed)).toHaveBeenCalledWith(W.notifyFailed(W.WORKER_SLOW)));
  });

  it("turns notifications off and says what changed, or that Straza could not be told", async () => {
    const { unmount } = mount({ enrollment: { ...enrollment, push: PUSHED } });
    await waitFor(() => expect(screen.getByRole("button", { name: W.TURN_OFF })).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: W.TURN_OFF }));
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.NOTIFY_OFF_TOAST));
    unmount();

    vi.mocked(disable).mockResolvedValue("the server is unreachable");
    mount({ enrollment: { ...enrollment, push: PUSHED } });
    await waitFor(() => expect(screen.getByRole("button", { name: W.TURN_OFF })).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: W.TURN_OFF }));
    await waitFor(() => expect(vi.mocked(notify.warn)).toHaveBeenCalledWith(W.notifyRemovedLocally("the server is unreachable")));
  });

  it("asks before removing this browser, then retires the device and deletes the key", async () => {
    mount();
    await row();
    await userEvent.click(screen.getByRole("button", { name: W.removeName("Firefox on Windows") }));
    expect(screen.getByText(W.removeTitle("Firefox on Windows"))).toBeTruthy();
    expect(screen.getByText(W.REMOVE_BODY)).toBeTruthy();
    expect(vi.mocked(selfUnenroll)).not.toHaveBeenCalled();

    await userEvent.click(screen.getByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(vi.mocked(selfUnenroll)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(teardown)).toHaveBeenCalledTimes(1);
    expect(vi.mocked(wipeEnrollment)).toHaveBeenCalledTimes(1);
    expect(setEnrollment).toHaveBeenCalledWith(null);
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.REMOVED_TOAST);
  });

  it("deletes the key anyway when Straza would not confirm it forgot this browser", async () => {
    vi.mocked(selfUnenroll).mockResolvedValue(false);
    mount();
    await row();
    await userEvent.click(screen.getByRole("button", { name: W.removeName("Firefox on Windows") }));
    await userEvent.click(screen.getByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(vi.mocked(wipeEnrollment)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(notify.warn)).toHaveBeenCalledWith(W.REMOVE_UNCONFIRMED);
  });

  it("lists the person's other devices, then this browser: phones and another browser, each with its last use", async () => {
    listed([laptop, pixel, iphone, here]);
    mount();
    await waitFor(() => expect(part("data-device=apd_iphone")).not.toBeNull());
    expect(rows().map((r) => r.getAttribute("data-device"))).toEqual(["apd_laptop", "apd_pixel", "apd_iphone", null]);
    expect(rows()[3].hasAttribute("data-this-browser")).toBe(true);
    const said = (id: string) => { const el = part("data-device=" + id)!; return [seenOf(el), notifiesOf(el)]; };
    expect(said("apd_iphone")).toEqual(["seen 2 h ago", "Notifications on"]);
    expect(said("apd_pixel")).toEqual(["not seen yet", "Notifications off"]);
    expect(said("apd_laptop")).toEqual(["seen 10 m ago", "Notifications on"]);
  });

  it("removes another browser after the confirm, then reads the list again", async () => {
    listed([laptop, here]);
    mount();
    await waitFor(() => expect(part("data-device=apd_laptop")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: W.removeName("Chrome on macOS") }));
    expect(screen.getByText(W.removeTitle("Chrome on macOS"))).toBeTruthy();
    expect(screen.getByText(W.removeOtherBody("Chrome on macOS"))).toBeTruthy();
    expect(within(screen.getByRole("alertdialog")).queryByRole("button", { name: /^Help/ })).toBeNull();

    listed([here]);
    await userEvent.click(screen.getByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(vi.mocked(removeSelfDevice)).toHaveBeenCalledWith("apd_laptop"));
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.removedOtherToast("Chrome on macOS"));
    await waitFor(() => expect(part("data-device=apd_laptop")).toBeNull());
    expect(vi.mocked(selfDevices)).toHaveBeenCalledTimes(2);
  });

  const ON_PHONE = "Straza did not remove Chrome on macOS, because a phone is removed in the Straza app on that phone. If you lost the phone, ask your admin to remove it.";
  it.each([
    ["with its reason", new ApiError("no such device for this person", 404), "Straza refused it: no such device for this person. If this keeps happening, tell your administrator."],
    ["in Straza's own sentence for a phone", new ApiError(ON_PHONE, 403, false, 0, { error: ON_PHONE, code: "remove_on_phone" }), ON_PHONE],
  ])("keeps the confirm open and says why when a removal is refused, %s", async (_what, err, said) => {
    listed([laptop, here]);
    vi.mocked(removeSelfDevice).mockRejectedValue(err);
    mount();
    await waitFor(() => expect(part("data-device=apd_laptop")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: W.removeName("Chrome on macOS") }));
    await userEvent.click(screen.getByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(part("data-refused-error")?.textContent).toBe(W.DEVICE_NOT_REMOVED + " " + said));
    expect(screen.getByRole("alertdialog")).toBeTruthy();
    expect(vi.mocked(notify.ok)).not.toHaveBeenCalled();
  });

  it("keeps this browser's row and offers Try again when the list could not be read", async () => {
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    mount();
    await waitFor(() => expect(part("data-unread")).not.toBeNull());
    expect(screen.getByText(W.DEVICES_UNREAD)).toBeTruthy();
    expect(part("data-this-browser")).not.toBeNull();
    listed([here, iphone]);
    await userEvent.click(screen.getByRole("button", { name: W.TRY_AGAIN }));
    await waitFor(() => expect(part("data-device=apd_iphone")).not.toBeNull());
    expect(part("data-unread")).toBeNull();
  });

  it("offers the setup of this browser beside a list that could not be read", async () => {
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    mount({ enrollment: null });
    await waitFor(() => expect(part("data-not-set-up")).not.toBeNull());
    await userEvent.click(within(part("data-not-set-up")!).getByRole("button", { name: "Set up" }));
    expect(setSheet).toHaveBeenCalledWith("enable", true);
    expect(part("data-no-device")).toBeNull();
  });

  it("draws a browser that another person set up as one row with Remove alone, without a setup and without the person", async () => {
    listed([laptop]);
    const push = { kind: "webpush" as const, token_or_endpoint: "e", p256dh: "p", auth: "a" };
    mount({ enrollment: null, othersHere: { ...enrollment, user: { id: "u-lena", username: "lena" }, push } });
    await waitFor(() => expect(part("data-device=apd_laptop")).not.toBeNull());
    const el = part("data-other-user")!;
    expect(within(el).getByText("Firefox on Windows").className).toContain("font-semibold");
    expect(within(el).getByText("this browser")).toBeTruthy();
    expect((el.querySelector("[data-device-line]") as HTMLElement).textContent).toBe("Set up for another user");
    expect(within(el).getAllByRole("button").map((b) => b.textContent)).toEqual(["Remove"]);
    expect(el.textContent).not.toContain("lena");
    expect(part("data-this-browser")).toBeNull();
    expect(part("data-setup-browser")).toBeNull();
    // Its notifications are the other person's, so nothing is renewed here.
    expect(vi.mocked(sync)).not.toHaveBeenCalled();
  });

  it("removes a browser that another person set up as it removes the person's own", async () => {
    mount({ enrollment: null, othersHere: enrollment });
    await userEvent.click(within(part("data-other-user")!).getByRole("button", { name: W.removeName("Firefox on Windows") }));
    await userEvent.click(await screen.findByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(setEnrollment).toHaveBeenCalledWith(null));
    expect(vi.mocked(selfUnenroll)).toHaveBeenCalledTimes(1);
  });

  it("offers a person whose only browser is another person's no setup here, and says why", async () => {
    listed([]);
    mount({ enrollment: null, othersHere: enrollment, self: account("browser", "mobile") });
    expect(await helpOf("No device to approve with")).toBe(W.SET_UP_FOR_OTHER);
    expect(part("data-setup-browser")).toBeNull();
    expect(part("data-use-phone")).not.toBeNull();
    expect(part("data-other-user")).not.toBeNull();
  });

  it.each<[string, Partial<SelfState>, boolean, boolean]>([
    ["and may be", {}, true, true],
    ["and keeps no key", { storage: { usable: false, outlook: "unknown" } }, true, false],
    ["and the account may set up a phone only", { self: account("mobile") }, false, false],
  ])("lists this browser last when it is not set up %s", async (_what, over, drawn, offers) => {
    listed([iphone]);
    mount({ enrollment: null, ...over });
    await waitFor(() => expect(part("data-device=apd_iphone")).not.toBeNull());
    expect(rows().map((r) => r.hasAttribute("data-not-set-up"))).toEqual(drawn ? [false, true] : [false]);
    const el = part("data-not-set-up");
    if (el) expect([within(el).getByText("This browser") && within(el).getByText("Not set up").getAttribute("data-tone"), !!within(el).queryByRole("button", { name: "Set up" })]).toEqual(["plain", offers]);
    if (el && !offers) expect(await helpOf("This browser")).toBe(W.NO_STORAGE);
  });

  it("tells an account that may set nothing up what is true for it", async () => {
    listed([]);
    mount({ enrollment: null, self: account() });
    await waitFor(() => expect(rows()).toHaveLength(1));
    expect(rows()[0].textContent).toContain("No role to approve");
    expect(await helpOf("No role to approve")).toBe("Ask your administrator for a role that lets you approve.");
    expect(part("data-setup-browser")).toBeNull();
  });

  it("offers no Remove on a phone and says where a phone is removed", async () => {
    listed([iphone, laptop, here]);
    mount();
    await waitFor(() => expect(part("data-device=apd_iphone")).not.toBeNull());
    const phone = part("data-device=apd_iphone")!;
    expect(within(phone).queryByRole("button", { name: W.removeName("iPhone") })).toBeNull();
    expect(await helpOf(W.removeName("iPhone"))).toBe("Remove it in the Straza app on this phone. Lost it? Ask your admin.");
    const browser = part("data-device=apd_laptop")!;
    expect(within(browser).getByRole("button", { name: W.removeName("Chrome on macOS") })).toBeTruthy();
    expect(within(browser).queryByText(W.REMOVE_ON_PHONE)).toBeNull();
  });

  it("marks a device that can approve and one that waits, with the time left", async () => {
    listed([{ ...pixel, state: "pending", pending_until: inMinutes(12) }, { ...laptop, state: "pending", pending_until: inMinutes(9) }, { ...iphone, state: "allowed" }]);
    mount({ enrollment: null });
    await waitFor(() => expect(part("data-device=apd_pixel")).not.toBeNull());
    const chip = (id: string) => part("data-device=" + id)!.querySelector("[data-device-state]") as HTMLElement;
    expect([chip("apd_iphone").textContent, chip("apd_iphone").getAttribute("data-tone")]).toEqual([CAN_APPROVE, "ok"]);
    const waiting = part("data-device=apd_pixel")!;
    expect([chip("apd_pixel").textContent, chip("apd_pixel").getAttribute("data-tone")]).toEqual([WAITING_TO_BE_ALLOWED, "warn"]);
    expect(within(waiting).getByText("12 min left")).toBeTruthy();
    // A device that waits says nothing of notifications or of its last
    // contact, and a phone that waits is not removed here either.
    expect(waiting.querySelector("[data-seen], [data-notifies]")).toBeNull();
    expect(within(waiting).queryByRole("button")).toBeNull();
    expect(within(waiting).queryByText(W.REMOVE_ON_PHONE)).toBeNull();
    // A browser that waits can be removed, and no list shows a code.
    expect(within(part("data-device=apd_laptop")!).getByRole("button", { name: W.removeName("Chrome on macOS") })).toBeTruthy();
    expect(part("data-device-code")).toBeNull();
  });

  // The row says the next step in the sentence of the Add a phone sheet.
  const otherPhone: SelfDevice = { ...iphone, id: "apd_tab", name: "Galaxy Tab", platform: "android" };
  const waitingPixel: SelfDevice = { ...pixel, state: "pending", can_confirm: false, pending_until: inMinutes(12) };
  it.each<[string, SelfDevice, SelfDevice[], string]>([
    ["a phone, with one phone that can confirm it", waitingPixel, [iphone], "iPhone"],
    ["a phone, with two phones that can", waitingPixel, [iphone, otherPhone], "one of your phones"],
    ["a phone, with one of two whose app is new enough", waitingPixel, [{ ...otherPhone, can_confirm: false }, iphone], "iPhone"],
    ["another browser", { ...laptop, state: "pending", pending_until: inMinutes(9) }, [iphone], "iPhone"],
  ])("says where to allow and deny a device that waits: %s", async (_what, waiting, phones, where) => {
    listed([waiting, ...phones]);
    mount({ enrollment: null });
    await waitFor(() => expect(part("data-device=" + waiting.id)).not.toBeNull());
    const said = "Allow it in the Straza app on " + where + ". Not yours? Deny it there.";
    expect(within(part("data-device=" + waiting.id)!).getByText(said)).toBeTruthy();
    expect(allowIt(phones.filter((p) => p.can_confirm).map((p) => p.name))).toBe(said);
    // A device that can approve needs no such step.
    expect(screen.getAllByText(/Deny it there/)).toHaveLength(1);
  });

  it("does not say that a device can approve for an account with no role to approve", async () => {
    listed([iphone]);
    mount({ enrollment: null, self: { username: "nhi", user_kind: "nhi", enroll_channels: [], sponsored: [] } });
    await waitFor(() => expect(part("data-device=apd_iphone")).not.toBeNull());
    expect(part("data-device-state")).toBeNull();
  });

  it("does not say that this browser can approve for an account with no role to approve, and still removes it", async () => {
    listed([here]);
    mount({ self: account() });
    const el = await row();
    expect(rows()[0].textContent).toContain("No role to approve");
    expect(el.textContent).not.toContain(CAN_APPROVE);
    expect(part("data-device-state")).toBeNull();
    expect(within(el).getByRole("button", { name: W.removeName("Firefox on Windows") })).toBeTruthy();
  });

  const pendingHere = { ...enrollment, pendingUntil: inMinutes(12) } as Enrollment;
  const waitingRow = { ...here, state: "pending" as const, pending_until: inMinutes(12) };

  it("shows this browser while it waits: its code, the phone that allows it, the time left and Remove", async () => {
    listed([waitingRow, iphone]);
    mount({ enrollment: null, pendingHere });
    await waitFor(() => expect(part("data-waiting-here")).not.toBeNull());
    const el = part("data-waiting-here")!;
    expect(within(el).getByText("Firefox on Windows")).toBeTruthy();
    expect(within(el).getByText(W.THIS_BROWSER_BADGE)).toBeTruthy();
    expect(within(el).getByText(WAITING_TO_BE_ALLOWED)).toBeTruthy();
    expect(within(el).getByText("12 min left")).toBeTruthy();
    expect(await within(el).findByText("Allow this browser in the Straza app on iPhone.")).toBeTruthy();
    await waitFor(() => expect(el.querySelector("[data-device-code]")?.textContent).toBe(browserKey.shown));
    // Its banner says the next step, so the sentence of a listed device that
    // waits is not said of it.
    expect(screen.queryByText(/Deny it there/)).toBeNull();
    // It is listed once, no setup is offered, and notifications belong to a
    // browser that approves.
    expect(part("data-device=" + here.id)).toBeNull();
    expect(part("data-setup-browser")).toBeNull();
    expect(part("data-this-browser")).toBeNull();
    expect(screen.queryByRole("button", { name: W.TURN_ON })).toBeNull();

    await userEvent.click(within(el).getByRole("button", { name: W.removeName("Firefox on Windows") }));
    await userEvent.click(screen.getByRole("button", { name: W.REMOVE_DEVICE }));
    await waitFor(() => expect(vi.mocked(wipeEnrollment)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(selfUnenroll)).toHaveBeenCalledTimes(1);
    expect(setEnrollment).toHaveBeenCalledWith(null);
  });

  it.each<[string, Partial<SelfDevice>]>([
    ["has an older app", { can_confirm: false }],
    ["is listed by an older strazad", {}],
  ])("does not send the person to a phone that %s", async (_what, old) => {
    listed([waitingRow, { ...pixel, ...old }, iphone]);
    mount({ enrollment: null, pendingHere });
    expect(await within(part("data-waiting-here")!).findByText("Allow this browser in the Straza app on iPhone.")).toBeTruthy();
  });

  it("reads the list again while a device waits, and keeps it when such a read fails", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      listed([{ ...pixel, state: "pending", pending_until: inMinutes(12) }, iphone]);
      mount({ enrollment: null });
      await waitFor(() => expect(part("data-device=apd_pixel")).not.toBeNull());
      vi.mocked(selfDevices).mockRejectedValueOnce(new ApiError("unreachable", 0, true));
      await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
      expect(part("data-device=apd_pixel")).not.toBeNull();
      expect(part("data-unread")).toBeNull();

      listed([{ ...pixel, state: "allowed" }, iphone]);
      await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
      expect(part("data-device=apd_pixel")!.querySelector("[data-device-state]")!.textContent).toBe(CAN_APPROVE);
      // Nothing waits any more, so the page stops asking.
      const asked = vi.mocked(selfDevices).mock.calls.length;
      await act(async () => { await vi.advanceTimersByTimeAsync(30000); });
      expect(vi.mocked(selfDevices).mock.calls.length).toBe(asked);
    } finally {
      vi.useRealTimers();
    }
  });

  it("reads the list again when the Add a phone sheet closes", async () => {
    listed([here]);
    const { rerender } = mount({ sheets: { enable: false, phone: true } });
    await row();
    expect(part("data-device=apd_pixel")).toBeNull();
    listed([{ ...pixel, state: "pending", pending_until: inMinutes(14) }, here]);
    rerender(<TooltipProvider><Page /></TooltipProvider>);
    await waitFor(() => expect(part("data-device=apd_pixel")).not.toBeNull());
  });
});
