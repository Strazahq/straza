// The sentences of the recorded conversations that the lists, the reader
// and the exports share.
import type { CaptureConfig, Transcript } from "./api";
import { absTime } from "./words";

// captureLine is the text of the chip beside the title, read live from the
// config. Unreadable renders as unknown, never as off.
export function captureLine(c: CaptureConfig | null | undefined, failed: boolean): { tone: "ok" | "plain" | "unknown"; word: string; text: string } {
  if (failed) return { tone: "unknown", word: "unknown", text: "Recording settings are unavailable." };
  if (!c) return { tone: "unknown", word: "reading", text: "" };
  if (c.policy_sets === undefined) return { tone: "unknown", word: "unknown", text: "Recording settings are incomplete." };
  if (c.policy_sets === 0) return { tone: "plain", word: "off", text: "No live policy records sessions." };
  const hours = c.retention_hours;
  const retention = hours === undefined ? "Retention is unavailable" : "Recorded messages are deleted after " + (hours >= 48 ? Math.round(hours / 24) + " d" : hours + " h");
  const bodies = c.body_store === "s3" ? "The text is stored in S3" : c.body_store === "inline" ? "The text is stored in the database" : "Message storage is unavailable";
  const mode = c.mode === "redact" ? "secrets masked" : c.mode === "verbatim" ? "word for word" : c.mode === "mixed" ? "word for word or with secrets masked, depending on the policy" : "recording mode unavailable";
  return { tone: "ok", word: "on", text: c.policy_sets + (c.policy_sets === 1 ? " live policy records" : " live policies record") + " sessions, " + mode + ". " + retention + ". " + bodies + "." };
}

export const modeWord = (mode: string | undefined) => (mode === "verbatim" ? "word for word" : "secrets masked");
// taskWord names a subagent's prompt. The agent that started it wrote it,
// so it never reads as the person's.
const taskWord = (agentType: string) => "Task for " + agentType;
export const speaker = (t: { kind: string; agent_type?: string }, username: string) => (t.kind === "prompt" ? (t.agent_type ? taskWord(t.agent_type) : username || "user") : t.agent_type ? "assistant · " + t.agent_type : "assistant");

export const EXACT_HINT = "Your browser hashes the value. Only the hash is sent.";
export const EXACT_NEEDS_SECURE = "Exact value needs HTTPS or localhost. Open the console over HTTPS.";
export const TYPE_WHAT = "Type what to search for.";
export const EMPTY_TURNS = "Nothing is recorded. No policy records this session, or nothing was said.";
export const BODY_UNAVAILABLE = "(body unavailable)";
export const BODY_MISSING = "The text of this turn is missing from the message store. Its hash on the audit chain proves the loss. Check the store and its retention.";
export const truncatedLine = (hash: string) => "Truncated. Full content hash " + hash;

// What the lists say while they are read.
export const READING_LIST = "Reading the recorded conversations.";
export const SEARCHING = "Searching the recorded turns.";

// clockTime is the wall clock part of a stamp in the active zone. A turn
// carries the clock and the day band above it carries the day.
export const clockTime = (iso: string) => absTime(iso).slice(11, 19);

// conversationText is the conversation as a reviewer reads it off the
// console: a header naming the session, the user and the recording mode,
// then one block per turn with the zone-labelled stamp and the speaker. A
// lost body and a truncated turn say so.
export function conversationText(t: Transcript): string {
  const turns = t.turns || [];
  const first = turns[0];
  const last = turns[turns.length - 1];
  const span = first
    ? modeWord(first.mode).replace(/^./, (c) => c.toUpperCase()) + ". " + turns.length + (turns.length === 1 ? " turn" : " turns") + " from " + absTime(first.at) + " to " + absTime(last.at) + "."
    : EMPTY_TURNS;
  const head = ["Session " + t.session_id, "User: " + (t.username || "not named"), span];
  const blocks = turns.map((turn) => {
    const body = turn.body_missing ? BODY_UNAVAILABLE + " " + BODY_MISSING + " Hash " + turn.content_hash : turn.content;
    const tail = turn.truncated ? "\n" + truncatedLine(turn.content_hash) : "";
    return "[" + absTime(turn.at) + "] " + speaker(turn, t.username || "") + ":\n" + body + tail;
  });
  return head.join("\n") + "\n\n" + blocks.join("\n\n") + "\n";
}

// conversationJSONL is one JSON object per turn: the turn as the API
// answered it plus the session id and the username, so a line stands on its
// own once it sits in a SIEM.
export const conversationJSONL = (t: Transcript) => (t.turns || []).map((turn) => JSON.stringify({ session_id: t.session_id, username: t.username, ...turn })).join("\n") + "\n";
