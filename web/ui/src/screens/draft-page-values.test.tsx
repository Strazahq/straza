import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { DraftPage } from "./draft-page";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type DraftDetail, type DraftFinding, type DraftItem, type DraftPrincipal, getConfig, listApps, listRoles } from "@/lib/api";
import { getDraft, updateDraft } from "@/lib/drafts-api";
import { manifestOf } from "@/lib/drafts-model";
import { CLIENT_ID } from "@/lib/rest-wizard-words";
import { adminServers, mayWrite, snapshot } from "@/lib/session";
import { ACCOUNT, ACCOUNT_PLACEHOLDER, PACKAGES, TWO_SERVERS, appItem, detailOf, draftOf, packageDetail, restApp, secretLine } from "@/test/publish-fixture";

// The draft page of a server whose draft leaves a value open: the card as a
// table with the field in its row, what Save writes, what the page shows
// after it, and who has to publish a draft once a value was filled in.

vi.mock("@/lib/drafts-api", async (orig) => ({ ...(await orig<typeof import("@/lib/drafts-api")>()), getDraft: vi.fn(), updateDraft: vi.fn(), publishDraft: vi.fn(), publishedFor: vi.fn() }));
vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), getConfig: vi.fn(), listApps: vi.fn(), listRoles: vi.fn() }));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), snapshot: vi.fn(), mayWrite: vi.fn(), adminServers: vi.fn() }));

const PLAY = packageDetail("play", "alpha");
const mount = async (d: DraftDetail) => {
  vi.mocked(getDraft).mockResolvedValue(d);
  render(<TooltipProvider><DraftPage id={d.draft.id} /></TooltipProvider>);
  // The page of a store package is large, and reading every role in it takes
  // seconds on a loaded machine, so this waits for the element itself.
  await waitFor(() => expect(document.querySelector("h1")).toBeTruthy(), { timeout: 15_000 });
};
const card = (object: string) => document.querySelector('[data-item="' + object + '"]') as HTMLElement;
const labels = (object: string) => [...card(object).querySelectorAll("[data-fact-table] dt")].map((x) => x.textContent);
const row = (object: string, label: string) => card(object).querySelector('[data-fact="' + label + '"]') as HTMLElement;
const input = () => screen.getByRole("textbox", { name: "Client id of play-alpha" }) as HTMLInputElement;
const save = () => screen.queryByRole("button", { name: "Save" });
const paste = async (text: string) => { await userEvent.clear(input()); await userEvent.click(input()); if (text) await userEvent.paste(text); };
const band = () => document.querySelector("[data-publish-band]") as HTMLElement;
const publish = () => within(band()).getByRole("button", { name: "Publish…" });
const fillIn = () => document.querySelector("[data-changes] [data-fill-in]");
const withClient = (clientId: string, revision = 2): DraftDetail => ({
  ...PLAY, draft: { ...PLAY.draft, revision, items: PLAY.draft.items.map((it, i) => (i ? it : { ...it, doc: (it.doc as string).replace(/clientId: .*/, "clientId: " + clientId) })) },
  verdict: { ...PLAY.verdict, revision },
});

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(snapshot).mockReturnValue({ user: "alice", roles: [], grants: "full", expiresIn: 300, sessionID: null });
  vi.mocked(mayWrite).mockReturnValue(true);
  vi.mocked(adminServers).mockReturnValue(0);
  vi.mocked(getConfig).mockResolvedValue({ apps: { default_remote_rps: 25 } });
  vi.mocked(listApps).mockResolvedValue([]);
  vi.mocked(listRoles).mockResolvedValue([]);
});

describe("the card of a server as a table", () => {
  it("puts the description first, the open value in its own row, and the key under it", async () => {
    await mount(PLAY);
    expect(labels("App/play-alpha")).toEqual(["Description", "Transport", "Base address", "Type", "Proves itself with", "Token address", "Client id", "Private key", "Scopes", "Sent as", "Rate limit", "Per-call timeout"]);
    expect(row("App/play-alpha", "Client id").getAttribute("data-open-value")).toBe("true");
    expect([input().value, input().placeholder, save()?.textContent, fillIn()?.textContent]).toEqual(["", "name@project.iam.gserviceaccount.com", "Save", "Fill this in"]);
    expect(row("App/play-alpha", "Private key").querySelector("dd")?.textContent).toBe("asked when you publish");
    expect(card("App/play-alpha").textContent).not.toContain("REPLACE-WITH");
    const look = (label: string) => row("App/play-alpha", label).querySelector("dd")?.firstElementChild as HTMLElement;
    for (const l of ["Base address", "Token address", "Scopes", "Sent as"]) expect([l, look(l).className.includes("font-mono")]).toEqual([l, true]);
    for (const l of ["Description", "Transport", "Type"]) expect([l, look(l).className.includes("font-mono")]).toEqual([l, false]);
    expect(["Rate limit", "Per-call timeout"].map((l) => [look(l).className.includes("rounded-pill"), look(l).textContent])).toEqual([[true, "2 calls per second, per session"], [true, "120 s"]]);
    expect(labels("Role/play-alpha-read")).toEqual(["Description", "Holders", "Behind Straza"]);
  });

  it.each(PACKAGES)("shows every value of the sign-in of %s as a field, and the chip on the open one alone", async (name, store, d) => {
    await mount(d);
    const fields = [...card("App/" + name).querySelectorAll("[data-value]")].map((x) => x.getAttribute("data-value"));
    expect(fields).toEqual(store === "play" ? ["clientId"] : ["keyId", "subject"]);
    expect([...card("App/" + name).querySelectorAll("[data-fill-in]")].map((x) => x.getAttribute("data-fill-in"))).toEqual([store === "play" ? "clientId" : "keyId"]);
    expect(card("App/" + name).querySelectorAll("[data-save-value]").length).toBe(1);
  });

  it("counts on the band and under Checks what the publish dialog asks to confirm", async () => {
    await mount(PLAY);
    expect(document.querySelector("[data-band-count=risk]")?.textContent).toBe("3 to confirm");
    expect(document.querySelector("[data-checks-count=risk]")?.textContent).toBe("3 to confirm");
    await userEvent.click(publish());
    expect((await screen.findByRole("dialog")).querySelectorAll("[data-act]").length).toBe(3);
  });

  it("carries a text typed on the page and not saved into the publish dialog, and back", async () => {
    await mount(PLAY);
    await paste(ACCOUNT);
    await userEvent.click(publish());
    const dialog = await screen.findByRole("dialog");
    const inDialog = within(dialog).getByLabelText("Client id") as HTMLInputElement;
    expect(inDialog.value).toBe(ACCOUNT);
    await userEvent.type(inDialog, ".x");
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(input().value).toBe(ACCOUNT + ".x"));
    expect(updateDraft).not.toHaveBeenCalled();
  });

  it("shows two servers of one draft each with the values it has", async () => {
    await mount(TWO_SERVERS);
    expect(document.querySelector("[data-value]")).toBeNull();
    expect(["App/desk", "App/shelf"].map((o) => labels(o)[0])).toEqual(["Transport", "Transport"]);
  });

  it("shows a changed value of a live server as the one now and a field", async () => {
    const doc = (clientId: string) => restApp("desk", "https://api.example.com", { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/token", clientId } });
    const item: DraftItem = appItem("desk", doc("REPLACE-WITH-ID"), true);
    await mount(detailOf(draftOf("9", "t", [item]), {}, { live: { "App/desk": { op: "put", doc: doc("desk-old") } } }));
    expect(labels("App/desk")).toEqual(["Client id"]);
    expect([row("App/desk", "Client id").querySelector("[data-was]")?.textContent, (screen.getByRole("textbox") as HTMLInputElement).value]).toEqual(["desk-old", ""]);
  });
});

describe("Save", () => {
  it("writes the whole item list with the one value, and shows the draft and the verdict it answers", async () => {
    const next = withClient(ACCOUNT);
    const line: DraftFinding = { code: "future.code", class: "risk", ack: "tick", object: "App/play-alpha", key: "k-new", sentence: "play-alpha does something new." };
    const answer = { draft: next.draft, verdict: { ...next.verdict, risks: [...PLAY.verdict.risks, line], risk_digest: "f".repeat(64) } };
    vi.mocked(updateDraft).mockResolvedValue(answer);
    await mount(PLAY);
    await paste(ACCOUNT);
    expect(fillIn()).toBeNull();
    await userEvent.click(save() as HTMLElement);
    await waitFor(() => expect(save()).toBeNull());
    const [id, body] = vi.mocked(updateDraft).mock.calls[0];
    expect([id, body.revision, body.items?.map((it) => it.kind + "/" + it.name)]).toEqual([PLAY.draft.id, PLAY.draft.revision, PLAY.draft.items.map((it) => it.kind + "/" + it.name)]);
    expect(manifestOf(body.items?.[0].doc)?.straza?.credential?.serviceToken?.clientId).toBe(ACCOUNT);
    expect(body.items?.slice(1).map((it) => it.doc)).toEqual(PLAY.draft.items.slice(1).map((it) => it.doc));
    expect([input().value, fillIn()]).toEqual([ACCOUNT, null]);
    expect(document.querySelector("[data-band-count=risk]")?.textContent).toBe("4 to confirm");
  });

  it.each<[string, string, string]>([
    ["nothing", "", CLIENT_ID.empty],
    ["a value over the limit", "a".repeat(257), CLIENT_ID.long],
  ])("sends nothing for %s and says what is wrong", async (_name, text, said) => {
    await mount(PLAY);
    await paste(text);
    await userEvent.click(save() as HTMLElement);
    expect(document.querySelector("[data-value-problem]")?.textContent).toBe(said);
    expect(document.activeElement).toBe(input());
    expect(updateDraft).not.toHaveBeenCalled();
  });

  it("sends nothing for another placeholder", async () => {
    await mount(PLAY);
    await paste("replace-with-the-account");
    await userEvent.click(save() as HTMLElement);
    expect([updateDraft, fillIn()?.textContent].map((x) => (typeof x === "function" ? vi.mocked(x).mock.calls.length : x))).toEqual([0, "Fill this in"]);
  });

  it("says that someone else changed the draft, reads it again, and drops a text the new revision answers", async () => {
    const said = "Draft 548 changed since revision 1. Read revision 2, then revise that one.";
    vi.mocked(updateDraft).mockRejectedValue(new ApiError(said, 409, false, 0, { error: said }));
    await mount(PLAY);
    await paste(ACCOUNT);
    vi.mocked(getDraft).mockResolvedValue(withClient("someone@example-project.iam.gserviceaccount.com"));
    await userEvent.click(save() as HTMLElement);
    expect((await screen.findByRole("alert")).textContent).toBe("Nothing was saved. " + said);
    await waitFor(() => expect(input().value).toBe("someone@example-project.iam.gserviceaccount.com"));
    expect(getDraft).toHaveBeenCalledTimes(2);
  });

  it("says that Straza did not answer, and keeps the text", async () => {
    vi.mocked(updateDraft).mockRejectedValue(new ApiError("unreachable", 0, true));
    await mount(PLAY);
    await paste(ACCOUNT);
    await userEvent.click(save() as HTMLElement);
    expect((await screen.findByRole("alert")).textContent).toContain("Nothing was saved.");
    expect([input().value, vi.mocked(getDraft).mock.calls.length]).toEqual([ACCOUNT, 1]);
  });

  it.each<[string, DraftDetail, boolean]>([
    ["a reader who may only read", PLAY, false],
    ["a draft that has expired", { ...PLAY, draft: { ...PLAY.draft, state: "expired" } }, true],
    ["a draft with an item withheld", { ...PLAY, draft: { ...PLAY.draft, items: [...PLAY.draft.items, { kind: "Role", name: "x", op: "put", existed: true, withheld: "Straza leaves it out." }] } }, true],
  ])("shows the value as text to %s", async (_name, d, writes) => {
    vi.mocked(mayWrite).mockReturnValue(writes);
    await mount(d);
    expect([document.querySelector("[data-changes] [data-value]"), save()]).toEqual([null, null]);
    expect(row("App/play-alpha", "Client id").querySelector("dd")?.textContent).toBe(ACCOUNT_PLACEHOLDER);
  });

  it("offers the field to the admin of a server, who holds no grant of an area", async () => {
    vi.mocked(mayWrite).mockReturnValue(false);
    vi.mocked(adminServers).mockReturnValue(1);
    await mount(PLAY);
    expect(input()).toBeTruthy();
  });
});

describe("a second person", () => {
  const SAID = "You filled in a value, so another admin has to publish this draft.";
  const by = (username: string, over: Partial<DraftPrincipal> = {}): DraftPrincipal => ({ user_id: "u-" + username, username, agent: false, via: "session", client: "console", ...over });
  const rev = (revision: number, author: DraftPrincipal, mechanical = false) => ({ revision, author, door: "console" as const, mechanical, created_at: "2026-12-27T09:00:00Z" });
  const ON = { apps: { default_remote_rps: 25 }, admin: { second_person: true } };
  type Revs = DraftDetail["revisions"];
  it.each<[string, object, Revs, boolean]>([
    ["whoever filled in a value", ON, [rev(1, by("bob")), rev(2, by("alice"))], true],
    ["the same person where no second person is needed", { apps: {} }, [rev(1, by("bob")), rev(2, by("alice"))], false],
    ["another person", ON, [rev(1, by("bob")), rev(2, by("carol"))], false],
    ["a person who only checked it again", ON, [rev(1, by("bob")), rev(2, by("alice"), true)], false],
    ["an API token of the same name", ON, [rev(1, by("bob")), rev(2, by("alice", { via: "api-token" }))], false],
    ["the person who wrote the draft, whom Straza refuses in its own words", ON, [rev(1, by("alice")), rev(2, by("alice"))], false],
  ])("tells %s", async (_name, config, revisions, want) => {
    vi.mocked(getConfig).mockResolvedValue(config);
    await mount({ ...withClient(ACCOUNT), revisions });
    if (want) await waitFor(() => expect(document.querySelector("[data-another-admin]")?.textContent).toBe(SAID));
    else await waitFor(() => expect(getConfig).toHaveBeenCalled());
    expect(!!document.querySelector("[data-another-admin]")).toBe(want);
    expect([publish().getAttribute("aria-disabled"), publish().getAttribute("title")]).toEqual(want ? ["true", SAID] : [null, null]);
    if (!want) return;
    await userEvent.click(publish());
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("says so right after a Save, and nothing while there is nothing to confirm", async () => {
    vi.mocked(getConfig).mockResolvedValue(ON);
    const next = withClient(ACCOUNT);
    vi.mocked(updateDraft).mockResolvedValue({ draft: next.draft, verdict: next.verdict });
    await mount(PLAY);
    await paste(ACCOUNT);
    await userEvent.click(save() as HTMLElement);
    await waitFor(() => expect(document.querySelector("[data-another-admin]")?.textContent).toBe(SAID));
    vi.mocked(updateDraft).mockResolvedValue({ draft: next.draft, verdict: { ...next.verdict, risks: [], warnings: [secretLine("play-alpha")] } });
    await paste("someone-else@example-project.iam.gserviceaccount.com");
    await userEvent.click(save() as HTMLElement);
    await waitFor(() => expect(document.querySelector("[data-another-admin]")).toBeNull());
  });
});
