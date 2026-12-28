import { describe, expect, it } from "vitest";
import type { DraftItem } from "./api";
import { type Filled, changesOf, exampleOf, foreignKey, itemsWith, keyAccount, keyExample, openKeys, problemOf, revisable, signInOf, textOf } from "./draft-values";
import { manifestOf } from "./drafts-model";
import { CLIENT_ID, ISSUER } from "./rest-wizard-words";
import { DETAIL } from "@/test/drafts-fixture";
import { ACCOUNT, ACCOUNT_PLACEHOLDER, KEY_PLACEHOLDER, OTHER_ACCOUNT, PACKAGES, TWO_SERVERS, appItem, draftOf, keyFile, packageDetail, restApp } from "@/test/publish-fixture";

// The values of a server's own token that a draft may leave open: which of
// them are open, what a person's text changes in the draft's documents, and
// whose key a pasted key file is.

const tokenApp = (serviceToken: object): DraftItem => appItem("desk", restApp("desk", "https://api.example.com", { kind: "service_token", serviceToken }));
const signOf = (serviceToken: object) => {
  const s = signInOf(tokenApp(serviceToken));
  if (!s) throw new Error("no sign-in in the document");
  return s;
};
const ASSERTION = { grant: "assertion", tokenUrl: "https://login.example.com/token" };

describe("the values a draft leaves open", () => {
  // Each case is the block of the document, what the person typed over it,
  // the values shown, and the ones that are open.
  const cases: [string, object, Filled, string[], string[]][] = [
    ["a client id that is a placeholder", { ...ASSERTION, clientId: ACCOUNT_PLACEHOLDER }, {}, ["clientId"], ["clientId"]],
    ["a placeholder in lower case", { ...ASSERTION, clientId: "replace-with-the-account" }, {}, ["clientId"], ["clientId"]],
    ["a client id left empty", { ...ASSERTION, clientId: "" }, {}, ["clientId"], ["clientId"]],
    ["a client id that is set", { ...ASSERTION, clientId: ACCOUNT }, {}, ["clientId"], []],
    ["a placeholder filled in", { ...ASSERTION, clientId: ACCOUNT_PLACEHOLDER }, { clientId: ACCOUNT }, ["clientId"], []],
    ["a placeholder typed over with spaces", { ...ASSERTION, clientId: ACCOUNT_PLACEHOLDER }, { clientId: "  " }, ["clientId"], ["clientId"]],
    ["another placeholder typed in", { ...ASSERTION, clientId: ACCOUNT_PLACEHOLDER }, { clientId: "Replace-With-mine" }, ["clientId"], ["clientId"]],
    ["a client id over 256 characters", { ...ASSERTION, clientId: ACCOUNT }, { clientId: "a".repeat(257) }, ["clientId"], ["clientId"]],
    ["a key id that is a placeholder, beside a subject", { grant: "self_signed", keyId: KEY_PLACEHOLDER, subject: "user" }, {}, ["keyId", "subject"], ["keyId"]],
    ["a key id cleared again, which the form alone would take empty", { grant: "self_signed", keyId: KEY_PLACEHOLDER, subject: "user" }, { keyId: "" }, ["keyId", "subject"], ["keyId"]],
    ["a key id filled in", { grant: "self_signed", keyId: KEY_PLACEHOLDER, issuer: "5a1c" }, { keyId: "ABC123DEFG" }, ["keyId", "issuer"], []],
    ["no key id, which the form takes", { grant: "self_signed", subject: "user" }, {}, ["subject"], []],
    ["neither an issuer nor a subject", { grant: "self_signed", keyId: "ABC123DEFG" }, {}, ["keyId", "issuer", "subject"], ["issuer"]],
    ["neither, with a subject typed in", { grant: "self_signed", keyId: "ABC123DEFG" }, { subject: "user" }, ["keyId", "issuer", "subject"], []],
  ];
  it.each(cases)("%s", (_name, block, typed, shown, open) => {
    const s = signOf(block);
    expect(s.keys).toEqual(shown);
    expect(openKeys(s, typed)).toEqual(open);
  });

  it("shows a placeholder as an empty field, and every other value as it is", () => {
    const s = signOf({ grant: "self_signed", keyId: KEY_PLACEHOLDER, subject: "user" });
    expect([textOf(s, {}, "keyId"), textOf(s, {}, "subject"), textOf(s, { keyId: "AB" }, "keyId")]).toEqual(["", "user", "AB"]);
  });

  it("says what is wrong in the words of the form", () => {
    const s = signOf({ ...ASSERTION, clientId: ACCOUNT });
    expect(problemOf(s, { clientId: "" }, "clientId")).toBe(CLIENT_ID.empty);
    expect(problemOf(s, { clientId: "a".repeat(257) }, "clientId")).toBe(CLIENT_ID.long);
    expect(problemOf(signOf({ grant: "self_signed", keyId: "A" }), {}, "issuer")).toBe(ISSUER.empty);
    expect(problemOf(s, {}, "clientId")).toBe("");
  });

  it.each<[string, DraftItem]>([
    ["one shared secret", appItem("desk", restApp("desk", "https://api.example.com", { kind: "static" }))],
    ["no credential", appItem("desk", restApp("desk", "https://api.example.com"))],
    ["a grant the console does not know", tokenApp({ grant: "mtls_bound", clientId: "x" })],
    ["a document that does not read", appItem("desk", "a: [")],
    ["a removal", { kind: "App", name: "desk", op: "remove", existed: true }],
    ["a role", DETAIL.draft.items[2]],
  ])("asks no value of %s", (_name, item) => {
    expect(signInOf(item)).toBeNull();
  });

  it.each(PACKAGES)("finds the open value of the package %s", (_name, store, d) => {
    const s = signInOf(d.draft.items[0]);
    expect(s && openKeys(s, {})).toEqual([store === "play" ? "clientId" : "keyId"]);
  });

  it("gives an example of a value and of a key where the document says whose they are", () => {
    const play = signInOf(packageDetail("play", "alpha").draft.items[0])!;
    const asc = signInOf(packageDetail("asc", "alpha").draft.items[0])!;
    const other = signOf({ ...ASSERTION, clientId: "" });
    expect([exampleOf(play, "clientId"), keyExample(play)]).toEqual(["name@project.iam.gserviceaccount.com", "Paste the key file"]);
    expect([exampleOf(asc, "keyId"), exampleOf(asc, "subject"), keyExample(asc)]).toEqual(["10 characters, beside the key in App Store Connect", "", "Paste the .p8 file"]);
    expect([exampleOf(other, "clientId"), keyExample(other)]).toEqual(["", "Paste the key file"]);
    expect(keyExample(signOf({ ...ASSERTION, grant: "secret", clientId: "" }))).toBe("");
  });
});

describe("the revision a value makes", () => {
  it("sends the whole item list and changes the one value", () => {
    const d = packageDetail("play", "alpha").draft;
    const items = itemsWith(d, { "play-alpha": { clientId: ACCOUNT } });
    expect(items.map((it) => [it.kind, it.name, it.op, Object.keys(it).sort().join()])).toEqual(d.items.map((it) => [it.kind, it.name, it.op, "doc,kind,name,op"]));
    expect(items.slice(1).map((it) => it.doc)).toEqual(d.items.slice(1).map((it) => it.doc));
    const [was, now] = [structuredClone(manifestOf(d.items[0].doc)!), manifestOf(items[0].doc)!];
    expect(now.straza?.credential?.serviceToken?.clientId).toBe(ACCOUNT);
    was.straza!.credential!.serviceToken!.clientId = ACCOUNT;
    expect(now).toEqual(was);
  });

  it.each<[string, Filled, object]>([
    ["trims a value", { keyId: " ABC123DEFG " }, { grant: "self_signed", keyId: "ABC123DEFG", subject: "user" }],
    ["keeps a value of digits a text", { keyId: "1234567890" }, { grant: "self_signed", keyId: "1234567890", subject: "user" }],
    ["drops a value that is cleared", { issuer: "5a1c", subject: "" }, { grant: "self_signed", keyId: KEY_PLACEHOLDER, issuer: "5a1c" }],
  ])("%s", (_name, filled, want) => {
    const d = draftOf("1", "t", [tokenApp({ grant: "self_signed", keyId: KEY_PLACEHOLDER, subject: "user" })]);
    expect(manifestOf(itemsWith(d, { desk: filled })[0].doc)?.straza?.credential?.serviceToken).toEqual(want);
  });

  it("counts a value as changed only when it differs from the draft", () => {
    const s = signOf({ ...ASSERTION, clientId: ACCOUNT });
    expect(changesOf(s, { clientId: ACCOUNT + " " })).toEqual({});
    expect(changesOf(s, { clientId: OTHER_ACCOUNT })).toEqual({ clientId: OTHER_ACCOUNT });
    expect(changesOf(signOf({ ...ASSERTION, clientId: ACCOUNT_PLACEHOLDER }), { clientId: "" })).toEqual({});
  });

  // A document the reader does not get whole cannot be sent back whole.
  type D = Parameters<typeof revisable>[0];
  const withDoc = (doc: string): D => draftOf("1", "t", [...TWO_SERVERS.draft.items, appItem("third", doc)]);
  it.each<[string, D, boolean]>([
    ["an open draft whose documents the reader has", TWO_SERVERS.draft, true],
    ["a published draft", { ...TWO_SERVERS.draft, state: "published" }, false],
    ["a draft with an item withheld from the reader", DETAIL.draft, false],
    ["a draft that holds a masked value", withDoc(restApp("third", "https://a.example", undefined, { headers: [{ name: "X-Team", value: "[REDACTED]" }] })), false],
    ["a draft that holds an address with its query hidden", withDoc(restApp("third", "https://a.example/?…")), false],
  ])("may be written on %s: %s", (_name, d, want) => {
    expect(revisable(d)).toBe(want);
  });
});

describe("whose key a key file is", () => {
  const PEM = "-----BEGIN WORDS----- not a key -----END WORDS-----";
  it.each<[string, string, string]>([
    ["a key file", keyFile(ACCOUNT), ACCOUNT],
    ["a key file with no account", JSON.stringify({ private_key: "words" }), ""],
    ["a key file whose account is no text", JSON.stringify({ client_email: 7 }), ""],
    ["a PEM", PEM, ""],
    ["text that is no key", "{not a key", ""],
    ["the JSON word null", "null", ""],
    ["nothing", "", ""],
  ])("reads %s", (_name, value, want) => {
    expect(keyAccount(value)).toBe(want);
  });

  const client = (clientId: string) => signOf({ ...ASSERTION, clientId });
  const signer = (over: object) => signOf({ grant: "self_signed", keyId: "A", ...over });
  it.each<[string, ReturnType<typeof signOf>, Filled, string, ReturnType<typeof foreignKey>]>([
    ["another account than the client id", client(OTHER_ACCOUNT), {}, keyFile(ACCOUNT), { key: "clientId", account: ACCOUNT, named: OTHER_ACCOUNT }],
    ["an account beside a placeholder, which is named as it is written", client(ACCOUNT_PLACEHOLDER), {}, keyFile(ACCOUNT), { key: "clientId", account: ACCOUNT, named: ACCOUNT_PLACEHOLDER }],
    ["the account of the client id", client(ACCOUNT), {}, keyFile(ACCOUNT), null],
    ["the account just typed", client(ACCOUNT_PLACEHOLDER), { clientId: ACCOUNT }, keyFile(ACCOUNT), null],
    ["an account beside a masked client id, which only strazad can compare", client("[REDACTED]"), {}, keyFile(ACCOUNT), null],
    ["a PEM, which names nobody", client(OTHER_ACCOUNT), {}, PEM, null],
    ["text that is no key", client(OTHER_ACCOUNT), {}, "hunter", null],
    ["another account than the issuer", signer({ issuer: "5a1c" }), {}, keyFile(ACCOUNT), { key: "issuer", account: ACCOUNT, named: "5a1c" }],
    ["an account where only a subject is named, which strazad takes", signer({ subject: "user" }), {}, keyFile(ACCOUNT), null],
    ["an account where the issuer is still open", signer({}), {}, keyFile(ACCOUNT), { key: "issuer", account: ACCOUNT, named: "" }],
    ["a key file for a grant that takes a client secret", signOf({ ...ASSERTION, grant: "secret", clientId: OTHER_ACCOUNT }), {}, keyFile(ACCOUNT), null],
  ])("compares %s", (_name, s, typed, value, want) => {
    expect(foreignKey(s, typed, value)).toEqual(want);
  });
});
