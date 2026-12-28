package agentguard

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// transcriptText is what one read of a transcript found. text is the
// assistant's texts in order, joined by newlines. answerAt is the offset in
// text at which the turn's answer begins, 0 when the text is not split. task
// is the instruction a delegate got, set only by a read of its own
// transcript that began at the file's first byte. nothingNew says that the
// hook only repeats an earlier one: no text followed the offset that one
// saved, and as far as the harness tells no new turn did.
type transcriptText struct {
	text       string
	answerAt   int
	task       string
	nothingNew bool
}

// turnStartedBefore reports whether the record that starts the Codex turn
// turnID stands before offset in f. A prompt of the delegate itself pins the
// offset behind that record, and then all that follows is the delegate's.
func turnStartedBefore(f *os.File, offset int64, turnID string) bool {
	turn := turnReader{turnID: turnID}
	_, _ = eachTranscriptLine(io.NewSectionReader(f, 0, offset), func(line []byte) {
		if !turn.own && bytes.Contains(line, []byte(turnID)) {
			turn.read(line)
		}
	})
	return turn.own
}

// forkType is the type Claude Code gives a subagent that starts with the
// context of the agent that called it.
const forkType = "fork"

// turnReader collects what a read of a transcript finds, one line after
// another. delegate says that the transcript is a delegate's own, turnID
// which of a Codex delegate's turns ended, forked that it is a Claude Code
// fork, and fromStart that the read begins at the file's first byte, where a
// delegate's task stands and what a fork took over from the agent that
// started it.
type turnReader struct {
	delegate  bool
	turnID    string
	forked    bool
	fromStart bool

	texts []string
	// answer is the index in texts at which the answer begins, by the lines
	// read so far. reported says that a delegate's report stands there, which
	// a later tool call does not move, and unsplit that a message did not say
	// whether it belongs to the answer.
	answer   int
	reported bool
	unsplit  bool
	task     string
	// calls are the prompts of a delegate's tool calls, by the call's id.
	calls map[string]string
	// rollout says that a message of a Codex rollout was read, asked that a
	// message to the agent was, and own that the start of a fork's own part
	// was.
	rollout bool
	asked   bool
	own     bool
}

// mixed reports whether the texts may be those of the agent that started
// this delegate. A fork has them at the front of its own transcript. Codex
// says of no child whether it is one.
func (t *turnReader) mixed() bool {
	return t.delegate && !t.own && (t.rollout || (t.forked && t.fromStart))
}

// begin drops what stands before a fork's own part.
func (t *turnReader) begin() {
	t.texts, t.answer, t.reported, t.unsplit, t.own = nil, 0, false, false, true
}

// result joins the texts by newlines and turns the index of the answer into
// its offset, which is 0 for a turn with no text on one of the two sides. It
// is empty for mixed texts.
func (t *turnReader) result() transcriptText {
	if t.mixed() {
		return transcriptText{}
	}
	out := transcriptText{text: strings.Join(t.texts, "\n"), task: t.task}
	if t.unsplit || t.answer == len(t.texts) {
		return out
	}
	for _, s := range t.texts[:t.answer] {
		out.answerAt += len(s) + 1
	}
	return out
}

// read takes one transcript line. Four records count, and a line that is
// none of them or does not parse is skipped:
//   - claude-jsonl:  {"type":"assistant","message":{"content":...}}
//   - codex rollout: {"type":"response_item","payload":{"type":"message",
//     "role":"assistant","phase":"commentary","content":[{"type":
//     "output_text","text":...}]}}, where the phase of the answer is
//     final_answer (~/.codex/sessions/**/rollout-*.jsonl; the vendor calls
//     the format unstable, hence a shape probe, never a strict schema)
//   - the start of a Codex turn, {"type":"event_msg","payload":{"type":
//     "task_started","turn_id":...}}
//   - a delegate's user record in claude-jsonl, {"type":"user","message":
//     {"content":...}}
func (t *turnReader) read(line []byte) {
	var rec struct {
		Type string `json:"type"`
		// Harness error banners ("API Error…") are assistant-typed records
		// but are the harness talking, not the model; never a reply.
		IsAPIError bool `json:"isApiErrorMessage"`
		// Raw, as the phase and the turn id are, so that a value of another
		// type costs no text.
		IsMeta  json.RawMessage `json:"isMeta"`
		Agent   json.RawMessage `json:"attributionAgent"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Phase   json.RawMessage `json:"phase"`
			TurnID  json.RawMessage `json:"turn_id"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	// Only a fork's transcript refers to a context it took over, and the
	// fork's own records name its type.
	if rec.Type == "fork-context-ref" || jsonString(rec.Agent) == forkType {
		t.forked = true
	}
	switch {
	case rec.Type == "assistant" && !rec.IsAPIError && len(rec.Message.Content) > 0:
		t.assistantText(rec.Message.Content)
	case rec.Type == "response_item" && rec.Payload.Type == "message" &&
		rec.Payload.Role == "assistant" && len(rec.Payload.Content) > 0:
		t.rollout = true
		t.assistantText(rec.Payload.Content)
		switch jsonString(rec.Payload.Phase) {
		case "final_answer":
		case "commentary":
			t.answer = len(t.texts)
		default:
			t.unsplit = true
		}
	case rec.Type == "response_item" && rec.Payload.Type == "message" && rec.Payload.Role == "user":
		t.asked = true
	case rec.Type == "event_msg" && rec.Payload.Type == "task_started" && t.turnID != "" &&
		!t.own && jsonString(rec.Payload.TurnID) == t.turnID:
		t.begin()
	case rec.Type == "user" && t.delegate:
		t.userRecord(rec.Message.Content, string(rec.IsMeta) == "true")
	}
}

// handbackTool is the Claude Code tool a delegate gives its report back
// with, as the string message of the call's input.
const handbackTool = "SubagentHandback"

// assistantText adds the texts of an assistant record's content, a plain
// string or a list of typed parts. A tool call puts the start of the answer
// behind itself. A delegate's report is a text at the place of its call, and
// the answer begins at the last one.
func (t *turnReader) assistantText(content json.RawMessage) {
	if s := jsonString(content); s != "" {
		t.texts = append(t.texts, s)
		return
	}
	var blocks []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    json.RawMessage `json:"id"`
		Name  json.RawMessage `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch {
		case (b.Type == "text" || b.Type == "output_text") && b.Text != "":
			t.texts = append(t.texts, b.Text)
		case b.Type == "tool_use":
			var in struct {
				Message json.RawMessage `json:"message"`
				Prompt  json.RawMessage `json:"prompt"`
			}
			if t.delegate && json.Unmarshal(b.Input, &in) == nil {
				if prompt := jsonString(in.Prompt); prompt != "" {
					if t.calls == nil {
						t.calls = map[string]string{}
					}
					t.calls[jsonString(b.ID)] = prompt
				}
				if report := jsonString(in.Message); report != "" && jsonString(b.Name) == handbackTool {
					t.answer, t.reported = len(t.texts), true
					t.texts = append(t.texts, report)
					continue
				}
			}
			if !t.reported {
				t.answer = len(t.texts)
			}
		}
	}
}

// userRecord takes the content of a user record in a delegate's transcript.
// The first string that the harness does not mark as its own is the
// delegate's task. A list that answers a tool call and holds a text that
// ends in that call's prompt is where a fork's own part begins, and the
// prompt is its task. Neither the record's ids nor its keys tell the two
// parts of a fork's transcript apart, because Claude Code writes the front
// under the fork's own id.
func (t *turnReader) userRecord(content json.RawMessage, meta bool) {
	if s := jsonString(content); s != "" {
		if t.fromStart && t.task == "" && !meta {
			t.task = s
		}
		return
	}
	var blocks []struct {
		Type string          `json:"type"`
		Text json.RawMessage `json:"text"`
		Call json.RawMessage `json:"tool_use_id"`
	}
	if len(t.calls) == 0 || json.Unmarshal(content, &blocks) != nil {
		return
	}
	task := ""
	for _, result := range blocks {
		if result.Type != "tool_result" {
			continue
		}
		// Of several calls that one record answers, the longest prompt is the
		// fork's, because a shorter one can be the end of it.
		prompt := t.calls[jsonString(result.Call)]
		for _, b := range blocks {
			if b.Type == "text" && len(prompt) > len(task) && strings.HasSuffix(jsonString(b.Text), prompt) {
				task = prompt
			}
		}
	}
	if task == "" {
		return
	}
	t.begin()
	if t.fromStart {
		t.task = task
	}
}

// jsonString is the string raw holds, "" for any other value.
func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}
