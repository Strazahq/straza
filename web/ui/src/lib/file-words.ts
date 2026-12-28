import type { RestAddress } from "./api";

// The files that a tool of a REST API server sends, in words. A tool's
// document marks each argument that takes a file with x-straza-file, and an
// audit record names each file of a call.

// FileLimit is what a document allows of the files of one argument: the
// types and the largest one in bytes.
export type FileLimit = { types: string[]; maxBytes: number };

// requestWords is the request of a tool as every screen names it: the
// method and the path, or for a tool that sends a file to an address the
// agent passes on, the method and the hosts the address may be at.
export function requestWords(request: { method?: string; path?: string; address?: RestAddress } | undefined): string {
  const hosts = (request?.address?.hosts || []).join(", ");
  const to = request?.address ? "an address" + (hosts && " at " + hosts) : request?.path;
  return [request?.method, to].filter(Boolean).join(" ");
}

// The pill of a tool that sends a file, the one of the argument that takes
// it, and FILE_HELP the help beside both.
export const SENDS_FILE = "sends a file";
export const FILE = "file";
export const FILE_HELP = "The agent gives a path on its machine, and Straza sends the file itself.";

const isMapping = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

// fileLimits answers the limits of the files a tool's body takes, each
// different one once, in the order of the document. A mark stands on the
// body itself or below properties and items, and one that is broken is left
// out, because strazad refuses its document.
export function fileLimits(body: unknown): FileLimit[] {
  const out: FileLimit[] = [];
  const walk = (s: unknown) => {
    if (!isMapping(s)) return;
    const mark = s["x-straza-file"];
    if (mark !== undefined) {
      if (!isMapping(mark) || !Array.isArray(mark.types) || typeof mark.maxBytes !== "number") return;
      const limit = { types: mark.types.map(String), maxBytes: mark.maxBytes };
      if (!out.some((l) => l.maxBytes === limit.maxBytes && l.types.join() === limit.types.join())) out.push(limit);
      return;
    }
    if (isMapping(s.properties)) Object.values(s.properties).forEach(walk);
    walk(s.items);
  };
  walk(body);
  return out;
}

// inSteps writes a count of bytes in steps of 1,000 with at most one
// decimal, round taking the tenths, and less than 1,000 as whole bytes. The
// tenths are counted whole, so no size reads as 1000 of its unit.
function inSteps(n: number, round: (tenths: number) => number): string {
  if (n < 1000) return n === 1 ? "1 byte" : n + " bytes";
  let step = 100, unit = "KB";
  for (const next of ["MB", "GB"]) {
    if (round(n / step) < 10_000) break;
    step *= 1000;
    unit = next;
  }
  return round(n / step) / 10 + " " + unit;
}

// sizeWords writes the size of a file and limitWords the largest file a
// tool takes, as strazad words both, such as 26.1 MB. A limit never rounds
// up, so no file that the words allow is refused. The cases both sides hold
// to are in pkg/api/testdata/file-size-words.json.
export const sizeWords = (n: number) => inSteps(n, Math.round);
export const limitWords = (n: number) => inSteps(n, Math.floor);
export const atMost = (n: number) => "at most " + limitWords(n);

// typesShown answers the types a mark allows as pills show them: the first
// three in words, and the rest. */* takes every type, so it stands alone.
export function typesShown(types: string[]): { shown: string[]; rest: string[] } {
  if (types.includes("*/*")) return { shown: ["every type"], rest: [] };
  const words = [...new Set(types)].map((t) => (t.endsWith("/*") ? "every " + t.slice(0, -2) + " type" : t));
  return { shown: words.slice(0, 3), rest: words.slice(3) };
}
export const moreTypes = (n: number) => "+" + n + (n === 1 ? " type" : " types");
export const alsoTakes = (rest: string[]) => "It also takes " + [rest.slice(0, -1).join(", "), rest[rest.length - 1]].filter(Boolean).join(" and ") + ".";

// FILE_COLUMN heads the table of the tools that newly send files.
export const FILE_COLUMN = { tool: "Tool", types: "Types", size: "Size" };

// recordedFiles reads the files of an audit record, one line each, in the
// words the approver read before the call ran: File.String of
// internal/filesend.
export const recordedFiles = (v: unknown): string[] =>
  (Array.isArray(v) ? v : []).filter(isMapping).map((f) =>
    [f.name, typeof f.size === "number" ? sizeWords(f.size) : "", f.type, typeof f.sha256 === "string" && f.sha256 ? "SHA-256 " + f.sha256.slice(0, 12) : ""]
      .filter((x): x is string => typeof x === "string" && x !== "").join(", ")).filter(Boolean);
