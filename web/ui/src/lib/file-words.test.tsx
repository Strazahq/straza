import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import sizes from "../../../../pkg/api/testdata/file-size-words.json";
import { FILE_HELP, alsoTakes, atMost, fileLimits, limitWords, moreTypes, recordedFiles, requestWords, sizeWords, typesShown } from "./file-words";
import { noteHelp, noteWord } from "./rest-words";

const mark = (types: string[], maxBytes: number, more: Record<string, unknown> = {}) => ({ type: "string", "x-straza-file": { types, maxBytes, ...more } });
const files = (name: string) => (JSON.parse(readFileSync(fileURLToPath(new URL("../../../../spec/events/examples/" + name + ".json", import.meta.url)), "utf8")) as { data: { files: unknown } }).data.files;

describe("the request of a tool in words", () => {
  it.each<[string, Parameters<typeof requestWords>[0], string]>([
    ["a method and a path", { method: "GET", path: "/invoices/{id}" }, "GET /invoices/{id}"],
    ["one host", { method: "PUT", address: { hosts: ["*.blobstore.apple.com"], from: { reserve: "data.url" } } }, "PUT an address at *.blobstore.apple.com"],
    ["two hosts", { method: "POST", address: { hosts: ["uploads.example.com", "*.files.example.com"] } }, "POST an address at uploads.example.com, *.files.example.com"],
    ["an address without a host, which strazad refuses", { method: "PUT", address: {} }, "PUT an address"],
    ["a method alone", { method: "GET" }, "GET"],
    ["no request", undefined, ""],
  ])("says %s", (_case, request, want) => {
    expect(requestWords(request)).toBe(want);
  });
});

describe("the files of a tool", () => {
  it("says who sends the file, and not where to, because a tool may send it to an address", () => {
    expect(FILE_HELP).toBe("The agent gives a path on its machine, and Straza sends the file itself.");
  });

  it.each<[string, unknown, string[]]>([
    ["a body that is one file", mark(["application/zip"], 200_000_000, { sendAs: "application/octet-stream" }), ["application/zip, at most 200 MB"]],
    ["a field of a form", { type: "object", properties: { note: { type: "string" }, file: mark(["*/*"], 100_000_000) } }, ["*/*, at most 100 MB"]],
    ["a file in a list", { type: "object", properties: { pictures: { type: "array", items: { type: "object", properties: { data: mark(["image/*"], 5_000_000) } } } } }, ["image/*, at most 5 MB"]],
    ["two files with one limit", { type: "object", properties: { a: mark(["image/png"], 1000), b: mark(["image/png"], 1000) } }, ["image/png, at most 1 KB"]],
    ["two files with two limits", { type: "object", properties: { a: mark(["image/png"], 1000), b: mark(["text/csv"], 1) } }, ["image/png, at most 1 KB", "text/csv, at most 1 byte"]],
    ["a body without a file", { type: "object", properties: { note: { type: "string" } } }, []],
    ["a property of that name, which is no mark", { type: "object", properties: { "x-straza-file": { type: "string" } } }, []],
    ["a broken mark", { type: "object", properties: { a: { type: "string", "x-straza-file": "yes" }, b: { type: "string", "x-straza-file": { types: "x" } } } }, []],
    ["no body", undefined, []],
  ])("reads %s", (_, body, want) => {
    expect(fileLimits(body).map((l) => l.types.join(" ") + ", " + atMost(l.maxBytes))).toEqual(want);
  });

  it("writes a size and a limit as strazad does", () => {
    expect(sizes.words.length).toBeGreaterThan(10);
    expect(sizes.words.map((w) => ({ bytes: w.bytes, size: sizeWords(w.bytes), limit: limitWords(w.bytes) }))).toEqual(sizes.words);
  });

  it.each<[string, string[], string[], string[]]>([
    ["one type", ["image/png"], ["image/png"], []],
    ["a kind beside a type", ["image/*", "application/pdf"], ["every image type", "application/pdf"], []],
    ["three types", ["a/b", "c/d", "e/f"], ["a/b", "c/d", "e/f"], []],
    ["a type written twice", ["a/b", "c/d", "a/b", "e/f"], ["a/b", "c/d", "e/f"], []],
    ["more than three", ["a/b", "c/d", "e/f", "g/h", "text/*"], ["a/b", "c/d", "e/f"], ["g/h", "every text type"]],
    ["every type beside others", ["image/png", "a/b", "c/d", "e/f", "*/*"], ["every type"], []],
  ])("shows the types of %s", (_case, types, shown, rest) => {
    expect(typesShown(types)).toEqual({ shown, rest });
  });

  it("counts and names the types that no pill shows", () => {
    expect([moreTypes(1), moreTypes(2)]).toEqual(["+1 type", "+2 types"]);
    expect([["g/h"], ["g/h", "i/j"], ["g/h", "i/j", "k/l"]].map(alsoTakes)).toEqual(["It also takes g/h.", "It also takes g/h and i/j.", "It also takes g/h, i/j and k/l."]);
  });

  // The console shows the notes of an import in the sentences that the
  // import writes beside the tool in the document.
  const inRepo = (path: string) => readFileSync(fileURLToPath(new URL("../../../../" + path, import.meta.url)), "utf8");
  it.each(["file-size-set", "file-size-from-text", "file-unsure", "file-left-out", "form-simplified"])("says the note %s as the import does", (code) => {
    const go = inRepo("internal/openapi/schema.go");
    expect(noteHelp(code)).not.toBe("");
    expect(go.match(new RegExp('"' + code + '": +"([^"]+)"'))?.[1]).toBe(noteHelp(code));
  });

  const UPLOAD = " so the agent gives the path of a file there, and Straza sends its content.";
  const REMOVE = " If your agents write this text themselves, save the text of View as YAML as app.yaml, remove x-straza-file there, and hand it in with strazactl drafts create -f app.yaml.";
  it.each<[string, string, Parameters<typeof noteHelp>[1], string]>([
    ["one guessed argument", "file-guessed", { names: ["content"] }, "The API file does not say that content takes a file. Straza guessed it," + UPLOAD + REMOVE],
    ["two guessed arguments", "file-guessed", { names: ["a", "b"] }, "The API file does not say that a and b take a file. Straza guessed it," + UPLOAD + REMOVE],
    ["a guessed body", "file-guessed", { names: ["body"], encoding: "raw" }, "The API file does not say that body takes a file. Straza guessed it," + UPLOAD],
    ["a guess of an older server", "file-guessed", {}, ""],
    ["a header in the wizard", "header-not-sent", { names: ["X-One"] }, "The description names the header X-One, and the API file does not list it. If the API needs it, add it under Fixed headers in the Server step."],
    ["two headers of a published server", "header-not-sent", { names: ["X-One", "X-Two"], exists: true },
      "The description names the headers X-One and X-Two, and the API file does not list them. If the API needs them, add them under Fixed headers on the Connection card."],
  ])("says what a person can do about %s", (_case, code, about, want) => {
    expect(noteHelp(code, about)).toBe(want);
  });
  it("words the two notes that name something", () => {
    expect(["file-guessed", "header-not-sent"].map(noteWord)).toEqual(["file guessed", "header not sent"]);
  });

  it("reads the files of a record as the approver read them", () => {
    expect(recordedFiles(files("valid-audit-mcp-files"))).toEqual(["start.png, 182 KB, image/png, SHA-256 9d282d43e7e1", "settings.png, 96.3 KB, image/png, SHA-256 8cec5900db3a"]);
    expect(recordedFiles(undefined)).toEqual([]);
    expect(recordedFiles([{ name: "a.bin", size: 0 }, "x", {}])).toEqual(["a.bin, 0 bytes"]);
  });
});
