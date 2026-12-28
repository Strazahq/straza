import * as React from "react";
import { beforeEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { CredentialStep } from "./credential-step";
import { stepFields } from "./form-schema";
import { useWizardForm } from "./use-wizard-form";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { ProviderRow } from "@/lib/api";
import { EMPTY_FORM, type Form, buildManifest, manifestYAML } from "@/lib/manifest";
import { CLIENT_ID, FROM_FILE, GRANTS, GRANT_LABEL, ISSUER, KEY_ID, AUDIENCE, SUBJECT, SERVICE_TOKEN, TOKEN_SCOPES, TOKEN_URL, scopeTwice } from "@/lib/rest-wizard-words";
import { credentialMore } from "@/lib/runtime-words";
import {
  AGENTS_SECRET_HINT, AGENT_ROWS, BASIC_NOTE, CALLER_NOT_HERE, CHANGE_ON_PAGE, CREDENTIAL_CHOICES, CREDENTIAL_MORE, ENV_WARNING_SHORT, HOW_THIS_WORKS, NOT_AVAILABLE, NO_PROVIDER_YET,
  PROVIDERS_UNREAD, SECRET_HINT, STORED_ENCRYPTED, STORED_NOW, STORE_AGAIN_LINE, credentialSay, oauthMore,
} from "@/lib/words";

const URL_ = "http://demo-tools:3001/mcp";
const KEYCLOAK: ProviderRow[] = [{ name: "keycloak", scopes: ["openid", "profile"], redirect_uri: "http://localhost:8420/v1/connect/callback" }];
const LABEL: Record<string, string> = Object.fromEntries([...CREDENTIAL_CHOICES, SERVICE_TOKEN].map((c) => [c.kind, c.label]));
const FACT: Record<string, string> = Object.fromEntries([...CREDENTIAL_CHOICES, SERVICE_TOKEN].map((c) => [c.kind, c.fact]));

type Note = { kind: string; text: string };

// Step draws the Credential step over the wizard's own form, started on
// the Server step's answers, with the manifest the fold shows. Check runs
// the step's checks as the wizard's Next does. note is what the OpenAPI
// file's reader said of the credential it led to.
function Step({ start, providers = KEYCLOAK, installed = "", note }: { start: Partial<Form>; providers?: ProviderRow[] | null; installed?: string; note?: Note }) {
  const { form, f, field, set } = useWizardForm();
  React.useEffect(() => { form.reset({ ...EMPTY_FORM, name: "scout-tools", ...start }); }, [form, start]);
  const yaml = manifestYAML(buildManifest(f));
  return (
    <TooltipProvider>
      <CredentialStep f={f} errors={form.formState.errors} control={form.control} field={field} set={set} providers={providers} installed={installed} dry={{ state: "idle" }} yaml={yaml} note={note} />
      <button type="button" onClick={() => void form.trigger(stepFields("credential", f))}>Check</button>
    </TooltipProvider>
  );
}

const REMOTE: Partial<Form> = { url: URL_ };
const COMMAND: Partial<Form> = { mode: "command", runtime: "command", exec: "/usr/local/bin/mcp-server" };
const OCI: Partial<Form> = { mode: "oci", runtime: "oci", image: "ghcr.io/org/server:1.2" };
const REST: Partial<Form> = { runtime: "rest" };
const radio = (name: string) => screen.getByRole("radio", { name });
const box = (name: string) => screen.getByRole("textbox", { name });
const choose = async (combo: string, option: string) => {
  await userEvent.click(screen.getByRole("combobox", { name: combo }));
  await userEvent.click(await screen.findByRole("option", { name: option }));
};
const manifest = () => (document.querySelector("[data-manifest]") as HTMLElement).textContent || "";
const row = (kind: string) => document.querySelector('[data-row="' + kind + '"]') as HTMLElement;
// rowFields maps each row that has its fields open to their text.
const rowFields = () => Object.fromEntries([...document.querySelectorAll("[data-row-fields]")].map((b) => [(b.parentElement as HTMLElement).dataset.row, b.textContent]));
// labels lists the field labels inside el, in the order they are drawn.
const labels = (el: HTMLElement) => [...el.querySelectorAll("label, span.font-semibold")].filter((l) => !l.closest('[role="radio"]')).map((l) => l.textContent);
// described is the line a radio row is described by, or "" without one.
const described = (name: string) => {
  const id = radio(name).getAttribute("aria-describedby");
  return id ? (document.getElementById(id) as HTMLElement).textContent : "";
};
const sends = () => (document.querySelector("[data-sends]") as HTMLElement).textContent;
// rowHead is the line of a choice's row with its radio, and facts the pills at
// its right.
const rowHead = (kind: string) => row(kind).firstElementChild as HTMLElement;
const facts = (kind: string) => [...rowHead(kind).querySelectorAll(".rounded-pill")].map((p) => p.textContent);
// headTips names the help icons on the lines of the choices.
const headTips = () => [...document.querySelectorAll("[data-row] > :first-child [data-help]")].map((h) => h.getAttribute("data-help"));
// tipOf opens the help icon of label inside el, reads its sentence and
// closes it again.
async function tipOf(el: HTMLElement, label: string): Promise<string> {
  const icon = within(el).getByRole("button", { name: "Help: " + label });
  await userEvent.pointer({ keys: "[MouseLeft]", target: icon });
  const text = screen.getByRole("tooltip").textContent || "";
  await userEvent.pointer({ keys: "[MouseLeft]", target: icon });
  return text;
}
// formRows reads the rows of the form under a picked choice: each row's
// label, the pills in it and the values in code.
const formRows = (el: HTMLElement) => [...el.querySelectorAll("[data-form-row]")].map((r) => [
  r.getAttribute("data-form-row"), [...r.querySelectorAll(".rounded-pill")].map((p) => p.textContent), [...r.querySelectorAll("code")].map((c) => c.textContent),
]);
// formLines lists the lines that stand in the rows of a form.
const formLines = (el: HTMLElement) => [...el.querySelectorAll("[data-form-row] p")].map((p) => p.textContent);
// oneTable says the rows of a form share one parent, so they read as one
// table, and that each row lays its label beside its field only where its
// own box is 640 px wide or wider. A row with a pill beside its field
// gives the field the 560 px of every other field and the pill a column
// of its own to the right.
const oneTable = (el: HTMLElement) => {
  const rows = [...el.querySelectorAll("[data-form-row]")] as HTMLElement[];
  expect(new Set(rows.map((r) => r.parentElement)).size).toBe(1);
  for (const r of rows) {
    expect(r.className).toContain("@container");
    const aside = r.querySelector("[data-form-aside]");
    expect((r.firstElementChild as HTMLElement).className).toContain(aside ? "@min-[640px]:grid-cols-[200px_minmax(0,560px)_auto]" : "@min-[640px]:grid-cols-[200px_minmax(0,1fr)]");
    expect(r.innerHTML).not.toMatch(/\bsm:grid-cols/);
  }
};
// asideOf is the text of the column right of a field's box, which the
// field's box itself does not hold.
const asideOf = (input: HTMLElement) => {
  const cell = input.parentElement as HTMLElement;
  expect(cell.textContent).toBe("");
  return (cell.nextElementSibling as HTMLElement | null)?.matches("[data-form-aside]") ? cell.nextElementSibling?.textContent : null;
};
// dangling lists the ids an element's aria-describedby names that are not
// in the page.
const dangling = () => [...document.querySelectorAll("[aria-describedby]")].flatMap((e) => (e.getAttribute("aria-describedby") || "").split(" ").filter((id) => !document.getElementById(id)));
const OAUTH_SCOPES_HINT = "The provider's default, editable. Space-separated.";
const REGISTER = "Register http://localhost:8420/v1/connect/callback at keycloak.";

// head and tail are the parts of every expected document around the
// credential block, as buildManifest writes them for each runtime.
const head = (runtime: string) =>
  "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata:\n  name: scout-tools\nserver:\n  name: scout-tools\n  version: \"0\"\nstraza:\n  runtime:\n" + runtime;
const TAIL = "  exposure:\n    tools:\n      - \"*\"\n";
const ON_REMOTE = "    kind: remote\n    remote:\n      url: " + URL_ + "\n";
const ON_COMMAND = "    kind: command\n    command:\n      exec: /usr/local/bin/mcp-server\n";
const ON_OCI = "    kind: oci\n    oci:\n      image: ghcr.io/org/server:1.2\n";
const ON_REST = "    kind: rest\n";
const inject = (as: string, name: string, template: string) => "    inject:\n      as: " + as + "\n      name: " + name + "\n      template: \"" + template + "\"\n";

// Each case is the Server step's answers, what the person does on the
// Credential step, and the whole app.yaml the step sends for them. The
// documents are written out in full, so the same answers always send the
// same manifest.
const cases: [string, Partial<Form>, () => Promise<void>, string][] = [
  ["no credential", REMOTE, async () => {}, head(ON_REMOTE) + TAIL],
  ["one shared secret as a bearer", REMOTE, async () => {
    await userEvent.click(radio(LABEL.static));
    await userEvent.type(screen.getByLabelText("secret"), "hunter2");
  }, head(ON_REMOTE) + "  credential:\n    kind: static\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  ["one shared secret in a named header", REMOTE, async () => {
    await userEvent.click(radio(LABEL.static));
    await choose("sent as", "A named header");
    await userEvent.type(box("header name"), "X-Demo-Key");
  }, head(ON_REMOTE) + "  credential:\n    kind: static\n" + inject("header", "X-Demo-Key", "{{secret}}") + TAIL],
  ["one shared secret as basic auth", REMOTE, async () => {
    await userEvent.click(radio(LABEL.static));
    await choose("sent as", "Basic auth in Authorization");
  }, head(ON_REMOTE) + "  credential:\n    kind: static\n" + inject("header", "Authorization", "Basic {{secret}}") + TAIL],
  ["one shared secret a command reads", COMMAND, async () => {
    await userEvent.click(radio(LABEL.static));
    await userEvent.type(box("variable name"), "API_TOKEN");
  }, head(ON_COMMAND) + "  credential:\n    kind: static\n" + inject("env", "API_TOKEN", "{{secret}}") + TAIL],
  ["one shared secret a container reads", OCI, async () => {
    await userEvent.click(radio(LABEL.static));
    await userEvent.type(box("variable name"), "API_TOKEN");
  }, head(ON_OCI) + "  credential:\n    kind: static\n" + inject("env", "API_TOKEN", "{{secret}}") + TAIL],
  ["each person's own token", REMOTE, async () => {
    await userEvent.click(radio(LABEL.token));
  }, head(ON_REMOTE) + "  credential:\n    kind: token\n    agents: own\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  ["each person's own token with the agents' shared secret", REMOTE, async () => {
    await userEvent.click(radio(LABEL.token));
    await userEvent.click(radio("Use this server's shared secret"));
    await userEvent.type(screen.getByLabelText("secret"), "shared-1");
  }, head(ON_REMOTE) + "  credential:\n    kind: token\n    agents: shared\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  ["each person's own sign-in", REMOTE, async () => {
    await userEvent.click(radio(LABEL.oauth));
  }, head(ON_REMOTE) + "  credential:\n    kind: oauth\n    agents: sponsor\n    oauth:\n      provider: keycloak\n      scopes:\n        - openid\n        - profile\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  // A REST API server sends the secret in a header, as a remote one does.
  // Its runtime block comes from its tools, which this step does not draw.
  ["one shared secret as a bearer on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.static));
    await userEvent.type(screen.getByLabelText("secret"), "hunter2");
  }, head(ON_REST) + "  credential:\n    kind: static\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  ["one shared secret in a named header on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.static));
    await choose("sent as", "A named header");
    await userEvent.type(box("header name"), "X-Api-Key");
  }, head(ON_REST) + "  credential:\n    kind: static\n" + inject("header", "X-Api-Key", "{{secret}}") + TAIL],
  ["each person's own token on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.token));
  }, head(ON_REST) + "  credential:\n    kind: token\n    agents: own\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  ["each person's own sign-in on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.oauth));
  }, head(ON_REST) + "  credential:\n    kind: oauth\n    agents: sponsor\n    oauth:\n      provider: keycloak\n      scopes:\n        - openid\n        - profile\n" + inject("header", "Authorization", "Bearer {{secret}}") + TAIL],
  // A server's own token writes its block and no inject. The client
  // secret or the private key never enters the document.
  ["a server's own token with a client secret on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.service_token));
    await userEvent.type(box(TOKEN_URL.label), "https://login.example.com/oauth2/token");
    await userEvent.type(box(CLIENT_ID.label), "invoices-client");
    await userEvent.type(screen.getByLabelText("secret"), "hunter2");
  }, head(ON_REST) + "  credential:\n    kind: service_token\n    serviceToken:\n      grant: secret\n      tokenUrl: https://login.example.com/oauth2/token\n      clientId: invoices-client\n" + TAIL],
  ["a server's own token with a private key and scopes on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.service_token));
    await userEvent.type(box(TOKEN_URL.label), "https://oauth2.googleapis.com/token");
    await choose("proves itself with", GRANTS.assertion.option);
    await userEvent.type(box(CLIENT_ID.label), "sa@p.iam.gserviceaccount.com");
    await userEvent.type(box(TOKEN_SCOPES.label), "https://www.googleapis.com/auth/cloud-platform  openid");
    fireEvent.change(screen.getByLabelText("secret"), { target: { value: "-----BEGIN PRIVATE KEY-----\nhunter2\n-----END PRIVATE KEY-----\n" } });
  }, head(ON_REST) + "  credential:\n    kind: service_token\n    serviceToken:\n      grant: assertion\n      tokenUrl: https://oauth2.googleapis.com/token\n      clientId: sa@p.iam.gserviceaccount.com\n      scopes:\n        - https://www.googleapis.com/auth/cloud-platform\n        - openid\n" + TAIL],
  ["a token the server signs itself on a REST API server", REST, async () => {
    await userEvent.click(radio(LABEL.service_token));
    await choose("proves itself with", GRANTS.self_signed.option);
    await userEvent.type(box(KEY_ID.label), "2X9R4HXF34");
    await userEvent.type(box(SUBJECT.label), "user");
    await userEvent.type(box(AUDIENCE.label), "appstoreconnect-v1");
    await userEvent.type(screen.getByLabelText("secret"), "not-a-real-secret");
  }, head(ON_REST) + "  credential:\n    kind: service_token\n    serviceToken:\n      grant: self_signed\n      keyId: 2X9R4HXF34\n      subject: user\n      audience: appstoreconnect-v1\n" + TAIL],
];

describe("the Credential step of Add MCP server", () => {
  beforeEach(() => { document.body.innerHTML = ""; });

  it.each(cases)("sends the same manifest as before for %s", async (_case, start, act, want) => {
    render(<Step start={start} />);
    await act();
    expect(manifest()).toBe(want);
    expect(manifest()).not.toMatch(/hunter2|shared-1/);
  });

  it("draws one row per choice with its fact as a pill, and opens the fields of the picked row under it", async () => {
    render(<Step start={REMOTE} />);
    expect(screen.getByRole("radiogroup", { name: "credential" })).toBeTruthy();
    for (const c of CREDENTIAL_CHOICES) {
      expect(radio(c.label).textContent).toBe(c.label);
      expect(facts(c.kind)).toEqual([c.fact]);
      expect(rowHead(c.kind).querySelector(".font-mono")).toBeNull();
      expect(radio(c.label).getAttribute("aria-disabled")).toBeNull();
    }
    // The picked None asks nothing, and its sentence sits behind the help
    // icon beside its name.
    expect(rowFields()).toEqual({});
    expect(headTips()).toEqual([LABEL.none]);
    expect(screen.queryByText("Nothing to set for this choice.")).toBeNull();
    expect(screen.getByText(HOW_THIS_WORKS)).toBeTruthy();

    await userEvent.click(radio(LABEL.static));
    expect(Object.keys(rowFields())).toEqual(["static"]);
    expect(headTips()).toEqual([LABEL.static]);
    expect(within(row("static")).getByLabelText("secret").getAttribute("type")).toBe("password");
    expect(labels(row("static"))).toEqual(["Secret", "Sent as", "Sends"]);
    expect(sends()).toBe("SendsAuthorization: Bearer <secret>");

    await userEvent.click(radio(LABEL.token));
    expect(Object.keys(rowFields())).toEqual(["token"]);
    expect(headTips()).toEqual([LABEL.token]);
    expect(labels(row("token"))).toEqual(["Sent as", "Sends", "Stored now", "Agents with no token of their own"]);
    expect([...row("token").querySelectorAll("[data-row-fields] .rounded-pill")].map((p) => p.textContent)).toEqual(["nothing yet", "each person pastes their own"]);
    expect(sends()).toBe("SendsAuthorization: Bearer <the person's token>");
    // Only the picked agents row says its line.
    expect(described(LABEL.token)).toBe("");
    expect(described(AGENT_ROWS.token[0].name)).toBe(AGENT_ROWS.token[0].line);
    for (const r of AGENT_ROWS.token.slice(1)) expect(described(r.name)).toBe("");
    await userEvent.click(radio(AGENT_ROWS.token[2].name));
    expect(described(AGENT_ROWS.token[2].name)).toBe(AGENT_ROWS.token[2].line);
    expect(described(AGENT_ROWS.token[0].name)).toBe("");
    expect(labels(row("token"))).toEqual(["Sent as", "Sends", "Stored now", "Agents with no token of their own", "Secret for agents"]);

    await userEvent.click(radio(LABEL.oauth));
    expect(Object.keys(rowFields())).toEqual(["oauth"]);
    expect(headTips()).toEqual([LABEL.oauth]);
    expect(rowFields().oauth).toContain(REGISTER);
    expect(labels(row("oauth"))).toEqual(["Provider", "Scopes", "Agents with no sign-in of their own"]);
    // The agents' shared choice carries over from the token row.
    expect(described(AGENT_ROWS.oauth[2].name)).toBe(AGENT_ROWS.oauth[2].line);
  });

  it("previews what a named header or basic auth sends as it is typed", async () => {
    render(<Step start={REMOTE} />);
    await userEvent.click(radio(LABEL.static));
    await choose("sent as", "A named header");
    expect(sends()).toBe("Sends<name>: <secret>");
    expect(labels(row("static"))).toEqual(["Secret", "Sent as", "Header name", "Sends"]);
    await userEvent.type(box("header name"), "X-Demo-Key");
    expect(sends()).toBe("SendsX-Demo-Key: <secret>");
    await choose("sent as", "Basic auth in Authorization");
    expect(sends()).toBe("SendsAuthorization: Basic <secret>" + BASIC_NOTE);
  });

  it("shows the one way a container reads the secret as a fact, not a picker", async () => {
    render(<Step start={OCI} />);
    await userEvent.click(radio(LABEL.static));
    expect(screen.queryByRole("combobox", { name: "sent as" })).toBeNull();
    expect(within(row("static")).getByText("an environment variable").className).toContain("rounded-pill");
    expect(labels(row("static"))).toEqual(["Secret", "Sent as", "Variable name", "Sends"]);
    expect(sends()).toBe("Sends<name>=<secret>");
    await userEvent.type(box("variable name"), "API_TOKEN");
    expect(sends()).toBe("SendsAPI_TOKEN=<secret>");
    expect(within(row("static")).getByText(ENV_WARNING_SHORT)).toBeTruthy();
  });

  // Each case is the Server step's answers, the identity providers as read,
  // a choice that is not available there, and the reason its row gives.
  const off: [string, Partial<Form>, ProviderRow[] | null, string, string][] = [
    ["a token on a command server", COMMAND, KEYCLOAK, "token", CALLER_NOT_HERE],
    ["a sign-in on a command server", COMMAND, KEYCLOAK, "oauth", CALLER_NOT_HERE],
    ["a token on a container server", OCI, KEYCLOAK, "token", CALLER_NOT_HERE],
    ["a sign-in on a container server", OCI, KEYCLOAK, "oauth", CALLER_NOT_HERE],
    ["a sign-in with no identity provider set up", REMOTE, [], "oauth", NO_PROVIDER_YET],
    ["a sign-in on a REST API server with no identity provider set up", REST, [], "oauth", NO_PROVIDER_YET],
    ["a sign-in when the identity providers could not be read", REMOTE, null, "oauth", PROVIDERS_UNREAD],
  ];
  it.each(off)("keeps %s as a row that is not available and says why", async (_case, start, providers, kind, why) => {
    render(<Step start={start} providers={providers} />);
    const label = LABEL[kind];
    expect(radio(label).getAttribute("aria-disabled")).toBe("true");
    expect(radio(label).textContent).toBe(label);
    expect(facts(kind)).toEqual([NOT_AVAILABLE]);
    expect(described(label)).toBe(why);
    await userEvent.click(radio(label));
    expect(radio(LABEL.none).getAttribute("aria-checked")).toBe("true");
    expect(rowFields()).toEqual({});
    expect(headTips()).toEqual([LABEL.none]);
    expect(manifest()).not.toContain("credential:");
  });

  // One shared secret's long form names the health checks only where
  // Straza runs them with the secret.
  const more: [string, Partial<Form>, string][] = [
    ["a remote server", REMOTE, credentialMore("static", "remote")],
    ["a REST API server", REST, "Straza keeps it encrypted and adds it to every call. The server sees one identity. Straza's audit keeps the person or agent. Rotation is setting it again. A different secret for one role can be set on the server's page later."],
  ];
  it.each(more)("says how one shared secret works on %s under How this works", async (_case, start, words) => {
    render(<Step start={{ ...start, cred: "static" }} />);
    await userEvent.click(screen.getByText(HOW_THIS_WORKS));
    const fold = (screen.getByText(HOW_THIS_WORKS).closest("[data-slot=collapsible]") || document.body).textContent || "";
    expect(fold).toContain(words);
    expect(fold.includes("health checks")).toBe(start === REMOTE);
  });

  it("opens both caller rows on a REST API server with the fields of a remote one", async () => {
    render(<Step start={REST} />);
    for (const kind of ["token", "oauth"]) {
      expect(radio(LABEL[kind]).getAttribute("aria-disabled")).toBeNull();
      expect(facts(kind)).toEqual(["each person"]);
    }
    await userEvent.click(radio(LABEL.token));
    expect(Object.keys(rowFields())).toEqual(["token"]);
    expect(labels(row("token"))).toEqual(["Sent as", "Sends", "Stored now", "Agents with no token of their own"]);
    expect(sends()).toBe("SendsAuthorization: Bearer <the person's token>");
    await userEvent.click(radio(LABEL.oauth));
    expect(Object.keys(rowFields())).toEqual(["oauth"]);
    expect(labels(row("oauth"))).toEqual(["Provider", "Scopes", "Agents with no sign-in of their own"]);
    expect(rowFields().oauth).toContain(REGISTER);
  });

  // Each case is a caller kind on a runtime and its long form under How
  // this works. On a REST API server the API itself takes the person's
  // token or the provider's, and a pasted token is not tested.
  const callerMore: [string, Partial<Form>, string, string][] = [
    ["a token on a remote server", REMOTE, "token", CREDENTIAL_MORE.token],
    ["a token on a REST API server", REST, "token", "Each person pastes a token the API issued to them, once, under MCP servers on their self-service page. Straza encrypts it and adds it to that person's calls, so two people are two identities at the API. Straza does not test it."],
    ["a sign-in on a remote server", REMOTE, "oauth", oauthMore("keycloak", "http://localhost:8420/v1/connect/callback", "remote")],
    ["a sign-in on a REST API server", REST, "oauth", "Each person signs in once at keycloak, an identity provider you registered a client at, and every call carries their own token, so two people are two identities at the API. The API must accept that provider's tokens. Register http://localhost:8420/v1/connect/callback at the provider."],
  ];
  it.each(callerMore)("says how %s works under How this works", async (_case, start, kind, words) => {
    render(<Step start={start} />);
    await userEvent.click(radio(LABEL[kind]));
    await userEvent.click(screen.getByText(HOW_THIS_WORKS));
    const fold = (screen.getByText(HOW_THIS_WORKS).closest("[data-slot=collapsible]") || document.body).textContent || "";
    expect(fold).toContain(words);
    expect(fold.includes("The API must accept")).toBe(start === REST && kind === "oauth");
  });

  it("opens the server's own token on a REST API server with its fields in order, the secret labelled by the proof", async () => {
    render(<Step start={REST} />);
    expect(radio(LABEL.service_token).getAttribute("aria-disabled")).toBeNull();
    expect(radio(LABEL.service_token).textContent).toBe("Server's own token");
    expect(facts("service_token")).toEqual(["one identity"]);
    expect(described(LABEL.service_token)).toBe("");
    await userEvent.click(radio(LABEL.service_token));
    expect(Object.keys(rowFields())).toEqual(["service_token"]);
    expect(credentialSay("service_token", "")).toBe("Straza adds a short-lived token to every call. It gets the token at a token address or signs it itself.");
    expect(await tipOf(rowHead("service_token"), LABEL.service_token)).toBe(credentialSay("service_token", ""));
    expect(labels(row("service_token"))).toEqual(["Proves itself with", "Token address", "Client id", "Scopes", "Client secret", "Sent as"]);
    expect(box(TOKEN_URL.label).getAttribute("placeholder")).toBe("https://");
    // A field that is right has no line under it.
    for (const id of ["mw-token-url-say", "mw-client-id-say", "mw-token-scopes-say", "mw-grant-say", "mw-secret-say"]) expect(document.getElementById(id)).toBeNull();
    // The proof is a picker of three, the client secret first.
    expect(screen.getByRole("combobox", { name: "proves itself with" }).textContent).toBe(GRANTS.secret.option);
    expect(screen.getByLabelText("secret").getAttribute("type")).toBe("password");
    // Optional stands beside the label of the scopes, and stored encrypted
    // to the right of the secret's field, outside its box.
    const scopes = row("service_token").querySelector('[data-form-row="Scopes"]') as HTMLElement;
    expect((scopes.querySelector("label") as HTMLElement).nextElementSibling?.textContent).toBe("optional");
    expect(asideOf(screen.getByLabelText("secret"))).toBe(STORED_ENCRYPTED);
    expect(STORED_ENCRYPTED).toBe("stored encrypted");
    // How the token travels is a fact in code, not a picker, and no preview
    // of a secret is drawn.
    expect(within(row("service_token")).getByText("Authorization: Bearer <token>").tagName).toBe("CODE");
    expect(screen.queryByRole("combobox", { name: "sent as" })).toBeNull();
    expect(document.querySelector("[data-sends]")).toBeNull();

    await choose("proves itself with", GRANTS.assertion.option);
    expect(labels(row("service_token"))).toEqual(["Proves itself with", "Token address", "Client id", "Scopes", "Private key", "Sent as"]);
    // A key is pasted into the one-line password field too, so it never
    // shows in clear.
    expect(screen.getByLabelText("secret").tagName).toBe("INPUT");
    expect(screen.getByLabelText("secret").getAttribute("type")).toBe("password");
    expect(manifest()).toContain("grant: assertion");

    await userEvent.click(screen.getByText(HOW_THIS_WORKS));
    const fold = (screen.getByText(HOW_THIS_WORKS).closest("[data-slot=collapsible]") || document.body).textContent || "";
    expect(fold).toContain(credentialMore("service_token", "rest"));
  });

  it("asks a token the server signs itself for its own fields, and keeps what was typed under each grant", async () => {
    render(<Step start={REST} />);
    await userEvent.click(radio(LABEL.service_token));
    const proof = screen.getByRole("combobox", { name: "proves itself with" });
    await userEvent.click(proof);
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["A client secret", "A private key", "A token Straza signs"]);
    await userEvent.click(screen.getByRole("option", { name: "A client secret" }));
    await userEvent.type(box(TOKEN_URL.label), "https://login.example.com/token");
    await userEvent.type(box(CLIENT_ID.label), "invoices");
    await choose("proves itself with", GRANTS.self_signed.option);
    expect(labels(row("service_token"))).toEqual(["Proves itself with", "Key id", "Issuer", "Subject", "Audience", "Private key", "Sent as"]);
    expect([KEY_ID, ISSUER, SUBJECT, AUDIENCE].map((w) => (box(w.label) as HTMLInputElement).value)).toEqual(["", "", "", ""]);
    expect(row("service_token").textContent).not.toMatch(/client secret|token address/i);
    await userEvent.type(box(ISSUER.label), "57246542");
    expect(manifest()).toContain("grant: self_signed\n      issuer: \"57246542\"\n");
    expect(manifest()).not.toMatch(/tokenUrl|clientId|scopes/);
    await choose("proves itself with", GRANTS.assertion.option);
    expect([TOKEN_URL, CLIENT_ID].map((w) => (box(w.label) as HTMLInputElement).value)).toEqual(["https://login.example.com/token", "invoices"]);
    expect(manifest()).not.toContain("issuer");
    await choose("proves itself with", GRANTS.self_signed.option);
    expect((box(ISSUER.label) as HTMLInputElement).value).toBe("57246542");
  });

  it("takes the issuer's sentence away once a subject is typed", async () => {
    render(<Step start={{ ...REST, cred: "service_token", grant: "self_signed", secret: "not-a-real-secret" }} />);
    await userEvent.click(screen.getByRole("button", { name: "Check" }));
    await waitFor(() => expect(document.getElementById("mw-issuer-say")?.textContent).toBe("Type an issuer, a subject or both."));
    await userEvent.type(box(SUBJECT.label), "user");
    await waitFor(() => expect(document.getElementById("mw-issuer-say")).toBeNull());
    expect(document.querySelectorAll('[aria-invalid="true"]')).toHaveLength(0);
  });

  it("offers the server's own token on a REST API server only", () => {
    render(<Step start={REMOTE} />);
    expect(screen.queryByRole("radio", { name: LABEL.service_token })).toBeNull();
  });

  // Each case is the answers of a server's own token, the field that says
  // what is wrong once the step is checked, and its sentence.
  const READY: Partial<Form> = { ...REST, cred: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client", secret: "s3cret" };
  const many = (n: number) => Array.from({ length: n }, (_, i) => "scope." + i).join(" ");
  const SELF: Partial<Form> = { grant: "self_signed", tokenUrl: "", clientId: "", subject: "user" };
  const wrong: [string, Partial<Form>, string, string][] = [
    ["no token address", { tokenUrl: "" }, "mw-token-url-say", TOKEN_URL.empty],
    ["a token address over http", { tokenUrl: "http://login.example.com/oauth2/token" }, "mw-token-url-say", TOKEN_URL.https],
    ["a token address with a query", { tokenUrl: "https://login.example.com/oauth2/token?tenant=acme" }, "mw-token-url-say", TOKEN_URL.parts],
    ["a token address with a user", { tokenUrl: "https://me@login.example.com/oauth2/token" }, "mw-token-url-say", TOKEN_URL.parts],
    ["no client id", { clientId: " " }, "mw-client-id-say", CLIENT_ID.empty],
    ["a client id over 256 characters", { clientId: "c".repeat(257) }, "mw-client-id-say", CLIENT_ID.long],
    ["33 scopes", { tokenScopes: many(33) }, "mw-token-scopes-say", TOKEN_SCOPES.many],
    ["a scope strazad would refuse", { tokenScopes: 'invoices."read"' }, "mw-token-scopes-say", TOKEN_SCOPES.bad],
    ["one scope twice", { tokenScopes: "invoices.read invoices.read" }, "mw-token-scopes-say", scopeTwice("invoices.read")],
    ["no client secret", { secret: "" }, "mw-secret-say", GRANTS.secret.takes.empty],
    ["no private key", { grant: "assertion", secret: "" }, "mw-secret-say", GRANTS.assertion.takes.empty],
    // A token the server signs itself is not asked for the empty fields of
    // a token address.
    ["neither an issuer nor a subject", { ...SELF, subject: " " }, "mw-issuer-say", "Type an issuer, a subject or both."],
    ["a key id over 256 characters", { ...SELF, keyId: "k".repeat(257) }, "mw-key-id-say", "At most 256 characters."],
    ["an issuer over 256 characters", { ...SELF, issuer: "i".repeat(257) }, "mw-issuer-say", "At most 256 characters."],
    ["a subject over 256 characters", { ...SELF, subject: "s".repeat(257) }, "mw-subject-say", "At most 256 characters."],
    ["an audience over 256 characters", { ...SELF, audience: "a".repeat(257) }, "mw-audience-say", "At most 256 characters."],
    ["no key to sign with", { ...SELF, secret: "" }, "mw-secret-say", "Paste the private key this server signs its tokens with."],
  ];
  it.each(wrong)("says under the field what is wrong with %s once the step is checked", async (_case, over, say, want) => {
    render(<Step start={{ ...READY, ...over }} />);
    expect(dangling()).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Check" }));
    expect(await screen.findByText(want)).toBeTruthy();
    expect(document.getElementById(say)?.textContent).toBe(want);
    const invalid = document.querySelectorAll('[aria-invalid="true"]');
    expect(invalid).toHaveLength(1);
    // The field is described by its line only while the line stands.
    expect(invalid[0].getAttribute("aria-describedby")).toBe(say);
    expect(dangling()).toEqual([]);
  });

  it.each<[string, Partial<Form>]>([
    ["at a token address", { tokenScopes: "invoices.read invoices.write" }],
    ["that it signs itself", SELF],
  ])("lets a server's own token %s with every field as strazad takes it pass the step's checks", async (_case, over) => {
    render(<Step start={{ ...READY, ...over }} />);
    await userEvent.click(screen.getByRole("button", { name: "Check" }));
    expect(document.getElementById("mw-token-url-say")).toBeNull();
    expect(formLines(row("service_token"))).toEqual([]);
    expect(document.querySelectorAll('[aria-invalid="true"]')).toHaveLength(0);
    expect(dangling()).toEqual([]);
  });

  // Each case is a name a header or a variable needs, left empty: its
  // field is described by the line under it only while the line stands.
  const names: [string, Partial<Form>, string, string][] = [
    ["a named header", { ...REMOTE, cred: "static", sentAs: "header", headerName: "" }, "header name", "mw-header-say"],
    ["a variable", { ...COMMAND, cred: "static", envName: "" }, "variable name", "mw-envname-say"],
  ];
  it.each(names)("describes the field of %s by its line only while the line stands", async (_case, start, name, say) => {
    render(<Step start={{ ...start, secret: "s3cret" }} />);
    expect(box(name).getAttribute("aria-describedby")).toBeNull();
    expect(dangling()).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Check" }));
    await waitFor(() => expect(document.getElementById(say)).toBeTruthy());
    expect(box(name).getAttribute("aria-describedby")).toBe(say);
    expect(dangling()).toEqual([]);
  });

  it("keeps the sign-in open while the identity providers are still being read", () => {
    render(<Step start={REMOTE} providers={undefined} />);
    expect(radio(LABEL.oauth).getAttribute("aria-disabled")).toBeNull();
    expect(described(LABEL.oauth)).toBe("");
  });

  // Each case is the installed choice, the facts it stands as, the label
  // and hint of the one field the step asks for again, and what the row
  // Sends under it previews, "" where it has none. The hint sits behind the
  // help icon beside the label, and stored encrypted to the right of the
  // field.
  const installed: [string, Partial<Form>, string, string, string, string][] = [
    ["one shared secret", { ...REMOTE, cred: "static", sentAs: "bearer" }, "One shared secretone identityheader Authorization", "Secret", SECRET_HINT, "Authorization: Bearer <secret>"],
    ["a token with the agents' shared secret", { ...REMOTE, cred: "token", agents: "shared", sentAs: "header", headerName: "X-Api-Key" }, "Each person's own tokeneach personheader X-Api-Key", "Secret for agents", AGENTS_SECRET_HINT, "X-Api-Key: <the person's token>"],
    ["one shared secret a command reads", { ...COMMAND, cred: "static", envName: "API_TOKEN" }, "One shared secretone identityvariable API_TOKEN", "Secret", SECRET_HINT, "API_TOKEN=<secret>"],
    ["a server's own token with a client secret", { ...REST, cred: "service_token", tokenUrl: "https://login.example.com/oauth2/token", clientId: "invoices-client" }, "Server's own tokenone identityAuthorization: Bearer <token>", "Client secret", SECRET_HINT, ""],
    ["a server's own token with a private key", { ...REST, cred: "service_token", grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com" }, "Server's own tokenone identityAuthorization: Bearer <token>", "Private key", GRANTS.assertion.takes.hint, ""],
    ["a token the server signs itself", { ...REST, cred: "service_token", ...SELF }, "Server's own tokenone identityAuthorization: Bearer <token>", "Private key", GRANTS.self_signed.takes.hint, ""],
  ];
  it.each(installed)("asks only for the secret when it comes back from Check on %s", async (_case, start, facts, label, hint, sent) => {
    render(<Step start={start} installed="scout-tools" />);
    expect(await screen.findByText(STORE_AGAIN_LINE)).toBeTruthy();
    expect(screen.getByText(STORE_AGAIN_LINE).textContent).toBe("Storing replaces the stored secret, then runs the check.");
    expect((document.querySelector("[data-installed-choice]") as HTMLElement).textContent).toBe(facts);
    expect(screen.getByText(CHANGE_ON_PAGE)).toBeTruthy();
    expect(screen.queryAllByRole("radio")).toEqual([]);
    expect(screen.queryByRole("combobox")).toBeNull();
    const fields = document.querySelector("[data-credential-box]") as HTMLElement;
    expect(labels(fields)).toEqual(sent ? [label, "Sends"] : [label]);
    expect(formRows(fields)).toEqual([[label, [STORED_ENCRYPTED], []], ...(sent ? [["Sends", [], [sent]]] : [])]);
    oneTable(fields);
    expect(asideOf(screen.getByLabelText("secret"))).toBe(STORED_ENCRYPTED);
    expect(formLines(fields)).toEqual([]);
    expect(dangling()).toEqual([]);
    expect(document.body.textContent).not.toContain(hint);
    expect(await tipOf(fields, label)).toBe(hint);
    expect(screen.queryByText(HOW_THIS_WORKS)).toBeNull();
  });

  // Each case is the Server step's answers, what the person does on the
  // Credential step, the picked choice, and the rows of its one form table:
  // the label, the pills in the row, the values in code, and the hint
  // behind the help icon beside the label, "" for none. The last column
  // lists the lines that still stand in the rows: the redirect a sign-in
  // needs registered and the line of the picked agents row. No hint stands
  // under a field.
  const forms: [string, Partial<Form>, () => Promise<void>, string, [string, string[], string[], string][], string[]][] = [
    ["one shared secret as a bearer", REMOTE, async () => {
      await userEvent.click(radio(LABEL.static));
    }, "static", [["Secret", [STORED_ENCRYPTED], [], SECRET_HINT], ["Sent as", [], [], ""], ["Sends", [], ["Authorization: Bearer <secret>"], ""]], []],
    ["one shared secret in a named header", REMOTE, async () => {
      await userEvent.click(radio(LABEL.static));
      await choose("sent as", "A named header");
    }, "static", [["Secret", [STORED_ENCRYPTED], [], SECRET_HINT], ["Sent as", [], [], ""], ["Header name", [], [], ""], ["Sends", [], ["<name>: <secret>"], ""]], []],
    ["one shared secret a container reads", OCI, async () => {
      await userEvent.click(radio(LABEL.static));
    }, "static", [["Secret", [STORED_ENCRYPTED], [], SECRET_HINT], ["Sent as", ["an environment variable"], [], ""], ["Variable name", [], [], ""], ["Sends", [], ["<name>=<secret>"], ""]], []],
    ["each person's own token", REMOTE, async () => {
      await userEvent.click(radio(LABEL.token));
    }, "token", [
      ["Sent as", [], [], ""], ["Sends", [], ["Authorization: Bearer <the person's token>"], ""], ["Stored now", STORED_NOW.pills, [], ""], ["Agents with no token of their own", [], [], ""],
    ], [AGENT_ROWS.token[0].line]],
    ["each person's own token in a named header with the agents' shared secret", REMOTE, async () => {
      await userEvent.click(radio(LABEL.token));
      await choose("sent as", "A named header");
      await userEvent.click(radio(AGENT_ROWS.token[2].name));
    }, "token", [
      ["Sent as", [], [], ""], ["Header name", [], [], ""], ["Sends", [], ["<name>: <the person's token>"], ""], ["Stored now", STORED_NOW.pills, [], ""],
      ["Agents with no token of their own", [], [], ""], ["Secret for agents", [STORED_ENCRYPTED], [], AGENTS_SECRET_HINT],
    ], [AGENT_ROWS.token[2].line]],
    ["each person's own sign-in", REMOTE, async () => {
      await userEvent.click(radio(LABEL.oauth));
    }, "oauth", [["Provider", [], ["http://localhost:8420/v1/connect/callback"], ""], ["Scopes", [], [], OAUTH_SCOPES_HINT], ["Agents with no sign-in of their own", [], [], ""]], [REGISTER, AGENT_ROWS.oauth[1].line]],
    ["a server's own token with a client secret", REST, async () => {
      await userEvent.click(radio(LABEL.service_token));
    }, "service_token", [
      [GRANT_LABEL, [], [], GRANTS.secret.hint], [TOKEN_URL.label, [], [], TOKEN_URL.hint], [CLIENT_ID.label, [], [], CLIENT_ID.hint], [TOKEN_SCOPES.label, ["optional"], [], TOKEN_SCOPES.hint],
      [GRANTS.secret.takes.label, [STORED_ENCRYPTED], [], SECRET_HINT], ["Sent as", [], ["Authorization: Bearer <token>"], ""],
    ], []],
    ["a server's own token with a private key", REST, async () => {
      await userEvent.click(radio(LABEL.service_token));
      await choose("proves itself with", GRANTS.assertion.option);
    }, "service_token", [
      [GRANT_LABEL, [], [], GRANTS.assertion.hint], [TOKEN_URL.label, [], [], TOKEN_URL.hint], [CLIENT_ID.label, [], [], CLIENT_ID.hint], [TOKEN_SCOPES.label, ["optional"], [], TOKEN_SCOPES.hint],
      [GRANTS.assertion.takes.label, [STORED_ENCRYPTED], [], GRANTS.assertion.takes.hint], ["Sent as", [], ["Authorization: Bearer <token>"], ""],
    ], []],
    ["a token the server signs itself", REST, async () => {
      await userEvent.click(radio(LABEL.service_token));
      await choose("proves itself with", GRANTS.self_signed.option);
    }, "service_token", [
      [GRANT_LABEL, [], [], GRANTS.self_signed.hint], [KEY_ID.label, ["optional"], [], KEY_ID.hint], [ISSUER.label, ["this or a subject"], [], ISSUER.hint], [SUBJECT.label, ["this or an issuer"], [], SUBJECT.hint],
      [AUDIENCE.label, ["optional"], [], AUDIENCE.hint], [GRANTS.self_signed.takes.label, [STORED_ENCRYPTED], [], GRANTS.self_signed.takes.hint], ["Sent as", [], ["Authorization: Bearer <token>"], ""],
    ], []],
  ];
  it.each(forms)("draws %s as one ruled form with each hint behind a help icon beside its label", async (_case, start, act, kind, want, lines) => {
    render(<Step start={start} />);
    await act();
    const fields = row(kind).querySelector("[data-row-fields]") as HTMLElement;
    expect(formRows(fields)).toEqual(want.map(([label, pills, codes]) => [label, pills, codes]));
    oneTable(fields);
    const secret = screen.queryByLabelText("secret");
    expect(secret && asideOf(secret)).toBe(want.some(([, pills]) => pills.includes(STORED_ENCRYPTED)) ? STORED_ENCRYPTED : null);
    expect(formLines(fields)).toEqual(lines);
    expect(dangling()).toEqual([]);
    for (const [label, , , hint] of want) {
      const cells = fields.querySelector('[data-form-row="' + label + '"]') as HTMLElement;
      const tips = [...cells.querySelectorAll("[data-help]")].map((h) => h.getAttribute("data-help"));
      expect(tips).toEqual(hint ? [label] : []);
      if (!hint) continue;
      expect(document.body.textContent).not.toContain(hint);
      expect(await tipOf(cells, label)).toBe(hint);
    }
  });

  // Each case is the picked choice and the sentence behind the help icon
  // beside its name. No other choice carries one, and no sentence stands
  // under the row.
  const says: [string, string, string][] = [
    ["None", "none", credentialSay("none", "")],
    ["One shared secret", "static", credentialSay("static", "")],
    ["Server's own token", "service_token", "Straza adds a short-lived token to every call. It gets the token at a token address or signs it itself."],
    ["Each person's own token", "token", credentialSay("token", "")],
    ["Each person's own sign-in", "oauth", credentialSay("oauth", "keycloak")],
  ];
  it.each(says)("says what %s does behind a help icon beside its name while it is picked", async (_case, kind, say) => {
    render(<Step start={REST} />);
    if (kind !== "none") await userEvent.click(radio(LABEL[kind]));
    expect(headTips()).toEqual([LABEL[kind]]);
    // The help icon is no part of the radio, so a click on it picks nothing.
    expect(radio(LABEL[kind]).querySelector("button")).toBeNull();
    expect(document.body.textContent).not.toContain(say);
    expect(await tipOf(rowHead(kind), LABEL[kind])).toBe(say);
    expect(radio(LABEL[kind]).getAttribute("aria-checked")).toBe("true");
  });

  // Each case is the Server step's answers, what the OpenAPI file's reader
  // said of the credential it led to, what the person does, and the choice
  // that carries the pill from the file with the note behind its help
  // icon, "" for none. No line under the choices says the note.
  const NO_SCHEME = "The file declares no security scheme, so the credential is none.";
  const MANY = "The file declares 2 security schemes, and Straza writes a credential only for a file that declares one, so the credential is none.";
  const notes: [string, Partial<Form>, Note | undefined, () => Promise<void>, string][] = [
    ["the file's None while it is picked", REST, { kind: "none", text: NO_SCHEME }, async () => {}, "none"],
    ["the file's None while another choice is picked", REST, { kind: "none", text: MANY }, async () => {
      await userEvent.click(radio(LABEL.service_token));
    }, "none"],
    ["the file's one shared secret", { ...REST, cred: "static" }, { kind: "static", text: NO_SCHEME }, async () => {}, "static"],
    ["a file whose reader said nothing", REST, { kind: "none", text: "" }, async () => {}, ""],
    ["a server with no file", REMOTE, undefined, async () => {}, ""],
  ];
  it.each(notes)("marks %s", async (_case, start, note, act, kind) => {
    render(<Step start={start} note={note} />);
    await act();
    const picked = (screen.getAllByRole("radio").find((r) => r.getAttribute("aria-checked") === "true") as HTMLElement).getAttribute("aria-label");
    const marked = [...document.querySelectorAll("[data-row]")].filter((r) => [...(r.firstElementChild as HTMLElement).querySelectorAll(".rounded-pill")].some((p) => p.textContent === FROM_FILE));
    expect(marked.map((r) => (r as HTMLElement).dataset.row)).toEqual(kind ? [kind] : []);
    expect(document.querySelector("[data-credential-note]")).toBeNull();
    if (!kind || !note) return;
    expect(facts(kind)).toEqual([FACT[kind], FROM_FILE]);
    expect(document.body.textContent).not.toContain(note.text);
    expect(await tipOf(rowHead(kind), FROM_FILE)).toBe(note.text);
    expect((screen.getAllByRole("radio").find((r) => r.getAttribute("aria-checked") === "true") as HTMLElement).getAttribute("aria-label")).toBe(picked);
  });
});
