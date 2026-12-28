import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { EnrollSheet } from "./approver-enroll-sheet";
import { ApiError, type EnrollTokenAnswer, type SelfAnswer, type SelfDevice, readSelf, selfDevices, selfEnrollToken } from "@/lib/api";
import {
  CAN_APPROVE,
  CLOSE,
  CODE_SPENT,
  COPIED,
  CREATE_ANOTHER,
  CREATE_QR,
  ENROLL_TEXT_TITLE,
  FOR_OTHERS_LINE,
  FOR_OTHERS_TITLE,
  MINT_VERB,
  NOT_YOURS_ASK_ADMIN,
  NOTHING_PAIRED,
  NO_ENROLL_ROLE,
  PAIRED_TITLE,
  PINNED,
  PLAINTEXT,
  PUBLIC_CA,
  PUBLIC_CA_LINE,
  QR_LABEL,
  QR_TOO_BIG,
  SERVERS_NONE,
  SUBJECT_SELF,
  TRANSPORT_UNKNOWN,
  TRANSPORT_UNKNOWN_LINE,
  WAITING_TO_BE_ALLOWED,
  approvesAtOnce,
  codeLeft,
  plaintextLine,
  selfPhoneLine,
} from "@/lib/approval-words";
import { copyText } from "@/lib/clipboard";
import { readFailed } from "@/lib/say";

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  readSelf: vi.fn(),
  selfDevices: vi.fn(),
  selfEnrollToken: vi.fn(),
}));
vi.mock("@/lib/clipboard", () => ({ copyText: vi.fn() }));

// alice is the signed-in administrator as GET /v1/self answers her.
const alice: SelfAnswer = { username: "alice", user_kind: "human", admin_grants: "full", enroll_channels: ["browser", "mobile"], sponsored: [] };

const TOKEN = "set_01a0b3f2c9d84e7fa6b1c0d2e3f4a5b6c7d8e9f0";
const PIN = "sha256/VRUrVgq7BM3bUMfYKk+3vSIluBrMOq+Dr8fdS6hNn0Y=";
const payload = (servers: string[], pin?: string) =>
  JSON.stringify({ v: 1, servers, token: TOKEN, ...(pin ? { pin } : {}), project: { id: "eval", name: "Straza eval" } });

// answer is the mint envelope; the pinned https case is what eval answers
// once the approver address is set.
const answer = (extra: Partial<EnrollTokenAnswer> = {}): EnrollTokenAnswer => ({
  enroll_token: TOKEN,
  expires_in: 600,
  user: { id: "usr_alice", username: "alice" },
  servers: ["https://straza.eval:8443"],
  tls_spki_pin: PIN,
  qr_payload: payload(["https://straza.eval:8443"], PIN),
  ...extra,
});

const mount = (onMinted?: () => void) => render(<EnrollSheet open onOpenChange={() => undefined} onMinted={onMinted} />);
const create = () => screen.getByRole("button", { name: CREATE_QR }) as HTMLButtonElement;
const box = (sel: string) => document.querySelector(sel) as HTMLElement;
const SELF_SERVICE = window.location.origin + "/self-service/";

beforeEach(() => { vi.mocked(selfDevices).mockReset().mockResolvedValue({ devices: [] }); });

async function mintFor(typist: ReturnType<typeof userEvent.setup>) {
  await waitFor(() => expect(create().disabled).toBe(false));
  await typist.click(create());
  await screen.findByRole("img", { name: QR_LABEL });
}

describe("the console's Add a phone sheet", () => {
  beforeEach(() => {
    vi.mocked(readSelf).mockReset().mockResolvedValue(alice);
    vi.mocked(selfEnrollToken).mockReset().mockResolvedValue(answer());
    vi.mocked(copyText).mockClear();
  });
  afterEach(() => vi.useRealTimers());

  it("is for the signed-in person's own phone and never asks for a person", async () => {
    mount();
    expect(await screen.findByText(selfPhoneLine("alice"))).toBeTruthy();
    expect(readSelf).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("combobox")).toBe(null);
    expect(box("[data-self-phone]").getAttribute("data-self-phone")).toBe("alice");
    expect(create().disabled).toBe(false);
    expect(selfEnrollToken).not.toHaveBeenCalled();
  });

  it("says how someone else gets a phone, with the self-service address to copy", async () => {
    const typist = userEvent.setup();
    mount();
    await screen.findByText(selfPhoneLine("alice"));
    expect(screen.getByText(FOR_OTHERS_TITLE)).toBeTruthy();
    expect(screen.getByText(FOR_OTHERS_LINE)).toBeTruthy();
    expect(box("[data-self-service]").textContent).toBe(SELF_SERVICE);
    await typist.click(screen.getByRole("button", { name: /Copy/ }));
    expect(copyText).toHaveBeenCalledWith(SELF_SERVICE, COPIED);
  });

  it("says the account holds no phone role and keeps the button shut", async () => {
    vi.mocked(readSelf).mockResolvedValue({ ...alice, username: "dana", enroll_channels: ["browser"] });
    mount();
    expect(await screen.findByText(NO_ENROLL_ROLE)).toBeTruthy();
    expect(screen.queryByText(selfPhoneLine("dana"))).toBe(null);
    expect(screen.getByText(FOR_OTHERS_LINE)).toBeTruthy();
    expect(create().disabled).toBe(true);
    expect(selfEnrollToken).not.toHaveBeenCalled();
  });

  it("says what could not be read when the self read fails, and keeps the button shut", async () => {
    const err = new ApiError("unreachable", 0, true);
    vi.mocked(readSelf).mockRejectedValue(err);
    mount();
    const block = await screen.findByRole("status");
    expect(block.textContent).toContain(readFailed(SUBJECT_SELF, err));
    expect(create().disabled).toBe(true);
  });

  it("mints the person's own phone on the self route and draws the server's own payload", async () => {
    const minted = vi.fn();
    const typist = userEvent.setup();
    mount(minted);
    await mintFor(typist);
    expect(selfEnrollToken).toHaveBeenCalledWith("mobile");
    const svg = screen.getByRole("img", { name: QR_LABEL });
    expect(svg.getAttribute("data-qr-source")).toBe(answer().qr_payload);
    expect(box("[data-enroll-token]").textContent).toBe(TOKEN);
    expect(minted).toHaveBeenCalled();
  });

  it("lists the servers the phone tries, in the order the server gave them", async () => {
    const servers = ["https://straza.eval:8443", "https://10.1.0.9:8443"];
    vi.mocked(selfEnrollToken).mockResolvedValue(answer({ servers, qr_payload: payload(servers, PIN) }));
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    expect([...box("[data-servers]").querySelectorAll("li")].map((li) => li.textContent)).toEqual(servers);
  });

  it("falls back to the enrolment envelope when the server sent no payload", async () => {
    const servers = ["https://straza.eval:8443"];
    vi.mocked(selfEnrollToken).mockResolvedValue(answer({ servers, qr_payload: undefined, tls_spki_pin: undefined }));
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    expect(screen.getByRole("img", { name: QR_LABEL }).getAttribute("data-qr-source"))
      .toBe(JSON.stringify({ v: 1, servers, token: TOKEN }));
  });

  const postures: [string, Partial<EnrollTokenAnswer>, string, string][] = [
    ["a pin from strazad itself", {}, PINNED, PIN],
    ["plain HTTP", { servers: ["http://10.1.0.9:8443"], tls_spki_pin: undefined }, PLAINTEXT, plaintextLine(["http://10.1.0.9:8443"])],
    ["https behind an ingress", { servers: ["https://approve.example.com"], tls_spki_pin: undefined }, PUBLIC_CA, PUBLIC_CA_LINE],
    ["no address at all", { servers: [], tls_spki_pin: undefined }, TRANSPORT_UNKNOWN, TRANSPORT_UNKNOWN_LINE],
  ];
  it.each(postures)("says how the phone will trust %s", async (_case, extra, word, line) => {
    vi.mocked(selfEnrollToken).mockResolvedValue(answer(extra));
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    expect(screen.getByText(word)).toBeTruthy();
    if (word === PINNED) expect(box("[data-pin]").textContent).toBe(line);
    else expect(box("[data-trust-line]").textContent).toBe(line);
    if (word === TRANSPORT_UNKNOWN) expect(screen.getByText(SERVERS_NONE)).toBeTruthy();
  });

  it("quotes a refused mint inside the sheet and keeps the button", async () => {
    const sentence = "strazad found no network address to advertise, so this QR would name https://127.0.0.1:8443, a loopback address a phone cannot dial. Set server.approverTLS.publicUrl (env STRAZA_APPROVER_TLS_PUBLIC_URL) to the https URL the phone should dial, restart strazad, and mint again";
    vi.mocked(selfEnrollToken).mockRejectedValue(new ApiError(sentence, 409));
    const typist = userEvent.setup();
    mount();
    await waitFor(() => expect(create().disabled).toBe(false));
    await typist.click(create());
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(MINT_VERB + " refused: " + sentence + ". Fix what it names, then try again.");
    expect(create()).toBeTruthy();
    expect(screen.queryByRole("img", { name: QR_LABEL })).toBe(null);
  });

  it("copies the one-time code and starts over on the first view", async () => {
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    await typist.click(screen.getByRole("button", { name: /Copy/ }));
    expect(copyText).toHaveBeenCalledWith(TOKEN, COPIED);
    await typist.click(screen.getByRole("button", { name: CREATE_ANOTHER }));
    expect(box("[data-enroll-sheet]").getAttribute("data-enroll-sheet")).toBe("person");
    expect(screen.getByText(selfPhoneLine("alice"))).toBeTruthy();
    expect(create().disabled).toBe(false);
  });

  // A long server list makes a text past the largest QR code, and the real
  // encoder refuses it.
  it("hands over the enrollment text when the code is too large to draw", async () => {
    const big = payload(Array.from({ length: 120 }, (_, i) => "https://approver-" + i + ".straza.example.com:8443"), PIN);
    vi.mocked(selfEnrollToken).mockResolvedValue(answer({ qr_payload: big }));
    const typist = userEvent.setup();
    mount();
    await waitFor(() => expect(create().disabled).toBe(false));
    await typist.click(create());
    expect(await screen.findByText(QR_TOO_BIG)).toBeTruthy();
    expect(screen.queryByRole("img", { name: QR_LABEL })).toBe(null);
    expect(screen.getByText(ENROLL_TEXT_TITLE)).toBeTruthy();
    expect(box("[data-enroll-text]").textContent).toBe(big);
    const copies = screen.getAllByRole("button", { name: /Copy/ });
    await typist.click(copies[copies.length - 1]);
    expect(copyText).toHaveBeenCalledWith(big, COPIED);
  });

  it("shows no enrollment text when the code is drawn", async () => {
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    expect(document.querySelector("[data-enroll-text]")).toBe(null);
    expect(screen.queryByText(ENROLL_TEXT_TITLE)).toBe(null);
  });

  // The clock is read from Date.now(), so only the clock is faked here: the
  // interval stays real and ticks once against the moved time.
  it("counts the code down from the life the server gave it, and says when it expired", async () => {
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    const left = () => box("[data-code-left]").textContent;
    expect(left()).toBe(codeLeft(600));
    const minted = Date.now();
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(minted + 60000);
    await waitFor(() => expect(left()).toBe(codeLeft(540)), { timeout: 3000 });
    vi.setSystemTime(minted + 600000);
    await waitFor(() => expect(left()).toBe(CODE_SPENT), { timeout: 3000 });
  });
});

describe("Add a phone on the self-service page", () => {
  beforeEach(() => {
    vi.mocked(readSelf).mockReset();
    vi.mocked(selfEnrollToken).mockReset();
  });

  it("mints through the page's own lane, reads nothing itself and says nothing of someone else", async () => {
    const answer = { enroll_token: "set_self_1", expires_in: 600, user: { id: "u-alice", username: "alice" }, servers: ["https://straza.example:8443"], qr_payload: '{"v":1}' };
    const mint = vi.fn(async () => answer);
    render(<EnrollSheet open onOpenChange={() => {}} self={{ username: "alice", mint }} />);
    expect(document.querySelector("[data-self-phone]")?.getAttribute("data-self-phone")).toBe("alice");
    expect(screen.queryByText(FOR_OTHERS_TITLE)).toBe(null);
    expect(readSelf).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole("button", { name: "Create QR code" }));
    await screen.findByText("set_self_1");
    expect(mint).toHaveBeenCalledTimes(1);
    expect(selfEnrollToken).not.toHaveBeenCalled();
    // The addresses and the transport are the operator's to fix, so the
    // self-service page shows neither.
    expect(document.querySelector("[data-servers]")).toBe(null);
    expect(document.querySelector("[data-trust-line]")).toBe(null);
  });
});

describe("Add a phone when the page is open on a phone", () => {
  const PASTE = "Paste this text in the approver app.";
  const self = { username: "alice", mint: async () => answer() };
  // phone answers the media queries a phone answers: a coarse pointer and a
  // window under the sm breakpoint.
  const phone = (on: boolean) => vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
    matches: on && query.includes("pointer: coarse"), media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  }) as MediaQueryList);

  beforeEach(() => {
    vi.mocked(readSelf).mockReset().mockResolvedValue(alice);
    vi.mocked(selfEnrollToken).mockReset().mockResolvedValue(answer());
    vi.mocked(copyText).mockClear();
  });
  afterEach(() => vi.mocked(window.matchMedia).mockRestore());

  it("draws the QR code on a wide screen", async () => {
    phone(false);
    render(<EnrollSheet open onOpenChange={() => {}} self={self} phonePaste={PASTE} />);
    await userEvent.click(screen.getByRole("button", { name: CREATE_QR }));
    expect(await screen.findByRole("img", { name: QR_LABEL })).toBeTruthy();
    expect(document.querySelector("[data-phone-paste]")).toBe(null);
  });

  it("hands over the text to paste in place of the QR code on a phone", async () => {
    phone(true);
    const typist = userEvent.setup();
    render(<EnrollSheet open onOpenChange={() => {}} self={self} phonePaste={PASTE} />);
    await typist.click(screen.getByRole("button", { name: CREATE_QR }));
    expect((await waitFor(() => box("[data-phone-paste]"))).textContent).toBe(PASTE);
    expect(screen.queryByRole("img", { name: QR_LABEL })).toBe(null);
    expect(document.querySelector("[data-qr-box]")).toBe(null);
    expect(box("[data-enroll-text]").textContent).toBe(answer().qr_payload);
    await typist.click(screen.getByRole("button", { name: /Copy/ }));
    expect(copyText).toHaveBeenCalledWith(answer().qr_payload, COPIED);
    // The self-service page shows no addresses and no transport.
    expect(document.querySelector("[data-servers]")).toBe(null);
  });

  it("keeps the QR code on a phone for the console, which names no sentence", async () => {
    phone(true);
    const typist = userEvent.setup();
    mount();
    await mintFor(typist);
    expect(document.querySelector("[data-phone-paste]")).toBe(null);
  });
});

// The devices of lena as GET /v1/self/devices answers them.
const inMinutes = (n: number) => new Date(Date.now() + n * 60000).toISOString();
const dev = (id: string, name: string, platform: string, extra: Partial<SelfDevice> = {}): SelfDevice =>
  ({ id, name, platform, key_security_level: "software", created_at: inMinutes(0), notifies: false, state: "allowed", can_confirm: false, ...extra });
const iphone = dev("apd_iphone", "iPhone 17", "ios", { can_confirm: true });
const tablet = dev("apd_tablet", "Galaxy Tab", "android", { can_confirm: true });
// An older app cannot confirm a device, and an older strazad says nothing of
// it.
const oldApp: SelfDevice = { ...iphone, can_confirm: false };
const unsaid: SelfDevice = { ...iphone, can_confirm: undefined };
const chrome = dev("apd_chrome", "Chrome on Windows", "browser");
const pixel = dev("apd_pixel", "Pixel 8", "android");
const waits = (d: SelfDevice): SelfDevice => ({ ...d, state: "pending", pending_until: inMinutes(14) });

describe("what paired with the code", () => {
  const lena = { username: "lena", mint: async () => answer({ user: { id: "usr_lena", username: "lena" } }) };
  const lists = (devices: SelfDevice[]) => vi.mocked(selfDevices).mockResolvedValue({ devices });
  // poll lets the sheet's next read of the devices, 3 seconds later, land.
  const poll = (ms = 3000) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const paired = () => document.querySelector('[data-section="' + PAIRED_TITLE + '"]') as HTMLElement;
  const row = (id: string) => document.querySelector('[data-paired="' + id + '"]') as HTMLElement | null;
  const open = async (before: SelfDevice[]) => {
    lists(before);
    render(<EnrollSheet open onOpenChange={() => {}} self={lena} />);
    await userEvent.click(create());
    await screen.findByText(NOTHING_PAIRED);
  };

  beforeEach(() => { vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] }); });
  afterEach(() => vi.useRealTimers());

  it("says Nothing yet and never names a device the person had before the code", async () => {
    await open([iphone, chrome]);
    await poll();
    expect(within(paired()).getByText(NOTHING_PAIRED)).toBeTruthy();
    expect(row("apd_iphone")).toBeNull();
    expect(row("apd_chrome")).toBeNull();
  });

  it("names a device that waits, how long, and the phone that allows it, and offers no Remove", async () => {
    await open([iphone, chrome]);
    lists([waits(pixel), iphone, chrome]);
    await poll();
    const el = row("apd_pixel")!;
    expect(within(el).getByText("Pixel 8")).toBeTruthy();
    expect(within(el).getByText("phone · Android")).toBeTruthy();
    expect(within(el).getByText(WAITING_TO_BE_ALLOWED).getAttribute("data-tone")).toBe("warn");
    expect(within(el).getByText("14 min left")).toBeTruthy();
    expect(within(el).getByText("Allow it in the Straza app on iPhone 17. Not yours? Deny it there.")).toBeTruthy();
    expect(within(paired()).queryByRole("button")).toBeNull();
    expect(within(paired()).queryByText(NOTHING_PAIRED)).toBeNull();
  });

  it.each<[string, SelfDevice[], string]>([
    ["names no single phone when several can answer", [iphone, tablet], "one of your phones"],
    ["names the one phone whose app can confirm a device", [{ ...tablet, can_confirm: false }, iphone, chrome], "iPhone 17"],
    ["names no phone that nobody said can confirm", [unsaid], "one of your phones"],
  ])("%s", async (_what, before, where) => {
    await open(before);
    lists([waits(pixel), ...before]);
    await poll();
    expect(within(row("apd_pixel")!).getByText("Allow it in the Straza app on " + where + ". Not yours? Deny it there.")).toBeTruthy();
  });

  it("turns to Can approve once the phone allowed it, and never says that it approved at once", async () => {
    await open([iphone]);
    lists([waits(pixel), iphone]);
    await poll();
    lists([pixel, iphone]);
    await poll();
    const el = row("apd_pixel")!;
    expect(within(el).getByText(CAN_APPROVE).getAttribute("data-tone")).toBe("ok");
    expect(within(el).getByText(NOT_YOURS_ASK_ADMIN)).toBeTruthy();
    expect(within(el).queryByText(/min left/)).toBeNull();
    expect(screen.queryByText(approvesAtOnce("lena"))).toBeNull();
  });

  it("drops a device that was denied", async () => {
    await open([iphone]);
    lists([waits(pixel), iphone]);
    await poll();
    lists([iphone]);
    await poll();
    expect(row("apd_pixel")).toBeNull();
    expect(within(paired()).getByText(NOTHING_PAIRED)).toBeTruthy();
  });

  it.each<[string, SelfDevice[], SelfDevice, boolean]>([
    ["the person's other phone has an older app", [oldApp], pixel, true],
    ["the other phone has an older app and the new one can confirm", [oldApp], { ...pixel, can_confirm: true }, true],
    ["an older strazad says of no phone whether it can confirm", [unsaid], pixel, true],
    ["the other phone can confirm, so it allowed this one", [iphone], pixel, false],
    ["one of the person's other phones can confirm", [oldApp, tablet], pixel, false],
    ["it is the person's first phone", [], pixel, false],
    ["the person has only a browser beside it", [chrome], pixel, false],
    ["the new device is a browser", [oldApp], dev("apd_new", "Edge on Windows", "browser"), false],
  ])("says that a new phone approves at once only when nobody could confirm it: %s", async (_what, before, fresh, said) => {
    await open(before);
    lists([fresh, ...before]);
    await poll();
    expect(within(row(fresh.id)!).getByText(CAN_APPROVE)).toBeTruthy();
    expect(!!within(paired()).queryByText("This phone approves at once, because no other phone of lena runs an app that can confirm a device yet.")).toBe(said);
  });

  // A page that slept did not see whether the device waited, so it claims
  // nothing about it.
  it("does not say that a phone approves at once when the reads had a gap", async () => {
    await open([oldApp]);
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    await poll(12000);
    lists([pixel, oldApp]);
    await poll();
    expect(within(row("apd_pixel")!).getByText(CAN_APPROVE)).toBeTruthy();
    expect(screen.queryByText(approvesAtOnce("lena"))).toBeNull();
  });

  it("keeps the last devices on screen while a read fails", async () => {
    await open([iphone]);
    lists([waits(pixel), iphone]);
    await poll();
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    await poll();
    expect(row("apd_pixel")).not.toBeNull();
  });

  it("says nothing of paired devices before a read answered", async () => {
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("database is down", 500));
    render(<EnrollSheet open onOpenChange={() => {}} self={lena} />);
    await userEvent.click(create());
    await screen.findByText(TOKEN);
    await poll();
    expect(paired()).toBeNull();
    // The first list that arrives is what the person had, as far as the
    // sheet can tell.
    lists([iphone]);
    await poll();
    expect(within(paired()).getByText(NOTHING_PAIRED)).toBeTruthy();
  });

  it("goes on for 15 minutes after the code expired, then stops asking", async () => {
    await open([iphone]);
    await poll(24 * 60000);
    lists([waits(pixel), iphone]);
    await poll();
    expect(row("apd_pixel")).not.toBeNull();
    await poll(2 * 60000);
    const asked = vi.mocked(selfDevices).mock.calls.length;
    await poll(60000);
    expect(vi.mocked(selfDevices).mock.calls.length).toBe(asked);
  });

  it("shows the section in the console's sheet too", async () => {
    vi.mocked(readSelf).mockReset().mockResolvedValue(alice);
    vi.mocked(selfEnrollToken).mockReset().mockResolvedValue(answer());
    lists([iphone]);
    mount();
    await waitFor(() => expect(create().disabled).toBe(false));
    await userEvent.click(create());
    await screen.findByText(NOTHING_PAIRED);
    lists([waits(pixel), iphone]);
    await poll();
    expect(row("apd_pixel")).not.toBeNull();
  });
});

describe("a code refused because another device waits", () => {
  const SAID = "Straza did not make a code, because another device already waits to be allowed. If that device is not in your hand, deny it in the Straza app on your phone. You can make a new code after 2026-12-22 09:46:00 UTC.";
  const UNTIL = "2026-12-22T09:46:00Z";
  const refusing = { username: "lena", mint: async () => { throw new ApiError(SAID, 409, false, 0, { error: SAID, code: "device_waiting", wait_until: UNTIL }); } };
  const held = () => document.querySelector("[data-place-held]") as HTMLElement | null;
  const press = async (onOpenChange = () => {}) => {
    render(<EnrollSheet open onOpenChange={onOpenChange} self={refusing} />);
    await userEvent.click(create());
  };

  it("names the device that waits and when the place frees, with Close alone", async () => {
    const closed = vi.fn();
    vi.mocked(selfDevices).mockResolvedValue({ devices: [{ ...pixel, state: "pending", pending_until: UNTIL }, iphone] });
    await press(closed);
    await waitFor(() => expect(held()).not.toBeNull());
    expect(within(held()!).getByText("Pixel 8 is waiting to be allowed. If it is not in your hand, deny it in the Straza app on your phone.")).toBeTruthy();
    expect(within(held()!).getByText("Free again at 09:46 UTC")).toBeTruthy();
    const foot = document.querySelector("[data-slot=sheet-footer]") as HTMLElement;
    expect(within(foot).getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
    expect(screen.queryByRole("alert")).toBeNull();
    await userEvent.click(within(foot).getByRole("button", { name: CLOSE }));
    expect(closed).toHaveBeenCalledWith(false);
  });

  it("says that the denied or cancelled device keeps the place when none waits", async () => {
    vi.mocked(selfDevices).mockResolvedValue({ devices: [iphone] });
    await press();
    await waitFor(() => expect(held()).not.toBeNull());
    expect(within(held()!).getByText("The device that was denied or cancelled still holds the one place for a new device.")).toBeTruthy();
  });

  it("quotes Straza's own sentence when the devices cannot be read", async () => {
    vi.mocked(selfDevices).mockRejectedValue(new ApiError("unreachable", 0, true));
    await press();
    expect((await screen.findByRole("alert")).textContent).toBe(MINT_VERB + " refused. " + SAID);
    expect(held()).toBeNull();
  });
});
