import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { DevicesTab } from "./approver-devices";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type ApproverDeviceRow, listApproverDevices, readSelf, revokeApproverDevice } from "@/lib/api";
import { deviceNeedsLook, devicePasses, shortID } from "@/lib/approval-model";
import {
  ATTESTATION_UNCHECKED,
  BY_PUSH,
  CAN_APPROVE,
  DEVICE_CHIP,
  DEVICES_EMPTY_BODY,
  DEVICES_EMPTY_TITLE,
  DEVICES_LEGEND,
  HARDWARE_KEY,
  KEY_HELP,
  MUST_CHECK,
  MUST_CHECK_LINE,
  NOT_ALLOWED,
  NOT_ATTESTED,
  REVOKE_DEVICE,
  SEEN_NEVER,
  SOFTWARE_BROWSER,
  SOFTWARE_KEY,
  SUBJECT_DEVICES,
  WAITING_TO_BE_ALLOWED,
  devicesTotal,
  groupDevices,
  hideDevices,
  matchWords,
  peopleWords,
  showDevices,
  shownWords,
  revokeBody,
  revokeTitle,
  revokedToast,
  selfPhoneLine,
} from "@/lib/approval-words";
import { notify } from "@/lib/notify";

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApproverDevices: vi.fn(),
  revokeApproverDevice: vi.fn(),
  readSelf: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const HOUR = 3600000;
const at = (ms: number) => new Date(Date.now() + ms).toISOString();

// The three devices are the eval shapes: alice's browser, her attested
// phone, and a phone whose owner the list answered by id alone.
const firefox: ApproverDeviceRow = {
  id: "apd_01a08b3d-de71-4c1b", user_id: "usr_01a0alice77f1", username: "alice",
  name: "Firefox on Windows", platform: "browser", key_security_level: "software",
  attestation: "none", enrolled_at: at(-96 * HOUR), last_seen: at(-3 * HOUR), push_routes: 0,
};
const pixel: ApproverDeviceRow = {
  id: "apd_01a09c4e-1f02-4d2a", user_id: "usr_01a0alice77f1", username: "alice",
  name: "Pixel 8", platform: "android", key_security_level: "strongbox",
  attestation: "play-integrity", enrolled_at: at(-72 * HOUR), last_seen: at(-2 * HOUR), push_routes: 1,
};
const iphone: ApproverDeviceRow = {
  id: "apd_01a0b71c-9a30-41ff", user_id: "usr_01a0bob4412c", username: "",
  name: "iPhone 15", platform: "ios", key_security_level: "software",
  attestation: "none", enrolled_at: at(-1 * HOUR), last_seen: null, push_routes: 0,
};
const rows = [firefox, pixel, iphone];

const mount = (addRequest = 0, onChanged = () => undefined) =>
  render(<TooltipProvider><DevicesTab addRequest={addRequest} onChanged={onChanged} /></TooltipProvider>);
const row = (name: string) => document.querySelector('[data-device="' + name + '"]') as HTMLElement;
const ask = () => screen.getByRole("alertdialog");

describe("the approver devices tab", () => {
  beforeEach(() => {
    vi.mocked(listApproverDevices).mockReset().mockResolvedValue(rows);
    vi.mocked(revokeApproverDevice).mockReset().mockResolvedValue({ status: "revoked" });
    vi.mocked(readSelf).mockReset().mockResolvedValue({ username: "alice", user_kind: "human", admin_grants: "full", enroll_channels: ["mobile"], sponsored: [] });
    vi.mocked(notify.ok).mockClear();
  });

  it("lists every device with its name, kind, identifier and person", async () => {
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    expect(within(row("Pixel 8")).getByText("Pixel 8")).toBeTruthy();
    expect(row("Pixel 8").querySelector("[data-device-kind]")?.textContent).toBe("phone · Android");
    expect(row("Firefox on Windows").querySelector("[data-device-kind]")?.textContent).toBe("browser");
    expect(row("iPhone 15").querySelector("[data-device-kind]")?.textContent).toBe("phone · iOS");
    // The kind is a fact, so a pill, never the toned chip of a state.
    const kind = row("iPhone 15").querySelector("[data-device-kind]") as HTMLElement;
    expect(kind.className).toContain("rounded-pill");
    expect(kind.hasAttribute("data-tone")).toBe(false);
    expect(within(row("Pixel 8")).getByText(shortID(pixel.id))).toBeTruthy();
    expect(within(row("Pixel 8")).getByText("alice")).toBeTruthy();
    // A row the server answered with no username still names its owner.
    expect(within(row("iPhone 15")).getByText(shortID(iphone.user_id))).toBeTruthy();
  });

  // The app pill says which app a phone runs, so an admin knows whom to ask
  // to update. A browser runs no app and gets none.
  const apps: { name: string; device: ApproverDeviceRow; want: string | null }[] = [
    { name: "a phone that reported its version and build", device: { ...pixel, app_version: "0.1.27", app_build: 29 }, want: "app 0.1.27 (29)" },
    { name: "a phone that reported nothing", device: iphone, want: "app not reported" },
    { name: "a phone that reported a build and no version", device: { ...iphone, app_build: 29 }, want: "app not reported" },
    { name: "a phone that reported a version and no build", device: { ...iphone, app_version: "0.1.27" }, want: "app not reported" },
    { name: "a browser", device: { ...firefox, app_version: "0.1.27", app_build: 29 }, want: null },
  ];
  it.each(apps)("shows the app of $name beside its kind", async ({ device, want }) => {
    vi.mocked(listApproverDevices).mockResolvedValue([device]);
    mount();
    await waitFor(() => expect(row(device.name)).toBeTruthy());
    const pill = row(device.name).querySelector("[data-device-app]") as HTMLElement | null;
    if (want === null) {
      expect(pill).toBe(null);
      return;
    }
    expect(pill?.textContent).toBe(want);
    // The app is a fact, so a borderless round pill beside the kind badge.
    expect(pill?.className).toContain("rounded-pill");
    expect(pill?.hasAttribute("data-tone")).toBe(false);
    expect(pill?.previousElementSibling?.hasAttribute("data-device-kind")).toBe(true);
  });

  // The Key cell keeps two facts apart. A plain chip says where the device
  // says its key lives, and on a phone a toned chip beside it says whether
  // the phone sent an attestation. A browser sends none, so it gets
  // no second chip, and its software key reads as normal.
  const enclave: ApproverDeviceRow = {
    id: "apd_01a0c2d8-77e1-4b90", user_id: "usr_01a0carol9d03", username: "carol",
    name: "iPhone 16", platform: "ios", key_security_level: "secure-enclave",
    attestation: "none", enrolled_at: at(-48 * HOUR), last_seen: at(-1 * HOUR), push_routes: 1,
  };
  type KeyRow = { name: string; device: ApproverDeviceRow; key: string; vouched: { text: string; tone: string; attr: string } | null; line: string | null };
  const keys: KeyRow[] = [
    { name: "a phone with a secure enclave and no attestation", device: enclave, key: HARDWARE_KEY, vouched: { text: NOT_ATTESTED, tone: "warn", attr: "no" }, line: null },
    { name: "a phone with StrongBox and Play Integrity", device: pixel, key: HARDWARE_KEY, vouched: { text: ATTESTATION_UNCHECKED, tone: "warn", attr: "unchecked" }, line: null },
    { name: "a phone with a software key and no attestation", device: iphone, key: SOFTWARE_KEY, vouched: { text: NOT_ATTESTED, tone: "warn", attr: "no" }, line: null },
    { name: "a browser with a software key", device: firefox, key: SOFTWARE_KEY, vouched: null, line: SOFTWARE_BROWSER },
    { name: "a phone with a hardware level and an empty attestation", device: { ...pixel, name: "Pixel 7", key_security_level: "tee", attestation: "" }, key: HARDWARE_KEY, vouched: { text: NOT_ATTESTED, tone: "warn", attr: "no" }, line: null },
    { name: "a phone that reported no level and App Attest", device: { ...iphone, name: "iPhone 14", key_security_level: "", attestation: "app-attest" }, key: SOFTWARE_KEY, vouched: { text: ATTESTATION_UNCHECKED, tone: "warn", attr: "unchecked" }, line: null },
    { name: "a phone with a software key and Play Integrity", device: { ...pixel, name: "Pixel 6", key_security_level: "software" }, key: SOFTWARE_KEY, vouched: { text: ATTESTATION_UNCHECKED, tone: "warn", attr: "unchecked" }, line: null },
    { name: "a browser that reported a hardware level", device: { ...firefox, name: "Edge on Windows", key_security_level: "tee" }, key: HARDWARE_KEY, vouched: null, line: null },
  ];
  it.each(keys)("says where $name keeps its key, and whether it sent an attestation", async ({ device, key, vouched, line }) => {
    vi.mocked(listApproverDevices).mockResolvedValue([device]);
    mount();
    await waitFor(() => expect(row(device.name)).toBeTruthy());
    const badge = row(device.name).querySelector("[data-key]") as HTMLElement;
    expect(badge.textContent).toBe(key);
    expect(badge.getAttribute("data-tone")).toBe("plain");
    const second = row(device.name).querySelector("[data-attested]") as HTMLElement | null;
    if (vouched === null) expect(second).toBe(null);
    else {
      expect(second?.textContent).toBe(vouched.text);
      expect(second?.getAttribute("data-tone")).toBe(vouched.tone);
      expect(second?.getAttribute("data-attested")).toBe(vouched.attr);
      // The two chips sit side by side on a line that wraps in the column,
      // and the words of the second chip wrap inside their own chip.
      expect(second?.previousElementSibling).toBe(badge);
      expect(badge.parentElement?.className).toContain("flex-wrap");
      expect(badge.parentElement?.className).not.toContain("flex-col");
      expect(second?.className).toContain("whitespace-normal");
      expect(second?.className).not.toContain("whitespace-nowrap");
    }
    if (line) expect(within(row(device.name)).getByText(line)).toBeTruthy();
    else expect(within(row(device.name)).queryByText(SOFTWARE_BROWSER)).toBe(null);
    // No sentence stands under a phone's software key.
    expect(within(row(device.name)).queryByText("the phone's own claim, not attested")).toBe(null);
  });

  // The Not attested filter takes a phone that sent no attestation,
  // whatever level the phone reported. A browser never counts.
  const unattested: { name: string; device: ApproverDeviceRow; want: boolean }[] = [
    { name: "a phone with a secure enclave and no attestation", device: enclave, want: true },
    { name: "a phone with StrongBox and Play Integrity", device: pixel, want: false },
    { name: "a phone with a software key and no attestation", device: iphone, want: true },
    { name: "a browser with a software key", device: firefox, want: false },
    { name: "a phone with a hardware level and an empty attestation", device: { ...pixel, key_security_level: "tee", attestation: "" }, want: true },
    { name: "a phone with a software key and Play Integrity", device: { ...pixel, key_security_level: "software" }, want: false },
    { name: "a browser with an empty attestation", device: { ...firefox, attestation: "" }, want: false },
  ];
  it.each(unattested)("counts $name as not attested: $want", ({ device, want }) => {
    expect(devicePasses(device, "unattested")).toBe(want);
  });

  it("counts an unattested phone as one to look at, and an attested one not", () => {
    // The enclave phone has a push route and was seen an hour ago, so only
    // the missing attestation can put it on the list.
    expect(deviceNeedsLook(enclave)).toBe(true);
    expect(deviceNeedsLook({ ...enclave, attestation: "app-attest" })).toBe(false);
  });

  it("explains the Key column behind its help icon in the agreed words", async () => {
    expect(KEY_HELP).toBe("Hardware or software is where the device says its signing key lives. Not attested means the phone sent no attestation. Straza does not check an attestation, so where the key lives is the phone's own word. A software key is normal for a browser.");
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: "Help: Key" }));
    expect((await screen.findAllByText(KEY_HELP)).length).toBeGreaterThan(0);
  });

  it("keeps a long address on one line in the Person column and shows it whole on hover", async () => {
    const address = "maximilian.oberhausen-lindqvist@platform-engineering.example.com";
    vi.mocked(listApproverDevices).mockResolvedValue([{ ...pixel, username: address }]);
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    const person = row("Pixel 8").querySelector("[data-person]") as HTMLElement;
    expect(person.textContent).toBe(address);
    expect(person.className).toContain("truncate");
    expect((row("Pixel 8").closest("table") as HTMLElement).querySelectorAll("col")[1].style.width).toBe("200px");
    await userEvent.hover(person);
    expect((await screen.findByRole("tooltip")).textContent).toBe(address);
  });

  // The name reads on its own line and the pills on the next, whatever the
  // name's length, so every row of the column has the same shape.
  const names: { name: string; device: ApproverDeviceRow }[] = [
    { name: "a phone with a short name", device: { ...iphone, name: "iPhone" } },
    { name: "a phone with a longer name", device: { ...pixel, name: "Pixel 4a" } },
    { name: "a browser with a long name", device: { ...firefox, name: "Firefox Developer Edition on the build laptop" } },
  ];
  it.each(names)("puts the name and the pills of $name on separate lines", async ({ device }) => {
    vi.mocked(listApproverDevices).mockResolvedValue([device]);
    mount();
    await waitFor(() => expect(row(device.name)).toBeTruthy());
    const name = row(device.name).querySelector("[data-device-name]") as HTMLElement;
    expect(name.textContent).toBe(device.name);
    const lines = name.parentElement as HTMLElement;
    expect(lines.className).toContain("flex-col");
    expect(lines.children.length).toBe(3);
    const [first, pills, id] = [...lines.children] as HTMLElement[];
    expect(first).toBe(name);
    expect(pills.className).toContain("flex-wrap");
    expect(pills.querySelector("[data-device-kind]")).toBeTruthy();
    expect(!!pills.querySelector("[data-device-app]")).toBe(device.platform !== "browser");
    expect(name.querySelector("[data-device-kind]")).toBe(null);
    expect(id.textContent).toBe(shortID(device.id));
  });

  it("marks the devices Straza cannot notify, and the one never seen", async () => {
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    expect(row("Pixel 8").querySelector("[data-notified]")?.textContent).toBe(BY_PUSH);
    const must = row("Firefox on Windows").querySelector("[data-notified]") as HTMLElement;
    expect(must.textContent).toBe(MUST_CHECK);
    expect(must.className).toContain("text-warn");
    expect(within(row("Firefox on Windows")).getByText(MUST_CHECK_LINE)).toBeTruthy();
    expect(row("iPhone 15").querySelector("[data-last-seen]")?.textContent).toBe(SEEN_NEVER);
  });

  it("says what would be here when no device is enrolled", async () => {
    vi.mocked(listApproverDevices).mockResolvedValue([]);
    mount();
    expect(await screen.findByText(DEVICES_EMPTY_TITLE)).toBeTruthy();
    expect(screen.getByText(DEVICES_EMPTY_BODY)).toBeTruthy();
  });

  it("keeps the legend behind the tab's help icon, off the page", async () => {
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    expect(screen.queryByText(DEVICES_LEGEND)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Help: Approver devices" }));
    expect((await screen.findAllByText(DEVICES_LEGEND)).length).toBeGreaterThan(0);
  });

  it("leads each row with its kind's tile and keeps the Notified column room with a floor", async () => {
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    expect(row("Pixel 8").querySelector("[data-kind-icon]")?.getAttribute("data-kind-icon")).toBe("phone");
    expect(row("Firefox on Windows").querySelector("[data-kind-icon]")?.getAttribute("data-kind-icon")).toBe("browser");
    expect((row("Pixel 8").closest("table") as HTMLElement).style.minWidth).toBe("1006px");
  });

  it("says what could not be read when the first read never arrives", async () => {
    vi.mocked(listApproverDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    mount();
    const block = await screen.findByRole("status");
    expect(block.textContent).toContain(SUBJECT_DEVICES + " could not be read because Straza did not answer.");
    expect(block.textContent).toContain("Check that it is running, then reload.");
  });

  it("keeps the rows on screen when a later read fails", async () => {
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: "Revoke Pixel 8" }));
    vi.mocked(listApproverDevices).mockRejectedValue(new ApiError("the database is unreachable", 500));
    await userEvent.click(within(ask()).getByRole("button", { name: REVOKE_DEVICE }));
    const block = await screen.findByRole("status");
    expect(block.textContent).toContain(SUBJECT_DEVICES + " could not be read: the database is unreachable.");
    expect(row("Pixel 8")).toBeTruthy();
  });

  it("asks with the device and the person named, and writes nothing until the verb", async () => {
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: "Revoke Firefox on Windows" }));
    expect(within(ask()).getByText(revokeTitle("Firefox on Windows"))).toBeTruthy();
    expect(ask().textContent).toContain(revokeBody("alice"));
    expect(ask().getAttribute("data-revoke-device")).toBe(firefox.id);
    expect(revokeApproverDevice).not.toHaveBeenCalled();
    await userEvent.click(within(ask()).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBe(null));
    expect(revokeApproverDevice).not.toHaveBeenCalled();
  });

  it("revokes through the dialog, says so, reads the list again and tells the page", async () => {
    const onChanged = vi.fn();
    mount(0, onChanged);
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: "Revoke Pixel 8" }));
    vi.mocked(listApproverDevices).mockResolvedValue([firefox, iphone]);
    await userEvent.click(within(ask()).getByRole("button", { name: REVOKE_DEVICE }));
    await waitFor(() => expect(revokeApproverDevice).toHaveBeenCalledWith(pixel.id));
    expect(notify.ok).toHaveBeenCalledWith(revokedToast("alice", "Pixel 8"));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBe(null));
    await waitFor(() => expect(row("Pixel 8")).toBe(null));
    expect(onChanged).toHaveBeenCalled();
  });

  it("quotes a refused revoke inside the dialog and keeps the button", async () => {
    vi.mocked(revokeApproverDevice).mockRejectedValue(new ApiError("no such approver device", 404));
    mount();
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: "Revoke Pixel 8" }));
    await userEvent.click(within(ask()).getByRole("button", { name: REVOKE_DEVICE }));
    const alert = await within(ask()).findByRole("alert");
    expect(alert.textContent).toBe(REVOKE_DEVICE + " refused: no such approver device. Fix what it names, then try again.");
    expect(within(ask()).getByRole("button", { name: REVOKE_DEVICE })).toBeTruthy();
    expect(notify.ok).not.toHaveBeenCalled();
  });

  it("opens the enrol sheet for the signed-in person's own phone when the head's counter moves, and not on its first value", async () => {
    const view = mount(0);
    await waitFor(() => expect(row("Pixel 8")).toBeTruthy());
    expect(screen.queryByRole("dialog")).toBe(null);
    expect(readSelf).not.toHaveBeenCalled();
    view.rerender(<TooltipProvider><DevicesTab addRequest={1} onChanged={() => undefined} /></TooltipProvider>);
    const sheet = await screen.findByRole("dialog");
    expect(sheet.getAttribute("data-enroll-sheet")).toBe("person");
    expect(await within(sheet).findByText(selfPhoneLine("alice"))).toBeTruthy();
  });

  // A fleet of sixty devices over six people: every third device has no
  // push route, every tenth phone sits on a software key, and the first
  // four have not been seen for forty days.
  const fleet = (): ApproverDeviceRow[] => Array.from({ length: 60 }, (_, i) => {
    const phone = i % 4 !== 0;
    return {
      id: "apd_" + String(i).padStart(4, "0"), user_id: "usr_" + (i % 6), username: ["alice", "bob", "carol", "dave", "erin", "frank"][i % 6],
      name: phone ? (i % 2 ? "Pixel 8" : "iPhone 15") : "Firefox on Windows", platform: phone ? (i % 2 ? "android" : "ios") : "browser",
      key_security_level: phone && i % 10 !== 5 ? "strongbox" : "software", attestation: phone && i % 10 !== 5 ? "play-integrity" : "none",
      enrolled_at: at(-(200 + i) * 24 * HOUR), last_seen: i < 4 ? at(-40 * 24 * HOUR) : at(-i * HOUR), push_routes: i % 3 === 0 ? 0 : 1,
    };
  });
  const chip = (f: string) => document.querySelector('[data-chip="' + f + '"]') as HTMLButtonElement;
  const count = () => (document.querySelector("[data-row-count]") as HTMLElement).textContent;

  it("counts the fleet on the strip and narrows the table by a chip", async () => {
    const rows = fleet();
    vi.mocked(listApproverDevices).mockResolvedValue(rows);
    mount();
    await waitFor(() => expect(document.querySelectorAll("[data-device]").length).toBe(50));
    expect(document.querySelector("[data-devices-total]")).toBe(null);
    expect(count()).toBe(devicesTotal(60));
    // One single choice: each option a label with its count, and no option
    // in a warning tone.
    const strip = screen.getByRole("group", { name: "Which devices to show" });
    expect(within(strip).getAllByRole("button").map((b) => b.textContent)).toEqual([
      "All 60", "Phones 45", "Browsers 15", "Must check 20", "Not attested, phone 6", "Quiet for 30 days 4",
    ]);
    expect(DEVICE_CHIP.unattested).toBe("Not attested, phone");
    expect(chip("all").getAttribute("aria-pressed")).toBe("true");
    expect(within(strip).getAllByRole("button").some((b) => b.className.includes("warn"))).toBe(false);
    expect(count()).toBe(matchWords(60, 60));
    await userEvent.click(chip("mustcheck"));
    expect(chip("mustcheck").getAttribute("aria-pressed")).toBe("true");
    expect(document.querySelectorAll("[data-device]").length).toBe(20);
    expect(count()).toBe(matchWords(20, 60));
    expect([...document.querySelectorAll("[data-notified]")].every((el) => el.textContent === MUST_CHECK)).toBe(true);
    // The Not attested chip leaves the six phones that sent no attestation.
    await userEvent.click(chip("unattested"));
    expect(document.querySelectorAll("[data-device]").length).toBe(6);
    expect([...document.querySelectorAll("[data-attested]")].map((el) => el.getAttribute("data-attested"))).toEqual(Array(6).fill("no"));
  });

  // Typing into a list of fifty ran out of vitest's 5 s under make ui-test's
  // full load and passes alone well inside it, so it carries its own budget.
  it("finds a person or a device as you type", async () => {
    vi.mocked(listApproverDevices).mockResolvedValue(fleet());
    mount();
    await waitFor(() => expect(document.querySelectorAll("[data-device]").length).toBe(50));
    await userEvent.type(screen.getByRole("textbox", { name: "Find a person or a device" }), "carol");
    expect(document.querySelectorAll("[data-device]").length).toBe(10);
    expect(count()).toBe(matchWords(10, 60));
    await userEvent.clear(screen.getByRole("textbox", { name: "Find a person or a device" }));
    await userEvent.type(screen.getByRole("textbox", { name: "Find a person or a device" }), "firefox");
    expect(document.querySelectorAll("[data-device]").length).toBe(15);
  }, 30000);

  it("shows fifty at a time, newest contact first, with Load more", async () => {
    vi.mocked(listApproverDevices).mockResolvedValue(fleet());
    mount();
    await waitFor(() => expect(document.querySelectorAll("[data-device]").length).toBe(50));
    expect((document.querySelector("[data-shown]") as HTMLElement).textContent).toBe(shownWords(50, 60));
    // The four stale devices were seen forty days ago, so they read last;
    // the fifth device, a browser seen four hours ago, reads first.
    const names = [...document.querySelectorAll("[data-device]")].map((el) => el.getAttribute("data-device"));
    expect(names[0]).toBe("Firefox on Windows");
    expect(names.slice(-4).every((n) => n === "Firefox on Windows" || n === "Pixel 8" || n === "iPhone 15")).toBe(true);
    await userEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(document.querySelectorAll("[data-device]").length).toBe(60);
    expect(screen.queryByRole("button", { name: "Load more" })).toBe(null);
  });

  it("groups the fleet by person, folded, with how many to look at, and opens one", async () => {
    vi.mocked(listApproverDevices).mockResolvedValue(fleet());
    mount();
    await waitFor(() => expect(document.querySelectorAll("[data-device]").length).toBe(50));
    await userEvent.click(screen.getByRole("switch", { name: "Group by person" }));
    expect(count()).toBe(peopleWords(6, 60));
    expect(document.querySelectorAll("[data-device]").length).toBe(0);
    const alice = screen.getByRole("button", { name: showDevices("alice") });
    // Every sixth device is alice's, and every one of those is a multiple of
    // three, so all ten lack a push route.
    expect(alice.textContent).toContain(groupDevices(10, 10));
    await userEvent.click(alice);
    expect(screen.getByRole("button", { name: hideDevices("alice") })).toBeTruthy();
    expect(document.querySelectorAll("[data-device]").length).toBe(10);
  });
});

describe("a new device that waits or was not allowed", () => {
  const MIN = 60000;
  const phone = (id: string, name: string, extra: Partial<ApproverDeviceRow> = {}): ApproverDeviceRow => ({
    id, user_id: "usr_lena", username: "lena", name, platform: "ios", key_security_level: "secure-enclave", attestation: "none",
    enrolled_at: at(-24 * HOUR), last_seen: at(-HOUR), push_routes: 1, state: "allowed", can_confirm: false, ...extra,
  });
  const lenas = phone("apd_lena_iphone", "Lena's iPhone", { can_confirm: true });
  const fresh = { enrolled_at: at(-3 * MIN), last_seen: null, push_routes: 0, platform: "android" };
  const waiting = phone("apd_lena_pixel", "Pixel 8", { ...fresh, state: "pending", pending_until: at(12 * MIN) });
  const ended = phone("apd_lena_edge", "Edge on Windows", { ...fresh, platform: "browser", state: "ended", pending_until: "2026-12-22T09:46:00Z" });
  const laptop = phone("apd_lena_chrome", "Chrome on Windows", { platform: "browser" });

  const show = async (list: ApproverDeviceRow[]) => {
    vi.mocked(listApproverDevices).mockReset().mockResolvedValue(list);
    vi.mocked(revokeApproverDevice).mockReset().mockResolvedValue({ status: "revoked" });
    mount();
    await waitFor(() => expect(row(list[0].name)).toBeTruthy());
  };
  const chipOf = (name: string) => row(name).querySelector("[data-device-state]");
  const askFor = async (name: string) => {
    await userEvent.click(within(row(name)).getByRole("button", { name: "Revoke " + name }));
    return ask();
  };

  it("marks the device that waits with the time left, and the one that was not allowed with when the place frees", async () => {
    await show([waiting, ended, lenas]);
    expect([chipOf("Pixel 8")?.textContent, chipOf("Pixel 8")?.getAttribute("data-tone")]).toEqual([WAITING_TO_BE_ALLOWED, "warn"]);
    expect(within(row("Pixel 8")).getByText("12 min left")).toBeTruthy();
    expect(row("Pixel 8").querySelector("[data-last-seen]")?.textContent).toBe(SEEN_NEVER);
    expect([chipOf("Edge on Windows")?.textContent, chipOf("Edge on Windows")?.getAttribute("data-tone")]).toEqual([NOT_ALLOWED, "danger"]);
    expect(within(row("Edge on Windows")).getByText("Free again at 09:46 UTC")).toBeTruthy();
    expect(within(row("Edge on Windows")).queryByText(/min left/)).toBe(null);
    // A device that may approve is the normal row, with no chip of its own.
    expect(chipOf("Lena's iPhone")).toBe(null);
    expect(screen.queryByText(CAN_APPROVE)).toBe(null);
  });

  it("does not ask to check a device that approves nothing for its notifications", async () => {
    await show([waiting, ended, lenas]);
    expect(within(row("Pixel 8")).queryByText(MUST_CHECK)).toBe(null);
    expect(within(row("Edge on Windows")).queryByText(MUST_CHECK)).toBe(null);
    expect(devicePasses(waiting, "mustcheck")).toBe(false);
    expect(devicePasses(ended, "mustcheck")).toBe(false);
    expect(devicePasses({ ...lenas, push_routes: 0 }, "mustcheck")).toBe(true);
  });

  it.each([["one that waits", waiting], ["one that was not allowed", ended]])("revokes %s, which frees the place", async (_what, device) => {
    await show([device, lenas]);
    await userEvent.click(within(await askFor(device.name)).getByRole("button", { name: REVOKE_DEVICE }));
    await waitFor(() => expect(revokeApproverDevice).toHaveBeenCalledWith(device.id));
  });

  // A device that waits or was not allowed never approved, so its revoke says
  // that its person can set up a new one.
  it.each([
    ["a device that waits", waiting, "It can then no longer be allowed, and lena can set up a new device.", "Revoked. Pixel 8 can no longer be allowed."],
    ["a device that was not allowed", ended, "This device cannot approve. Once it is revoked, lena can set up a new device at once.", "Revoked. lena can set up a new device."],
    ["a device that approves", lenas, revokeBody("lena"), revokedToast("lena", "Lena's iPhone")],
  ])("says on the revoke of %s what it does, and says so when it did", async (_what, device, body, toast) => {
    await show([device, laptop]);
    vi.mocked(notify.ok).mockClear();
    const dialog = await askFor(device.name);
    expect(dialog.querySelector("[data-slot=alert-dialog-description]")?.firstChild?.textContent).toBe(body);
    await userEvent.click(within(dialog).getByRole("button", { name: REVOKE_DEVICE }));
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith(toast));
  });

  it.each<[string, Partial<ApproverDeviceRow>, string, string]>([
    ["allowed", { state: "allowed", pending_until: undefined }, revokeBody("lena"), revokedToast("lena", "Pixel 8")],
    ["denied", { state: "ended" }, "This device cannot approve. Once it is revoked, lena can set up a new device at once.", "Revoked. lena can set up a new device."],
  ])("follows a device that is %s while the dialog is open", async (_what, then, body, toast) => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      await show([waiting, lenas]);
      vi.mocked(notify.ok).mockClear();
      const dialog = await askFor("Pixel 8");
      expect(dialog.textContent).toContain("It can then no longer be allowed");
      vi.mocked(listApproverDevices).mockResolvedValue([{ ...waiting, ...then }, lenas]);
      await act(async () => { await vi.advanceTimersByTimeAsync(60000); });
      expect(dialog.textContent).toContain(body);
      await userEvent.click(within(dialog).getByRole("button", { name: REVOKE_DEVICE }));
      await waitFor(() => expect(notify.ok).toHaveBeenCalledWith(toast));
    } finally {
      vi.useRealTimers();
    }
  });

  // The person's next device pairs without being allowed when no phone is
  // left that can confirm it, so a line under the revoke of a phone says so.
  const NO_PHONE = "lena has no other phone, so the next device lena pairs approves at once, without being allowed.";
  const NO_APP = "No other phone of lena runs an app that can confirm a device, so the next device lena pairs approves at once, without being allowed.";
  const work = phone("apd_lena_work", "Work phone", { can_confirm: true });
  const oldWork = { ...work, can_confirm: false };
  const cases: [string, ApproverDeviceRow[], string, string | null][] = [
    ["the person's only phone", [lenas], "Lena's iPhone", NO_PHONE],
    ["the last phone beside a browser", [lenas, laptop], "Lena's iPhone", NO_PHONE],
    ["the last phone beside one that only waits", [lenas, waiting], "Lena's iPhone", NO_PHONE],
    ["the last phone beside another person's", [lenas, { ...pixel, can_confirm: true }], "Lena's iPhone", NO_PHONE],
    ["a phone beside one that can confirm a device", [lenas, work], "Lena's iPhone", null],
    ["a phone beside one with an older app", [lenas, oldWork], "Lena's iPhone", NO_APP],
    ["a phone beside one an older strazad lists", [lenas, { ...work, can_confirm: undefined }], "Lena's iPhone", NO_APP],
    ["a phone beside one with an older app and one that can confirm", [lenas, oldWork, phone("apd_lena_tab", "Galaxy Tab", { can_confirm: true })], "Lena's iPhone", null],
    ["a phone beside one with an older app and another person's", [lenas, oldWork, { ...pixel, can_confirm: true }], "Lena's iPhone", NO_APP],
    ["the phone with the older app beside one that can confirm", [lenas, oldWork], "Work phone", null],
    ["a browser", [lenas, laptop], "Chrome on Windows", null],
    ["a phone that waits", [waiting, lenas], "Pixel 8", null],
  ];
  it.each(cases)("says on the revoke of %s whether the next device pairs at once", async (_what, list, name, said) => {
    await show(list);
    const dialog = await askFor(name);
    expect(dialog.querySelector("[data-last-phone]")?.textContent ?? null).toBe(said);
  });
});
