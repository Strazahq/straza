// A whole conversation as a file: the two forms of transcript-words.ts, with
// each of its sessions under its own header.
import type { Transcript } from "./api";
import type { Turn } from "./conversations";
import { conversationJSONL, conversationText } from "./transcript-words";

// bySession groups the turns by their session, in the order the sessions
// started.
function bySession(turns: Turn[], username: string | undefined): Transcript[] {
  const out = new Map<string, Transcript>();
  for (const t of turns) {
    const mine = out.get(t.session_id);
    if (mine) mine.turns.push(t); else out.set(t.session_id, { session_id: t.session_id, username, turns: [t] });
  }
  return [...out.values()];
}

export const exportText = (turns: Turn[], username: string | undefined) => bySession(turns, username).map(conversationText).join("\n");
export const exportLines = (turns: Turn[], username: string | undefined) => bySession(turns, username).map(conversationJSONL).join("");
