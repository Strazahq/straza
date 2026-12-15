import { describe, expect, it } from "vitest";
import { CLIENT_ID, GRANTS, PROOF_SECRET, SERVICE_TOKEN, TOKEN_SCOPES, TOKEN_URL, clientIdProblem, scopeTwice, scopesProblem, tokenUrlProblem } from "./rest-wizard-words";

// The fields of a server's own token on a REST API server, and the
// sentence the console says under each before strazad is asked, in the
// words of strazad's own checks (internal/manager validateServiceToken).

describe("the fields of a server's own token", () => {
  it("says each field in the approved words", () => {
    expect(SERVICE_TOKEN).toEqual({ kind: "service_token", label: "Server's own token", fact: "one identity" });
    expect(TOKEN_URL).toEqual({
      label: "Token address",
      placeholder: "https://",
      hint: "The https address that issues the token.",
      empty: "Type the token address, starting with https://.",
      https: "A token address is an https address.",
      parts: "A token address is https, a host and a path. Leave out the user, the query and the fragment.",
    });
    expect(GRANTS).toEqual({
      secret: { option: "A client secret", hint: "Sent to the token address with the client id.", pill: "a client secret" },
      assertion: { option: "A private key", hint: "Signs each token request. The key is never sent. Google service accounts work this way.", pill: "a private key" },
    });
    expect(CLIENT_ID).toEqual({ label: "Client id", hint: "The id the provider issued for this server.", empty: "Type the client id.", long: "A client id is at most 256 characters." });
    expect(TOKEN_SCOPES).toEqual({
      label: "Scopes",
      pill: "optional",
      hint: "Separated by spaces. Leave empty when the provider needs none.",
      many: "At most 32 scopes fit.",
      bad: "A scope is 1 to 256 printable characters without a space, \" or \\.",
    });
    expect(scopeTwice("invoices.read")).toBe("invoices.read is listed twice. Keep one.");
    expect(PROOF_SECRET).toEqual({
      secret: { label: "Client secret", empty: "Type the client secret the token address expects." },
      assertion: { label: "Private key", hint: "An RSA private key in PEM form or Google's key file as downloaded.", empty: "Paste the private key this server signs its token request with." },
    });
  });

  // Each case is a token address and the sentence under it, "" for one the
  // console lets through to strazad.
  const URLS: [string, string, string][] = [
    ["nothing typed", "", TOKEN_URL.empty],
    ["only white space", "   ", TOKEN_URL.empty],
    ["no scheme", "login.example.com/oauth2/token", TOKEN_URL.https],
    ["http on a host that is not this machine", "http://login.example.com/oauth2/token", TOKEN_URL.https],
    ["another scheme", "ftp://login.example.com/oauth2/token", TOKEN_URL.https],
    ["a user before the host", "https://client:pw@login.example.com/oauth2/token", TOKEN_URL.parts],
    ["a query", "https://login.example.com/oauth2/token?tenant=acme", TOKEN_URL.parts],
    ["a fragment", "https://login.example.com/oauth2/token#top", TOKEN_URL.parts],
    ["an https address", "https://oauth2.googleapis.com/token", ""],
    ["white space around an https address", "  https://oauth2.googleapis.com/token ", ""],
    // strazad takes http on a loopback host, so the console does too.
    ["http on a loopback host", "http://127.0.0.1:9000/token", ""],
  ];
  it.each(URLS)("says of a token address with %s what is wrong", (_case, typed, want) => {
    expect(tokenUrlProblem(typed)).toBe(want);
  });

  // strazad counts a client id in characters, not in UTF-16 units.
  const IDS: [string, string, string][] = [
    ["nothing typed", "", CLIENT_ID.empty],
    ["only white space", "  ", CLIENT_ID.empty],
    ["256 characters", "c".repeat(256), ""],
    ["257 characters", "c".repeat(257), CLIENT_ID.long],
    ["256 characters outside the basic plane", "\u{1F511}".repeat(256), ""],
    ["257 characters outside the basic plane", "\u{1F511}".repeat(257), CLIENT_ID.long],
    ["a service account", "sa@p.iam.gserviceaccount.com", ""],
  ];
  it.each(IDS)("says of a client id with %s what is wrong", (_case, typed, want) => {
    expect(clientIdProblem(typed)).toBe(want);
  });

  const many = (n: number) => Array.from({ length: n }, (_, i) => "scope." + i).join(" ");
  const SCOPES: [string, string, string][] = [
    ["none", "", ""],
    ["only white space", "   ", ""],
    ["two, with spaces around and between them", "  invoices.read   invoices.write ", ""],
    ["two split by a tab", "invoices.read\tinvoices.write", ""],
    ["an address of a scope", "https://www.googleapis.com/auth/cloud-platform", ""],
    ["a comma, which a scope may hold", "read,write", ""],
    ["32 scopes", many(32), ""],
    ["33 scopes", many(33), TOKEN_SCOPES.many],
    ["a double quote", 'invoices."read"', TOKEN_SCOPES.bad],
    ["a backslash", "invoices\\read", TOKEN_SCOPES.bad],
    ["a letter outside ASCII", "rechnungen.läsen", TOKEN_SCOPES.bad],
    ["256 characters", "s".repeat(256), ""],
    ["257 characters", "s".repeat(257), TOKEN_SCOPES.bad],
    ["one scope twice", "invoices.read invoices.write invoices.read", scopeTwice("invoices.read")],
    ["one scope twice before a bad one", "a a \"b", scopeTwice("a")],
    ["a bad one before one scope twice", "\"b a a", TOKEN_SCOPES.bad],
  ];
  it.each(SCOPES)("says of scopes with %s what is wrong", (_case, typed, want) => {
    expect(scopesProblem(typed)).toBe(want);
  });
});
