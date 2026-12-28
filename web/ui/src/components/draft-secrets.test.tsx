import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { DraftPublish } from "./draft-publish";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type AppRow, type Draft, type DraftFinding, type DraftPublished, type SecretRow, listApps, recheckApp, setListingCredential, setSecret } from "@/lib/api";
import { publishDraft } from "@/lib/drafts-api";
import {
  NOT_PUBLISHED,
  notSent,
  againHint,
  laterLine,
  laterListing,
  listingHint,
  listingNotStored,
  listingNotStoredText,
  listsSoon,
  maybeStored,
  maybeText,
  notStored,
  notStoredText,
  retryHint,
  secretHint,
  storedNotPassed,
} from "@/lib/drafts-words";
import { notify } from "@/lib/notify";
import { GRANTS } from "@/lib/rest-wizard-words";
import { navigate } from "@/lib/router";
import { snapshot } from "@/lib/session";
import { OUTAGE_SAID, STORED_SAID, outageError, storedError } from "@/test/stored-fixture";
import { ALICE, DETAIL, GITHUB_APP, HOST_RISK, REACH_RISK, VERDICT } from "@/test/drafts-fixture";

// The secrets of the review page's publish dialog: one field for each value
// the verdict warns a server lacks, and the run after the publish that
// stores each value once and checks the server with the wizard's sequence,
// with no second publish on a retry and no check under a refused secret.

vi.mock("@/lib/drafts-api", async (orig) => ({ ...(await orig<typeof import("@/lib/drafts-api")>()), publishDraft: vi.fn() }));
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApps: vi.fn(), setSecret: vi.fn(), setListingCredential: vi.fn(), recheckApp: vi.fn(),
}));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), snapshot: vi.fn() }));
vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn(), undo: vi.fn() } }));

const PG_APP = `apiVersion: straza.dev/v1beta1
kind: App
metadata:
  name: postgres
straza:
  runtime:
    kind: remote
    remote:
      url: https://postgres-mcp.example.com/mcp
  credential:
    kind: static
  objects:
    type: database
    plural: databases
    list:
      tool: list_databases
`;
const PIN = { type: "database", plural: "databases", tool: "list_databases" };
const URL_ = "https://api.githubcopilot.com/mcp/";

const secretWarn = (name: string): DraftFinding => ({
  code: "ready.secret-missing", class: "warning", object: "App/" + name, key: "k-sec-" + name,
  sentence: name + " needs a static secret and none is stored yet, so every call fails until one is.", fix: "After publishing, run strazactl apps secret set " + name + ".",
});
const LISTING_WARN: DraftFinding = {
  code: "ready.objects-listing", class: "warning", object: "App/postgres", key: "k-lst",
  sentence: "postgres has no listing credential, so Straza cannot list its databases, and only roles on every database can use its database tools until it has one.",
};
const DRAFT: Draft = {
  ...DETAIL.draft,
  items: [
    { kind: "App", name: "github", op: "put", doc: GITHUB_APP, existed: false },
    { kind: "App", name: "linear", op: "put", doc: GITHUB_APP.replace("name: github", "name: linear"), existed: false },
    { kind: "App", name: "postgres", op: "put", doc: PG_APP, existed: false },
  ],
};
const PUBLISHED: DraftPublished = { draft: { ...DRAFT, state: "published" }, snapshot: "3be0a1ff", servers: [{ name: "github", change: "created", status: "pending" }], next: [] };
const app = (name: string, over: Partial<AppRow> = {}): AppRow => ({ id: "app-" + name, name, runtime: "remote", status: "running", tools: ["get_me", "list_issues"], reached_by: [], ...over });

function mount(warnings: DraftFinding[], opts: { risks?: DraftFinding[]; draft?: Draft; checks?: boolean } = {}) {
  const onPublished = vi.fn();
  const onOpenChange = vi.fn();
  const onChecked = vi.fn();
  render(
    <TooltipProvider>
      <DraftPublish
        draft={opts.draft || DRAFT}
        verdict={{ ...VERDICT, risks: opts.risks || [], warnings }}
        open
        onOpenChange={onOpenChange}
        onPublished={onPublished}
        onChecked={opts.checks === false ? undefined : onChecked}
      />
    </TooltipProvider>,
  );
  return { onPublished, onOpenChange, onChecked };
}

const dialog = () => screen.getByRole("dialog");
const go = () => within(dialog()).getByRole("button", { name: /^Publish/ }) as HTMLButtonElement;
const field = (label: string) => within(dialog()).getByLabelText(label) as HTMLInputElement;
const laterOf = (key: string) => within(document.querySelector('[data-secret="' + key + '"]') as HTMLElement).getByRole("button", { name: "Add it later" });
const rows = (scope: ParentNode = document) => [...(scope.querySelector("[data-landed]") as HTMLElement).querySelectorAll("li")].map((li) => li.textContent);
const foot = () => [...(document.querySelector('[data-slot="dialog-footer"]') as HTMLElement).querySelectorAll("button")].map((b) => b.textContent);
const title = () => within(dialog()).getByRole("heading").textContent;
const left = () => document.querySelector("[data-open]")?.textContent;
const help = async (name: string) => {
  await userEvent.click(within(dialog()).getByRole("button", { name: "Help: " + name }));
  return (await screen.findByRole("tooltip")).textContent;
};

// deferred is a promise the test settles by hand, to read the rows between
// two calls.
function deferred<T>() {
  let resolve: (v: T) => void = () => undefined;
  let reject: (e: unknown) => void = () => undefined;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

describe("the secrets of the publish dialog", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(snapshot).mockReturnValue({ user: "alice", roles: [], grants: "full", expiresIn: 300, sessionID: null });
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    vi.mocked(listApps).mockResolvedValue([app("github", { url: URL_ }), app("linear"), app("postgres")]);
    vi.mocked(setSecret).mockResolvedValue({ id: "c1", scope: "app", role: "", fingerprint: "a1c4" });
    vi.mocked(setListingCredential).mockResolvedValue({ app: "postgres", fingerprint: "9f3a", setAt: "2026-11-11T09:20:14Z" });
    vi.mocked(recheckApp).mockImplementation(async (id) => app(id.replace("app-", ""), { url: id === "app-github" ? URL_ : undefined }));
  });

  it("asks for the secret of a server the verdict warns has none, only from the review page", async () => {
    const view = mount([secretWarn("github")]);
    const part = document.querySelector("[data-server-part=github]") as HTMLElement;
    expect(within(part).getByRole("heading").textContent).toBe("Sign-in");
    // The heading reads like the dialog's other section labels, never in caps.
    expect(within(part).getByRole("heading").className).not.toContain("uppercase");
    expect(field("Secret of github").type).toBe("password");
    expect(await help("Secret of github")).toBe(secretHint("joe-java-developer-agent"));
    expect(view.onChecked).not.toHaveBeenCalled();
  });

  it.each([
    ["the wizard's and the editors' dialog", [secretWarn("github")], false],
    ["a verdict with no secret warning", [VERDICT.warnings[0]], true],
  ])("asks for no secret in %s", (_name, warnings, checks) => {
    mount(warnings, { checks });
    expect(document.querySelector("[data-sign-in]")).toBeNull();
    expect([go().disabled, left()]).toEqual([false, ""]);
  });

  // Each case is the credential of a new server, the label of its field,
  // and what its help says first of which value fits, "" where any fits.
  const TOKEN_AT = { tokenUrl: "https://login.example.com/token", clientId: "asc" };
  const ASKED: [string, object, string, string][] = [
    ["one shared secret", { kind: "static" }, "Secret", ""],
    ["a client secret", { kind: "service_token", serviceToken: { grant: "secret", ...TOKEN_AT } }, "Client secret", ""],
    ["a private key", { kind: "service_token", serviceToken: { grant: "assertion", ...TOKEN_AT } }, "Private key", GRANTS.assertion.takes.hint],
    ["a token Straza signs", { kind: "service_token", serviceToken: { grant: "self_signed", subject: "user" } }, "Private key", GRANTS.self_signed.takes.hint],
    ["a grant the console does not know", { kind: "service_token", serviceToken: { grant: "mtls_bound" } }, "Secret", ""],
  ];
  const ascDraft = (credential: object): Draft => ({ ...DRAFT, items: [{ ...DRAFT.items[0], name: "asc", doc: JSON.stringify({ kind: "App", metadata: { name: "asc" }, straza: { runtime: { kind: "rest" }, credential } }) }] });
  it.each(ASKED)("labels the field of a new server with %s by what it takes, with which value fits behind the help", async (_case, credential, label, hint) => {
    mount([secretWarn("asc")], { draft: ascDraft(credential) });
    expect(field(label).type).toBe("password");
    expect(await help(label)).toBe((hint ? hint + " " : "") + secretHint("joe-java-developer-agent"));
  });

  it("asks for the private key again under its label when it was not stored", async () => {
    vi.mocked(publishDraft).mockResolvedValue({ ...PUBLISHED, servers: [{ name: "asc", change: "created", status: "pending" }] });
    vi.mocked(listApps).mockResolvedValue([app("asc", { runtime: "rest" })]);
    vi.mocked(setSecret).mockRejectedValue(new ApiError("asc signs its own token with a private key, and the value is not one Straza can sign with.", 400));
    mount([secretWarn("asc")], { draft: ascDraft(ASKED[3][1]) });
    await userEvent.type(field("Private key"), "not-a-real-secret");
    await userEvent.click(go());
    await waitFor(() => expect(document.querySelector("[data-retry]")).not.toBeNull());
    expect(field("Private key of asc").value).toBe("");
    expect(within(dialog()).getByRole("button", { name: "Help: Private key of asc" })).toBeTruthy();
  });

  it("leaves the agent out of the hint of a draft only people wrote", async () => {
    mount([secretWarn("github")], { draft: { ...DRAFT, authors: [ALICE] } });
    expect(secretHint(null)).toBe("Stored encrypted and never shown again.");
    expect(await help("Secret of github")).toBe(secretHint(null));
  });

  it("turns Add it later on and off, says what it means, and drops a typed value", async () => {
    mount([secretWarn("github"), secretWarn("linear")]);
    expect(left()).toBe("Secret of github and Secret of linear are open");
    await userEvent.click(laterOf("linear"));
    expect([field("Secret of linear").disabled, laterOf("linear").getAttribute("aria-pressed"), left()]).toEqual([true, "true", "Secret of github is open"]);
    expect(document.querySelector('[data-secret="linear"] [data-later]')?.textContent).toBe(laterLine("linear"));
    await userEvent.click(laterOf("linear"));
    expect([field("Secret of linear").disabled, laterOf("linear").getAttribute("aria-pressed"), left()]).toEqual([false, "false", "Secret of github and Secret of linear are open"]);
    expect(document.querySelector("[data-later]")).toBeNull();
  });

  it("keeps the button off until every line is confirmed and every field answered, and says what is open", async () => {
    mount([secretWarn("github")], { risks: [HOST_RISK, REACH_RISK] });
    expect([go().disabled, left()]).toEqual([true, "1 address, 1 role and Secret of github are open"]);
    expect(go().getAttribute("aria-describedby")).toBe((document.querySelector("[data-open]") as HTMLElement).id);
    await userEvent.type(within(dialog()).getByRole("textbox", { name: "Type the address api.githubcopilot.com" }), "api.githubcopilot.com");
    await userEvent.click(within(dialog()).getByRole("checkbox", { name: (n) => n.includes(REACH_RISK.sentence) }));
    expect([go().disabled, left()]).toEqual([true, "Secret of github is open"]);
    await userEvent.type(field("Secret of github"), "s3cret");
    expect([go().disabled, left(), go().getAttribute("aria-describedby")]).toEqual([false, "", null]);
  });

  it("publishes as today with Add it later, and stores nothing", async () => {
    const { onPublished } = mount([secretWarn("github")]);
    await userEvent.click(laterOf("github"));
    await userEvent.click(go());
    await waitFor(() => expect(onPublished).toHaveBeenCalled());
    expect(onPublished.mock.calls[0]).toEqual([PUBLISHED]);
    for (const fn of [listApps, setSecret, recheckApp]) expect(fn).not.toHaveBeenCalled();
  });

  it("runs the rows in the dialog after the click, with Cancel off, and ends with the check's sentence", async () => {
    const pub = deferred<DraftPublished>();
    const store = deferred<SecretRow>();
    vi.mocked(publishDraft).mockReturnValue(pub.promise);
    vi.mocked(setSecret).mockReturnValue(store.promise);
    const { onPublished, onChecked, onOpenChange } = mount([secretWarn("github")]);
    await userEvent.type(field("Secret of github"), "s3cret");
    await userEvent.click(go());
    expect(title()).toBe("Publishing draft 41");
    expect(rows()).toEqual(["runningPublish draft 41", "pendingStore the secret of github", "pendingCheck github"]);
    expect(foot()).toEqual(["Cancel", "Publish"]);
    expect([...(document.querySelector('[data-slot="dialog-footer"]') as HTMLElement).querySelectorAll("button")].every((b) => b.disabled)).toBe(true);
    pub.resolve(PUBLISHED);
    await waitFor(() => expect(rows()).toEqual(["donePublish draft 41", "runningStore the secret of github", "pendingCheck github"]));
    expect(onPublished).toHaveBeenCalledWith(PUBLISHED, true);
    store.resolve({ id: "c1", scope: "app", role: "", fingerprint: "a1c4" });
    await waitFor(() => expect(title()).toBe("Draft 41 is live."));
    expect(rows()).toEqual(["donePublish draft 41", "doneStore the secret of github", "doneCheck github"]);
    expect(setSecret).toHaveBeenCalledWith("app-github", "s3cret");
    expect(setSecret).toHaveBeenCalledTimes(1);
    expect(vi.mocked(publishDraft).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(setSecret).mock.invocationCallOrder[0]);
    expect(vi.mocked(setSecret).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(recheckApp).mock.invocationCallOrder[0]);
    expect(document.querySelector("[data-health]")?.textContent).toBe("Running. 2 tools: get_me, list_issues.");
    expect(onChecked).toHaveBeenCalledWith("github", expect.objectContaining({ id: "app-github", status: "running" }), secretWarn("github").fix);
    expect(foot()).toEqual(["Close", "Open github"]);
    expect(notify.ok).not.toHaveBeenCalled();
    await userEvent.click(within(document.querySelector('[data-slot="dialog-footer"]') as HTMLElement).getByRole("button", { name: "Open github" }));
    expect(navigate).toHaveBeenCalledWith("servers", ["app-github"]);
    await userEvent.click(within(document.querySelector('[data-slot="dialog-footer"]') as HTMLElement).getByRole("button", { name: "Close" }));
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  // A check under a secret Straza refused would say nothing about it, so it
  // does not run and its row says so. An answer that never came may have
  // stored the secret, so that check runs.
  it.each([
    ["Straza refused it", new ApiError("store secret failed", 500), "alert", notStored("github") + " " + notStoredText("41", "github", "store secret failed"), "Not checked"],
    ["another 503 came back", outageError(), "alert", notStored("github") + " " + notStoredText("41", "github", OUTAGE_SAID), "Not checked"],
    ["no answer came back", new ApiError("unreachable", 0, true), "status", maybeStored("github") + " " + maybeText("41", "github"), "failedCheck github"],
  ])("says the publish stays done when %s, and stores and checks again with no second publish", async (_name, failure, role, said, check) => {
    vi.mocked(setSecret).mockRejectedValueOnce(failure);
    const ran = check !== "Not checked";
    if (ran) vi.mocked(recheckApp).mockResolvedValueOnce(app("github", { status: "degraded", detail: "requires a credential and none is stored", tools: [] }));
    const { onChecked } = mount([secretWarn("github")]);
    await userEvent.type(field("Secret of github"), "s3cret");
    await userEvent.click(go());
    await waitFor(() => expect(title()).toBe("Draft 41 is live."));
    expect(rows()).toEqual(["donePublish draft 41", "failedStore the secret of github", check]);
    expect(recheckApp).toHaveBeenCalledTimes(ran ? 1 : 0);
    expect(within(dialog()).getByRole(role).textContent).toBe(said);
    expect(document.querySelector("[data-health]")).toBeNull();
    expect(onChecked).toHaveBeenCalledWith("github", expect.objectContaining({ status: ran ? "degraded" : "running" }), null);
    expect(foot()).toEqual(["Close"]);
    expect(field("Secret of github").value).toBe("");
    expect(document.getElementById(field("Secret of github").getAttribute("aria-describedby") || "")?.textContent).toBe(retryHint("github"));
    const again = within(dialog()).getByRole("button", { name: "Store and check" }) as HTMLButtonElement;
    expect(again.disabled).toBe(true);
    await userEvent.type(field("Secret of github"), "right-one");
    await userEvent.click(again);
    await waitFor(() => expect(document.querySelector("[data-health]")?.getAttribute("data-health")).toBe("running"));
    expect(setSecret).toHaveBeenLastCalledWith("app-github", "right-one");
    expect(publishDraft).toHaveBeenCalledTimes(1);
    expect(listApps).toHaveBeenCalledTimes(1);
    expect(onChecked).toHaveBeenLastCalledWith("github", expect.objectContaining({ status: "running" }), secretWarn("github").fix);
  });

  // A secret that landed and that Straza could not load yet: only Straza's
  // sentence stands under the rows, and no door asks for the secret again.
  // The check ran without that secret, so its words stay away until Recheck.
  it.each([
    ["the server has no credential yet", "requires a credential and none is stored", "Degraded. The server requires a credential and none is stored. Recheck."],
    ["the check ran on another secret", "ping: upstream answered 401 Unauthorized", "Refused. " + URL_ + " answered 401 to the secret you stored. Check the value with whoever issued it, set it again, then Recheck."],
  ])("shows Straza's sentence and no field when the secret is stored but not loaded, and %s", async (_name, detail, read) => {
    vi.mocked(setSecret).mockRejectedValueOnce(storedError());
    vi.mocked(recheckApp).mockResolvedValue(app("github", { url: URL_, status: "degraded", detail, tools: [] }));
    const { onChecked } = mount([secretWarn("github")]);
    await userEvent.type(field("Secret of github"), "s3cret");
    await userEvent.click(go());
    await waitFor(() => expect(title()).toBe("Draft 41 is live."));
    expect(rows().slice(0, 2)).toEqual(["donePublish draft 41", "doneStore the secret of github"]);
    expect(within(dialog()).getByRole("status").textContent).toBe(STORED_SAID);
    expect(within(dialog()).queryByRole("alert")).toBeNull();
    expect(within(dialog()).queryByLabelText("Secret of github")).toBeNull();
    for (const s of ["[data-health]", "[data-stored-not-passed]", "[data-retry]"]) expect(document.querySelector(s)).toBeNull();
    expect(foot()).toEqual(["Recheck", "Open github"]);
    expect(onChecked).toHaveBeenLastCalledWith("github", expect.objectContaining({ status: "degraded" }), secretWarn("github").fix);
    await userEvent.click(within(dialog()).getByRole("button", { name: "Recheck" }));
    await waitFor(() => expect(document.querySelector("[data-health]")).not.toBeNull());
    expect(document.querySelector("[data-health]")?.textContent).toBe(read);
    expect(within(dialog()).queryByText(STORED_SAID)).toBeNull();
    expect(setSecret).toHaveBeenCalledTimes(1);
  });

  it("keeps Straza's sentence beside a check that passed, because a REST API server runs before its secret is loaded", async () => {
    vi.mocked(setSecret).mockRejectedValueOnce(storedError());
    mount([secretWarn("github")]);
    await userEvent.type(field("Secret of github"), "s3cret");
    await userEvent.click(go());
    await waitFor(() => expect(title()).toBe("Draft 41 is live."));
    expect(rows()).toEqual(["donePublish draft 41", "doneStore the secret of github", "doneCheck github"]);
    expect(document.querySelector("[data-stored-note]")?.textContent).toBe(STORED_SAID);
    expect(document.querySelector("[data-health]")?.getAttribute("data-health")).toBe("running");
    expect(document.querySelector("[data-retry]")).toBeNull();
    expect(foot()).toEqual(["Close", "Open github"]);
  });

  it("says the secret is stored when the check fails, with the wizard's sentence and three doors", async () => {
    vi.mocked(recheckApp).mockResolvedValue(app("github", { url: URL_, status: "degraded", detail: "ping: upstream answered 401 Unauthorized", tools: [] }));
    mount([secretWarn("github")]);
    await userEvent.type(field("Secret of github"), "s3cret");
    await userEvent.click(go());
    await waitFor(() => expect(title()).toBe("Draft 41 is live."));
    expect(rows()).toEqual(["donePublish draft 41", "doneStore the secret of github", "refusedCheck github"]);
    expect(document.querySelector("[data-stored-not-passed]")?.textContent).toBe(storedNotPassed("github"));
    expect(document.querySelector("[data-health]")?.textContent).toBe("Refused. " + URL_ + " answered 401 to the secret you stored. Check the value with whoever issued it, set it again, then Recheck.");
    expect(foot()).toEqual(["Set it again", "Recheck", "Open github"]);
    await userEvent.click(within(dialog()).getByRole("button", { name: "Set it again" }));
    expect(document.getElementById(field("Secret of github").getAttribute("aria-describedby") || "")?.textContent).toBe(againHint("github"));
    expect(foot()).toEqual(["Recheck", "Open github"]);
    await userEvent.click(within(dialog()).getByRole("button", { name: "Recheck" }));
    await waitFor(() => expect(recheckApp).toHaveBeenCalledTimes(2));
    expect(setSecret).toHaveBeenCalledTimes(1);
    await userEvent.click(within(dialog()).getByRole("button", { name: "Open github" }));
    expect(navigate).toHaveBeenCalledWith("servers", ["app-github"]);
    expect(publishDraft).toHaveBeenCalledTimes(1);
  });

  it("runs two servers one by one, and brings back only the field of the one that failed", async () => {
    vi.mocked(setSecret).mockImplementation(async (id) => {
      if (id === "app-linear") throw new ApiError("store secret failed", 500);
      return { id: "c1", scope: "app", role: "", fingerprint: "a1c4" };
    });
    vi.mocked(recheckApp).mockImplementation(async (id) => (id === "app-linear" ? app("linear", { status: "degraded", detail: "requires a credential and none is stored", tools: [] }) : app("github")));
    const { onChecked } = mount([secretWarn("github"), secretWarn("linear")]);
    await userEvent.type(field("Secret of github"), "one");
    await userEvent.type(field("Secret of linear"), "two");
    await userEvent.click(go());
    await waitFor(() => expect(title()).toBe("Draft 41 is live."));
    expect(rows()).toEqual(["donePublish draft 41"]);
    const github = document.querySelector('[data-run="github"]') as HTMLElement;
    const linear = document.querySelector('[data-run="linear"]') as HTMLElement;
    expect(rows(github)).toEqual(["doneStore the secret of github", "doneCheck github"]);
    expect(github.querySelector("[data-health]")?.getAttribute("data-health")).toBe("running");
    expect(within(github).getByRole("button", { name: "Open github" })).toBeTruthy();
    expect(rows(linear)).toEqual(["failedStore the secret of linear", "Not checked"]);
    expect(within(linear).getByRole("alert").textContent).toBe(notStored("linear") + " " + notStoredText("41", "linear", "store secret failed"));
    expect(within(dialog()).getAllByRole("button", { name: "Store and check" }).length).toBe(1);
    expect(within(linear).getByLabelText("Secret of linear")).toBeTruthy();
    expect(within(dialog()).queryByLabelText("Secret of github")).toBeNull();
    expect(vi.mocked(setSecret).mock.calls).toEqual([["app-github", "one"], ["app-linear", "two"]]);
    expect(onChecked).toHaveBeenCalledWith("github", expect.anything(), secretWarn("github").fix);
    expect(onChecked).toHaveBeenCalledWith("linear", expect.anything(), null);
    expect(foot()).toEqual(["Close"]);
  });

  it("drops a typed secret when the dialog closes, so it is empty when it opens again", async () => {
    const ui = (open: boolean) => (
      <TooltipProvider>
        <DraftPublish draft={DRAFT} verdict={{ ...VERDICT, risks: [], warnings: [secretWarn("github")] }} open={open} onOpenChange={vi.fn()} onPublished={vi.fn()} onChecked={vi.fn()} />
      </TooltipProvider>
    );
    const { rerender } = render(ui(true));
    await userEvent.type(field("Secret of github"), "s3cret");
    rerender(ui(false));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    rerender(ui(true));
    expect(field("Secret of github").value).toBe("");
    expect(setSecret).not.toHaveBeenCalled();
  });

  it("sends no secret when the second-person rule refuses the publish, empties the field and says so", async () => {
    const sentence = "You sponsor joe-java-developer-agent, which proposed this draft, and this deployment needs a publisher other than the proposer and its sponsor for a change that widens access (admin.secondPerson). Ask another administrator to review and publish it.";
    vi.mocked(publishDraft).mockRejectedValue(new ApiError(sentence, 409, false, 0, { error: sentence, code: "second_person" }));
    const { onPublished } = mount([secretWarn("github")]);
    await userEvent.type(field("Secret of github"), "s3cret");
    await userEvent.click(go());
    expect((await screen.findByRole("alert")).textContent).toBe(NOT_PUBLISHED + " " + sentence + notSent(1));
    expect(field("Secret of github").value).toBe("");
    expect(go().disabled).toBe(true);
    for (const fn of [listApps, setSecret, recheckApp]) expect(fn).not.toHaveBeenCalled();
    expect(onPublished).not.toHaveBeenCalled();
  });

  describe("the listing credential of a server that pins objects", () => {
    it("asks for both values of a server with both warnings", async () => {
      mount([secretWarn("postgres"), LISTING_WARN]);
      expect(field("Secret of postgres").type).toBe("password");
      expect(field("Listing credential of postgres").type).toBe("password");
      expect(listingHint(PIN, null)).toBe("Straza uses it only to list databases. Stored encrypted and never shown again.");
      expect(await help("Listing credential of postgres")).toBe(listingHint(PIN, "joe-java-developer-agent"));
      expect(left()).toBe("Secret of postgres and Listing credential of postgres are open");
    });

    it("asks for the listing credential alone when it is the only value missing", async () => {
      mount([LISTING_WARN]);
      expect([...document.querySelectorAll("input[type=password]")].map((i) => i.getAttribute("aria-label"))).toEqual(["Listing credential of postgres"]);
      expect(left()).toBe("Listing credential of postgres is open");
      await userEvent.type(field("Listing credential of postgres"), "list-token");
      expect(go().disabled).toBe(false);
    });

    it("stores the secret, then the listing credential, then checks, and says when the first listing runs", async () => {
      mount([secretWarn("postgres"), LISTING_WARN]);
      await userEvent.type(field("Secret of postgres"), "s3cret");
      await userEvent.type(field("Listing credential of postgres"), "list-token");
      await userEvent.click(go());
      await waitFor(() => expect(title()).toBe("Draft 41 is live."));
      expect(rows()).toEqual(["donePublish draft 41", "doneStore the secret of postgres", "doneStore the listing credential of postgres", "doneCheck postgres"]);
      expect(setListingCredential).toHaveBeenCalledWith("app-postgres", "list-token");
      expect(vi.mocked(setSecret).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(setListingCredential).mock.invocationCallOrder[0]);
      expect(vi.mocked(setListingCredential).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(recheckApp).mock.invocationCallOrder[0]);
      expect(document.querySelector("[data-health]")?.getAttribute("data-health")).toBe("running");
      expect(document.querySelector("[data-lists-soon]")?.textContent).toBe(listsSoon("postgres", PIN));
      expect(foot()).toEqual(["Close", "Open postgres"]);
    });

    it("brings back only the listing field when the listing credential is refused with the secret stored, and publishes nothing again", async () => {
      vi.mocked(setListingCredential).mockRejectedValueOnce(new ApiError("store the listing credential failed", 500));
      mount([secretWarn("postgres"), LISTING_WARN]);
      await userEvent.type(field("Secret of postgres"), "s3cret");
      await userEvent.type(field("Listing credential of postgres"), "list-token");
      await userEvent.click(go());
      await waitFor(() => expect(title()).toBe("Draft 41 is live."));
      expect(rows()).toEqual(["donePublish draft 41", "doneStore the secret of postgres", "failedStore the listing credential of postgres", "doneCheck postgres"]);
      expect(document.querySelector("[data-health]")?.getAttribute("data-health")).toBe("running");
      expect(within(dialog()).getByRole("alert").textContent).toBe(listingNotStored("postgres") + " " + listingNotStoredText("41", "postgres", PIN, true, "store the listing credential failed"));
      expect(listingNotStoredText("41", "postgres", PIN, true, "store the listing credential failed")).toBe("Draft 41 is published and stays published, and the secret of postgres is stored, so its calls work. Straza cannot list its databases, and only roles on every database can use its database tools until it has one. The reason Straza gave: \"store the listing credential failed\". Enter it again below.");
      expect(within(dialog()).queryByLabelText("Secret of postgres")).toBeNull();
      expect(foot()).toEqual(["Close", "Open postgres"]);
      await userEvent.type(field("Listing credential of postgres"), "list-token-2");
      await userEvent.click(within(dialog()).getByRole("button", { name: "Store the listing credential" }));
      await waitFor(() => expect(document.querySelector("[data-lists-soon]")).not.toBeNull());
      expect(setListingCredential).toHaveBeenLastCalledWith("app-postgres", "list-token-2");
      expect(publishDraft).toHaveBeenCalledTimes(1);
      expect(setSecret).toHaveBeenCalledTimes(1);
      expect(recheckApp).toHaveBeenCalledTimes(1);
      expect(within(dialog()).queryByLabelText("Listing credential of postgres")).toBeNull();
    });

    // Each case is what the two stores answer, the fields that come back,
    // and the refusal beside Straza's sentence.
    it.each<[string, ApiError | null, ApiError | null, string[], string]>([
      ["only the listing credential is not loaded", null, storedError(), [], ""],
      ["neither value is loaded", storedError(), storedError(), [], ""],
      ["the secret is not loaded and the listing credential was refused", storedError(), new ApiError("store the listing credential failed", 500), ["listing"],
        listingNotStored("postgres") + " " + listingNotStoredText("41", "postgres", PIN, false, "store the listing credential failed")],
      ["the secret was refused and the listing credential is not loaded", new ApiError("store secret failed", 500), storedError(), ["secret"],
        notStored("postgres") + " " + notStoredText("41", "postgres", "store secret failed")],
    ])("shows Straza's sentence once when %s", async (_name, secret, listing, fields, alert) => {
      if (secret) vi.mocked(setSecret).mockRejectedValueOnce(secret);
      if (listing) vi.mocked(setListingCredential).mockRejectedValueOnce(listing);
      mount([secretWarn("postgres"), LISTING_WARN]);
      await userEvent.type(field("Secret of postgres"), "s3cret");
      await userEvent.type(field("Listing credential of postgres"), "list-token");
      await userEvent.click(go());
      await waitFor(() => expect(title()).toBe("Draft 41 is live."));
      expect([...document.querySelectorAll("[data-stored-note]")].map((n) => n.textContent)).toEqual([STORED_SAID]);
      expect([...document.querySelectorAll("[data-retry]")].map((n) => n.getAttribute("data-retry"))).toEqual(fields);
      expect(within(dialog()).queryByRole("alert")?.textContent || "").toBe(alert);
      expect(document.querySelector("[data-lists-soon]")).toBeNull();
      expect(rows().slice(1, 3)).toEqual([
        (fields.includes("secret") ? "failed" : "done") + "Store the secret of postgres",
        (fields.includes("listing") ? "failed" : "done") + "Store the listing credential of postgres",
      ]);
    });

    it("closes the listing field again when its second store is not loaded", async () => {
      vi.mocked(setListingCredential).mockRejectedValueOnce(new ApiError("store the listing credential failed", 500)).mockRejectedValueOnce(storedError());
      mount([secretWarn("postgres"), LISTING_WARN]);
      await userEvent.type(field("Secret of postgres"), "s3cret");
      await userEvent.type(field("Listing credential of postgres"), "list-token");
      await userEvent.click(go());
      await waitFor(() => expect(title()).toBe("Draft 41 is live."));
      await userEvent.type(field("Listing credential of postgres"), "list-token-2");
      await userEvent.click(within(dialog()).getByRole("button", { name: "Store the listing credential" }));
      await waitFor(() => expect(document.querySelector("[data-stored-note]")?.textContent).toBe(STORED_SAID));
      expect(document.querySelector("[data-retry]")).toBeNull();
      expect(document.querySelector("[data-lists-soon]")).toBeNull();
      expect(rows()[2]).toBe("doneStore the listing credential of postgres");
    });

    it("stores the secret alone when the listing credential waits for later", async () => {
      mount([secretWarn("postgres"), LISTING_WARN]);
      await userEvent.type(field("Secret of postgres"), "s3cret");
      await userEvent.click(laterOf("postgres/listing"));
      expect(document.querySelector('[data-secret="postgres/listing"] [data-later]')?.textContent).toBe(laterListing("postgres", PIN));
      expect(go().textContent).toBe("Publish");
      await userEvent.click(go());
      await waitFor(() => expect(title()).toBe("Draft 41 is live."));
      expect(rows()).toEqual(["donePublish draft 41", "doneStore the secret of postgres", "doneCheck postgres"]);
      expect(setListingCredential).not.toHaveBeenCalled();
      expect(document.querySelector("[data-run] [data-later]")?.textContent).toBe(laterListing("postgres", PIN));
    });

    it("sends neither value when the publish is refused", async () => {
      vi.mocked(publishDraft).mockRejectedValue(new ApiError("Draft 41 cannot be published: the draft changed.", 409, false, 0, { error: "Draft 41 cannot be published: the draft changed." }));
      mount([secretWarn("postgres"), LISTING_WARN]);
      await userEvent.type(field("Secret of postgres"), "s3cret");
      await userEvent.type(field("Listing credential of postgres"), "list-token");
      await userEvent.click(go());
      expect((await screen.findByRole("alert")).textContent).toContain(notSent(2));
      expect(notSent(2)).toBe("The secrets you entered were not sent anywhere, because nothing was published. The fields are empty again.");
      expect([field("Secret of postgres").value, field("Listing credential of postgres").value]).toEqual(["", ""]);
      for (const fn of [listApps, setSecret, setListingCredential, recheckApp]) expect(fn).not.toHaveBeenCalled();
    });
  });
});
