import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ServerOverview } from "./server-overview";
import { TooltipProvider } from "@/components/ui/tooltip";
import { outageError, storedError } from "@/test/stored-fixture";
import { ApiError, type AppRow, type Credential, type SecretRow, listRoles, listSecrets, removeSecret, setSecret } from "@/lib/api";
import { notify } from "@/lib/notify";
import { proofOf } from "@/lib/rest-wizard-words";
import { setTimeZone } from "@/lib/timezone";

// The person of this suite may change the server. The seats that may not are
// in read-only-seat.test.tsx.
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), mayChange: () => true }));
vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), listSecrets: vi.fn(), listRoles: vi.fn(), setSecret: vi.fn(), removeSecret: vi.fn(), listUsers: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("@/components/origin-line", () => ({ OriginLine: () => null }));

// play-publisher is a REST API server that gets its own token at the token
// address of its document, with a private key. Two roles reach it.
const play: AppRow = {
  id: "01a09150", name: "play-publisher", runtime: "rest", version: "1.0.0", status: "running", tools: [], reached_by: ["play-readers", "play-writers"],
  url: "https://androidpublisher.googleapis.com/androidpublisher/v3",
  manifest: {
    metadata: { name: "play-publisher" },
    straza: {
      runtime: { kind: "rest", rest: { baseUrl: "https://androidpublisher.googleapis.com/androidpublisher/v3", tools: [] } },
      credential: { kind: "service_token", serviceToken: { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com" } },
    },
  },
};
const shared: SecretRow = { id: "s-5d2a", scope: "app", role: "", fingerprint: "5d2a", set_at: "2026-09-11T12:00:00Z" };
const forRole: SecretRow = { id: "s-b7e2", scope: "role", role: "play-readers", fingerprint: "b7e2", set_at: "2026-09-04T08:00:00Z" };

const card = () => screen.getByRole("region", { name: "Server authentication" });

// parts reads what an element draws in order: a run of text as its words,
// a chip as its tone and its word, a pill, a tag and code by their shape,
// a help icon as i and its label, and any other button by its name.
function parts(el: Element): string[] {
  const out: string[] = [];
  let text = "";
  const flush = () => { const t = text.replace(/\s+/g, " ").trim(); if (t) out.push(t); text = ""; };
  const walk = (n: Node) => {
    for (const c of n.childNodes) {
      if (c.nodeType === Node.TEXT_NODE) { text += c.textContent; continue; }
      if (!(c instanceof Element)) continue;
      const shape = c.matches("button[data-help]") ? "i " + c.getAttribute("data-help")
        : c.matches("button") ? "button " + c.textContent
          : c.matches("[data-tone]") ? c.getAttribute("data-tone") + " " + c.textContent
            : c.matches(".rounded-pill") ? "pill " + c.textContent
              : c.matches("code") ? "code " + c.textContent
                : c.querySelector(":scope > svg") ? "tag " + c.textContent : "";
      if (shape) { flush(); out.push(shape); } else walk(c);
    }
  };
  walk(el);
  flush();
  return out;
}

// rows reads the card's ruled table as label to the parts of its value,
// and labels the parts of each label in order.
const rows = (): Record<string, string[]> => Object.fromEntries([...card().querySelectorAll("dt")].map((dt) => [dt.textContent || "", parts(dt.nextElementSibling as Element)]));
const labels = () => [...card().querySelectorAll("dt")].map(parts);

// roles reads the Per-role secrets block: the parts of its head, its
// column heads or null where it draws no table, and each row's cells.
function roles(): { head: string[]; cols: string[] | null; rows: string[][][] } {
  const box = card().querySelector("[data-role-secrets]") as HTMLElement;
  const table = box.querySelector("table");
  return {
    head: parts(box.querySelector("[data-role-head]") as HTMLElement),
    cols: table ? [...table.querySelectorAll("th")].map((th) => th.textContent || "") : null,
    rows: table ? [...table.querySelectorAll("tbody tr")].map((tr) => [...tr.querySelectorAll("td")].map(parts)) : [],
  };
}

// tip opens a help icon, reads its sentence and closes it again.
async function tip(icon: HTMLElement): Promise<string> {
  fireEvent.click(icon);
  const text = (await screen.findByRole("tooltip")).textContent || "";
  fireEvent.click(icon);
  await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull());
  return text;
}
// tips reads the sentence of every help icon inside an element, by label.
async function tips(el: HTMLElement): Promise<Record<string, string>> {
  const out: Record<string, string> = {};
  for (const icon of el.querySelectorAll<HTMLElement>("button[data-help]")) out[icon.getAttribute("data-help") || ""] = await tip(icon);
  return out;
}

const onRefused = vi.fn();
const mount = (app: AppRow = play) => render(<TooltipProvider><ServerOverview app={app} upstreamTimeout={30} remoteRps={20} globalAdmin onChange={vi.fn()} onRefused={onRefused} /></TooltipProvider>);
const settled = () => waitFor(() => expect(card().textContent).not.toContain("Reading the stored credential."));

const TYPE_HELP = "The server sees one identity. Straza's audit keeps the person or agent.";
const TYPE = ["tag Server's own token", "pill one identity"];
// TOKEN is where and how play-publisher gets its token.
const TOKEN: Record<string, string[]> = {
  "Proves itself with": ["pill a private key"], "Token address": ["code https://oauth2.googleapis.com/token"],
  "Client id": ["code sa@p.iam.gserviceaccount.com"], Scopes: ["pill none"],
};
const SENT = ["code Authorization: Bearer <token>"];
const NOT_STORED = ["warn not stored", "button Set one"];
const stored = (date: string, fingerprint: string) => ["ok stored", "pill " + date, "code " + fingerprint + "…", "button Set it again", "button Remove"];
const REPLACES = "A role's own secret replaces the shared one for that role's calls.";
const HEAD = ["Per-role secrets", "i Per-role secrets", "button Add for a role"];
const COLS = ["Role", "Fingerprint", "State", ""];
const NONE = [[["None"]]];
// roleRow is a role's row as parts. The fingerprint cell's title carries
// the full stamp of when the secret was set, which sets reads.
const roleRow = (role: string, fingerprint: string, state: string[] = []) => [["tag " + role], ["code " + fingerprint + "…"], state, ["button Remove"]];
const sets = () => [...card().querySelectorAll("[data-role-secrets] tbody tr")].map((tr) => tr.querySelectorAll("td")[1]?.getAttribute("title"));

describe("the Server authentication card of a server that gets its own token", () => {
  beforeEach(() => vi.clearAllMocks());

  // Each case is the stored rows, the card's ruled rows and its Per-role
  // secrets table as they render.
  const cases: [string, SecretRow[], Record<string, string[]>, string[][][]][] = [
    ["no stored secret", [], { Type: TYPE, ...TOKEN, "Sent as": SENT, "Private key": NOT_STORED }, NONE],
    ["the server's secret", [shared], { Type: TYPE, ...TOKEN, "Sent as": SENT, "Private key": stored("2026-09-11 12:00:00 UTC", "5d2a") }, NONE],
    ["a role's secret", [forRole], { Type: TYPE, ...TOKEN, "Sent as": SENT, "Private key": NOT_STORED }, [roleRow("play-readers", "b7e2")]],
  ];
  it.each(cases)("reads true with %s and offers Set for the server and for a role", async (_case, secrets, want, roleRows) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount();
    await settled();
    expect(rows()).toEqual(want);
    expect(roles()).toEqual({ head: HEAD, cols: COLS, rows: roleRows });
    expect(sets()).toEqual(roleRows === NONE ? [undefined] : ["2026-09-04 08:00:00 UTC"]);
    expect(card().querySelectorAll("[data-warn], [data-sub]")).toHaveLength(0);
  });

  // The token block shows after the Type row: the token address and the
  // client id as code, the grant as a pill, and the scopes as code or the
  // pill none.
  const tokenOf = (serviceToken: NonNullable<Credential["serviceToken"]>): AppRow => ({ ...play, manifest: { ...play.manifest, straza: { ...play.manifest?.straza, credential: { kind: "service_token", serviceToken } } } });
  const blocks: [string, AppRow, string, Record<string, string[]>][] = [
    ["a private key and no scopes", play, "Private key", TOKEN],
    ["a client secret and two scopes", tokenOf({ grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "play", scopes: ["read", "write"] }), "Client secret", {
      "Proves itself with": ["pill a client secret"], "Token address": ["code https://login.example.com/token"],
      "Client id": ["code play"], Scopes: ["code read write"],
    }],
    ["a private key, a subject and an audience", tokenOf({ grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", subject: "anna@example.com", audience: "https://a.example.com" }), "Private key", {
      ...TOKEN, Subject: ["code anna@example.com"], Audience: ["code https://a.example.com"],
    }],
    ["a token it signs itself for an individual key", tokenOf({ grant: "self_signed", keyId: "2X9R4HXF34", subject: "user", audience: "appstoreconnect-v1" }), "Private key", {
      "Proves itself with": ["pill a token Straza signs"], "Key id": ["code 2X9R4HXF34"], Subject: ["code user"], Audience: ["code appstoreconnect-v1"],
    }],
    ["a token it signs itself with an issuer and claims", tokenOf({ grant: "self_signed", issuer: "57246542", claims: { bid: "com.example.app", tenant: "a, b" } }), "Private key", {
      "Proves itself with": ["pill a token Straza signs"], Issuer: ["code 57246542"], "Fixed claims": ["code bid=com.example.app", "code tenant=a, b"],
    }],
    ["a grant the console does not know", tokenOf({ grant: "mtls_bound", clientId: "play" }), "Secret", { "Proves itself with": ["pill mtls_bound"], "Client id": ["code play"] }],
  ];
  it.each(blocks)("shows where the server gets its token with %s", async (_case, app, secret, want) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(app);
    await settled();
    expect(labels()).toEqual([["Type", "i Type"], ...Object.keys(want).map((label) => [label]), ["Sent as"], [secret, "i " + secret]]);
    const got = rows();
    expect(Object.fromEntries(Object.keys(want).map((k) => [k, got[k]]))).toEqual(want);
    // The help beside the label of the stored secret says which value fits.
    expect(await tip(within(card()).getByRole("button", { name: "Help: " + secret }))).toBe(proofOf(app.manifest?.straza?.credential?.serviceToken?.grant).takes.hint);
  });

  // The Add for a role door opens where a role holds an access row on the
  // server, and the card reads no roles of its own.
  const doors: [string, AppRow, string[]][] = [
    ["roles that reach the server", play, HEAD],
    ["no role that reaches the server", { ...play, reached_by: [] }, ["Per-role secrets", "i Per-role secrets"]],
  ];
  it.each(doors)("offers a role's secret with %s", async (_case, app, want) => {
    vi.mocked(listSecrets).mockResolvedValue([shared]);
    mount(app);
    await settled();
    expect(roles()).toEqual({ head: want, cols: COLS, rows: NONE });
    expect(await tips(card().querySelector("[data-role-head]") as HTMLElement)).toEqual({ "Per-role secrets": REPLACES });
    expect(listRoles).not.toHaveBeenCalled();
  });

  it("says removing the server's secret refuses calls until one is set again, with the focus on Cancel", async () => {
    vi.mocked(listSecrets).mockResolvedValue([shared, forRole]);
    mount();
    await settled();
    fireEvent.click(within(card()).getAllByRole("button", { name: "Remove" })[0]);
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading").textContent).toBe("Remove the private key?");
    expect(dialog.querySelector("p")?.textContent).toBe("Calls are refused until a private key is set again. Roles with their own secret keep working.");
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Remove private key"]);
    await waitFor(() => expect(document.activeElement).toBe(within(dialog).getByRole("button", { name: "Cancel" })));
  });

  // Each case is the way of a server's own token, or a kind that is none,
  // and the word its toasts and its Remove dialog say of the server's row.
  it.each<[string, AppRow, string]>([
    ["a client secret", tokenOf({ grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "play" }), "client secret"],
    ["a private key", play, "private key"],
    ["a token Straza signs", tokenOf({ grant: "self_signed", subject: "user" }), "private key"],
    ["a grant the console does not know", tokenOf({ grant: "mtls_bound" }), "secret"],
    ["one shared secret", { ...play, manifest: { straza: { runtime: { kind: "rest" }, credential: { kind: "static", inject: { as: "header", name: "X-Api-Key" } } } } }, "shared secret"],
  ])("names the server's row by its way in the toasts and the Remove dialog, for %s", async (_case, app, word) => {
    vi.mocked(listSecrets).mockResolvedValue([shared]);
    vi.mocked(setSecret).mockResolvedValue(shared);
    vi.mocked(removeSecret).mockResolvedValue(undefined as never);
    mount(app);
    await settled();
    fireEvent.click(screen.getByRole("button", { name: "Set it again" }));
    fireEvent.change(screen.getByLabelText("secret"), { target: { value: "not-a-real-secret" } });
    fireEvent.click(screen.getByRole("button", { name: "Store it" }));
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith("The " + word + " for play-publisher is stored."));
    await settled();
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading").textContent).toBe("Remove the " + word + "?");
    fireEvent.click(within(dialog).getAllByRole("button")[1]);
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith("The " + word + " for play-publisher was removed."));
  });

  it("asks a server with a client secret for the secret the token address expects", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    const secretGrant: AppRow = { ...play, manifest: { ...play.manifest, straza: { ...play.manifest?.straza, credential: { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "play" } } } } };
    render(<TooltipProvider><ServerOverview app={secretGrant} upstreamTimeout={30} remoteRps={20} globalAdmin onChange={vi.fn()} onRefused={onRefused} /></TooltipProvider>);
    await settled();
    fireEvent.click(screen.getByRole("button", { name: "Set one" }));
    fireEvent.click(await screen.findByRole("button", { name: "Store it" }));
    expect(screen.getByRole("alert").textContent).toBe("Type the client secret the token address expects.");
  });

  it.each([
    ["signs its own tokens", "self_signed", "Paste the private key this server signs its tokens with."],
    ["has a grant the console does not know", "mtls_bound", "Type the secret the server expects."],
  ])("asks a server that %s for its secret in that grant's words", async (_case, grant, want) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(tokenOf({ grant, issuer: "57246542" }));
    await settled();
    fireEvent.click(screen.getByRole("button", { name: "Set one" }));
    fireEvent.click(await screen.findByRole("button", { name: "Store it" }));
    expect(screen.getByRole("alert").textContent).toBe(want);
    expect(card().textContent).not.toMatch(/client secret/i);
  });

  // A server that signs its own tokens takes one key for all of it. A key
  // of a role stored earlier stands as not used, whatever it was saved for
  // and whether the role still reaches the server, and may be removed.
  const signer = tokenOf({ grant: "self_signed", keyId: "2X9R4HXF34", subject: "user" });
  const ONE_KEY_HEAD = ["Per-role secrets", "pill one key for the whole server", "i one key for the whole server"];
  const ownKey: SecretRow = { ...shared, kind: "service_token" };
  it.each<[string, SecretRow[], string[][][]]>([
    ["no key of a role", [ownKey], []],
    ["a role's key", [ownKey, { ...forRole, kind: "service_token" }], [roleRow("play-readers", "b7e2", ["pill not used"])]],
    ["a role's row saved to be sent", [ownKey, { ...forRole, kind: "static" }], [roleRow("play-readers", "b7e2", ["pill not used"])]],
    ["the key of a role that no longer reaches it", [ownKey, { ...forRole, role: "old-readers", kind: "service_token" }], [roleRow("old-readers", "b7e2", ["pill not used"])]],
  ])("offers no key for a role on a server that signs its own tokens, with %s stored", async (_case, secrets, want) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(signer);
    await settled();
    expect(roles()).toEqual({ head: ONE_KEY_HEAD, cols: want.length ? COLS : null, rows: want });
    expect(await tips(card().querySelector("[data-role-head]") as HTMLElement)).toEqual({ "one key for the whole server": "The server signs with one key, so a role cannot have a key of its own." });
    expect(screen.queryByRole("button", { name: "Add for a role" })).toBeNull();
  });

  it.each([
    ["the server's key", 0, "Calls are refused until a private key is set again."],
    ["a role's key", 1, "Nothing reads it. Removing it changes no call. The stored value is deleted."],
  ])("says what removing %s does on a server that signs its own tokens", async (_case, at, want) => {
    vi.mocked(listSecrets).mockResolvedValue([ownKey, { ...forRole, kind: "service_token" }]);
    mount(signer);
    await settled();
    fireEvent.click(within(card()).getAllByRole("button", { name: "Remove" })[at]);
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.querySelector("p")?.textContent).toBe(want);
  });

  it("asks a server with a private key for the key, and hands the route's refusal on", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount();
    await settled();
    fireEvent.click(screen.getByRole("button", { name: "Set one" }));
    fireEvent.click(await screen.findByRole("button", { name: "Store it" }));
    expect(screen.getByRole("alert").textContent).toBe("Paste the private key this server signs its token request with.");
    expect(setSecret).not.toHaveBeenCalled();
    const refused = new ApiError("play-publisher takes a private key, and the value is not one Straza can read. Store an RSA private key in PEM form, or Google's key file as it was downloaded.", 400);
    vi.mocked(setSecret).mockRejectedValue(refused);
    fireEvent.change(screen.getByLabelText("secret"), { target: { value: "{" } });
    fireEvent.click(screen.getByRole("button", { name: "Store it" }));
    await waitFor(() => expect(onRefused).toHaveBeenCalledWith(refused));
    expect(setSecret).toHaveBeenCalledWith("01a09150", "{", "");
  });

  // A secret that landed and that Straza could not load yet closes the
  // field and reads the rows again. Another 503 keeps the field.
  it.each([
    ["the server's secret, stored but not loaded", "Set one", storedError(), false],
    ["the server's secret, refused with another 503", "Set one", outageError(), true],
  ])("hands %s on, with the field to enter it only when nothing landed", async (_case, door, err, open) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    vi.mocked(setSecret).mockRejectedValue(err);
    mount();
    await settled();
    const reads = vi.mocked(listSecrets).mock.calls.length;
    fireEvent.click(screen.getByRole("button", { name: door }));
    fireEvent.change(screen.getByLabelText("secret"), { target: { value: "words" } });
    fireEvent.click(screen.getByRole("button", { name: "Store it" }));
    await waitFor(() => expect(onRefused).toHaveBeenCalledWith(err));
    await waitFor(() => expect(listSecrets).toHaveBeenCalledTimes(reads + (open ? 0 : 1)));
    expect(screen.queryByLabelText("secret") !== null).toBe(open);
  });

  it.each([
    ["stored but not loaded", storedError(), 1],
    ["refused with another 503", outageError(), 0],
  ])("reads the rows again after a removal that was %s", async (_case, err, more) => {
    vi.mocked(listSecrets).mockResolvedValue([shared]);
    vi.mocked(removeSecret).mockRejectedValue(err);
    mount();
    await settled();
    const reads = vi.mocked(listSecrets).mock.calls.length;
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    fireEvent.click(await screen.findByRole("button", { name: "Remove private key" }));
    await waitFor(() => expect(onRefused).toHaveBeenCalledWith(err));
    await waitFor(() => expect(listSecrets).toHaveBeenCalledTimes(reads + more));
  });

  // The set form says the value is stored encrypted as a pill beside the
  // input, with the sentence behind its help icon and no line under it.
  it.each([
    ["the server's secret", "Set one", ["pill stored encrypted", "i stored encrypted", "button Store it", "button Cancel"]],
    ["a role's secret", "Add for a role", ["button Pick an application role", "pill stored encrypted", "i stored encrypted", "button Store it", "button Cancel"]],
  ])("says %s is stored encrypted beside the input", async (_case, door, want) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount();
    await settled();
    fireEvent.click(screen.getByRole("button", { name: door }));
    const form = card().querySelector("[data-secret-form]") as HTMLElement;
    expect(parts(form)).toEqual(want);
    expect(form.querySelector("input")?.nextElementSibling?.textContent).toBe("stored encrypted");
    expect(await tips(form)).toEqual({ "stored encrypted": "Stored encrypted. Never shown again." });
    expect(card().textContent).not.toContain("Never shown again.");
  });
});

const header = { as: "header", name: "Authorization", template: "Bearer {{secret}}" };
const withCred = (credential: Credential): AppRow => ({ ...play, manifest: { ...play.manifest, straza: { ...play.manifest?.straza, credential } } });
const staticServer = withCred({ kind: "static", inject: header });
const agentsShared = withCred({ kind: "token", agents: "shared", inject: header });
const agentsOwn = withCred({ kind: "token", inject: header });
const signIn = withCred({ kind: "oauth", oauth: { provider: "keycloak" }, inject: header });
const noCredential = withCred({ kind: "none" });
const clientSecret = withCred({ kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "play" } });
const noManifest: AppRow = { ...play, manifest: undefined };
// oneProcess is a command or container server of play-publisher's name,
// which runs every call on the secret it started with.
const oneProcess = (kind: string): AppRow => ({ ...play, runtime: kind, url: "", manifest: { metadata: { name: "play-publisher" }, straza: { runtime: { kind }, credential: { kind: "static", inject: { as: "env", name: "API_KEY" } } } } });
const sent: SecretRow = { ...shared, kind: "static" };
const fetched: SecretRow = { ...shared, kind: "service_token" };

describe("the Type row", () => {
  beforeEach(() => vi.clearAllMocks());

  // Each case is a credential, the parts of the Type label and value, and
  // the sentence behind its help icon. The pill is the wizard's fact of
  // the same choice.
  const cases: [string, AppRow, string[], string[], Record<string, string>][] = [
    ["no credential", noCredential, ["Type", "i Type"], ["tag None", "pill no credential"], { Type: "No credential is sent." }],
    ["one shared secret", staticServer, ["Type", "i Type"], ["tag One shared secret", "pill one identity"], { Type: TYPE_HELP }],
    ["each person's own token", agentsOwn, ["Type", "i Type"], ["tag Each person's own token", "pill each person"], { Type: "People paste theirs under MCP servers on their self-service page." }],
    ["each person's own sign-in", signIn, ["Type"], ["tag Each person's own sign-in", "pill each person"], {}],
    ["the server's own token", play, ["Type", "i Type"], TYPE, { Type: TYPE_HELP }],
    ["a manifest not known here", noManifest, ["Type"], ["Not known here: the console cannot read a stored manifest for this server. The rows below are what Straza holds."], {}],
  ];
  it.each(cases)("reads %s as a tag and its fact", async (_case, app, label, value, help) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(app);
    await settled();
    expect(labels()[0]).toEqual(label);
    expect(rows().Type).toEqual(value);
    expect(await tips(card().querySelector("dt") as HTMLElement)).toEqual(help);
    expect(card().textContent).not.toContain(help.Type || "no sentence");
  });
});

describe("the Sent as row", () => {
  beforeEach(() => vi.clearAllMocks());

  const inject = (name: string, template: string) => ({ as: "header", name, template });
  const bearer = inject("Authorization", "Bearer {{secret}}");
  const basic = inject("Authorization", "Basic {{secret}}");
  const named = inject("X-Api-Key", "{{secret}}");
  const written = inject("Authorization", "Token {{secret}}");
  // Each case is a credential and the Sent as value: the code the wizard's
  // Sends preview shows for the same setting, a server's own token as its
  // bearer in code, and in words what the preview cannot write, a header
  // written in another form and an environment variable.
  const cases: [string, Credential, string[]][] = [
    ["one shared secret as a bearer", { kind: "static", inject: bearer }, ["code Authorization: Bearer <secret>"]],
    ["one shared secret as basic auth", { kind: "static", inject: basic }, ["code Authorization: Basic <secret>"]],
    ["one shared secret in a named header", { kind: "static", inject: named }, ["code X-Api-Key: <secret>"]],
    ["one shared secret alone in Authorization", { kind: "static", inject: inject("Authorization", "{{secret}}") }, ["code Authorization: <secret>"]],
    ["each person's own token as a bearer", { kind: "token", inject: bearer }, ["code Authorization: Bearer <the person's token>"]],
    ["each person's own token as basic auth", { kind: "token", inject: basic }, ["code Authorization: Basic <the person's token>"]],
    ["each person's own token in a named header", { kind: "token", inject: named }, ["code X-Api-Key: <the person's token>"]],
    ["each person's own sign-in as a bearer", { kind: "oauth", oauth: { provider: "keycloak" }, inject: bearer }, ["code Authorization: Bearer <the person's token>"]],
    ["each person's own sign-in in a named header", { kind: "oauth", oauth: { provider: "keycloak" }, inject: named }, ["code X-Api-Key: <the person's token>"]],
    ["the server's own token", { kind: "service_token", serviceToken: { grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "play" } }, ["code Authorization: Bearer <token>"]],
    ["one shared secret written in another form", { kind: "static", inject: written }, ["The header Authorization, written as Token <the secret>."]],
    ["each person's own token written in another form", { kind: "token", inject: written }, ["The header Authorization, written as Token <the person's token>."]],
    ["one shared secret in an environment variable", { kind: "static", inject: { as: "env", name: "API_KEY", template: "{{secret}}" } }, ["Variable API_KEY"]],
  ];
  it.each(cases)("reads %s", async (_case, credential, want) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(withCred(credential));
    await settled();
    expect(rows()["Sent as"]).toEqual(want);
  });

  it("draws no Sent as row where no credential is sent", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(noCredential);
    await settled();
    expect(rows()["Sent as"]).toBeUndefined();
  });
});

describe("the row of the stored secret", () => {
  beforeEach(() => vi.clearAllMocks());

  const OTHER_CALLS = "Saved for another credential type. Calls are refused until it is stored again.";
  const OTHER_AGENTS = "Saved for another credential type. Agents that fall back to it are refused until it is stored again.";
  const UNUSED = "This credential type does not read it. Remove it or let agents fall back to it.";
  const DATE = "pill 2026-09-11 12:00:00 UTC";
  const KEPT = ["code 5d2a…", "button Set it again", "button Remove"];
  const STORED = stored("2026-09-11 12:00:00 UTC", "5d2a");

  // Each case is the server, its stored rows, the label of the row, its
  // parts, and the sentences behind its help icons. The label is the
  // wizard's word for what is stored.
  const cases: [string, AppRow, SecretRow[], string, string[], Record<string, string>][] = [
    ["a server's own token with a client secret, none stored", clientSecret, [], "Client secret", NOT_STORED, {}],
    ["a server's own token with a private key, stored", play, [fetched], "Private key", STORED, {}],
    ["one shared secret, stored", staticServer, [sent], "Secret", STORED, {}],
    ["one shared secret, none stored", staticServer, [], "Secret", NOT_STORED, {}],
    ["a row that names no type", staticServer, [shared], "Secret", STORED, {}],
    ["one shared secret saved for a token address", staticServer, [fetched], "Secret", ["warn other type", "danger calls refused", "i calls refused", DATE, ...KEPT], { "calls refused": OTHER_CALLS }],
    ["a server's own token with its row saved to be sent", play, [sent], "Private key", ["warn other type", "danger calls refused", "i calls refused", DATE, ...KEPT], { "calls refused": OTHER_CALLS }],
    ["agents on the shared secret with its row saved for a token address", agentsShared, [fetched], "Secret for agents", ["warn other type", "danger agents refused", "i agents refused", DATE, ...KEPT], { "agents refused": OTHER_AGENTS }],
    ["agents on the shared secret, stored", agentsShared, [sent], "Secret for agents", STORED, {}],
    ["agents on the shared secret, none stored", agentsShared, [], "Secret for agents", NOT_STORED, {}],
    ["each person's own token, none stored", agentsOwn, [], "Secret for agents", ["pill kept per person"], {}],
    ["each person's own sign-in, none stored", signIn, [], "Secret for agents", ["pill kept per person"], {}],
    ["each person's own token with a shared secret stored", agentsOwn, [fetched], "Secret for agents", ["pill not used", "i not used", DATE, ...KEPT], { "not used": UNUSED }],
    ["no credential, none stored", noCredential, [], "Secret", ["pill none"], {}],
    ["no credential with a shared secret stored", noCredential, [shared], "Secret", ["pill not used", "i not used", DATE, ...KEPT], { "not used": UNUSED }],
    ["a manifest not known here, none stored", noManifest, [], "Secret", NOT_STORED, {}],
  ];
  it.each(cases)("reads %s", async (_case, app, secrets, label, want, help) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(app);
    await settled();
    expect(rows()[label]).toEqual(want);
    expect(rows()["Stored here"]).toBeUndefined();
    const dd = [...card().querySelectorAll("dt")].find((dt) => dt.textContent === label)?.nextElementSibling as HTMLElement;
    expect(await tips(dd)).toEqual(help);
    expect(card().querySelectorAll("[data-warn], [data-sub]")).toHaveLength(0);
  });

  it("says the stored credential is being read, then why it could not be", async () => {
    let fail: (e: unknown) => void = () => {};
    vi.mocked(listSecrets).mockReturnValue(new Promise((_, reject) => { fail = reject; }));
    mount(staticServer);
    expect(rows().Secret).toEqual(["Reading the stored credential."]);
    expect(card().querySelector("[data-role-secrets] table")).toBeNull();
    fail(new ApiError("the store is locked", 500));
    await settled();
    expect(rows().Secret).toEqual(["The stored credential could not be read: the store is locked. Reload the page to try again."]);
  });
});

describe("the Per-role secrets table", () => {
  beforeEach(() => vi.clearAllMocks());

  const UNUSED = "This credential type does not read it. Remove it or let agents fall back to it.";
  const readersSent: SecretRow = { ...forRole, kind: "static" };
  const readersFetched: SecretRow = { ...forRole, kind: "service_token" };
  const writers: SecretRow = { id: "s-c4f1", scope: "role", role: "play-writers", fingerprint: "c4f1", set_at: "2026-09-05T08:00:00Z" };
  // notes-readers holds no access row on play-publisher, and old-readers
  // is a role that no longer exists.
  const notesRow: SecretRow = { id: "s-9a01", scope: "role", role: "notes-readers", kind: "service_token", fingerprint: "9a01", set_at: "2026-09-06T08:00:00Z" };
  const notesSent: SecretRow = { ...notesRow, kind: "static" };
  const oldRow: SecretRow = { id: "s-0d17", scope: "role", role: "old-readers", kind: "service_token", fingerprint: "0d17", set_at: "2026-09-07T08:00:00Z" };

  // states reads the State cell of each role's row, and help the sentence
  // behind the help icon of each State cell that carries one.
  const states = () => Object.fromEntries(roles().rows.map((r) => [r[0][0].slice(4), r[2]]));
  const help = async () => {
    const out: Record<string, string> = {};
    for (const tr of card().querySelectorAll<HTMLElement>("[data-role-secrets] tbody tr")) {
      const icon = tr.querySelectorAll("td")[2]?.querySelector<HTMLElement>("button[data-help]");
      if (icon) out[tr.querySelector("td")?.textContent || ""] = await tip(icon);
    }
    return out;
  };
  const OTHER = ["warn other type", "i other type"];
  const NO_ACCESS = ["warn no access", "i no access"];
  const NOT_USED = ["pill not used", "i not used"];
  const calls = (role: string) => "Saved for another credential type. Calls by " + role + " are refused until it is stored again or removed.";
  const agents = (role: string) => "Saved for another credential type. Agents in " + role + " are refused until it is stored again or removed.";
  const noAccess = (role: string) => role + " gives no access to this server. Remove its secret.";

  // Each case is the server, its stored rows, the State cell of each
  // role's row, and the sentence behind each State cell's help icon.
  const cases: [string, AppRow, SecretRow[], Record<string, string[]>, Record<string, string>][] = [
    ["a server's own token with a role's row saved to be sent", play, [readersSent], { "play-readers": OTHER }, { "play-readers": calls("play-readers") }],
    ["a server's own token with two roles' rows saved to be sent", play, [readersSent, { ...writers, kind: "static" }],
      { "play-readers": OTHER, "play-writers": OTHER }, { "play-readers": calls("play-readers"), "play-writers": calls("play-writers") }],
    ["a server's own token with a role's row of each type", play, [readersSent, { ...writers, kind: "service_token" }],
      { "play-readers": OTHER, "play-writers": [] }, { "play-readers": calls("play-readers") }],
    ["agents on the shared secret with a role's row saved for a token address", agentsShared, [sent, readersFetched], { "play-readers": OTHER }, { "play-readers": agents("play-readers") }],
    ["agents on the shared secret with two roles' rows saved for a token address", agentsShared, [sent, readersFetched, { ...writers, kind: "service_token" }],
      { "play-readers": OTHER, "play-writers": OTHER }, { "play-readers": agents("play-readers"), "play-writers": agents("play-writers") }],
    ["a credential that reads no stored row, with a role's row", agentsOwn, [readersFetched], { "play-readers": NOT_USED }, { "play-readers": UNUSED }],
    ["a command server with a role's row saved for a token address", oneProcess("command"), [sent, readersFetched], { "play-readers": ["pill not used"] }, {}],
    ["a container server with a role's row saved for a token address", oneProcess("oci"), [sent, readersFetched], { "play-readers": ["pill not used"] }, {}],
    ["rows that name no type", staticServer, [shared, forRole], { "play-readers": [] }, {}],
    // A role with no access row on this server marks its row, where a
    // role's secret is read for each call. A command or a container server
    // marks none, because the process can start on that row.
    ["a role that does not reach the server", play, [fetched, readersFetched, notesRow], { "play-readers": [], "notes-readers": NO_ACCESS }, { "notes-readers": noAccess("notes-readers") }],
    ["a role that no longer exists", play, [fetched, oldRow], { "old-readers": NO_ACCESS }, { "old-readers": noAccess("old-readers") }],
    ["two roles with no access", play, [fetched, notesRow, oldRow], { "notes-readers": NO_ACCESS, "old-readers": NO_ACCESS }, { "notes-readers": noAccess("notes-readers"), "old-readers": noAccess("old-readers") }],
    ["a role with no access beside a row saved to be sent", play, [fetched, notesRow, readersSent],
      { "notes-readers": NO_ACCESS, "play-readers": OTHER }, { "notes-readers": noAccess("notes-readers"), "play-readers": calls("play-readers") }],
    ["a role with no access whose row was saved to be sent", play, [fetched, notesSent], { "notes-readers": NO_ACCESS }, { "notes-readers": noAccess("notes-readers") }],
    ["a role with no access on a credential that reads no role row", agentsOwn, [notesRow], { "notes-readers": NOT_USED }, { "notes-readers": UNUSED }],
    ["a role with no access on a command server", oneProcess("command"), [sent, notesSent], { "notes-readers": [] }, {}],
    ["a role with no access on a container server", oneProcess("oci"), [sent, notesSent], { "notes-readers": [] }, {}],
  ];
  it.each(cases)("marks the State of %s", async (_case, app, secrets, want, sentences) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(app);
    await settled();
    expect(states()).toEqual(want);
    expect(await help()).toEqual(sentences);
    expect(card().querySelectorAll("[data-warn]")).toHaveLength(0);
  });

  // The table fits the card with no floor, so it never scrolls sideways:
  // Fingerprint is 76 px, State fits other type with its help icon,
  // the last column fits Remove, and the Role column takes the rest, room
  // for a name of 20 characters at a 1380 px window. It cuts a longer
  // name. The fingerprint cell carries the full stamp of when the secret
  // was set as its title.
  it("draws each role's row as its tag, fingerprint, state and Remove, and cuts a long name", async () => {
    const long = "billing-audit-for-the-northern-region-and-its-subsidiaries";
    vi.mocked(listSecrets).mockResolvedValue([shared, { ...writers, role: long }]);
    mount({ ...play, reached_by: [...(play.reached_by || []), long] });
    await settled();
    expect(roles()).toEqual({ head: HEAD, cols: COLS, rows: [roleRow(long, "c4f1")] });
    const table = card().querySelector("[data-role-secrets] table") as HTMLElement;
    expect(table.className).toContain("table-fixed");
    expect(table.className).not.toContain("min-w-");
    expect([...table.querySelectorAll("colgroup col")].map((c) => c.className)).toEqual(["", "w-[76px]", "w-[130px]", "w-[78px]"]);
    const cells = table.querySelectorAll("tbody td");
    const tag = cells[0].querySelector("span") as HTMLElement;
    expect(tag.getAttribute("title")).toBe(long);
    expect(tag.querySelector(".truncate")?.textContent).toBe(long);
    expect([cells[1].textContent, cells[1].getAttribute("title")]).toEqual(["c4f1…", "2026-09-05 08:00:00 UTC"]);
    expect(cells[1].className).toContain("whitespace-nowrap");
  });

  // The stamp in the fingerprint cell's title is the one of the console's
  // zone.
  describe("in the zone the console shows", () => {
    const tz = process.env.TZ;
    afterEach(() => {
      setTimeZone("utc");
      process.env.TZ = tz;
    });
    const late: SecretRow = { ...forRole, set_at: "2026-09-04T23:30:00Z" };
    it.each([
      ["utc", "2026-09-04 23:30:00 UTC"],
      ["local", "2026-09-05 01:30:00 +02:00"],
    ] as const)("stamps a role's secret in %s", async (zone, stamp) => {
      process.env.TZ = "Europe/Prague";
      setTimeZone(zone);
      vi.mocked(listSecrets).mockResolvedValue([shared, late]);
      mount();
      await settled();
      expect(roles().rows).toEqual([roleRow("play-readers", "b7e2")]);
      expect(sets()).toEqual([stamp]);
    });
  });

  // Where each person's own token or sign-in is the credential and agents
  // do not fall back to a shared secret, no role's secret is read: no
  // table, one pill with the reason behind its help icon.
  it.each([
    ["token", agentsOwn, "Each person's own token is the credential."],
    ["sign-in", signIn, "Each person's own sign-in is the credential."],
  ])("says per-role secrets are not used here on each person's own %s", async (_case, app, sentence) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(app);
    await settled();
    expect(roles()).toEqual({ head: ["Per-role secrets", "pill not used here", "i not used here"], cols: null, rows: [] });
    expect(await tips(card().querySelector("[data-role-head]") as HTMLElement)).toEqual({ "not used here": sentence });
  });

  it("draws no Per-role secrets block on a server with no credential and no role's secret", async () => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    mount(noCredential);
    await settled();
    expect(card().querySelector("[data-role-secrets]")).toBeNull();
  });

  // The server's own row of the other type changes no call when removed. A
  // role's row of the other type keeps the words of any role's row, since
  // its removal lets that role's calls fall back to the server's row.
  const UNUSED_REMOVE = "Nothing reads it while this credential type is set. Removing it changes no call. The stored value is deleted.";
  const removals: [string, AppRow, SecretRow[], number, string][] = [
    ["the server's row saved to be sent", play, [sent], 0, UNUSED_REMOVE],
    ["a role's row on a credential that reads no role row", agentsOwn, [readersSent], 0, UNUSED_REMOVE],
    ["a role's row saved to be sent", play, [fetched, readersSent], 1, "Calls by play-readers fall back to the private key."],
    ["the row of a role with no access here", play, [fetched, notesRow], 1, "Nothing reads it. Removing it changes no call. The stored value is deleted."],
    ["a role's row with the manifest not known", noManifest, [shared, forRole], 1, "Calls by play-readers fall back to the shared secret. With none stored they run without one."],
    ["a role's row with the shared secret read", play, [fetched, readersFetched], 1, "Calls by play-readers fall back to the private key."],
    ["a role's row on a server with a client secret", clientSecret, [fetched, readersFetched], 1, "Calls by play-readers fall back to the client secret."],
    ["a role's row on a server with one shared secret", staticServer, [sent, readersSent], 1, "Calls by play-readers fall back to the shared secret."],
    ["an agents' role's row with the shared secret read", agentsShared, [sent, readersSent], 1, "Agents in play-readers fall back to the shared secret."],
    ["a role's row with the shared secret saved for the other type", play, [sent, readersFetched], 1,
      "Calls by play-readers are refused until the private key is stored again. The stored one was saved for the other credential type."],
    ["an agents' role's row with the shared secret saved for the other type", agentsShared, [fetched, readersSent], 1,
      "Agents in play-readers are refused until the shared secret is stored again. The stored one was saved for the other credential type."],
    ["a role's row with no shared secret", play, [readersFetched], 0, "Calls by play-readers are refused until a private key is set."],
    ["an agents' role's row with no shared secret", agentsShared, [readersSent], 0, "Agents in play-readers are refused until a shared secret is set."],
  ];
  it.each(removals)("says what removing %s does", async (_case, app, secrets, at, want) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(app);
    await settled();
    fireEvent.click(within(card()).getAllByRole("button", { name: "Remove" })[at]);
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.querySelector("p")?.textContent).toBe(want);
  });

  // A command or a container server runs every call on one secret: its own,
  // or the first role's by name when it has none. Removing the one it runs
  // on stops it or starts it on the next, and removing any other changes no
  // call. A row saved for the other type keeps the words of any server.
  const STOPS = "The server stops until a secret is set again.";
  const startsOn = (role: string) => "The server starts again on the secret of " + role + ", and every call runs on it.";
  const SHARED_FIRST = "No call uses this secret while the shared one is stored.";
  const runsOn = (role: string) => "No call uses this secret. The server runs on the secret of " + role + ".";
  const NO_READER = "Nothing reads it. Removing it changes no call. The stored value is deleted.";
  const one: [string, SecretRow[], number, string][] = [
    ["the shared secret with no role's secret", [sent], 0, STOPS],
    ["the shared secret with a role's secret", [sent, readersSent], 0, startsOn("play-readers")],
    ["the shared secret with two roles' secrets", [sent, readersSent, notesSent], 0, startsOn("notes-readers")],
    ["the shared secret with a role's secret saved for the other type", [sent, readersFetched], 0, STOPS],
    ["a role's secret beside the shared one", [sent, notesSent], 1, SHARED_FIRST],
    ["a role's secret beside a shared one saved for the other type", [fetched, readersSent], 1, SHARED_FIRST],
    ["the only role's secret", [readersSent], 0, STOPS],
    ["the first role's secret with another role's", [notesSent, readersSent], 0, startsOn("play-readers")],
    ["the first role's secret, listed last", [readersSent, notesSent], 1, startsOn("play-readers")],
    ["the first role's secret with another role's saved for the other type", [notesSent, readersFetched], 0, STOPS],
    ["the second role's secret", [notesSent, readersSent], 1, runsOn("notes-readers")],
    ["the second role's secret after one saved for the other type", [{ ...notesSent, kind: "service_token" }, readersSent], 1, NO_READER],
    ["a shared secret saved for the other type", [fetched, readersSent], 0, UNUSED_REMOVE],
    ["a role's secret saved for the other type", [sent, readersFetched], 1, "Calls by play-readers fall back to the shared secret."],
  ];
  it.each(["command", "oci"].flatMap((runtime) => one.map(([name, secrets, at, want]) => [runtime, name, secrets, at, want] as const)))("on a %s server says what removing %s does", async (runtime, _case, secrets, at, want) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(oneProcess(runtime));
    await settled();
    fireEvent.click(within(card()).getAllByRole("button", { name: "Remove" })[at]);
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.querySelector("p")?.textContent).toBe(want);
  });

  // Removing the shared secret says roles with their own keep working only
  // while every role's row is one a call reads.
  const shares: [string, AppRow, SecretRow[], string][] = [
    ["a server's own token with a role's row no call reads", play, [fetched, readersSent], "Calls are refused until a private key is set again."],
    ["agents on the shared secret with a role's row no call reads", agentsShared, [sent, { ...forRole, kind: "service_token" }],
      "Agents with no token or sign-in of their own are refused until a secret is set again."],
    ["a server's own token whose role rows are all read", play, [fetched, { ...forRole, kind: "service_token" }],
      "Calls are refused until a private key is set again. Roles with their own secret keep working."],
    ["agents on the shared secret whose role rows are all read", agentsShared, [sent, readersSent],
      "Agents with no token or sign-in of their own are refused until a secret is set again. Roles with their own secret keep working."],
  ];
  it.each(shares)("says what removing the shared secret does on %s", async (_case, app, secrets, want) => {
    vi.mocked(listSecrets).mockResolvedValue(secrets);
    mount(app);
    await settled();
    fireEvent.click(within(card()).getAllByRole("button", { name: "Remove" })[0]);
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.querySelector("p")?.textContent).toBe(want);
  });
});

describe("the Per-role secrets head by runtime", () => {
  beforeEach(() => vi.clearAllMocks());

  // A command or a container server is one process, which runs every call
  // on the secret it started with, so no role's secret replaces it.
  const ONE_PROCESS = "This server is one process. It runs every call on its own secret, and on the first role's by name when it has none.";
  const env: Credential = { kind: "static", inject: { as: "env", name: "API_KEY" } };
  const cases: [string, string, Credential, string][] = [
    ["remote server", "remote", env, REPLACES],
    ["rest server", "rest", env, REPLACES],
    ["command server", "command", env, ONE_PROCESS],
    ["oci server", "oci", env, ONE_PROCESS],
    ["remote server whose agents fall back to the shared secret", "remote", { kind: "token", agents: "shared", inject: header }, "A role's own secret replaces the shared one for that role's agents."],
  ];
  it.each(cases)("says on a %s what a role's secret does", async (_case, kind, credential, want) => {
    vi.mocked(listSecrets).mockResolvedValue([]);
    const app: AppRow = { ...play, runtime: kind, url: "", manifest: { metadata: { name: "play-publisher" }, straza: { runtime: { kind }, credential } } };
    mount(app);
    await settled();
    expect(roles().rows).toEqual(NONE);
    expect(await tips(card().querySelector("[data-role-head]") as HTMLElement)).toEqual({ "Per-role secrets": want });
  });
});
