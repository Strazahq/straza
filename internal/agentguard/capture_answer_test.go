package agentguard

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// block is one part of a transcript record.
type block = map[string]any

func text(s string) block { return block{"type": "text", "text": s} }

func toolUse(name, input any) block {
	return block{"type": "tool_use", "id": "toolu_01", "name": name, "input": input}
}

func bash() block { return toolUse("Bash", block{"command": "ls"}) }

func handback(message any) block { return toolUse("SubagentHandback", block{"message": message}) }

// claude is one assistant record of a Claude Code transcript.
func claude(t *testing.T, content ...block) string {
	return jsonText(t, block{"type": "assistant", "message": block{"role": "assistant", "content": content}})
}

// userRecord is one user record of a Claude Code transcript, with the keys
// of more beside its message.
func userRecord(t *testing.T, content any, more block) string {
	rec := block{"type": "user", "message": block{"role": "user", "content": content}}
	for k, v := range more {
		rec[k] = v
	}
	return jsonText(t, rec)
}

// codex is one assistant message of a Codex rollout, without the phase key
// when phase is "none".
func codex(t *testing.T, phase any, texts ...string) string {
	parts := []block{}
	for _, s := range texts {
		parts = append(parts, block{"type": "output_text", "text": s})
	}
	payload := block{"type": "message", "role": "assistant", "content": parts, "phase": phase}
	if phase == "none" {
		delete(payload, "phase")
	}
	return jsonText(t, block{"type": "response_item", "payload": payload})
}

func codexCall(t *testing.T) string {
	return jsonText(t, block{"type": "response_item", "payload": block{"type": "function_call", "name": "shell"}})
}

// TestTranscriptAnswer pins what one read of a transcript answers: the texts
// in order, joined by one newline as before, and the offset in them at which
// the turn's answer begins, 0 when the text is not split.
func TestTranscriptAnswer(t *testing.T) {
	banner := jsonText(t, block{"type": "assistant", "isApiErrorMessage": true, "message": block{"content": []block{text("API Error")}}})
	tests := []struct {
		name     string
		delegate bool
		lines    []string
		want     string
		answer   string // the text from answerAt on, "" when it is not split
	}{
		// Claude Code, a main transcript.
		{name: "a note, a call and the answer", lines: []string{claude(t, text("note")), claude(t, bash()), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "notes between calls and an answer of two texts",
			lines: []string{claude(t, text("one")), claude(t, bash()), claude(t, text("two")), claude(t, bash()), claude(t, text("three")), claude(t, text("four"))},
			want:  "one\ntwo\nthree\nfour", answer: "three\nfour"},
		{name: "a call between two texts of one record", lines: []string{claude(t, text("note"), bash(), text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "two calls in one record", lines: []string{claude(t, text("note"), bash(), bash()), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "a call's answer is no text", lines: []string{claude(t, text("note")), claude(t, bash()),
			userRecord(t, []block{{"type": "tool_result", "content": "file.go"}}, nil), claude(t, text("answer"))}, want: "note\nanswer", answer: "answer"},
		{name: "no tool call", lines: []string{claude(t, text("one")), claude(t, text("two"))}, want: "one\ntwo"},
		{name: "a tool call last", lines: []string{claude(t, text("one")), claude(t, text("two")), claude(t, bash())}, want: "one\ntwo"},
		{name: "a tool call first", lines: []string{claude(t, bash()), claude(t, text("answer"))}, want: "answer"},
		{name: "only tool calls", lines: []string{claude(t, bash()), claude(t, bash())}, want: ""},
		{name: "an empty text after the last call", lines: []string{claude(t, text("note")), claude(t, bash()), claude(t, text(""))}, want: "note"},
		{name: "an error banner after the last call", lines: []string{claude(t, text("note")), claude(t, bash()), banner}, want: "note"},
		{name: "thinking after the last call", lines: []string{claude(t, text("note")), claude(t, bash()),
			claude(t, block{"type": "thinking", "thinking": "hm"}, text("answer"))}, want: "note\nanswer", answer: "answer"},
		{name: "content that is one string", lines: []string{jsonText(t, block{"type": "assistant", "message": block{"content": "note"}}),
			claude(t, bash()), jsonText(t, block{"type": "assistant", "message": block{"content": "answer"}})}, want: "note\nanswer", answer: "answer"},
		{name: "a line that is no JSON", lines: []string{claude(t, text("note")), "not json", claude(t, bash()), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "text that is not ASCII", lines: []string{claude(t, text("žluťoučký kôň 🐎")), claude(t, bash()), claude(t, text("ďakujem 🙏"))},
			want: "žluťoučký kôň 🐎\nďakujem 🙏", answer: "ďakujem 🙏"},
		{name: "half a surrogate pair in the notes", lines: []string{`{"type":"assistant","message":{"content":[{"type":"text","text":"note \ud83d"}]}}`,
			claude(t, bash()), claude(t, text("answer"))}, want: "note \ufffd\nanswer", answer: "answer"},
		{name: "a call whose name is no string", lines: []string{claude(t, text("note"), toolUse(5, block{})), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "a handback in a main transcript is a call and no text", lines: []string{claude(t, text("note")), claude(t, handback("report")), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "a handback alone in a main transcript", lines: []string{claude(t, handback("report"))}, want: ""},

		// Codex.
		{name: "codex: commentary, then the answer", lines: []string{codex(t, "commentary", "note"), codexCall(t), codex(t, "final_answer", "answer")},
			want: "note\nanswer", answer: "answer"},
		{name: "codex: an answer of two messages", lines: []string{codex(t, "commentary", "note"), codex(t, "final_answer", "one", "two"), codexCall(t), codex(t, "final_answer", "three")},
			want: "note\none\ntwo\nthree", answer: "one\ntwo\nthree"},
		{name: "codex: two runs of final_answer", lines: []string{codex(t, "final_answer", "one"), codex(t, "commentary", "note"), codex(t, "final_answer", "two")},
			want: "one\nnote\ntwo", answer: "two"},
		{name: "codex: only the answer", lines: []string{codexCall(t), codex(t, "final_answer", "answer")}, want: "answer"},
		{name: "codex: commentary last", lines: []string{codex(t, "final_answer", "one"), codex(t, "commentary", "note")}, want: "one\nnote"},
		{name: "codex: no phase, as from an older Codex", lines: []string{codex(t, "none", "note"), codexCall(t), codex(t, "none", "answer")}, want: "note\nanswer"},
		{name: "codex: a message without a phase first", lines: []string{codex(t, "none", "one"), codex(t, "commentary", "note"), codex(t, "final_answer", "answer")},
			want: "one\nnote\nanswer"},
		{name: "codex: a message without a phase last", lines: []string{codex(t, "commentary", "note"), codex(t, "final_answer", "answer"), codex(t, "none", "one")},
			want: "note\nanswer\none"},
		{name: "codex: a phase that is null", lines: []string{codex(t, "commentary", "note"), codex(t, nil, "one"), codex(t, "final_answer", "answer")}, want: "note\none\nanswer"},
		{name: "codex: a phase that is no string", lines: []string{codex(t, 7, "note"), codex(t, "final_answer", "answer")}, want: "note\nanswer"},
		{name: "codex: a phase Straza does not know", lines: []string{codex(t, "plan", "note"), codex(t, "final_answer", "answer")}, want: "note\nanswer"},

		// A delegate's own transcript.
		{name: "delegate: no handback", delegate: true, lines: []string{claude(t, text("note")), claude(t, bash()), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "delegate: a handback with no text", delegate: true, lines: []string{claude(t, bash()), claude(t, handback("report"))}, want: "report"},
		{name: "delegate: a handback with text before", delegate: true, lines: []string{claude(t, text("note")), claude(t, bash()), claude(t, handback("report"))},
			want: "note\nreport", answer: "report"},
		{name: "delegate: a handback with text after", delegate: true, lines: []string{claude(t, handback("report")), claude(t, text("done"))}, want: "report\ndone"},
		{name: "delegate: a handback with text before and after", delegate: true,
			lines: []string{claude(t, text("note")), claude(t, handback("report"), text("done"))}, want: "note\nreport\ndone", answer: "report\ndone"},
		{name: "delegate: two handbacks", delegate: true,
			lines: []string{claude(t, text("note")), claude(t, handback("draft")), claude(t, text("more")), claude(t, handback("report"))},
			want:  "note\ndraft\nmore\nreport", answer: "report"},
		{name: "delegate: two handbacks and no text", delegate: true, lines: []string{claude(t, handback("draft")), claude(t, handback("report"))},
			want: "draft\nreport", answer: "report"},
		{name: "delegate: a call after the handback", delegate: true,
			lines: []string{claude(t, text("note")), claude(t, handback("report")), claude(t, bash()), claude(t, text("done"))}, want: "note\nreport\ndone", answer: "report\ndone"},
		{name: "delegate: a message that is no string", delegate: true,
			lines: []string{claude(t, text("note")), claude(t, handback(block{"text": "report"})), claude(t, text("answer"))}, want: "note\nanswer", answer: "answer"},
		{name: "delegate: a message that is null", delegate: true, lines: []string{claude(t, text("note")), claude(t, handback(nil))}, want: "note"},
		{name: "delegate: an empty message", delegate: true, lines: []string{claude(t, text("note")), claude(t, handback("")), claude(t, text("answer"))},
			want: "note\nanswer", answer: "answer"},
		{name: "delegate: a handback whose input is a list", delegate: true,
			lines: []string{claude(t, text("note"), toolUse("SubagentHandback", []string{"report"})), claude(t, text("answer"))}, want: "note\nanswer", answer: "answer"},
		{name: "delegate: another tool with a message", delegate: true, lines: []string{claude(t, text("note")), claude(t, toolUse("SendMessage", block{"message": "hello"}))}, want: "note"},
		{name: "delegate: a report that is not ASCII", delegate: true, lines: []string{claude(t, text("čítam súbor")), claude(t, handback("Hotovo ✅"))},
			want: "čítam súbor\nHotovo ✅", answer: "Hotovo ✅"},
		{name: "delegate: a Codex rollout without the start of its turn", delegate: true, lines: []string{codex(t, "commentary", "note"), codex(t, "final_answer", "answer")}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, path := captureFixture(t)
			appendTranscript(t, path, strings.Join(tc.lines, "\n")+"\n")
			got, _, err := takeDelta(store, path, turnReader{delegate: tc.delegate})
			if err != nil || got.text != tc.want {
				t.Fatalf("read = %q and %v, want %q", got.text, err, tc.want)
			}
			at := 0
			if tc.answer != "" {
				at = len(tc.want) - len(tc.answer)
			}
			if got.answerAt != at {
				t.Fatalf("answerAt = %d, want %d, where %q begins", got.answerAt, at, tc.answer)
			}
		})
	}
}

// TestTranscriptAnswerIsOfTheRead pins that the offset counts in the text of
// its own read and not in the transcript.
func TestTranscriptAnswerIsOfTheRead(t *testing.T) {
	store, path := captureFixture(t)
	for i, notes := range []string{"first note", "ž"} {
		appendTranscript(t, path, claude(t, text(notes))+"\n"+claude(t, bash())+"\n"+claude(t, text("answer"))+"\n")
		got, _, err := takeDelta(store, path, turnReader{})
		if err != nil || got.text != notes+"\nanswer" || got.answerAt != len(notes)+1 {
			t.Errorf("read %d = %+v and %v, want the answer after %q", i+1, got, err, notes)
		}
	}
}

// TestAnswerPerHarness drives each harness's own payloads through its
// adapter and pins the reply and the offset the service gets: split for
// Claude Code and Codex, whole for a reply that comes in the payload.
func TestAnswerPerHarness(t *testing.T) {
	adapters, err := LoadAdapters()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, harness string
		prompt, end   block
		lines         []string
		want          localapi.CaptureRequest
	}{
		{name: "claude-code", harness: "claude-code",
			prompt: block{"hook_event_name": "UserPromptSubmit", "prompt": "go"}, end: block{"hook_event_name": "Stop"},
			lines: []string{claude(t, text("note")), claude(t, bash()), claude(t, text("answer"))},
			want:  localapi.CaptureRequest{Text: "note\nanswer", AnswerAt: 5}},
		{name: "codex", harness: "codex",
			prompt: block{"hook_event_name": "UserPromptSubmit", "prompt": "go"}, end: block{"hook_event_name": "Stop", "last_assistant_message": "answer"},
			lines: []string{codex(t, "commentary", "note"), codex(t, "final_answer", "answer")},
			want:  localapi.CaptureRequest{Text: "note\nanswer", AnswerAt: 5}},
		{name: "gemini", harness: "gemini",
			prompt: block{"hook_event_name": "BeforeAgent", "prompt": "go"}, end: block{"hook_event_name": "AfterAgent", "prompt_response": "note\nanswer"},
			lines: []string{geminiSessionStateLines[4].line}, want: localapi.CaptureRequest{Text: "note\nanswer"}},
		{name: "python-sdk", harness: "python-sdk",
			prompt: block{"hook_event_name": "UserPromptSubmit", "prompt": "go"}, end: block{"hook_event_name": "SessionEnd", "prompt_response": "note\nanswer"},
			want: localapi.CaptureRequest{Text: "note\nanswer"}},
		{name: "a delegate of claude-code", harness: "claude-code",
			end:   block{"hook_event_name": "SubagentStop", "agent_id": "a1", "agent_type": "researcher", "last_assistant_message": "note"},
			lines: []string{claude(t, text("note")), claude(t, handback("report"))},
			want:  localapi.CaptureRequest{Text: "note\nreport", AnswerAt: 5, AgentType: "researcher", AgentID: "a1"}},
		{name: "a delegate whose reply is in the payload", harness: "codex",
			end:  block{"hook_event_name": "SubagentStop", "agent_id": "a1", "agent_type": "researcher", "last_assistant_message": "note\nanswer"},
			want: localapi.CaptureRequest{Text: "note\nanswer", AgentType: "researcher", AgentID: "a1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := newFakeService(t)
			svc.capture = policy.CaptureDirective{Conversations: true}
			d := serviceDecider{store: svc.store(t), svc: NewServiceClient()}
			path := filepath.Join(t.TempDir(), "t.jsonl")
			fire := func(payload block) {
				t.Helper()
				payload["session_id"] = "w1"
				if len(tc.lines) > 0 {
					payload["transcript_path"], payload["agent_transcript_path"] = path, path
				}
				n, err := Normalize(adapters[tc.harness], payload)
				if err != nil {
					t.Fatal(err)
				}
				d.Decide(n)
			}
			wants := 1
			if tc.prompt != nil {
				fire(tc.prompt)
				wants = 2
			}
			if len(tc.lines) > 0 {
				appendTranscript(t, path, strings.Join(tc.lines, "\n")+"\n")
			}
			fire(tc.end)
			tc.want.Harness, tc.want.Kind = localapi.Harness{Name: tc.harness, Session: "w1"}, localapi.CaptureReply
			got := svc.captured()
			if len(got) != wants || got[wants-1] != tc.want {
				t.Fatalf("captures = %+v, want %d and the last %+v", got, wants, tc.want)
			}
		})
	}
}

// TestLateReplyKeepsItsAnswer pins that the reply a prompt recovers from a
// turn whose session.end never fired is split as one session.end reads.
func TestLateReplyKeepsItsAnswer(t *testing.T) {
	r := newOffsetRig(t)
	r.capture(true)
	r.prompt("go")
	appendTranscript(t, r.transcript, claude(t, text("note"), bash())+"\n"+claude(t, text("answer"))+"\n")
	r.prompt("next")
	got := r.svc.captured()
	if len(got) != 3 || got[1].Text != "note\nanswer" || got[1].AnswerAt != 5 || got[0].AnswerAt != 0 || got[2].AnswerAt != 0 {
		t.Fatalf("captures = %+v, want the late reply between the prompts with its answer at 5", got)
	}
}

// TestDelegateTask pins the instruction a delegate got, read from its own
// transcript at its first stop and handed over as a prompt of that delegate
// before its reply. Only the first user record with a string content that
// the harness does not mark as its own is one.
func TestDelegateTask(t *testing.T) {
	reply := claude(t, text("found it"))
	attachment := jsonText(t, block{"type": "attachment", "attachment": block{"type": "file"}})
	long := strings.Repeat("ž", 40<<10)
	const task = "prompt: find it"
	tests := []struct {
		name  string
		lines []string
		want  []string // what the first stop hands over
	}{
		{name: "on line 1", lines: []string{userRecord(t, "find it", nil), reply}, want: []string{task, "reply: found it"}},
		{name: "on line 3", lines: []string{attachment, attachment, userRecord(t, "find it", nil), reply}, want: []string{task, "reply: found it"}},
		{name: "on line 4", lines: []string{attachment, attachment, attachment, userRecord(t, "find it", nil), reply}, want: []string{task, "reply: found it"}},
		{name: "after a meta record", lines: []string{userRecord(t, "Caveat: read this", block{"isMeta": true}), userRecord(t, "find it", block{"isMeta": false}), reply},
			want: []string{task, "reply: found it"}},
		{name: "with an isMeta that is no boolean", lines: []string{userRecord(t, "find it", block{"isMeta": "true"}), reply}, want: []string{task, "reply: found it"}},
		{name: "after a record of more than 8 MiB", lines: []string{jsonText(t, block{"type": "attachment", "text": strings.Repeat("x", maxTranscriptLine)}), userRecord(t, "find it", nil), reply},
			want: []string{task, "reply: found it"}},
		{name: "after a user record with a list", lines: []string{userRecord(t, []block{text("listed")}, nil), userRecord(t, "find it", nil), reply}, want: []string{task, "reply: found it"}},
		{name: "only the first of two", lines: []string{userRecord(t, "find it", nil), reply, userRecord(t, "and that", nil)}, want: []string{task, "reply: found it"}},
		{name: "longer than the service keeps", lines: []string{userRecord(t, long, nil), reply}, want: []string{"prompt: " + long, "reply: found it"}},
		{name: "with no reply in the transcript", lines: []string{userRecord(t, "find it", nil)}, want: []string{task, "reply: from the payload"}},
		{name: "with a report", lines: []string{userRecord(t, "find it", nil), claude(t, handback("found it"))}, want: []string{task, "reply: found it"}},
		{name: "missing", lines: []string{attachment, reply}, want: []string{"reply: found it"}},
		{name: "empty", lines: []string{userRecord(t, "", nil), reply}, want: []string{"reply: found it"}},
		{name: "only a list", lines: []string{userRecord(t, []block{text("listed")}, nil), reply}, want: []string{"reply: found it"}},
		{name: "only a meta record", lines: []string{userRecord(t, "Caveat", block{"isMeta": true}), reply}, want: []string{"reply: found it"}},
		{name: "in a Codex rollout", lines: []string{jsonText(t, block{"type": "response_item", "payload": block{"type": "message", "role": "user",
			"content": []block{{"type": "input_text", "text": "find it"}}}}), codex(t, "final_answer", "found it")}, want: []string{"reply: from the payload"}},
	}
	stop := func(r *offsetRig) {
		r.t.Helper()
		r.decide(Normalized{Event: policy.Event{Kind: policy.EventSubagentStop}, AgentType: "researcher", AgentID: "a1",
			AgentTranscriptPath: r.transcript, AgentReply: "from the payload"})
	}
	handed := func(t *testing.T, r *offsetRig) []string {
		t.Helper()
		var got []string
		for _, c := range r.svc.captured() {
			if c.AgentType != "researcher" || c.AgentID != "a1" || (c.Kind == localapi.CapturePrompt && c.AnswerAt != 0) {
				t.Errorf("capture = %.200q, want it tagged with the delegate, and no answer in a prompt", jsonText(t, c))
			}
			got = append(got, c.Kind+": "+c.Text)
		}
		return got
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newOffsetRig(t)
			r.capture(true)
			appendTranscript(t, r.transcript, strings.Join(tc.lines, "\n")+"\n")
			stop(r)
			if got := handed(t, r); strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("captures = %.200q, want %.200q", got, tc.want)
			}
			// A second stop after more work sends its reply and no task again,
			// also when another message reached the delegate.
			appendTranscript(t, r.transcript, userRecord(t, "one more", nil)+"\n"+claude(t, text("and more"))+"\n")
			stop(r)
			if got, want := handed(t, r), append(tc.want, "reply: and more"); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("captures after the second stop = %.200q, want %.200q", got, want)
			}
		})
	}
}

// TestDelegateTaskIsNotSent pins the events that hand over no task: a stop
// with recording off, and the first one after it is turned on, a delegate
// without a type, and the main transcript, whose first user record the
// person's own prompt already recorded.
func TestDelegateTaskIsNotSent(t *testing.T) {
	turn := userRecord(t, "find it", nil) + "\n" + claude(t, text("found it")) + "\n"
	tests := []struct {
		name  string
		steps func(r *offsetRig)
		want  []string
	}{
		{name: "recording off", steps: func(r *offsetRig) {
			appendTranscript(r.t, r.transcript, turn)
			r.stop()
		}},
		{name: "recording on after a stop with it off", steps: func(r *offsetRig) {
			appendTranscript(r.t, r.transcript, turn)
			r.stop()
			r.capture(true)
			r.reply("and more")
			r.stop()
		}, want: []string{"reply: and more"}},
		{name: "a delegate without a type", steps: func(r *offsetRig) {
			r.capture(true)
			appendTranscript(r.t, r.transcript, turn)
			r.decide(Normalized{Event: policy.Event{Kind: policy.EventSubagentStop}, AgentID: "a1", AgentTranscriptPath: r.transcript})
		}},
		{name: "a delegate whose transcript is missing", steps: func(r *offsetRig) {
			r.capture(true)
			r.stop()
		}},
		{name: "a delegate whose transcript is a folder", steps: func(r *offsetRig) {
			r.capture(true)
			r.transcript = filepath.Dir(r.transcript)
			r.stop()
		}},
		{name: "the main transcript read from its first byte", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("find it")
			appendTranscript(r.t, r.transcript, turn)
			r.end()
		}, want: []string{"prompt: find it", "reply: found it"}},
		{name: "a main transcript a prompt recovers", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("find it")
			appendTranscript(r.t, r.transcript, turn)
			r.prompt("next")
		}, want: []string{"prompt: find it", "reply: found it", "prompt: next"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newOffsetRig(t)
			tc.steps(r)
			var got []string
			for _, c := range r.svc.captured() {
				got = append(got, c.Kind+": "+c.Text)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("captures = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStopSentTwice pins how many replies a stop leaves that the harness
// fires twice, as Codex 0.179.0 did with a parent's Stop. The saved offset
// tells a delegate's second stop and a second read of a main transcript
// apart, also when lines without text arrived between the two. A reply that comes in the payload alone has no offset to tell by,
// and neither has a delegate without a transcript, so those are recorded
// once for each stop.
func TestStopSentTwice(t *testing.T) {
	adapters, err := LoadAdapters()
	if err != nil {
		t.Fatal(err)
	}
	task, note := userRecord(t, "find it", nil), claude(t, text("note"))
	child := block{"hook_event_name": "SubagentStop", "agent_id": "a1", "agent_type": "researcher", "last_assistant_message": "last"}
	attachment := jsonText(t, block{"type": "attachment", "attachment": block{"type": "file"}})
	result := userRecord(t, []block{{"type": "tool_result", "tool_use_id": "toolu_01", "content": "ok"}}, nil)
	report := task + "\n" + note + "\n" + claude(t, handback("report")) + "\n"
	tests := []struct {
		name, harness string
		prompt        block  // fired before the transcript is written, when set
		transcript    string // what the harness wrote before the first stop
		between       string // what it wrote between the two
		noFile        bool   // the payload names no file that exists
		stop          block
		want          []string
	}{
		{name: "a delegate with a task and a report", harness: "claude-code", transcript: task + "\n" + note + "\n" + claude(t, handback("report")) + "\n",
			stop: child, want: []string{"prompt: find it", "reply: note\nreport"}},
		{name: "a delegate with no text", harness: "claude-code", transcript: task + "\n" + claude(t, bash()) + "\n",
			stop: child, want: []string{"prompt: find it", "reply: last"}},
		{name: "a delegate, with an attachment between", harness: "claude-code", transcript: report, between: attachment + "\n",
			stop: child, want: []string{"prompt: find it", "reply: note\nreport"}},
		{name: "a delegate, with a tool result between", harness: "claude-code", transcript: report, between: result + "\n",
			stop: child, want: []string{"prompt: find it", "reply: note\nreport"}},
		{name: "a delegate, with a call and its result between", harness: "claude-code", transcript: report, between: claude(t, bash()) + "\n" + result + "\n",
			stop: child, want: []string{"prompt: find it", "reply: note\nreport"}},
		{name: "a delegate, with new text between", harness: "claude-code", transcript: report, between: attachment + "\n" + claude(t, text("more")) + "\n",
			stop: child, want: []string{"prompt: find it", "reply: note\nreport", "reply: more"}},
		{name: "a delegate with no text, with an attachment between", harness: "claude-code", transcript: task + "\n" + claude(t, bash()) + "\n", between: attachment + "\n",
			stop: child, want: []string{"prompt: find it", "reply: last"}},
		{name: "a delegate whose first whole line comes between", harness: "claude-code", between: attachment + "\n", stop: child, want: []string{"reply: last", "reply: last"}},
		{name: "a delegate whose last line is half written", harness: "claude-code", transcript: task + "\n" + note + "\n" + `{"type":"assist`,
			stop: child, want: []string{"prompt: find it", "reply: note"}},
		{name: "a delegate without a transcript", harness: "claude-code", noFile: true, stop: child, want: []string{"reply: last", "reply: last"}},
		{name: "a delegate whose transcript is empty", harness: "claude-code", stop: child, want: []string{"reply: last", "reply: last"}},
		{name: "a delegate whose transcript has no whole line yet", harness: "claude-code", transcript: `{"type":"assist`,
			stop: child, want: []string{"reply: last", "reply: last"}},
		{name: "a main Codex turn", harness: "codex", prompt: block{"hook_event_name": "UserPromptSubmit", "prompt": "go", "turn_id": "turn-1"},
			transcript: codex(t, "commentary", "note") + "\n" + codex(t, "final_answer", "last") + "\n",
			stop:       block{"hook_event_name": "Stop", "turn_id": "turn-1", "last_assistant_message": "last"}, want: []string{"prompt: go", "reply: note\nlast"}},
		{name: "a main Claude Code turn", harness: "claude-code", prompt: block{"hook_event_name": "UserPromptSubmit", "prompt": "go"},
			transcript: note + "\n", stop: block{"hook_event_name": "Stop"}, want: []string{"prompt: go", "reply: note"}},
		{name: "a gemini turn", harness: "gemini", prompt: block{"hook_event_name": "BeforeAgent", "prompt": "go"},
			transcript: geminiSessionStateLines[4].line + "\n", stop: block{"hook_event_name": "AfterAgent", "prompt_response": "last"},
			want: []string{"prompt: go", "reply: last", "reply: last"}},
		{name: "a turn of the Python SDK", harness: "python-sdk", noFile: true, stop: block{"hook_event_name": "SessionEnd", "prompt_response": "last"},
			want: []string{"reply: last", "reply: last"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := newFakeService(t)
			svc.capture = policy.CaptureDirective{Conversations: true}
			d := serviceDecider{store: svc.store(t), svc: NewServiceClient()}
			path := filepath.Join(t.TempDir(), "t.jsonl")
			fire := func(payload block) {
				t.Helper()
				payload["session_id"] = "w1"
				if payload["agent_id"] != nil {
					payload["agent_transcript_path"] = path
				} else if tc.harness != "python-sdk" {
					payload["transcript_path"] = path
				}
				n, err := Normalize(adapters[tc.harness], payload)
				if err != nil {
					t.Fatal(err)
				}
				d.Decide(n)
			}
			if tc.prompt != nil {
				fire(tc.prompt)
			}
			if !tc.noFile {
				appendTranscript(t, path, tc.transcript)
			}
			fire(tc.stop)
			if tc.between != "" {
				appendTranscript(t, path, tc.between)
			}
			fire(tc.stop)
			var got []string
			for _, c := range svc.captured() {
				got = append(got, c.Kind+": "+c.Text)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("captures = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestDelegateStopAfterRecordingWasOff pins that a stop that finds no text
// since the offset saved while the recording was off records nothing, also
// not the last message of the payload, which was written then.
func TestDelegateStopAfterRecordingWasOff(t *testing.T) {
	r := newOffsetRig(t)
	stop := Normalized{Event: policy.Event{Kind: policy.EventSubagentStop}, AgentType: "researcher", AgentID: "a1",
		AgentTranscriptPath: r.transcript, AgentReply: "found it"}
	appendTranscript(t, r.transcript, userRecord(t, "find it", nil)+"\n"+claude(t, text("found it"))+"\n")
	r.decide(stop)
	r.capture(true)
	r.decide(stop)
	appendTranscript(t, r.transcript, jsonText(t, block{"type": "attachment"})+"\n")
	r.decide(stop)
	if got := r.svc.captured(); len(got) != 0 {
		t.Errorf("captures = %+v, want none", got)
	}
}
