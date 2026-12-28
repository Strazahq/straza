import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as React from "react";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@/components/ui/tooltip";
import { CANCEL, CLOSE, WAITING_TO_BE_ALLOWED, freesAt } from "@/lib/approval-words";
import { notify } from "@/lib/notify";
import { ApiError, type SelfDevice, readSelf, selfDevices, selfEnrollToken } from "@/lib/api";
import vectors from "../../../../pkg/api/testdata/approver-device-v1.json";
import { ApproverError, dropDevice, enrollDevice, selfUnenroll } from "./approver-api";
import { SelfContext, type SelfState } from "./context";
import { enable, support, teardown } from "./push";
import { SetupDialog } from "./setup-dialog";
import { exportPublicKeyB64, generateDeviceKey } from "./sign";
import { type Enrollment, requestDurable, saveEnrollment, wipeEnrollment } from "./store";
import * as W from "./words";

// The run's three server calls and its three local ones are the seam, with
// the push lane for the box that turns notifications on.
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  readSelf: vi.fn(),
  selfDevices: vi.fn(),
  selfEnrollToken: vi.fn(),
}));
vi.mock("./approver-api", async (orig) => ({
  ...(await orig<typeof import("./approver-api")>()),
  enrollDevice: vi.fn(),
  selfUnenroll: vi.fn(async () => true),
  dropDevice: vi.fn(async () => undefined),
}));
vi.mock("./sign", async (orig) => ({
  ...(await orig<typeof import("./sign")>()),
  generateDeviceKey: vi.fn(),
  exportPublicKeyB64: vi.fn(),
}));
vi.mock("./store", async (orig) => ({
  ...(await orig<typeof import("./store")>()),
  requestDurable: vi.fn(async () => true),
  saveEnrollment: vi.fn(async () => true),
  wipeEnrollment: vi.fn(async () => undefined),
}));
vi.mock("./push", () => ({ enable: vi.fn(), support: vi.fn(), teardown: vi.fn(async () => undefined) }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const ANSWER = { username: "alice", user_kind: "human", enroll_channels: ["browser"], sponsored: [] };
const MINT = { enroll_token: "etk-1", expires_in: 120, project: { id: "prj_01", name: "acme-prod" }, user: { id: "u-alice", username: "alice" } };
const ENROLLED = {
  approver_device_id: "apd_01", device_token: "dt-live", expires_in: 2592000,
  project: { id: "prj_01", name: "acme-prod" }, user: { id: "u-alice", username: "alice" },
  webpush: { vapid_public_key: "BFxc" },
};
const KEYS = { privateKey: "private", publicKey: "public" } as unknown as CryptoKeyPair;
const PUSHED = { kind: "webpush" as const, token_or_endpoint: "https://push.example/wp/s", p256dh: "p", auth: "a" };

const setEnrollment = vi.fn();
const refreshSelf = vi.fn(async () => undefined);
const onOpenChange = vi.fn();

function shared(over: Partial<SelfState> = {}): SelfState {
  return {
    session: { user: "alice", grants: "", servers: 0 },
    self: ANSWER,
    refreshSelf,
    enrollment: null,
    pendingHere: null,
    othersHere: null,
    takeStored: async () => false,
    setEnrollment,
    storage: { usable: true, outlook: "durable" },
    signedIn: vi.fn(),
    notice: null,
    setNotice: () => undefined,
    sheets: { enable: false, phone: false },
    setSheet: vi.fn(),
    devices: { list: null, failed: false, reread: () => undefined },
    setServers: () => undefined,
    waiting: null,
    setWaiting: () => undefined,
    servers: null,
    readServers: () => undefined,
    ...over,
  };
}

const mount = (over: Partial<SelfState> = {}) => render(
  <TooltipProvider>
    <SelfContext.Provider value={shared(over)}><SetupDialog open onOpenChange={onOpenChange} /></SelfContext.Provider>
  </TooltipProvider>,
);

// Shell is the shell's part: it holds the record, and hands it to the
// dialog as the one that waits or the one that approves.
let record: { get: () => Enrollment | null; set: (rec: Enrollment | null) => void };
function Shell({ start = null }: { start?: Enrollment | null }) {
  const [rec, setRec] = React.useState<Enrollment | null>(start);
  record = { get: () => rec, set: setRec };
  const state = shared({
    enrollment: rec && !rec.pendingUntil ? rec : null,
    pendingHere: rec && rec.pendingUntil ? rec : null,
    setEnrollment: (r) => { setEnrollment(r); setRec(r); },
  });
  return (
    <TooltipProvider>
      <SelfContext.Provider value={state}><SetupDialog open onOpenChange={onOpenChange} /></SelfContext.Provider>
    </TooltipProvider>
  );
}

const nameField = () => screen.getByLabelText(W.DEVICE_NAME_LABEL) as HTMLInputElement;
const primary = (label: string) => screen.getByRole("button", { name: label });
const order = (fn: { mock: { invocationCallOrder: number[] } }) => fn.mock.invocationCallOrder[0];
const refusal = () => (document.querySelector("[data-refused-error]") as HTMLElement | null)?.textContent || "";
const box = () => screen.queryByRole("checkbox", { name: new RegExp(W.NOTIFY_ME) }) as HTMLInputElement | null;

// pushable stands this browser up as one that could receive notifications:
// a service worker, the Push API and a permission not yet asked.
function pushable(permission: NotificationPermission = "default", answer: NotificationPermission = "granted") {
  const requestPermission = vi.fn(async () => answer);
  Object.defineProperty(navigator, "serviceWorker", { configurable: true, value: {} });
  vi.stubGlobal("PushManager", function PushManager() { return undefined; });
  vi.stubGlobal("Notification", { permission, requestPermission });
  return requestPermission;
}

describe("the Set up this browser dialog", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(readSelf).mockResolvedValue(ANSWER);
    vi.mocked(selfDevices).mockResolvedValue({ devices: [] });
    vi.mocked(selfEnrollToken).mockResolvedValue(MINT);
    vi.mocked(enrollDevice).mockResolvedValue(ENROLLED);
    vi.mocked(generateDeviceKey).mockResolvedValue(KEYS);
    vi.mocked(exportPublicKeyB64).mockResolvedValue("PUB");
    vi.mocked(saveEnrollment).mockResolvedValue(true);
    vi.mocked(support).mockReturnValue({ available: true, why: "" });
    vi.mocked(enable).mockResolvedValue(PUSHED);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(navigator, "serviceWorker");
  });

  it("is a dialog titled Set up this browser that says what the key does", () => {
    mount();
    const dialog = screen.getByRole("dialog", { name: W.SETUP_BROWSER });
    expect(dialog.hasAttribute("data-setup-dialog")).toBe(true);
    expect(screen.getByText(W.SETUP_SUB)).toBeTruthy();
    expect(screen.getByText(W.DEVICE_NAME_HINT)).toBeTruthy();
    expect(nameField().id).toBe("device-name");
    expect(primary(W.SET_UP).hasAttribute("data-setup-run")).toBe(true);
  });

  it("names the browser, then reads, mints, makes the key and sets up, in that order", async () => {
    mount();
    expect(nameField().value.length).toBeGreaterThan(0);
    await userEvent.clear(nameField());
    await userEvent.type(nameField(), "Dana's work laptop");
    await userEvent.click(primary(W.SET_UP));

    await waitFor(() => expect(vi.mocked(enrollDevice)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(readSelf)).toHaveBeenCalledTimes(1);
    expect(vi.mocked(selfEnrollToken)).toHaveBeenCalledTimes(1);
    expect(order(vi.mocked(readSelf))).toBeLessThan(order(vi.mocked(selfEnrollToken)));
    // The key is made only once the one-time code is in hand, so a refused
    // mint leaves no orphan key behind.
    expect(order(vi.mocked(selfEnrollToken))).toBeLessThan(order(vi.mocked(generateDeviceKey)));
    expect(vi.mocked(requestDurable)).toHaveBeenCalledTimes(1);
  });

  it("sets up with the honest posture of a browser key", async () => {
    mount();
    await userEvent.clear(nameField());
    await userEvent.type(nameField(), "Dana's work laptop");
    await userEvent.click(primary(W.SET_UP));

    await waitFor(() => expect(vi.mocked(enrollDevice)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(enrollDevice).mock.calls[0][0]).toEqual({
      enroll_token: "etk-1",
      device: {
        name: "Dana's work laptop",
        platform: "browser",
        key_alg: "ES256",
        public_key: "PUB",
        key_security_level: "software",
        attestation: { kind: "none", blob: "" },
      },
    });
  });

  it("keeps the record, closes and says who this browser approves as", async () => {
    mount();
    await userEvent.click(primary(W.SET_UP));

    await waitFor(() => expect(setEnrollment).toHaveBeenCalledTimes(1));
    const rec = setEnrollment.mock.calls[0][0];
    expect(rec.deviceId).toBe("apd_01");
    expect(rec.deviceToken).toBe("dt-live");
    expect(rec.keys).toBe(KEYS);
    expect(rec.webpush).toEqual({ vapid_public_key: "BFxc" });
    expect(vi.mocked(saveEnrollment)).toHaveBeenCalledTimes(1);
    expect(onOpenChange).toHaveBeenCalledWith(false);
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.setUpToast("alice"));
  });

  it("asks for a name at the field without calling anything", async () => {
    mount();
    await userEvent.clear(nameField());
    await userEvent.click(primary(W.SET_UP));

    const said = document.querySelector("[data-name-required]") as HTMLElement;
    expect(said.textContent).toBe(W.DEVICE_NAME_REQUIRED);
    expect(nameField().getAttribute("aria-invalid")).toBe("true");
    expect(nameField().getAttribute("aria-describedby")).toBe(said.id);
    expect(refusal()).toBe("");
    expect(vi.mocked(readSelf)).not.toHaveBeenCalled();
    expect(vi.mocked(selfEnrollToken)).not.toHaveBeenCalled();
  });

  it("leaves a record that stands here alone, whoever's it is, and makes nothing", async () => {
    const takeStored = vi.fn(async () => true);
    mount({ takeStored });
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
    expect(takeStored).toHaveBeenCalledTimes(1);
    expect(vi.mocked(selfEnrollToken)).not.toHaveBeenCalled();
    expect(vi.mocked(generateDeviceKey)).not.toHaveBeenCalled();
    expect(vi.mocked(saveEnrollment)).not.toHaveBeenCalled();
  });

  it("makes nothing when it cannot read whether a record stands here", async () => {
    mount({ takeStored: vi.fn(async () => { throw new Error("it did not answer within 3 seconds"); }) });
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(refusal()).toContain(W.STORAGE_BROKEN("it did not answer within 3 seconds")));
    expect(vi.mocked(selfEnrollToken)).not.toHaveBeenCalled();
    expect(vi.mocked(saveEnrollment)).not.toHaveBeenCalled();
  });

  it("says the setup runs while it works", async () => {
    let release = (v: typeof MINT) => { void v; };
    vi.mocked(selfEnrollToken).mockReturnValue(new Promise((res) => { release = res; }));
    mount();
    await userEvent.click(primary(W.SET_UP));
    expect(await screen.findByText(W.SETTING_UP)).toBeTruthy();
    release(MINT);
    await waitFor(() => expect(setEnrollment).toHaveBeenCalledTimes(1));
  });

  it("never sets up a run the person cancelled", async () => {
    let release = (v: typeof MINT) => { void v; };
    vi.mocked(selfEnrollToken).mockReturnValue(new Promise((res) => { release = res; }));
    mount();
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(vi.mocked(selfEnrollToken)).toHaveBeenCalledTimes(1));

    await userEvent.click(primary(CANCEL));
    release(MINT);
    await new Promise((r) => setTimeout(r, 10));

    expect(vi.mocked(enrollDevice)).not.toHaveBeenCalled();
    expect(setEnrollment).not.toHaveBeenCalled();
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("counts down a rate limited mint and offers the way back", async () => {
    vi.mocked(selfEnrollToken).mockRejectedValue(new ApiError("too many enrolment tokens", 429, false, 30));
    mount();
    await userEvent.click(primary(W.SET_UP));

    await waitFor(() => expect(screen.getByText(W.cooldownLine(30))).toBeTruthy());
    expect(screen.getByRole("button", { name: W.TRY_AGAIN })).toBeTruthy();
    expect(vi.mocked(enrollDevice)).not.toHaveBeenCalled();
  });

  it("leaves the dialog for the page's resting state when the account may not set up a browser", async () => {
    vi.mocked(readSelf).mockResolvedValue({ ...ANSWER, enroll_channels: ["mobile"] });
    mount();
    await userEvent.click(primary(W.SET_UP));

    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
    expect(vi.mocked(selfEnrollToken)).not.toHaveBeenCalled();
    expect(refreshSelf).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["Straza could not say what the account may set up", () => vi.mocked(readSelf).mockRejectedValue(new ApiError("database is down", 500)), W.ELIGIBILITY_FAILED],
    ["the read of the account found no server", () => vi.mocked(readSelf).mockRejectedValue(new ApiError("unreachable", 0, true)), W.NO_ANSWER],
    ["the code was refused", () => vi.mocked(selfEnrollToken).mockRejectedValue(new ApiError("browser setup is not allowed for this account", 403)), "Straza refused it: browser setup is not allowed for this account. If this keeps happening, tell your administrator."],
    ["the code found no server", () => vi.mocked(selfEnrollToken).mockRejectedValue(new ApiError("unreachable", 0, true)), W.NO_ANSWER],
    ["the setup was refused", () => vi.mocked(enrollDevice).mockRejectedValue(new ApproverError("the code was already used", { status: 410 })), "Straza refused it: the code was already used. If this keeps happening, tell your administrator."],
    ["the setup answered a bare status", () => vi.mocked(enrollDevice).mockRejectedValue(new ApproverError("HTTP 502", { status: 502 })), "Straza refused it. If this keeps happening, tell your administrator."],
  ])("says why nothing was set up when %s", async (_what, arrange, said) => {
    arrange();
    mount();
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(refusal()).toBe(W.SETUP_FAILED + " " + said));
    expect(setEnrollment).not.toHaveBeenCalled();
  });

  // A browser that waits holds the person's one waiting place after its
  // removal too, so it cannot be set up again before its time.
  it.each<[string, { state?: "allowed" | "pending"; pending_until?: string }, string]>([
    ["was allowed at once", { state: "allowed" }, "then set up again in a normal window."],
    ["an older strazad set up", {}, "then set up again in a normal window."],
    ["waits to be allowed", { state: "pending", pending_until: "2099-12-22T09:46:00Z" }, "then set up again after 09:46 UTC."],
  ])("names the device to remove under Devices when the record of a browser that %s cannot be kept", async (_what, answer, end) => {
    vi.mocked(enrollDevice).mockResolvedValue({ ...ENROLLED, ...answer });
    vi.mocked(saveEnrollment).mockRejectedValue(new Error("the quota is exhausted"));
    mount();
    await userEvent.clear(nameField());
    await userEvent.type(nameField(), "Kiosk");
    await userEvent.click(primary(W.SET_UP));

    await waitFor(() => expect(refusal()).toBe(W.SETUP_FAILED + " This browser could not keep the key (the quota is exhausted). Remove Kiosk under Devices, " + end));
    expect(setEnrollment).not.toHaveBeenCalled();
  });

  it.each<[string, () => Promise<boolean>]>([
    ["stands", async () => true],
    ["is gone again", async () => false],
    ["cannot be read", async () => { throw new Error("jammed"); }],
  ])("takes the new device back and closes when another tab stored a record first, which %s", async (_what, again) => {
    vi.mocked(saveEnrollment).mockResolvedValue(false);
    const takeStored = vi.fn(async () => false).mockImplementationOnce(async () => false).mockImplementationOnce(again);
    mount({ takeStored });
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
    expect(vi.mocked(dropDevice).mock.calls).toEqual([["dt-live"]]);
    expect(takeStored).toHaveBeenCalledTimes(2);
    expect(takeStored.mock.invocationCallOrder[1]).toBeGreaterThan(order(vi.mocked(dropDevice)));
    expect(setEnrollment).not.toHaveBeenCalled();
    expect(vi.mocked(notify.ok)).not.toHaveBeenCalled();
    expect(vi.mocked(wipeEnrollment)).not.toHaveBeenCalled();
    expect(refusal()).toBe("");
  });

  it("says the key could not be made instead of spinning on", async () => {
    vi.mocked(generateDeviceKey).mockRejectedValue(new Error("NotSupportedError"));
    mount();
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(refusal()).toContain(W.KEY_FAILED));
    expect(document.querySelector("[data-setup-step]")).toBeNull();
    expect(vi.mocked(enrollDevice)).not.toHaveBeenCalled();
  });

  it.each([
    ["a private window", "ephemeral", W.PRIVATE_WINDOW],
    ["a browser that may clear the key", "unknown", W.OUTLOOK_UNKNOWN],
  ] as const)("warns before the key is made in %s", (_what, outlook, said) => {
    mount({ storage: { usable: true, outlook } });
    expect(screen.getByText(said)).toBeTruthy();
  });

  it("draws no notify box where this browser could not receive notifications", () => {
    const { unmount } = mount();
    expect(box()).toBeNull();
    unmount();

    pushable("denied");
    const second = mount();
    expect(box()).toBeNull();
    second.unmount();

    pushable();
    mount({ storage: { usable: true, outlook: "ephemeral" } });
    expect(box()).toBeNull();
  });

  it("draws the notify box ticked, asks the browser inside the press and turns notifications on once set up", async () => {
    const ask = pushable();
    // The registration is a call to Straza, which answers after the shell
    // took the record.
    vi.mocked(enable).mockImplementation(async () => { await new Promise((r) => setTimeout(r, 0)); return PUSHED; });
    render(<Shell />);
    expect(box()!.checked).toBe(true);
    expect(screen.getByText(W.NOTIFY_HINT)).toBeTruthy();
    await userEvent.click(primary(W.SET_UP));
    expect(ask).toHaveBeenCalledTimes(1);
    expect(order(ask)).toBeLessThan(order(vi.mocked(readSelf)));

    await waitFor(() => expect(vi.mocked(enable)).toHaveBeenCalledTimes(1));
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.setUpToast("alice"));
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.NOTIFY_ON_TOAST));
    // The shell gets a fresh copy, so a tab that shows this browser reads
    // the subscription.
    await waitFor(() => expect(setEnrollment).toHaveBeenCalledTimes(2));
  });

  it("leaves notifications off when the box is unticked", async () => {
    const ask = pushable();
    mount();
    await userEvent.click(box()!);
    expect(box()!.checked).toBe(false);
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(setEnrollment).toHaveBeenCalledTimes(1));
    expect(ask).not.toHaveBeenCalled();
    expect(vi.mocked(enable)).not.toHaveBeenCalled();
  });

  it("keeps the setup when the person says no at the browser's prompt", async () => {
    pushable("default", "denied");
    mount();
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(vi.mocked(notify.warn)).toHaveBeenCalledWith(W.NOTIFY_DECLINED));
    expect(setEnrollment).toHaveBeenCalledTimes(1);
    expect(vi.mocked(enable)).not.toHaveBeenCalled();
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.setUpToast("alice"));
  });

  it("does not bring back a browser that was removed while notifications were turned on", async () => {
    pushable();
    let release = () => {};
    vi.mocked(enable).mockImplementation(async (rec) => { await new Promise<void>((r) => { release = r; }); rec.push = PUSHED; return PUSHED; });
    render(<Shell />);
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(vi.mocked(enable)).toHaveBeenCalledTimes(1));
    act(() => record.set(null));
    release();
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.NOTIFY_ON_TOAST));
    expect(record.get()).toBeNull();
  });

  it("keeps the setup when notifications could not be turned on", async () => {
    pushable();
    vi.mocked(enable).mockRejectedValue(new Error(W.WORKER_SLOW));
    mount();
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(vi.mocked(notify.failed)).toHaveBeenCalledWith(W.notifyFailed(W.WORKER_SLOW)));
    expect(setEnrollment).toHaveBeenCalledTimes(1);
  });
});

// browserKey is the vectors' key of a new browser, whose code the dialog
// shows.
const browserKey = vectors.keys.find((k) => k.name.startsWith("a new browser"))!;
const SHOWN = browserKey.shown;

describe("a browser that waits to be allowed", () => {
  const phone = (id: string, name: string): SelfDevice =>
    ({ id, name, platform: "ios", key_security_level: "hardware", created_at: new Date().toISOString(), notifies: true, state: "allowed", can_confirm: true });
  const until = (ms: number) => new Date(Date.now() + ms).toISOString();
  const pendingFor = (ms: number) => ({ ...ENROLLED, state: "pending" as const, pending_until: until(ms) });

  const dialog = () => document.querySelector("[data-setup-dialog]") as HTMLElement;
  const step = () => dialog().getAttribute("data-setup-dialog");
  const foot = () => dialog().querySelector("[data-slot=dialog-footer]") as HTMLElement;
  const buttons = () => within(foot()).getAllByRole("button").map((b) => b.textContent!.trim());
  const setUp = async (ms = 15 * 60000) => {
    vi.mocked(enrollDevice).mockResolvedValue(pendingFor(ms));
    render(<Shell />);
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(step()).toBe("waiting"));
  };

  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(readSelf).mockResolvedValue(ANSWER);
    vi.mocked(selfEnrollToken).mockResolvedValue(MINT);
    vi.mocked(selfDevices).mockResolvedValue({ devices: [phone("apd_iphone", "Lena's iPhone")] });
    vi.mocked(generateDeviceKey).mockResolvedValue(KEYS);
    vi.mocked(exportPublicKeyB64).mockResolvedValue(browserKey.public_key);
    vi.mocked(saveEnrollment).mockResolvedValue(true);
    vi.mocked(selfUnenroll).mockResolvedValue(true);
    vi.mocked(support).mockReturnValue({ available: true, why: "" });
    vi.mocked(enable).mockResolvedValue(PUSHED);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(navigator, "serviceWorker");
  });

  it("shows its own code, the phone that allows it and the time left, and claims nothing yet", async () => {
    await setUp();
    expect(await screen.findByText("Allow this browser in the Straza app on Lena's iPhone.")).toBeTruthy();
    await waitFor(() => expect(document.querySelector("[data-device-code]")?.textContent).toBe(SHOWN));
    expect(screen.getByText(WAITING_TO_BE_ALLOWED).getAttribute("data-tone")).toBe("warn");
    expect(screen.getByText("15 min left")).toBeTruthy();
    expect(buttons()).toEqual([W.REMOVE_THIS_BROWSER, CLOSE]);
    // The person types the code on the phone, so the dialog asks for no
    // comparison, and the sentence about the key belongs to the first step.
    expect(dialog().textContent).not.toMatch(/check that/i);
    expect(screen.queryByText(W.SETUP_SUB)).toBeNull();
    expect(record.get()!.pendingUntil).toBeTruthy();
    expect(vi.mocked(saveEnrollment).mock.calls[0][0].pendingUntil).toBe(record.get()!.pendingUntil);
    expect(vi.mocked(notify.ok)).not.toHaveBeenCalled();
    expect(onOpenChange).not.toHaveBeenCalled();
  });

  it("names every phone that can answer as a tag", async () => {
    const waiting: SelfDevice = { ...phone("apd_pixel", "Pixel 8"), platform: "android", state: "pending", can_confirm: false, pending_until: until(60000) };
    const laptop: SelfDevice = { ...phone("apd_laptop", "Chrome on Windows"), platform: "browser", can_confirm: false };
    const oldApp: SelfDevice = { ...phone("apd_old", "Old phone"), can_confirm: false };
    vi.mocked(selfDevices).mockResolvedValue({ devices: [phone("apd_iphone", "Lena's iPhone"), oldApp, phone("apd_work", "Work phone"), waiting, laptop] });
    await setUp();
    expect(await screen.findByText("Allow this browser in the Straza app on one of your phones:")).toBeTruthy();
    expect([...document.querySelectorAll("[data-allowing-phone]")].map((t) => t.textContent)).toEqual(["Lena's iPhone", "Work phone"]);
  });

  it.each<[string, Partial<SelfDevice>]>([
    ["has an older app", { can_confirm: false }],
    ["is listed by an older strazad", { can_confirm: undefined }],
  ])("does not send the person to a phone that %s", async (_what, old) => {
    vi.mocked(selfDevices).mockResolvedValue({ devices: [{ ...phone("apd_old", "Old phone"), ...old }, phone("apd_iphone", "Lena's iPhone")] });
    await setUp();
    expect(await screen.findByText("Allow this browser in the Straza app on Lena's iPhone.")).toBeTruthy();
    expect(document.querySelector("[data-allowing-phone]")).toBeNull();
  });

  it("names no phone when the devices cannot be read", async () => {
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    await setUp();
    expect(await screen.findByText("Allow this browser in the Straza app on one of your phones.")).toBeTruthy();
    await waitFor(() => expect(document.querySelector("[data-device-code]")?.textContent).toBe(SHOWN));
  });

  it("closes once a phone allowed it", async () => {
    await setUp();
    act(() => record.set({ ...record.get()!, pendingUntil: undefined }));
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  });

  it.each([
    ["was not allowed while time was left", 10 * 60000, "denied", "This browser was not allowed, so it cannot approve. If that was a mistake, set it up again after CLOCK UTC."],
    ["waited out its time", 0, "expired", "Nobody allowed this browser within 15 minutes, so Straza removed it. Set it up again to try once more."],
    // The two clocks can differ by some seconds, and a wait that ran out
    // must never read as a deny.
    ["stopped waiting in the last seconds", 10000, "expired", "Nobody allowed this browser within 15 minutes, so Straza removed it. Set it up again to try once more."],
  ])("says that it %s", async (_what, left, want, said) => {
    await setUp(left);
    act(() => record.set(null));
    await waitFor(() => expect(step()).toBe(want));
    const clock = vi.mocked(saveEnrollment).mock.calls[0][0].pendingUntil!.slice(11, 16);
    expect(screen.getByText(said.replace("CLOCK", clock))).toBeTruthy();
    expect(buttons()).toEqual([CLOSE]);
    expect(document.querySelector("[data-device-code]")).toBeNull();
    expect(onOpenChange).not.toHaveBeenCalled();
  });

  // A denied browser holds the person's one waiting place until its time, and
  // from then on it can be set up again.
  it.each<[string, string | undefined, string]>([
    ["with time left", "2026-12-22T09:46:00Z", "set it up again after 09:46 UTC."],
    ["at its time", "2026-12-22T09:40:00Z", "set it up again."],
    ["past its time", "2026-12-22T09:31:00Z", "set it up again."],
    ["with no time", undefined, "set it up again."],
    ["with a time it cannot read", "soon", "set it up again."],
  ])("says of a browser that was not allowed when to set it up again, %s", (_what, pendingUntil, end) => {
    expect(W.deniedHere(freesAt(pendingUntil, Date.parse("2026-12-22T09:40:00Z")))).toBe("This browser was not allowed, so it cannot approve. If that was a mistake, " + end);
  });

  it("removes the waiting browser at Straza before it deletes the key, and says so", async () => {
    await setUp();
    await userEvent.click(within(foot()).getByRole("button", { name: W.REMOVE_THIS_BROWSER }));
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
    expect(order(vi.mocked(selfUnenroll))).toBeLessThan(order(vi.mocked(wipeEnrollment)));
    expect(vi.mocked(teardown)).toHaveBeenCalledTimes(1);
    expect(setEnrollment).toHaveBeenLastCalledWith(null);
    expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(W.REMOVED_TOAST);
    expect(step()).toBe("waiting");
  });

  it("opens on the code again when this browser already waits", async () => {
    const rec = { deviceId: "apd_01", deviceToken: "dt", keys: KEYS, deviceName: "Chrome on macOS", user: null, project: null, webpush: null, tokenExpiresAt: 0, enrolledAt: until(0), pendingUntil: until(8 * 60000) };
    render(<Shell start={rec} />);
    expect(step()).toBe("waiting");
    await waitFor(() => expect(document.querySelector("[data-device-code]")?.textContent).toBe(SHOWN));
    expect(screen.getByText("8 min left")).toBeTruthy();
    expect(vi.mocked(selfEnrollToken)).not.toHaveBeenCalled();
  });

  it("turns notifications on while it waits, and keeps an answer that came meanwhile", async () => {
    pushable();
    let release = () => {};
    vi.mocked(enable).mockImplementation(async (rec) => { await new Promise<void>((r) => { release = r; }); rec.push = PUSHED; return PUSHED; });
    await setUp();
    await waitFor(() => expect(vi.mocked(enable)).toHaveBeenCalledTimes(1));
    act(() => record.set({ ...record.get()!, deviceToken: "dt-renewed", pendingUntil: undefined }));
    release();
    await waitFor(() => expect(record.get()!.push).toEqual(PUSHED));
    expect(record.get()!.pendingUntil).toBeUndefined();
    expect(record.get()!.deviceToken).toBe("dt-renewed");
  });

  const MINT_SAID = "Straza did not make a code, because another device already waits to be allowed. If that device is not in your hand, deny it in the Straza app on your phone. You can make a new code after 2026-12-22 09:46:00 UTC.";
  const ENROLL_SAID = "This device was not paired, because another device already waits to be allowed. If that device is not in your hand, deny it in the Straza app on your phone. You can pair this device with a new code after 2026-12-22 09:46:00 UTC.";
  it.each([
    ["the code", () => vi.mocked(selfEnrollToken).mockRejectedValue(new ApiError(MINT_SAID, 409, false, 0, { error: MINT_SAID, code: "device_waiting", wait_until: "2026-12-22T09:46:00Z" })), MINT_SAID],
    ["the setup", () => vi.mocked(enrollDevice).mockRejectedValue(new ApproverError(ENROLL_SAID, { status: 409, code: "device_waiting" })), ENROLL_SAID],
  ])("quotes Straza and offers Close alone when %s is refused because another device waits", async (_what, arrange, said) => {
    arrange();
    render(<Shell />);
    await userEvent.click(primary(W.SET_UP));
    await waitFor(() => expect(refusal()).toBe(W.SETUP_FAILED + " " + said));
    expect(buttons()).toEqual([CLOSE]);
    expect(screen.queryByLabelText(W.DEVICE_NAME_LABEL)).toBeNull();
    expect(setEnrollment).not.toHaveBeenCalled();
  });
});
