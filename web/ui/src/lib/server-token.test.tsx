import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import type { ManifestDoc, SecretRow, ServiceToken } from "./api";
import { whenWords } from "./change-words";
import { EMPTY_FORM, type Form, buildManifest, needsSecret, toYAML } from "./manifest";
import { type CredentialEdit, changeRows, editBaseUrl, editCredential, editSettings, readCredential, readSettings } from "./manifest-edit";
import { type RestToolDoc, editHeaders, editRestTools, restRuntime } from "./rest-model";
import { AUDIENCE, GRANTS, ISSUER, KEY_ID, SUBJECT, type TokenValues, proofOf, signsItself, tokenFacts, tokenFields, tokenProblem } from "./rest-wizard-words";

// A server's own token under each grant the document knows and under one
// this console does not: what the table says of it, which fields it has,
// and what every reader and writer of the document makes of it. A grant
// other than secret never reads as a client secret.

const APPLE: ServiceToken = { grant: "self_signed", keyId: "2X9R4HXF34", subject: "user", audience: "appstoreconnect-v1" };
// APPLE_ALL holds every member self_signed takes, the claims the form does
// not show included. The names and values are ones YAML reads as another
// type when they are not quoted.
const APPLE_ALL: ServiceToken = { ...APPLE, issuer: "57246542-96fe-1a63-e053-0824d011072a", claims: { bid: "com.example.app", "https://api.example.com/tenant": "42", no: "true", scope: "GET /v1/apps?a=b, c" } };
const GOOGLE: ServiceToken = { grant: "assertion", tokenUrl: "https://oauth2.googleapis.com/token", clientId: "sa@p.iam.gserviceaccount.com", scopes: ["https://mail.google.com/"], subject: "anna@example.com", audience: "https://login.example.com" };
const SECRET: ServiceToken = { grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "invoices" };
const FUTURE: ServiceToken = { grant: "mtls_bound", tokenUrl: "https://login.example.com/token", ...({ certificate: "client-7" } as object) };

const TOOL: RestToolDoc = { name: "apps_list", access: "read", description: "Lists the apps.", request: { method: "GET", path: "/v1/apps" } };
const docOf = (serviceToken: ServiceToken): ManifestDoc => ({
  apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name: "asc", description: "App Store Connect." }, server: { name: "asc", version: "0" },
  straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.appstoreconnect.apple.com", tools: [TOOL] } }, credential: { kind: "service_token", serviceToken }, limits: { rps: 5 } },
});

describe("the table of the grants", () => {
  it("says each grant in the approved words, what it takes and whether it has a token address", () => {
    expect(GRANTS).toEqual({
      secret: {
        option: "A client secret", hint: "Sent to the token address with the client id.", pill: "a client secret", tokenAddress: true,
        takes: { label: "Client secret", hint: "Stored encrypted. Never shown again.", empty: "Type the client secret the token address expects." },
      },
      assertion: {
        option: "A private key", hint: "Signs each token request. The key is never sent. Google service accounts work this way.", pill: "a private key", tokenAddress: true,
        takes: { label: "Private key", hint: "An RSA private key in PEM form or Google's key file as downloaded.", empty: "Paste the private key this server signs its token request with." },
      },
      self_signed: {
        option: "A token Straza signs", pill: "a token Straza signs", tokenAddress: false,
        hint: "Straza signs a short-lived token with the private key and sends it with every call. There is no token address. App Store Connect works this way.",
        takes: { label: "Private key", hint: "An RSA private key of 2048 bits or more, or a P-256 key such as Apple's .p8 file.", empty: "Paste the private key this server signs its tokens with." },
      },
    });
  });

  it("says the fields of a token the server signs itself in the approved words", () => {
    expect(KEY_ID).toEqual({ label: "Key id", pill: "optional", hint: "The id the API shows beside the key. App Store Connect needs it." });
    expect(ISSUER).toEqual({ label: "Issuer", pill: "this or a subject", hint: "Who signs. App Store Connect: the issuer id for a team key, and empty for an individual key.", empty: "Type an issuer, a subject or both." });
    expect(SUBJECT).toEqual({ label: "Subject", pill: "this or an issuer", hint: "Whom the token acts for. App Store Connect: user for an individual key, and empty for a team key." });
    expect(AUDIENCE).toEqual({ label: "Audience", pill: "optional", hint: "Which API the token is for. App Store Connect: appstoreconnect-v1." });
  });

  // Each case is a grant as a document writes it, the pill a fact says, the
  // label of the secret it takes, whether it signs its own tokens, and its
  // fields in the order the form draws them.
  const ADDRESS = ["tokenUrl", "clientId", "tokenScopes"];
  const PROOFS: [string | undefined, string, string, boolean, string[]][] = [
    ["secret", "a client secret", "Client secret", false, ADDRESS],
    ["assertion", "a private key", "Private key", false, ADDRESS],
    ["self_signed", "a token Straza signs", "Private key", true, ["keyId", "issuer", "subject", "audience"]],
    ["mtls_bound", "mtls_bound", "Secret", false, []],
    // A name every object has is no grant either.
    ["constructor", "constructor", "Secret", false, []],
    ["", "none", "Secret", false, []],
    [undefined, "none", "Secret", false, []],
  ];
  it.each(PROOFS)("reads the grant %s", (grant, pill, label, signs, fields) => {
    expect([proofOf(grant).pill, proofOf(grant).takes.label, signsItself(grant), tokenFields(grant)]).toEqual([pill, label, signs, fields]);
    if (grant !== "secret") expect(JSON.stringify(proofOf(grant)).toLowerCase()).not.toContain("client secret");
  });
});

describe("the facts of a server's own token", () => {
  const CASES: [string, ServiceToken | undefined, [string, string[]][]][] = [
    ["a client secret", SECRET, [["Proves itself with", ["a client secret"]], ["Token address", ["https://login.example.com/token"]], ["Client id", ["invoices"]], ["Scopes", ["none"]]]],
    ["a private key with a subject and an audience", GOOGLE, [
      ["Proves itself with", ["a private key"]], ["Token address", ["https://oauth2.googleapis.com/token"]], ["Client id", ["sa@p.iam.gserviceaccount.com"]], ["Scopes", ["https://mail.google.com/"]],
      ["Subject", ["anna@example.com"]], ["Audience", ["https://login.example.com"]],
    ]],
    ["a token it signs itself", APPLE, [["Proves itself with", ["a token Straza signs"]], ["Key id", ["2X9R4HXF34"]], ["Subject", ["user"]], ["Audience", ["appstoreconnect-v1"]]]],
    ["a token it signs itself with every member", APPLE_ALL, [
      ["Proves itself with", ["a token Straza signs"]], ["Key id", ["2X9R4HXF34"]], ["Issuer", ["57246542-96fe-1a63-e053-0824d011072a"]], ["Subject", ["user"]], ["Audience", ["appstoreconnect-v1"]],
      ["Fixed claims", ["bid=com.example.app", "https://api.example.com/tenant=42", "no=true", "scope=GET /v1/apps?a=b, c"]],
    ]],
    ["empty members, which read as absent", { grant: "self_signed", keyId: "", issuer: "acme", subject: "", claims: {} }, [["Proves itself with", ["a token Straza signs"]], ["Issuer", ["acme"]]]],
    ["a grant the console does not know", FUTURE, [["Proves itself with", ["mtls_bound"]], ["Token address", ["https://login.example.com/token"]]]],
    ["no block", undefined, [["Proves itself with", ["none"]]]],
  ];
  it.each(CASES)("are, with %s, the ones the document holds", (_case, block, want) => {
    expect(tokenFacts(block).map((f) => [f.label, f.values])).toEqual(want);
  });
});

describe("the checks of a server's own token", () => {
  const VALUES: TokenValues = { grant: "self_signed", tokenUrl: "", clientId: "", tokenScopes: "", keyId: "", issuer: "", subject: "", audience: "" };
  // Each case is what a person typed, the fields whose stored value is
  // hidden, and the sentence of each field that has one.
  const CASES: [string, Partial<TokenValues>, string[], [string, string][]][] = [
    ["nothing typed", {}, [], [["issuer", "Type an issuer, a subject or both."]]],
    ["spaces alone", { issuer: " ", subject: "  " }, [], [["issuer", "Type an issuer, a subject or both."]]],
    ["a subject alone", { subject: "user" }, [], []],
    ["an issuer alone", { issuer: "57246542" }, [], []],
    ["both", { issuer: "57246542", subject: "user", keyId: "2X9R4HXF34", audience: "appstoreconnect-v1" }, [], []],
    ["256 characters in each", { keyId: "k".repeat(256), issuer: "i".repeat(256), subject: "s".repeat(256), audience: "a".repeat(256) }, [], []],
    ["256 characters outside the basic plane", { issuer: "\u{1F511}".repeat(256) }, [], []],
    ["257 characters in each", { keyId: "k".repeat(257), issuer: "i".repeat(257), subject: "s".repeat(257), audience: "a".repeat(257) }, [],
      [["keyId", "At most 256 characters."], ["issuer", "At most 256 characters."], ["subject", "At most 256 characters."], ["audience", "At most 256 characters."]]],
    ["a hidden issuer left empty", {}, ["issuer"], []],
    ["a hidden subject left empty", {}, ["subject"], []],
    ["a hidden subject replaced by a space", { subject: " " }, ["subject"], [["issuer", "Type an issuer, a subject or both."]]],
    ["the fields of a token address empty", { issuer: "acme", tokenUrl: "http://x", clientId: "", tokenScopes: "a a" }, [], []],
    ["a token address asked by a private key, not the issuer", { grant: "assertion", clientId: "invoices" }, [], [["tokenUrl", "Type the token address, starting with https://."]]],
    ["a grant the console does not know", { grant: "mtls_bound" }, [], []],
  ];
  it.each(CASES)("say what is wrong with %s", (_case, typed, hidden, want) => {
    const v = { ...VALUES, ...typed };
    expect(tokenFields(v.grant).flatMap((k) => { const say = tokenProblem(k, v, hidden); return say ? [[k, say]] : []; })).toEqual(want);
  });
});

describe("the document the wizard writes for a server's own token", () => {
  // TYPED holds an answer for every field of every grant, as a person
  // leaves them who switched between the grants.
  const TYPED: Partial<Form> = {
    runtime: "rest", name: "asc", cred: "service_token", tokenUrl: " https://login.example.com/token ", clientId: " invoices ", tokenScopes: "read  write",
    keyId: " 2X9R4HXF34 ", issuer: "  ", subject: " user ", audience: "appstoreconnect-v1 ",
  };
  const CASES: [string, Partial<Form>, ServiceToken][] = [
    ["secret", {}, { grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "invoices", scopes: ["read", "write"] }],
    ["assertion", {}, { grant: "assertion", tokenUrl: "https://login.example.com/token", clientId: "invoices", scopes: ["read", "write"] }],
    ["self_signed", {}, APPLE],
    ["self_signed", { keyId: "", issuer: "57246542", subject: "", audience: "" }, { grant: "self_signed", issuer: "57246542" }],
  ];
  it.each(CASES)("holds the fields of the grant %s and no other", (grant, over, want) => {
    const form = { ...EMPTY_FORM, ...TYPED, ...over, grant } as Form;
    const block = buildManifest(form, restRuntime("https://api.example.com", [TOOL])).straza?.credential;
    expect(block).toEqual({ kind: "service_token", serviceToken: want });
    expect(Object.keys(block?.serviceToken || {})).toEqual(Object.keys(want));
    expect(needsSecret(form)).toBe(true);
  });
});

describe("a stored server's own token that a Change sheet edits", () => {
  const EDITS: [string, (d: ManifestDoc) => ManifestDoc][] = [
    ["Change server authentication", (d) => editCredential(d, readCredential(d))],
    ["Change address and headers", (d) => editHeaders(editBaseUrl(d, "https://api.example.com"), [{ name: "X-Tenant", value: "7" }])],
    ["Change tools", (d) => editRestTools(d, [{ ...TOOL, name: "apps" }])],
    ["Change tools and limits", (d) => editSettings(d, { ...readSettings(d, []), rps: "9", desc: "Other." }, [])],
  ];
  const BLOCKS: [string, ServiceToken][] = [
    ["every member of a token it signs itself", APPLE_ALL], ["a private key's subject and audience", GOOGLE], ["a client secret", SECRET], ["a grant the console does not know", FUTURE],
    ["hidden values", { grant: "self_signed", keyId: "[REDACTED]", issuer: "[REDACTED]", subject: "user", claims: { tenant: "[REDACTED]" } }],
  ];
  it.each(EDITS.flatMap(([sheet, edit]) => BLOCKS.map(([held, block]) => [sheet, held, edit, block] as const)))("goes back unchanged from %s with %s", (_sheet, _held, edit, block) => {
    const doc = docOf(block);
    const before = JSON.stringify(doc);
    const after = edit(doc);
    expect(after.straza?.credential).toEqual({ kind: "service_token", serviceToken: block });
    // The document travels as YAML, and strazad reads the same values back.
    expect(parse(toYAML(after))).toEqual(after);
    expect(JSON.stringify(doc)).toBe(before);
    expect(changeRows(doc, after).filter(([label]) => tokenFacts(block).some((f) => f.label === label))).toEqual([]);
  });

  // Each case is a stored block, what the person changes in the form, and
  // the block that goes out. A member the form does not show stays while
  // the grant does, and leaves with it, because strazad refuses it there.
  const CHANGES: [string, ServiceToken, Partial<CredentialEdit>, ServiceToken][] = [
    ["a new audience beside the claims", APPLE_ALL, { audience: " appstoreconnect-v2 " }, { ...APPLE_ALL, audience: "appstoreconnect-v2" }],
    ["the key id removed", APPLE_ALL, { keyId: "" }, { grant: "self_signed", issuer: APPLE_ALL.issuer, subject: "user", audience: "appstoreconnect-v1", claims: APPLE_ALL.claims }],
    ["new scopes beside a subject and an audience", GOOGLE, { tokenScopes: "openid" }, { ...GOOGLE, scopes: ["openid"] }],
    ["a typed issuer that a private key does not show", GOOGLE, { issuer: "acme", subject: "other", audience: "" }, GOOGLE],
    ["a private key in place of a token it signs itself", APPLE_ALL, { grant: "assertion", tokenUrl: "https://login.example.com/token", clientId: "asc" }, { grant: "assertion", tokenUrl: "https://login.example.com/token", clientId: "asc" }],
    ["a client secret in place of a private key with a subject", GOOGLE, { grant: "secret" }, { grant: "secret", tokenUrl: GOOGLE.tokenUrl, clientId: GOOGLE.clientId, scopes: GOOGLE.scopes }],
    ["a token it signs itself in place of a private key", GOOGLE, { grant: "self_signed", keyId: "k-1" }, { grant: "self_signed", keyId: "k-1", subject: "anna@example.com", audience: "https://login.example.com" }],
    ["a token it signs itself in place of a client secret with a hidden client id", { ...SECRET, clientId: "[REDACTED]" }, { grant: "self_signed", issuer: "acme" }, { grant: "self_signed", issuer: "acme" }],
    ["a private key in place of a client secret with a hidden client id", { ...SECRET, clientId: "[REDACTED]" }, { grant: "assertion" }, { ...SECRET, grant: "assertion", clientId: "[REDACTED]" }],
    ["a client secret in place of a grant the console does not know", FUTURE, { grant: "secret", clientId: "c" }, { grant: "secret", tokenUrl: FUTURE.tokenUrl, clientId: "c", ...({ certificate: "client-7" } as object) }],
  ];
  it.each(CHANGES)("sends %s", (_case, stored, p, want) => {
    const doc = docOf(stored);
    const after = editCredential(doc, { ...readCredential(doc), ...p });
    expect(after.straza?.credential).toEqual({ kind: "service_token", serviceToken: want });
    expect({ ...after, straza: { ...after.straza, credential: null } }).toEqual({ ...doc, straza: { ...doc.straza, credential: null } });
  });

  it("keeps what was typed under each grant, and comes back to the stored block with it", () => {
    const doc = docOf(APPLE_ALL);
    const typed = { ...readCredential(doc), grant: "secret", tokenUrl: "https://login.example.com/token", clientId: "c" };
    expect(editCredential(doc, { ...typed, grant: "self_signed" })).toEqual(doc);
  });

  // Each case is a document before and after, and its rows in What changes.
  const NONE = "none";
  const ROWS: [string, ServiceToken, ServiceToken, string[][]][] = [
    ["the key id, the issuer and the claims", APPLE_ALL, { ...APPLE_ALL, keyId: "ABC", issuer: undefined, claims: { bid: "com.example.app" } }, [
      ["Key id", "2X9R4HXF34", "ABC"], ["Issuer", "57246542-96fe-1a63-e053-0824d011072a", NONE],
      ["Fixed claims", "bid=com.example.app, https://api.example.com/tenant=42, no=true, scope=GET /v1/apps?a=b, c", "bid=com.example.app"],
    ]],
    ["claims written in another order", { ...APPLE, claims: { a: "1", b: "2" } }, { ...APPLE, claims: { b: "2", a: "1" } }, []],
    ["a private key's subject and audience", GOOGLE, { ...GOOGLE, subject: "eva@example.com", audience: undefined }, [["Subject", "anna@example.com", "eva@example.com"], ["Audience", "https://login.example.com", NONE]]],
    ["a client secret to a token it signs itself", SECRET, APPLE, [
      ["Proves itself with", "a client secret", "a token Straza signs"], ["Token address", "https://login.example.com/token", NONE], ["Client id", "invoices", NONE],
      ["Key id", NONE, "2X9R4HXF34"], ["Subject", NONE, "user"], ["Audience", NONE, "appstoreconnect-v1"],
    ]],
    ["a grant the console does not know", FUTURE, { ...FUTURE, grant: "dpop" }, [["Proves itself with", "mtls_bound", "dpop"]]],
  ];
  it.each(ROWS)("names %s", (_case, before, after, want) => {
    expect(changeRows(docOf(before), docOf(after))).toEqual(want);
  });
});

describe("the When you publish words of each grant", () => {
  const GETS = "Straza gets a token at the token address and adds it to every call from now on.";
  const SIGNS = "Straza signs a token itself and adds it to every call from now on.";
  const refused = (what: string) => "Calls are refused until the " + what + " is stored on the Server authentication card.";
  const ROLE_UNUSED = "A role's own secret stays, unused. Remove it on the Server authentication card.";
  const ROLES_REFUSED = "Calls of a role whose own secret was saved for the other credential type are refused until that secret is stored again.";
  const OWN: SecretRow = { id: "s1", scope: "app", role: "", kind: "service_token", fingerprint: "3f9a" };
  const SENT: SecretRow = { ...OWN, kind: "static" };
  const ROLE: SecretRow = { id: "s2", scope: "role", role: "billing", kind: "service_token", fingerprint: "b7e2" };
  const ROLE_SENT: SecretRow = { ...ROLE, kind: "static" };
  const NONE: ManifestDoc = { straza: { runtime: { kind: "rest" } } };
  const CASES: [string, ManifestDoc, ServiceToken, SecretRow[] | null, string[]][] = [
    ["no credential to a client secret", NONE, SECRET, [], [GETS, refused("client secret")]],
    ["no credential to a private key", NONE, GOOGLE, [], [GETS, refused("private key")]],
    ["no credential to a token it signs itself", NONE, APPLE, [], [SIGNS, refused("private key")]],
    ["no credential to a grant the console does not know", NONE, FUTURE, [], [refused("secret")]],
    ["no credential to a token it signs itself, the key stored", NONE, APPLE, [OWN], [SIGNS]],
    ["no credential to a token it signs itself, the stored secrets not read", NONE, APPLE, null, [SIGNS]],
    ["no credential to a token it signs itself, a secret stored to be sent", NONE, APPLE, [SENT], [SIGNS, refused("private key") + " The stored secret was saved for the other credential type."]],
    // A role's key is not used by a server that signs its own tokens, and
    // is by one that gets them.
    ["no credential to a private key, a role's key alone stored", NONE, GOOGLE, [ROLE], [GETS]],
    ["no credential to a token it signs itself, a role's key alone stored", NONE, APPLE, [ROLE], [SIGNS, refused("private key"), ROLE_UNUSED]],
    ["no credential to a private key, a role's row of the other type", NONE, GOOGLE, [OWN, ROLE_SENT], [GETS, ROLES_REFUSED]],
    ["no credential to a token it signs itself, a role's row of the other type", NONE, APPLE, [OWN, ROLE_SENT], [SIGNS, ROLE_UNUSED]],
    // A key stored to sign the token request signs the server's own tokens
    // too. The other way it need not fit, so it is asked again.
    ["a private key to a token it signs itself", docOf(GOOGLE), APPLE, [OWN], [SIGNS]],
    ["a private key to a token it signs itself, a role's key alone stored", docOf(GOOGLE), APPLE, [ROLE], [SIGNS, refused("private key"), ROLE_UNUSED]],
    ["a private key to a token it signs itself, a role's key stored beside the server's", docOf(GOOGLE), APPLE, [OWN, ROLE], [SIGNS, ROLE_UNUSED]],
    ["a client secret to a token it signs itself, a role's secret stored too", docOf(SECRET), APPLE, [OWN, ROLE], [SIGNS, refused("private key"), ROLE_UNUSED]],
    ["a token it signs itself to a private key, a role's key stored", docOf(APPLE), GOOGLE, [OWN, ROLE], [GETS, refused("private key")]],
    ["a token it signs itself with another audience, a role's key stored", docOf(APPLE), { ...APPLE, audience: "other" }, [OWN, ROLE], []],
    ["a private key to a token it signs itself, the stored secrets not read", docOf(GOOGLE), APPLE, null, [SIGNS]],
    ["a token it signs itself to a private key", docOf(APPLE), GOOGLE, [OWN], [GETS, refused("private key")]],
    ["a client secret to a token it signs itself", docOf(SECRET), APPLE, [OWN], [SIGNS, refused("private key")]],
    ["a token it signs itself to a client secret", docOf(APPLE), SECRET, [OWN], [GETS, refused("client secret")]],
    ["a client secret to a grant the console does not know", docOf(SECRET), FUTURE, [OWN], [refused("secret")]],
    ["a token it signs itself with another audience", docOf(APPLE), { ...APPLE, audience: "other" }, [OWN], []],
    ["a token it signs itself with another key id", docOf(APPLE), { ...APPLE, keyId: "7Q2M8LKD55" }, [OWN], [refused("private key of the new key id")]],
    ["a token it signs itself with a key id for the first time", docOf({ ...APPLE, keyId: undefined }), APPLE, [OWN], [refused("private key of the new key id")]],
    ["a token it signs itself without its key id", docOf(APPLE), { ...APPLE, keyId: undefined }, [OWN], []],
  ];
  it.each(CASES)("say what a change from %s does", (_case, before, after, secrets, want) => {
    expect(whenWords({ name: "asc", paused: false, which: "credential", before, after: docOf(after), changed: true, secrets })).toEqual(want);
  });
});
