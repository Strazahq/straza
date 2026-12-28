import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { parse } from "yaml";
import { ChangeSheet } from "./server-change-sheet";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { CredentialEdit } from "@/lib/manifest-edit";
import type { DraftSaveOptions } from "@/components/use-draft-save";
import { type AppRow, type ManifestDoc, dryRunApp, listApps, listProviders, listSecrets } from "@/lib/api";
import { NOTHING_YET } from "@/lib/change-words";
import type { SaveItem } from "@/lib/draft-save";
import { AUDIENCE, CLIENT_ID, GRANTS, GRANT_LABEL, ISSUER, KEY_ID, SUBJECT, TOKEN_SCOPES, TOKEN_URL, scopeTwice } from "@/lib/rest-wizard-words";
import { ONLY_GLOBAL_CHANGES_TOKEN, ONLY_GLOBAL_SETS_TOKEN, credentialMore } from "@/lib/runtime-words";
import { HOW_THIS_WORKS, NOT_AVAILABLE, credentialSay } from "@/lib/words";

// The Change server authentication sheet of a REST API server that gets
// its own token: the stored block read back into its fields, a masked
// value kept, a change of one field that sends the rest as stored, and a
// server's own admin, whom strazad refuses any change to or from this kind.

vi.mock("@/lib/api", () => ({ dryRunApp: vi.fn(), listApps: vi.fn(), listProviders: vi.fn(), listSecrets: vi.fn() }));
const save = vi.hoisted(() => ({
  opts: null as DraftSaveOptions | null,
  draft: vi.fn<(items: SaveItem[]) => Promise<void>>(), publish: vi.fn<(items: SaveItem[]) => Promise<void>>(),
}));
vi.mock("@/components/use-draft-save", async (orig) => ({
  ...(await orig<typeof import("@/components/use-draft-save")>()),
  useDraftSave: (o: DraftSaveOptions) => { save.opts = o; return { busy: null, note: null, saveDraft: save.draft, saveAndPublish: save.publish, dialog: null, edited: () => {} }; },
  useWorkingDraft: () => null,
}));
vi.mock("@/lib/public", () => ({ version: vi.fn(() => Promise.resolve(null)) }));
// The session's standing: root by default, and a server's own admin, who
// holds no apps grant, where a case says so.
const sess = vi.hoisted(() => ({ areas: null as Record<string, true> | null }));
vi.mock("@/lib/session", () => ({ adminAreas: () => sess.areas, adminServers: () => 1, mayWrite: (area: string) => sess.areas === null || !!sess.areas[area] }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const TOKEN_ADDRESS = "https://oauth2.googleapis.com/token";
const SA = "sa@p.iam.gserviceaccount.com";
const SCOPES = ["https://www.googleapis.com/auth/androidpublisher", "openid"];
// PLAY is the stored document of a REST API server that gets its own token
// with a private key, as the servers list answers it.
const PLAY = {
  apiVersion: "straza.dev/v1beta1", kind: "App",
  metadata: { name: "play", description: "Reviews of the app." },
  server: { name: "play", version: "0" },
  straza: {
    runtime: { kind: "rest", rest: { baseUrl: "https://androidpublisher.googleapis.com", tools: [{ name: "reviews_list", access: "read", description: "Lists the reviews.", request: { method: "GET", path: "/reviews" } }] } },
    credential: { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: TOKEN_ADDRESS, clientId: SA, scopes: SCOPES } },
    limits: { rps: 5 },
  },
} as ManifestDoc;
const STORED = JSON.stringify(PLAY);
// doc answers the stored document with its credential block replaced.
const doc = (credential: unknown) => ({ ...JSON.parse(STORED), straza: { ...JSON.parse(STORED).straza, credential } }) as ManifestDoc;
const HIDDEN = doc({ kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: TOKEN_ADDRESS, clientId: "[REDACTED]" } });
// APPLE signs its own tokens and holds claims, which the form does not
// show. FUTURE holds a grant this console does not know.
const APPLE_TOKEN = { grant: "self_signed", keyId: "2X9R4HXF34", subject: "user", audience: "appstoreconnect-v1", claims: { bid: "com.example.app" } };
const APPLE = doc({ kind: "service_token", serviceToken: APPLE_TOKEN });
const FUTURE = doc({ kind: "service_token", serviceToken: { grant: "mtls_bound", certificate: "client-7" } });
const STATIC = doc({ kind: "static", inject: { as: "header", name: "Authorization", template: "Bearer {{secret}}" } });
const ROWS = ["None", "One shared secret", "Server's own token", "Each person's own token", "Each person's own sign-in"];

const row = (manifest: ManifestDoc): AppRow => ({ id: "a-play", name: "play", runtime: "rest", status: "running", reached_by: [], manifest });
async function open(manifest: ManifestDoc = PLAY, fill?: Partial<CredentialEdit>) {
  vi.mocked(listApps).mockResolvedValue([row(manifest)]);
  render(<TooltipProvider><ChangeSheet app={row(manifest)} which="credential" tools={["reviews_list"]} upstreamTimeout={30} remoteRps={20} fill={fill} onClose={vi.fn()} onSaved={vi.fn()} /></TooltipProvider>);
  await waitFor(() => expect(document.querySelector("[data-change-say]")).toBeNull());
}
const radio = (label: string) => screen.getByRole("radio", { name: label });
const described = (label: string) => document.getElementById(radio(label).getAttribute("aria-describedby") || "")?.textContent ?? "";
const field = (name: string) => screen.getByRole("textbox", { name }) as HTMLInputElement;
const say = (id: string) => document.getElementById(id)?.textContent;
const grant = () => screen.getByRole("combobox", { name: "proves itself with" });
const changeRows = () => [...document.querySelectorAll("[data-change-rows] tbody tr")].map((r) => [...r.children].map((c) => c.textContent));
const nothingYet = () => expect((document.querySelector("[data-change-rows]") as HTMLElement).textContent).toBe(NOTHING_YET);
const published = () => parse(save.publish.mock.calls[0][0][0].doc || "") as unknown;
const hiddenPills = () => [...document.querySelectorAll("[data-hidden-field]")].map((p) => p.getAttribute("data-hidden-field"));
// facts lists the pills at the right of a choice's row.
const facts = (label: string) => [...((radio(label).closest("[data-row]") as HTMLElement).firstElementChild as HTMLElement).querySelectorAll(".rounded-pill")].map((p) => p.textContent);
// formRows reads the rows of the sheet's form: each row's label, the pills
// in it and the values in code. formLines lists the lines in the rows.
const formRows = () => [...document.querySelectorAll("[data-form-row]")].map((r) => [
  r.getAttribute("data-form-row"), [...r.querySelectorAll(".rounded-pill")].map((p) => p.textContent), [...r.querySelectorAll("code")].map((c) => c.textContent),
]);
const formLines = () => [...document.querySelectorAll("[data-form-row] p")].map((p) => p.textContent);
// dangling lists the ids an element's aria-describedby names that are not
// in the page.
const dangling = () => [...document.querySelectorAll("[aria-describedby]")].flatMap((e) => (e.getAttribute("aria-describedby") || "").split(" ").filter((id) => !document.getElementById(id)));
// tipOf opens the help icon of label, reads its sentence and closes it.
async function tipOf(label: string): Promise<string> {
  const icon = screen.getByRole("button", { name: "Help: " + label });
  await userEvent.pointer({ keys: "[MouseLeft]", target: icon });
  const text = screen.getByRole("tooltip").textContent || "";
  await userEvent.pointer({ keys: "[MouseLeft]", target: icon });
  return text;
}

beforeEach(() => {
  vi.clearAllMocks();
  sess.areas = null;
  save.publish.mockResolvedValue(undefined);
  vi.mocked(dryRunApp).mockResolvedValue({ name: "play", tools: [], runtime: "rest", credential: "service_token" });
  vi.mocked(listProviders).mockResolvedValue([]);
  vi.mocked(listSecrets).mockResolvedValue([]);
});

describe("the Change server authentication sheet of a server's own token", () => {
  it("reads the stored block into its fields, with the row's sentence and each hint behind a help icon and the long form under How this works", async () => {
    await open();
    expect(screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"))).toEqual(ROWS);
    expect(radio("Server's own token").getAttribute("aria-checked")).toBe("true");
    expect(screen.queryByText(credentialSay("service_token", ""))).toBeNull();
    expect(await tipOf("Server's own token")).toBe(credentialSay("service_token", ""));
    expect(screen.queryByRole("button", { name: "Help: None" })).toBeNull();
    expect([TOKEN_URL.label, CLIENT_ID.label, TOKEN_SCOPES.label].map((n) => field(n).value)).toEqual([TOKEN_ADDRESS, SA, SCOPES.join(" ")]);
    expect(grant().textContent).toBe(GRANTS.assertion.option);
    expect(say("cs-grant-say")).toBeUndefined();
    expect(await tipOf(GRANT_LABEL)).toBe(GRANTS.assertion.hint);
    for (const words of [TOKEN_URL, CLIENT_ID, TOKEN_SCOPES]) {
      expect(screen.queryByText(words.hint)).toBeNull();
      expect(await tipOf(words.label)).toBe(words.hint);
    }
    expect(screen.getByText("Authorization: Bearer <token>").tagName).toBe("CODE");
    expect(screen.queryByLabelText("secret")).toBeNull();
    expect(hiddenPills()).toEqual([]);
    nothingYet();
    await userEvent.click(screen.getByRole("button", { name: HOW_THIS_WORKS }));
    expect(screen.getByText(credentialMore("service_token", "rest"))).toBeTruthy();
  });

  // The account of a pasted key comes filled in, as a change to publish.
  it("opens with a value filled in, and publishes it with the rest of the block as stored", async () => {
    await open(PLAY, { clientId: "publisher@example-project.iam.gserviceaccount.com" });
    expect(field(CLIENT_ID.label).value).toBe("publisher@example-project.iam.gserviceaccount.com");
    expect(changeRows()).toEqual([["Client id", SA, "publisher@example-project.iam.gserviceaccount.com"]]);
    await waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    const want = JSON.parse(STORED);
    want.straza.credential.serviceToken.clientId = "publisher@example-project.iam.gserviceaccount.com";
    expect(published()).toEqual(want);
  });

  it("publishes a change of the scopes with every other member of the block and the document as stored", async () => {
    await open();
    fireEvent.change(field(TOKEN_SCOPES.label), { target: { value: "openid" } });
    expect(changeRows()).toEqual([["Scopes", SCOPES.join(" "), "openid"]]);
    await waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    const want = JSON.parse(STORED);
    want.straza.credential.serviceToken.scopes = ["openid"];
    expect(published()).toEqual(want);
  });

  it("publishes the other proof with the rest of the block as stored", async () => {
    await open();
    await userEvent.click(grant());
    await userEvent.click(await screen.findByRole("option", { name: GRANTS.secret.option }));
    expect(await tipOf(GRANT_LABEL)).toBe(GRANTS.secret.hint);
    expect(changeRows()).toEqual([["Proves itself with", "a private key", "a client secret"]]);
    await waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    const want = JSON.parse(STORED);
    want.straza.credential.serviceToken.grant = "secret";
    expect(published()).toEqual(want);
  });

  it("shows a masked stored value as an empty field marked hidden, and sends the mask back while the field stays empty", async () => {
    await open(HIDDEN);
    expect(field(CLIENT_ID.label).value).toBe("");
    expect(hiddenPills()).toEqual(["Client id"]);
    expect(screen.getByText("hidden").className).toContain("rounded-pill");
    expect(say("cs-client-id-say")).toBeUndefined();
    nothingYet();
    // A typed value replaces the mask, and the field emptied again keeps it.
    fireEvent.change(field(CLIENT_ID.label), { target: { value: "other" } });
    expect(hiddenPills()).toEqual([]);
    expect(changeRows()).toEqual([["Client id", "[REDACTED]", "other"]]);
    fireEvent.change(field(CLIENT_ID.label), { target: { value: "" } });
    expect(hiddenPills()).toEqual(["Client id"]);
    expect(say("cs-client-id-say")).toBeUndefined();
    nothingYet();
    fireEvent.change(field(TOKEN_SCOPES.label), { target: { value: "openid" } });
    await waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(published()).toEqual({ ...JSON.parse(STORED), straza: { ...JSON.parse(STORED).straza, credential: { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: TOKEN_ADDRESS, clientId: "[REDACTED]", scopes: ["openid"] } } } });
  });

  it("comes back to the stored block as stored when the person picks it again", async () => {
    await open();
    fireEvent.change(field(TOKEN_URL.label), { target: { value: "https://oauth2.example.com/token" } });
    await userEvent.click(radio("None"));
    await userEvent.click(radio("Server's own token"));
    expect(field(TOKEN_URL.label).value).toBe(TOKEN_ADDRESS);
    nothingYet();
  });

  // Each case is a field, what the person types into it, the line under it
  // and the sentence there. strazad is never asked.
  const WRONG: [string, string, string, string, string][] = [
    ["an empty token address", TOKEN_URL.label, "", "cs-token-url-say", TOKEN_URL.empty],
    ["a token address over http", TOKEN_URL.label, "http://oauth2.example.com/token", "cs-token-url-say", TOKEN_URL.https],
    ["a token address with a fragment", TOKEN_URL.label, "https://oauth2.example.com/token#a", "cs-token-url-say", TOKEN_URL.parts],
    ["an empty client id", CLIENT_ID.label, " ", "cs-client-id-say", CLIENT_ID.empty],
    ["a client id over 256 characters", CLIENT_ID.label, "c".repeat(257), "cs-client-id-say", CLIENT_ID.long],
    ["33 scopes", TOKEN_SCOPES.label, Array.from({ length: 33 }, (_, i) => "s" + i).join(" "), "cs-token-scopes-say", TOKEN_SCOPES.many],
    ["a scope with a backslash", TOKEN_SCOPES.label, "a\\b", "cs-token-scopes-say", TOKEN_SCOPES.bad],
    ["one scope twice", TOKEN_SCOPES.label, "openid openid", "cs-token-scopes-say", scopeTwice("openid")],
  ];
  it.each(WRONG)("says what is wrong with %s under the field, and saves nothing", async (_case, name, typed, id, words) => {
    await open();
    vi.mocked(dryRunApp).mockClear();
    expect(field(name).getAttribute("aria-describedby")).toBeNull();
    fireEvent.change(field(name), { target: { value: typed } });
    expect(say(id)).toBe(words);
    expect(field(name).getAttribute("aria-invalid")).toBe("true");
    // The field is described by its line only while the line stands.
    expect(field(name).getAttribute("aria-describedby")).toBe(id);
    expect(dangling()).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(document.activeElement).toBe(field(name));
    expect(save.publish).not.toHaveBeenCalled();
    expect(dryRunApp).not.toHaveBeenCalled();
  });

  it("reads a token the server signs itself into its own fields, and publishes a change with the claims as stored", async () => {
    await open(APPLE);
    expect(grant().textContent).toBe("A token Straza signs");
    expect([KEY_ID, ISSUER, SUBJECT, AUDIENCE].map((w) => field(w.label).value)).toEqual(["2X9R4HXF34", "", "user", "appstoreconnect-v1"]);
    for (const other of [TOKEN_URL, CLIENT_ID, TOKEN_SCOPES]) expect(screen.queryByRole("textbox", { name: other.label })).toBeNull();
    nothingYet();
    fireEvent.change(field(AUDIENCE.label), { target: { value: "appstoreconnect-v2" } });
    expect(changeRows()).toEqual([["Audience", "appstoreconnect-v1", "appstoreconnect-v2"]]);
    await waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(published()).toEqual(doc({ kind: "service_token", serviceToken: { ...APPLE_TOKEN, audience: "appstoreconnect-v2" } }));
  });

  it("asks for an issuer or a subject under the issuer, and takes either", async () => {
    await open(APPLE);
    fireEvent.change(field(SUBJECT.label), { target: { value: "" } });
    expect(say("cs-issuer-say")).toBe("Type an issuer, a subject or both.");
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(document.activeElement).toBe(field(ISSUER.label));
    expect(save.publish).not.toHaveBeenCalled();
    fireEvent.change(field(ISSUER.label), { target: { value: "57246542" } });
    expect(say("cs-issuer-say")).toBeUndefined();
    expect(changeRows()).toEqual([["Issuer", "none", "57246542"], ["Subject", "user", "none"]]);
  });

  it("switches from a private key to a token the server signs itself with that grant's fields alone, and back with nothing changed", async () => {
    await open();
    await userEvent.click(grant());
    await userEvent.click(await screen.findByRole("option", { name: "A token Straza signs" }));
    fireEvent.change(field(ISSUER.label), { target: { value: "57246542" } });
    expect(changeRows()).toEqual([
      ["Proves itself with", "a private key", "a token Straza signs"], ["Token address", TOKEN_ADDRESS, "none"], ["Client id", SA, "none"], ["Scopes", SCOPES.join(" "), "none"], ["Issuer", "none", "57246542"],
    ]);
    await waitFor(() => expect(document.querySelector("[data-dry-chip=ok]")).not.toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(published()).toEqual(doc({ kind: "service_token", serviceToken: { grant: "self_signed", issuer: "57246542" } }));
    await userEvent.click(grant());
    await userEvent.click(await screen.findByRole("option", { name: "A private key" }));
    expect(field(TOKEN_URL.label).value).toBe(TOKEN_ADDRESS);
    nothingYet();
  });

  it("shows a grant it does not know as written, and offers it again after another was picked", async () => {
    await open(FUTURE);
    expect(grant().textContent).toBe("mtls_bound");
    expect(document.body.textContent).not.toMatch(/client secret/i);
    nothingYet();
    await userEvent.click(grant());
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["A client secret", "A private key", "A token Straza signs", "mtls_bound"]);
    await userEvent.click(screen.getByRole("option", { name: "A client secret" }));
    await userEvent.click(grant());
    await userEvent.click(await screen.findByRole("option", { name: "mtls_bound" }));
    nothingYet();
  });

  // Each case is a stored credential and the id of the field the sheet
  // gives the first focus to, "" where the sheet keeps it itself. The help
  // icons never take it.
  const BEARER = { as: "header", name: "Authorization", template: "Bearer {{secret}}" };
  const FIRST: [string, ManifestDoc, string][] = [
    ["a server's own token", PLAY, "cs-token-url"],
    ["a token the server signs itself", APPLE, "cs-key-id"],
    ["no credential", doc(undefined), ""],
    ["one shared secret", STATIC, ""],
    ["each person's own token", doc({ kind: "token", agents: "own", inject: BEARER }), ""],
    ["each person's own sign-in", doc({ kind: "oauth", agents: "sponsor", oauth: { provider: "keycloak" }, inject: BEARER }), "cs-scopes"],
  ];
  it.each(FIRST)("gives the first focus of the sheet of %s to the same place as before the help icons", async (_case, manifest, id) => {
    await open(manifest);
    await waitFor(() => expect(screen.getAllByRole("radio").length).toBeGreaterThan(0));
    await new Promise((r) => setTimeout(r, 20));
    const at = document.activeElement as HTMLElement;
    expect(at.hasAttribute("data-help")).toBe(false);
    if (id) expect(at.id).toBe(id);
    else expect(at.getAttribute("role")).toBe("dialog");
  });

  // Each case is a stored credential and the rows of the sheet's one form
  // table: the label, the pills in the row, the values in code, and the
  // hint behind the help icon beside the label, "" for none. The last
  // column lists the lines that still stand in the rows. Each row stacks
  // its label over its field where its own box is narrower than 640 px.
  const KEYCLOAK = [{ name: "keycloak", scopes: ["openid"], redirect_uri: "http://localhost:8420/v1/connect/callback" }];
  const FORMS: [string, ManifestDoc, [string, string[], string[], string][], string[]][] = [
    ["one shared secret as a bearer", STATIC, [["Sent as", [], [], ""], ["Sends", [], ["Authorization: Bearer <secret>"], ""]], []],
    ["one shared secret in a named header", doc({ kind: "static", inject: { as: "header", name: "X-Api-Key", template: "{{secret}}" } }), [
      ["Sent as", [], [], ""], ["Header name", [], [], ""], ["Sends", [], ["X-Api-Key: <secret>"], ""],
    ], []],
    ["a template kept as written", doc({ kind: "static", inject: { as: "header", name: "Authorization", template: "Token {{secret}}" } }), [
      ["Sent as", [], [], ""], ["Sends", [], [], ""],
    ], ["The header Authorization, written as Token <the secret>."]],
    ["each person's own token", doc({ kind: "token", agents: "own", inject: BEARER }), [
      ["Sent as", [], [], ""], ["Sends", [], ["Authorization: Bearer <the person's token>"], ""], ["Agents with no token of their own", [], [], ""],
    ], ["Refused until a sponsor pastes a token for the agent."]],
    ["each person's own sign-in", doc({ kind: "oauth", agents: "sponsor", oauth: { provider: "keycloak", scopes: ["openid"] }, inject: BEARER }), [
      ["Identity provider", [], ["http://localhost:8420/v1/connect/callback"], ""], ["Scopes", [], [], "The provider's default, editable. Space-separated."], ["Agents with no sign-in of their own", [], [], ""],
    ], ["Register http://localhost:8420/v1/connect/callback at keycloak.", "Once the sponsor allows it under MCP servers on their self-service page."]],
    ["a server's own token", PLAY, [
      [GRANT_LABEL, [], [], GRANTS.assertion.hint], [TOKEN_URL.label, [], [], TOKEN_URL.hint], [CLIENT_ID.label, [], [], CLIENT_ID.hint], [TOKEN_SCOPES.label, ["optional"], [], TOKEN_SCOPES.hint],
      ["Sent as", [], ["Authorization: Bearer <token>"], ""],
    ], []],
    ["a token the server signs itself", APPLE, [
      [GRANT_LABEL, [], [], GRANTS.self_signed.hint], [KEY_ID.label, ["optional"], [], KEY_ID.hint], [ISSUER.label, ["this or a subject"], [], ISSUER.hint], [SUBJECT.label, ["this or an issuer"], [], SUBJECT.hint],
      [AUDIENCE.label, ["optional"], [], AUDIENCE.hint], ["Sent as", [], ["Authorization: Bearer <token>"], ""],
    ], []],
    ["a grant the console does not know", FUTURE, [[GRANT_LABEL, [], [], ""], ["Sent as", [], ["Authorization: Bearer <token>"], ""]], []],
  ];
  it.each(FORMS)("draws the sheet of %s as one ruled form with each hint behind a help icon beside its label", async (_case, manifest, want, lines) => {
    vi.mocked(listProviders).mockResolvedValue(KEYCLOAK);
    await open(manifest);
    await waitFor(() => expect(formRows()).toEqual(want.map(([label, pills, codes]) => [label, pills, codes])));
    const rows = [...document.querySelectorAll("[data-form-row]")] as HTMLElement[];
    expect(new Set(rows.map((r) => r.parentElement)).size).toBe(1);
    for (const r of rows) {
      expect(r.className).toContain("@container");
      expect((r.firstElementChild as HTMLElement).className).toContain("@min-[640px]:grid-cols-[200px_minmax(0,1fr)]");
    }
    expect(formLines()).toEqual(lines);
    expect(dangling()).toEqual([]);
    for (const [label, , , hint] of want) {
      const cells = document.querySelector('[data-form-row="' + label + '"]') as HTMLElement;
      expect([...cells.querySelectorAll("[data-help]")].map((h) => h.getAttribute("data-help"))).toEqual(hint ? [label] : []);
      if (!hint) continue;
      expect(document.body.textContent).not.toContain(hint);
      expect(await tipOf(label)).toBe(hint);
    }
  });
});

describe("the sheet of a server's own admin, whom strazad refuses a change to or from a server's own token", () => {
  beforeEach(() => { sess.areas = {}; });

  it("shows the server's own token off with why on a server of another kind, and a click picks nothing", async () => {
    await open(STATIC);
    const label = "Server's own token";
    expect(radio(label).getAttribute("aria-disabled")).toBe("true");
    expect(facts(label)).toEqual([NOT_AVAILABLE]);
    expect(described(label)).toBe(ONLY_GLOBAL_SETS_TOKEN);
    expect(described(label)).toBe("Only a global admin sets a server's own token.");
    for (const other of ["None", "Each person's own token"]) expect(radio(other).getAttribute("aria-disabled")).toBeNull();
    await userEvent.click(radio(label));
    expect(radio("One shared secret").getAttribute("aria-checked")).toBe("true");
    nothingYet();
  });

  it("shows a stored server's own token read-only, and every other row off with why", async () => {
    await open();
    expect(radio("Server's own token").getAttribute("aria-checked")).toBe("true");
    expect(radio("Server's own token").getAttribute("aria-disabled")).toBeNull();
    for (const other of ROWS.filter((r) => r !== "Server's own token")) {
      expect(radio(other).getAttribute("aria-disabled")).toBe("true");
      expect(facts(other)).toEqual([NOT_AVAILABLE]);
      expect(described(other)).toBe(ONLY_GLOBAL_CHANGES_TOKEN);
    }
    expect(ONLY_GLOBAL_CHANGES_TOKEN).toBe("Only a global admin changes a server's own token.");
    for (const name of [TOKEN_URL.label, CLIENT_ID.label, TOKEN_SCOPES.label]) expect(field(name).readOnly).toBe(true);
    expect([TOKEN_URL.label, CLIENT_ID.label, TOKEN_SCOPES.label].map((n) => field(n).value)).toEqual([TOKEN_ADDRESS, SA, SCOPES.join(" ")]);
    expect(grant().hasAttribute("disabled")).toBe(true);
    await userEvent.click(radio("None"));
    expect(radio("Server's own token").getAttribute("aria-checked")).toBe("true");
    nothingYet();
    await userEvent.click(screen.getByRole("button", { name: "Save and publish" }));
    expect(save.publish).not.toHaveBeenCalled();
  });

  it("shows a stored token the server signs itself read-only", async () => {
    await open(APPLE);
    for (const w of [KEY_ID, ISSUER, SUBJECT, AUDIENCE]) expect(field(w.label).readOnly).toBe(true);
    expect(grant().hasAttribute("disabled")).toBe(true);
    nothingYet();
  });
});
