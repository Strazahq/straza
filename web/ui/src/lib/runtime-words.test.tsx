import { describe, expect, it } from "vitest";
import type { AppRow } from "./api";
import { remoteRpsMiss } from "./change-words";
import { CHANGE_ADDRESS, ONLY_GLOBAL_CHANGES_TOKEN, ONLY_GLOBAL_REST, ONLY_GLOBAL_SETS_TOKEN, addressAndToolsHeld, credentialMore, runtimeOf, runtimeShort } from "./runtime-words";
import { defaultRate, rpsWords, transportWords } from "./server-words";
import { CREDENTIAL_MORE } from "./words";

// The words of a server's runtime kind: the long words every reader of
// transportWords shows, the short pill of the servers list, and the rate a
// server gets when its manifest sets none.
describe("the words of a runtime kind", () => {
  const KINDS: [string, string, string][] = [
    ["remote", "Streamable HTTP", "HTTP"],
    ["command", "stdio, a process Straza starts on the strazad host", "stdio"],
    ["oci", "A container Straza runs with docker on the strazad host", "container"],
    ["rest", "A REST API Straza calls itself, with one request for each tool", "REST API"],
    ["wasm", "The wasm runtime", "The wasm runtime"],
  ];
  it.each(KINDS)("names the kind %s in long words and as a short pill", (kind, long, short) => {
    expect(transportWords(kind)).toBe(long);
    expect(runtimeShort(kind)).toBe(short);
  });

  // A remote or rest server with no rps of its own gets the remote default,
  // and the console names the number the config answered. Every other
  // kind with none is not limited.
  const RATES: [string, number | undefined, number | null, string][] = [
    ["remote", undefined, 20, "20 calls per second, per session, the default."],
    ["rest", undefined, 20, "20 calls per second, per session, the default."],
    ["rest", 0, 20, "20 calls per second, per session, the default."],
    ["remote", undefined, null, "The default for a remote server."],
    ["rest", undefined, null, "The default for a REST API server."],
    ["rest", 5, 20, "5 calls per second, per session."],
    ["remote", 10, 20, "10 calls per second, per session."],
    ["command", undefined, 20, "Not limited."],
    ["oci", undefined, 20, "Not limited."],
    ["command", 3, 20, "3 calls per second, per session."],
  ];
  it.each(RATES)("says the rate limit of a %s server with rps %s and the default %s", (kind, rps, remoteDefault, words) => {
    expect(rpsWords(rps, kind, remoteDefault)).toBe(words);
  });

  it("gives the remote default rate to a remote and a REST API server only", () => {
    expect(["remote", "rest", "command", "oci"].map(defaultRate)).toEqual([true, true, false, false]);
  });

  it("asks for a rate above zero with the default the config named", () => {
    expect(remoteRpsMiss(20)).toBe("Type a number of calls per second above zero, or leave it empty for the default of 20.");
    expect(remoteRpsMiss(null)).toBe("Type a number of calls per second above zero, or leave it empty for the default.");
  });
});

describe("a REST API server's credential words", () => {
  // Each case is a kind, a runtime and the long form the fold shows.
  // A REST API server runs no health check and stores a person's token
  // without a test.
  const MORE: [string, string, string][] = [
    ["static", "rest", "Straza keeps it encrypted and adds it to every call. The server sees one identity. Straza's audit keeps the person or agent. Rotation is setting it again. A different secret for one role can be set on the server's page later."],
    ["static", "remote", CREDENTIAL_MORE.static],
    ["static", "command", CREDENTIAL_MORE.static],
    ["static", "oci", CREDENTIAL_MORE.static],
    ["token", "rest", "Each person pastes a token the API issued to them, once, under MCP servers on their self-service page. Straza encrypts it and adds it to that person's calls, so two people are two identities at the API. Straza does not test it."],
    ["token", "remote", CREDENTIAL_MORE.token],
    ["none", "rest", CREDENTIAL_MORE.none],
    ["oauth", "rest", ""],
    ["service_token", "rest", "Straza gets a short-lived token at the token address, with the client id and the stored client secret or with a request signed by the stored private key. Or it signs the token itself with the stored private key, for an API without a token address. It adds the token to every call as Authorization: Bearer and renews it before it ends. The API sees one identity. Straza's audit keeps the person or agent."],
  ];
  it.each(MORE)("says the long form of %s on a %s server", (kind, runtime, words) => {
    expect(credentialMore(kind, runtime)).toBe(words);
  });

  it("says why a server's own admin cannot set or leave a server's own token", () => {
    expect(ONLY_GLOBAL_SETS_TOKEN).toBe("Only a global admin sets a server's own token.");
    expect(ONLY_GLOBAL_CHANGES_TOKEN).toBe("Only a global admin changes a server's own token.");
  });
});

describe("the Change doors held on a REST API server", () => {
  const row = (runtime: string, kind?: string) => ({ id: "a", name: "a", runtime, status: "running", reached_by: [], ...(kind ? { manifest: { straza: { runtime: { kind } } } } : {}) }) as AppRow;
  // The address and tools doors of a REST API server are held only for a
  // person who is not a global admin, whom strazad refuses a change under
  // straza.runtime.rest.
  const HELD: [string, AppRow, string, boolean, boolean][] = [
    ["a rest row", row("rest", "rest"), "rest", false, true],
    ["a rest row without a manifest", row("rest"), "rest", false, true],
    ["a remote row", row("remote", "remote"), "remote", false, false],
    ["a command row", row("command", "command"), "command", false, false],
    ["a container row", row("oci", "oci"), "oci", false, false],
  ];
  it.each(HELD)("reads the kind of %s and holds its doors", (_, app, kind, globalAdmin, serverAdmin) => {
    expect(runtimeOf(app)).toBe(kind);
    expect(addressAndToolsHeld(runtimeOf(app), true)).toBe(globalAdmin);
    expect(addressAndToolsHeld(runtimeOf(app), false)).toBe(serverAdmin);
  });

  it("names the address door and says who changes the address and the tools", () => {
    expect(CHANGE_ADDRESS).toBe("Change address and headers");
    expect(ONLY_GLOBAL_REST).toBe("Only a global admin changes the address, the fixed headers or the tools of a REST API server.");
  });
});
