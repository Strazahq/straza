import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { DraftPublish, type DraftPublishProps } from "./draft-publish";
import { TooltipProvider } from "@/components/ui/tooltip";
import * as api from "@/lib/api";
import { ApiError, type AppRow, type DraftDetail, type DraftFinding } from "@/lib/api";
import { publishDraft, updateDraft } from "@/lib/drafts-api";
import { manifestOf } from "@/lib/drafts-model";
import { snapshot } from "@/lib/session";
import {
  ACCOUNT, APPLE_HOST, GOOGLE_TOKEN_HOST, KEY_PLACEHOLDER, OTHER_ACCOUNT, PACKAGES, PLAY_HOST, TWO_SERVERS,
  appItem, detailOf, draftOf, keyFile, packageDetail, restApp, risksOf, secretLine, verdictOf,
} from "@/test/publish-fixture";

// The publish dialog on whole packages: the rows of what a server may reach
// and send, the values its draft leaves open, whose key was pasted, and
// what goes to Straza when a value was filled in here.

vi.mock("@/lib/drafts-api", async (orig) => ({ ...(await orig<typeof import("@/lib/drafts-api")>()), publishDraft: vi.fn(), updateDraft: vi.fn() }));
vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), listApps: vi.fn(), setSecret: vi.fn(), recheckApp: vi.fn() }));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), snapshot: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn(), undo: vi.fn() } }));

const PLAY = packageDetail("play", "alpha");
const ASC = packageDetail("asc", "alpha");
const row = (name: string): AppRow => ({ id: "app-" + name, name, runtime: "rest", status: "running", tools: [], reached_by: [] });

function mount(d: DraftDetail, over: Partial<DraftPublishProps> = {}) {
  const calls = { onPublished: vi.fn(), onRevised: vi.fn(), onMoved: vi.fn(), onChecked: vi.fn() };
  const ui = (at: DraftDetail) => (
    <TooltipProvider><DraftPublish draft={at.draft} verdict={at.verdict} live={at.live} open onOpenChange={vi.fn()} {...calls} {...over} /></TooltipProvider>
  );
  const { rerender } = render(ui(d));
  return { ...calls, show: (at: DraftDetail) => rerender(ui(at)) };
}

const dialog = () => screen.getByRole("dialog");
const field = (label: string) => within(dialog()).getByLabelText(label) as HTMLInputElement;
const type = async (label: string, text: string) => {
  await userEvent.click(field(label));
  await userEvent.paste(text);
};
const button = (name: string) => within(dialog()).getByRole("button", { name }) as HTMLButtonElement;
const left = () => document.querySelector("[data-open]")?.textContent;
const state = () => [button("Publish").disabled, left()];
const headings = () => within(dialog()).getAllByRole("heading").map((h) => h.textContent);
const block = () => document.querySelector("[data-foreign-key]");
const cells = (sel: string) => [...document.querySelectorAll(sel)].map((r) => [...r.children].map((c) => [...c.querySelectorAll("span.rounded-pill, button, [data-goes]")].map((x) => x.textContent).filter(Boolean).join(" ") || c.textContent));
// confirm types every address and ticks the files.
const confirm = async (...hosts: string[]) => {
  for (const h of hosts) await type("Type the address " + h, h);
  for (const box of within(dialog()).queryAllByRole("checkbox")) await userEvent.click(box);
};

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(snapshot).mockReturnValue({ user: "alice", roles: [], grants: "full", expiresIn: 300, sessionID: null });
  vi.mocked(publishDraft).mockImplementation(async () => ({ draft: { ...PLAY.draft, state: "published" }, snapshot: "3be0a1ff", servers: [], next: [] }));
  vi.mocked(api.listApps).mockResolvedValue([row("play-alpha"), row("asc-alpha")]);
  vi.mocked(api.setSecret).mockResolvedValue({ id: "c1", scope: "app", role: "", fingerprint: "a1c4" });
  vi.mocked(api.recheckApp).mockImplementation(async (id) => row(id.replace("app-", "")));
});

describe("a package in the dialog", () => {
  it.each(PACKAGES)("says what %s adds, reaches, sends and still needs", async (name, store, d) => {
    mount(d);
    const play = store === "play";
    expect(headings()).toEqual(["Publish " + name, play ? "New addresses" : "New address", "Files it may send", "Sign-in"]);
    expect([...document.querySelectorAll("[data-publish-chips] > *")].map((c) => c.textContent)).toEqual(["new", "1 MCP server", "2 roles", "1 policy", "nobody has the roles yet"]);
    expect(cells("[data-address]").map((c) => c.slice(0, 2))).toEqual(play
      ? [[PLAY_HOST, "Calls, with the server's token"], [GOOGLE_TOKEN_HOST, "Gets the token, signed with the key"]]
      : [[APPLE_HOST, "Calls, with a token Straza signs"]]);
    expect(cells("[data-file-row]")).toEqual(play
      ? [["bundle_upload", "ZIP 200 MB"], ["image_upload", "PNG JPEG 15.7 MB"]]
      : [["upload_send", "PNG JPEG PDF +1 20 MB"]]);
    expect(document.querySelector("[data-goes-to]")?.textContent ?? null).toBe(play ? null : "Goes to*.blobstore.apple.com*.object-storage.apple.com");
    expect([...document.querySelectorAll("[data-fill-in]")].map((c) => c.getAttribute("data-fill-in"))).toEqual([play ? "clientId" : "keyId"]);
    expect(field("Private key").placeholder).toBe(play ? "Paste the key file" : "Paste the .p8 file");
    expect(state()).toEqual([true, play ? "2 addresses, files, Client id and Private key are open" : "1 address, files, Key id and Private key are open"]);
    // No line of the verdict is missing: each stands in a row or behind its help.
    const helps: string[] = [];
    for (const b of within(dialog()).getAllByRole("button", { name: /^Help: / })) {
      await userEvent.click(b);
      helps.push((await screen.findByRole("tooltip")).textContent || "");
      await userEvent.click(b);
    }
    for (const f of d.verdict.risks) expect(helps.some((h) => h.includes(f.sentence))).toBe(true);
  });

  it("shows every type behind the count of a list cut short", async () => {
    mount(ASC);
    await userEvent.click(button("+1"));
    expect((await screen.findByRole("tooltip")).textContent).toMatch(/^PNG, JPEG, PDF, /);
  });

  it("names each of two servers once above its own sections, and keeps their one host two acts", async () => {
    mount(TWO_SERVERS);
    expect(headings()[0]).toBe("Publish draft " + TWO_SERVERS.draft.id);
    const parts = [...document.querySelectorAll<HTMLElement>("[data-server-part]")];
    expect(parts.map((p) => [p.getAttribute("data-server-part"), p.querySelectorAll("[data-object]").length, [...p.querySelectorAll("[data-address]")].map((a) => a.getAttribute("data-address"))]))
      .toEqual([["desk", 1, ["api.example.com"]], ["shelf", 1, ["api.example.com"]]]);
    await userEvent.type(within(parts[0]).getByRole("textbox"), "api.example.com");
    expect(state()).toEqual([true, "1 address and Secret of desk are open"]);
  });
});

describe("the values in the dialog", () => {
  it("asks no value without the page behind it, and says the placeholder only where it is written", () => {
    mount(PLAY, { onRevised: undefined });
    expect(document.querySelector("[data-value]")).toBeNull();
    expect(left()).toBe("2 addresses, files and Private key are open");
  });

  it("asks no value of a server that needs none", () => {
    const doc = restApp("desk", "https://api.example.com", { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://login.example.com/token", clientId: "desk" } });
    mount(detailOf(draftOf("7", "t", [appItem("desk", doc)]), {}));
    expect(headings()).toEqual(["Publish desk"]);
    expect(state()).toEqual([false, ""]);
  });

  it("says what the form's rule finds wrong with a value, and keeps Publish off", async () => {
    mount(PLAY);
    await type("Client id", "Replace-with-mine");
    expect(document.querySelector("[data-fill-in=clientId]")).not.toBeNull();
    await userEvent.clear(field("Client id"));
    await userEvent.click(field("Client id"));
    await userEvent.paste("a".repeat(257));
    expect(document.querySelector("[data-value-problem]")?.textContent).toMatch(/256/);
    expect(field("Client id").getAttribute("aria-invalid")).toBe("true");
    await userEvent.clear(field("Client id"));
    await type("Client id", ACCOUNT);
    expect([document.querySelector("[data-value-problem]"), document.querySelector("[data-fill-in]")]).toEqual([null, null]);
    expect(left()).toBe("2 addresses, files and Private key are open");
  });
});

// The revision a filled value makes: its verdict asks the same unless the
// test adds a line.
const revised = (store: "asc" | "play", extra: DraftFinding[] = [], over: Partial<DraftDetail["verdict"]> = {}) => {
  const from = store === "play" ? PLAY : ASC;
  const name = store + "-alpha";
  const risks = [...risksOf(store, name, store === "asc" ? "ABC123DEFG" : KEY_PLACEHOLDER), ...extra];
  return { draft: { ...from.draft, revision: from.draft.revision + 1 }, verdict: { ...verdictOf(from.draft.id, { risks, warnings: from.verdict.warnings }), revision: from.draft.revision + 1, risk_digest: "f".repeat(64), ...over } };
};

describe("a publish that fills in a value", () => {
  it("saves the value as a revision, publishes that revision with its own keys, then stores the key", async () => {
    vi.mocked(updateDraft).mockResolvedValue(revised("asc"));
    const { onRevised, onPublished } = mount(ASC);
    await confirm(APPLE_HOST);
    await type("Key id", "ABC123DEFG");
    await type("Private key", "words of a key");
    expect(state()).toEqual([false, ""]);
    await userEvent.click(button("Publish"));
    await waitFor(() => expect(onPublished).toHaveBeenCalled());
    const [id, body] = vi.mocked(updateDraft).mock.calls[0];
    expect([id, body.revision, body.items?.length]).toEqual([ASC.draft.id, ASC.draft.revision, ASC.draft.items.length]);
    expect(manifestOf(body.items?.[0].doc)?.straza?.credential?.serviceToken?.keyId).toBe("ABC123DEFG");
    const next = revised("asc");
    expect(onRevised).toHaveBeenCalledWith(next, false);
    expect(vi.mocked(publishDraft).mock.calls).toEqual([[ASC.draft.id, {
      revision: next.draft.revision, risk_digest: next.verdict.risk_digest, ticked: next.verdict.risks.map((f) => f.key), typed: { "asc-alpha-credential": APPLE_HOST },
    }]]);
    await waitFor(() => expect(api.setSecret).toHaveBeenCalledWith("app-asc-alpha", "words of a key"));
    // The key goes out once, to the store, and in no other request.
    for (const calls of [vi.mocked(updateDraft).mock.calls, vi.mocked(publishDraft).mock.calls]) expect(JSON.stringify(calls)).not.toContain("words of a key");
    expect(window.location.href).not.toContain("words");
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }])).not.toContain("words of a key");
  });

  it("writes no revision when no value was typed over", async () => {
    const filled = packageDetail("play", "alpha");
    filled.draft.items[0].doc = (filled.draft.items[0].doc as string).replace(/clientId: .*/, "clientId: " + ACCOUNT);
    mount(filled);
    await confirm(PLAY_HOST, GOOGLE_TOKEN_HOST);
    await userEvent.click(button("Add it later"));
    await userEvent.click(button("Publish"));
    await waitFor(() => expect(publishDraft).toHaveBeenCalledTimes(1));
    expect(updateDraft).not.toHaveBeenCalled();
  });

  const extra: DraftFinding = { code: "future.code", class: "risk", ack: "tick", object: "App/play-alpha", key: "k-extra", sentence: "play-alpha does something new." };
  it("stays open with the new verdict when the revision asks something new, keeps the key, and publishes nothing", async () => {
    const next = revised("play", [extra]);
    vi.mocked(updateDraft).mockResolvedValue(next);
    const { onRevised, show } = mount(PLAY);
    await confirm(PLAY_HOST, GOOGLE_TOKEN_HOST);
    await type("Client id", ACCOUNT);
    await type("Private key", "words of a key");
    await userEvent.click(button("Publish"));
    await waitFor(() => expect(onRevised).toHaveBeenCalledWith(next, true));
    show({ ...PLAY, ...next, draft: { ...next.draft, items: PLAY.draft.items.map((it, i) => (i ? it : { ...it, doc: (it.doc as string).replace(/clientId: .*/, "clientId: " + ACCOUNT) })) } });
    expect(within(dialog()).getByRole("status").textContent).toBe("The draft changed. Check it again.");
    expect(dialog().textContent).toContain(extra.sentence);
    // The rows start again, and the values stay.
    expect(state()).toEqual([true, "2 addresses, files and 1 MCP server are open"]);
    expect([field("Client id").value, field("Private key").value]).toEqual([ACCOUNT, "words of a key"]);
    expect(publishDraft).not.toHaveBeenCalled();
    expect(api.setSecret).not.toHaveBeenCalled();
  });

  it("stays open with what the revision's check refuses", async () => {
    const refused: DraftFinding = { code: "server.invalid", class: "refused", object: "App/play-alpha", key: "k-ref", sentence: "play-alpha cannot run as it is written." };
    vi.mocked(updateDraft).mockResolvedValue(revised("play", [], { refused: [refused] }));
    mount(PLAY);
    await confirm(PLAY_HOST, GOOGLE_TOKEN_HOST);
    await type("Client id", ACCOUNT);
    await userEvent.click(button("Add it later"));
    await userEvent.click(button("Publish"));
    expect((await screen.findByRole("alert")).textContent).toContain(refused.sentence);
    expect(publishDraft).not.toHaveBeenCalled();
  });

  it("says that someone else changed the draft, and has the page read it again", async () => {
    const said = "Draft 548 changed since revision 1. Read revision 2, then revise that one.";
    vi.mocked(updateDraft).mockRejectedValue(new ApiError(said, 409, false, 0, { error: said }));
    const { onMoved, onRevised } = mount(PLAY);
    await confirm(PLAY_HOST, GOOGLE_TOKEN_HOST);
    await type("Client id", ACCOUNT);
    await type("Private key", "words of a key");
    await userEvent.click(button("Publish"));
    expect((await screen.findByRole("alert")).textContent).toBe("Nothing was published. " + said);
    expect(onMoved).toHaveBeenCalledTimes(1);
    expect(onRevised).not.toHaveBeenCalled();
    expect([publishDraft, api.setSecret].map((f) => vi.mocked(f).mock.calls.length)).toEqual([0, 0]);
    expect(field("Private key").value).toBe("words of a key");
  });
});

describe("a second person", () => {
  const SAID = "You filled in a value, so another admin has to publish this draft.";
  it("turns Publish off for whoever fills in a value, while there is something to confirm", async () => {
    mount(PLAY, { secondPerson: true });
    await confirm(PLAY_HOST, GOOGLE_TOKEN_HOST);
    await userEvent.click(button("Add it later"));
    expect(document.querySelector("[data-another-admin]")).toBeNull();
    await type("Client id", ACCOUNT);
    expect(document.querySelector("[data-another-admin]")?.textContent).toBe(SAID);
    expect(state()).toEqual([true, ""]);
    await userEvent.click(button("Publish"));
    expect(updateDraft).not.toHaveBeenCalled();
  });
  it.each<[string, DraftDetail, Partial<DraftPublishProps>, boolean]>([
    ["a person who filled one in before", TWO_SERVERS, { secondPerson: true, filledIn: true }, true],
    ["the same person where no second person is needed", TWO_SERVERS, { filledIn: true }, false],
    ["the same person on a draft with nothing to confirm", detailOf(TWO_SERVERS.draft, {}), { secondPerson: true, filledIn: true }, false],
  ])("reads %s", (_name, d, over, want) => {
    mount(d, over);
    expect(!!document.querySelector("[data-another-admin]")).toBe(want);
  });
});

describe("the key", () => {
  it("shows a key of another account beside the client id, and takes its account on the button", async () => {
    mount(PLAY);
    await type("Client id", OTHER_ACCOUNT);
    await type("Private key", keyFile(ACCOUNT));
    expect(block()?.textContent).toBe("The key is for another accountKey" + ACCOUNT + "Client id" + OTHER_ACCOUNT + "Use the account of the key");
    expect(state()).toEqual([true, "The key and the Client id do not match"]);
    await userEvent.click(button("Use the account of the key"));
    expect([field("Client id").value, block()]).toEqual([ACCOUNT, null]);
    expect(left()).toBe("2 addresses and files are open");
  });

  it("names the placeholder beside a key pasted before the client id", async () => {
    mount(PLAY);
    await type("Private key", keyFile(ACCOUNT));
    expect(block()?.querySelectorAll("dd")[1].textContent).toMatch(/^REPLACE-WITH/);
  });

  it("compares with the issuer of a token Straza signs", async () => {
    const signed = packageDetail("asc", "alpha");
    signed.draft.items[0].doc = (signed.draft.items[0].doc as string).replace(/^(\s*)subject: .*/m, "$1issuer: 5a1c");
    mount(signed);
    await type("Private key", keyFile(ACCOUNT));
    expect([...(block()?.querySelectorAll("dt, dd") || [])].map((x) => x.textContent)).toEqual(["Key", ACCOUNT, "Issuer", "5a1c"]);
    expect(left()).toBe("The key and the Issuer do not match");
  });

  it.each([["a PEM", "-----BEGIN WORDS----- not a key -----END WORDS-----"], ["text that is no key", "hunter"]])("asks nothing about %s, which names no account", async (_name, value) => {
    mount(PLAY);
    await type("Private key", value);
    expect(block()).toBeNull();
    expect(left()).toBe("2 addresses, files and Client id are open");
  });

  it("lets a person add the key later in place of a key that does not match, and says what that means", async () => {
    mount(PLAY);
    await type("Client id", OTHER_ACCOUNT);
    await type("Private key", keyFile(ACCOUNT));
    await userEvent.clear(field("Private key"));
    await userEvent.click(button("Add it later"));
    expect(document.querySelector("[data-later]")?.textContent).toBe("play-alpha goes live with no secret. Every call fails until one is stored.");
    expect([block(), field("Private key").disabled, left()]).toEqual([null, true, "2 addresses and files are open"]);
  });

  // strazad's own check stays the authority: a key it refuses is not
  // stored, and the check that would run under it does not run.
  it("does not check the server under a key Straza refused", async () => {
    const said = "The value is not a private key Straza can sign with.";
    vi.mocked(updateDraft).mockResolvedValue(revised("play"));
    vi.mocked(api.setSecret).mockRejectedValue(new ApiError(said, 400));
    mount(PLAY);
    await confirm(PLAY_HOST, GOOGLE_TOKEN_HOST);
    await type("Client id", ACCOUNT);
    await type("Private key", "words of a key");
    await userEvent.click(button("Publish"));
    await waitFor(() => expect(document.querySelector("[data-retry]")).not.toBeNull());
    expect([...document.querySelectorAll("[data-landed] li")].map((li) => li.textContent)).toEqual(["donePublish draft " + PLAY.draft.id, "failedStore the secret of play-alpha", "Not checked"]);
    expect(api.recheckApp).not.toHaveBeenCalled();
    expect(document.querySelector("[data-health]")).toBeNull();
  });
});

it("puts the warning of a missing secret nowhere when the page does not store one", () => {
  mount({ ...PLAY, verdict: { ...PLAY.verdict, warnings: [secretLine("play-alpha")] } }, { onChecked: undefined, onRevised: undefined });
  expect(document.querySelector("[data-sign-in]")).toBeNull();
});
