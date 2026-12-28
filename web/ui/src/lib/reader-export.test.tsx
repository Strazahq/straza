import { describe, expect, it } from "vitest";
import type { Turn } from "./conversations";
import { exportLines, exportText } from "./reader-export";

const turn = (id: string, session: string, at: string, kind: string, content: string, extra: Partial<Turn> = {}): Turn =>
  ({ id, session_id: session, at, kind, mode: "redact", content, content_hash: "sha256:" + id, ...extra });

// One conversation over two sessions, with a subagent's reply of the first
// session that arrived after the second had started.
const TURNS = [
  turn("1", "s1", "2026-12-21T09:00:00Z", "prompt", "Move the packages"),
  turn("2", "s1", "2026-12-21T09:05:00Z", "reply", "Done.", { truncated: true }),
  turn("3", "s2", "2026-12-22T09:00:00Z", "prompt", "Good?"),
  turn("4", "s1", "2026-12-22T09:01:00Z", "reply", "Report", { agent_type: "worker" }),
  turn("5", "s2", "2026-12-22T09:02:00Z", "reply", "", { body_missing: true }),
];

describe("the export of a conversation", () => {
  it("is text with one header for each session", () => {
    const text = exportText(TURNS, "mara");
    expect(text.match(/^Session .*$/gm)).toEqual(["Session s1", "Session s2"]);
    expect(text.match(/^User: mara$/gm)).toHaveLength(2);
    expect(text).toContain("Secrets masked. 3 turns from 2026-12-21 09:00:00 UTC to 2026-12-22 09:01:00 UTC.");
    expect(text.indexOf("assistant · worker:\nReport")).toBeLessThan(text.indexOf("Session s2"));
    expect(text).toContain("Truncated. Full content hash sha256:2");
    expect(text).toContain("missing from the message store");
  });

  it("is one JSON object for each turn, with its session and the user", () => {
    const lines = exportLines(TURNS, "mara").trimEnd().split("\n").map((l) => JSON.parse(l));
    expect(lines.map((l) => [l.session_id, l.id, l.username])).toEqual([["s1", "1", "mara"], ["s1", "2", "mara"], ["s1", "4", "mara"], ["s2", "3", "mara"], ["s2", "5", "mara"]]);
  });

  it("names no user when the server did not", () => {
    expect(exportText(TURNS.slice(0, 1), undefined)).toContain("User: not named");
  });
});
