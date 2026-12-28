package agentguard

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// TestDelegateRecordingTurnedOn pins what a subagent's stop records around a
// change of the recording. While the main transcript's saved offset is from
// a time with the recording off, a delegate's transcript is sealed at its
// end and its stop records nothing, the payload included. What the delegate
// writes after that is recorded at its next stop.
func TestDelegateRecordingTurnedOn(t *testing.T) {
	type rig struct {
		*offsetRig
		harness, main string
		child         func(id string) string
	}
	prompt := func(r rig) {
		r.t.Helper()
		appendTranscript(r.t, r.main, userRecord(r.t, "go", nil)+"\n")
		r.d.Decide(Normalized{HarnessName: r.harness, SessionID: "w1", Event: policy.Event{Kind: policy.EventPromptSubmit}, TranscriptPath: r.main, Prompt: "go"})
	}
	// says appends what the child writes, in the shape of the harness.
	says := func(r rig, id, s string) {
		r.t.Helper()
		line := claude(r.t, text(s))
		if r.harness == "codex" {
			line = codex(r.t, "final_answer", s)
		}
		appendTranscript(r.t, r.child(id), line+"\n")
	}
	begins := func(r rig, id string) {
		r.t.Helper()
		line := userRecord(r.t, "TASK "+id, nil)
		if r.harness == "codex" {
			line = codexEvent(r.t, "task_started", block{"turn_id": "turn-" + id})
		}
		appendTranscript(r.t, r.child(id), line+"\n")
	}
	stop := func(r rig, id string) {
		r.t.Helper()
		r.d.Decide(Normalized{HarnessName: r.harness, SessionID: "w1", Event: policy.Event{Kind: policy.EventSubagentStop}, TranscriptPath: r.main,
			AgentType: "researcher", AgentID: id, AgentTurnID: map[string]string{"codex": "turn-" + id}[r.harness], AgentTranscriptPath: r.child(id), AgentReply: "PAYLOAD"})
	}
	end := func(r rig) {
		r.t.Helper()
		appendTranscript(r.t, r.main, claude(r.t, text("main answer"))+"\n")
		r.d.Decide(Normalized{HarnessName: r.harness, SessionID: "w1", Event: policy.Event{Kind: policy.EventSessionEnd}, TranscriptPath: r.main})
	}
	tests := []struct {
		name, harness string
		steps         func(r rig)
		want          []string // what the children's stops record
	}{
		{name: "on from the start", steps: func(r rig) {
			r.capture(true)
			prompt(r)
			begins(r, "a")
			says(r, "a", "note")
			stop(r, "a")
		}, want: []string{"a prompt: TASK a", "a reply: note"}},
		{name: "turned on while the subagent runs, and stopped twice with new text between", steps: func(r rig) {
			prompt(r)
			begins(r, "a")
			says(r, "a", "OFF")
			r.capture(true)
			says(r, "a", "ON")
			stop(r, "a")
			says(r, "a", "new")
			stop(r, "a")
		}, want: []string{"a reply: new"}},
		{name: "turned off while the subagent runs, and on again", steps: func(r rig) {
			r.capture(true)
			prompt(r)
			begins(r, "a")
			says(r, "a", "first")
			r.capture(false)
			prompt(r)
			says(r, "a", "OFF")
			r.capture(true)
			stop(r, "a")
			says(r, "a", "new")
			stop(r, "a")
		}, want: []string{"a reply: new"}},
		{name: "stopped with the recording off, and it runs on before it is on", steps: func(r rig) {
			prompt(r)
			begins(r, "a")
			stop(r, "a")
			says(r, "a", "OFF")
			r.capture(true)
			stop(r, "a")
			says(r, "a", "new")
			stop(r, "a")
		}, want: []string{"a reply: new"}},
		{name: "a background subagent that stops after the main agent", steps: func(r rig) {
			r.capture(true)
			prompt(r)
			begins(r, "a")
			says(r, "a", "note")
			end(r)
			says(r, "a", "late")
			stop(r, "a")
		}, want: []string{"a prompt: TASK a", "a reply: note\nlate"}},
		{name: "a subagent that a subagent started", steps: func(r rig) {
			r.capture(true)
			prompt(r)
			begins(r, "a")
			begins(r, "b")
			says(r, "b", "inner")
			stop(r, "b")
			says(r, "a", "outer")
			stop(r, "a")
		}, want: []string{"b prompt: TASK b", "b reply: inner", "a prompt: TASK a", "a reply: outer"}},
		{name: "a subagent that a subagent started, turned on while both run", steps: func(r rig) {
			prompt(r)
			begins(r, "a")
			begins(r, "b")
			says(r, "b", "OFF")
			r.capture(true)
			stop(r, "b")
			stop(r, "a")
			says(r, "a", "new")
			stop(r, "a")
		}, want: []string{"a reply: new"}},
		{name: "a subagent without a transcript, turned on while it runs", steps: func(r rig) {
			prompt(r)
			r.capture(true)
			stop(r, "a")
		}},
		{name: "codex, on from the start", harness: "codex", steps: func(r rig) {
			r.capture(true)
			prompt(r)
			begins(r, "a")
			says(r, "a", "note")
			stop(r, "a")
		}, want: []string{"a reply: note"}},
		{name: "codex, turned on while the child runs", harness: "codex", steps: func(r rig) {
			prompt(r)
			begins(r, "a")
			says(r, "a", "OFF")
			r.capture(true)
			stop(r, "a")
			says(r, "a", "new")
			stop(r, "a")
		}, want: []string{"a reply: new"}},
		{name: "codex, turned on after the child's own prompt", harness: "codex", steps: func(r rig) {
			prompt(r)
			begins(r, "a")
			r.d.Decide(Normalized{HarnessName: "codex", SessionID: "w1", Event: policy.Event{Kind: policy.EventPromptSubmit}, TranscriptPath: r.child("a"),
				Prompt: "OFF", AgentType: "researcher", AgentID: "a"})
			says(r, "a", "OFF")
			r.capture(true)
			stop(r, "a")
			says(r, "a", "new")
			stop(r, "a")
		}, want: []string{"a reply: new"}},
		{name: "no saved offset for the main transcript", steps: func(r rig) {
			r.capture(true)
			begins(r, "a")
			says(r, "a", "note")
			stop(r, "a")
		}, want: []string{"a prompt: TASK a", "a reply: note"}},
		{name: "a stop that names no main transcript", steps: func(r rig) {
			prompt(r)
			r.main = ""
			r.capture(true)
			begins(r, "a")
			says(r, "a", "note")
			stop(r, "a")
		}, want: []string{"a prompt: TASK a", "a reply: note"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			r := rig{offsetRig: newOffsetRig(t), harness: "claude-code", main: filepath.Join(dir, "main.jsonl"),
				child: func(id string) string { return filepath.Join(dir, "agent-"+id+".jsonl") }}
			if tc.harness != "" {
				r.harness = tc.harness
			}
			tc.steps(r)
			var got []string
			for _, c := range r.svc.captured() {
				if c.AgentID != "" {
					got = append(got, c.AgentID+" "+c.Kind+": "+c.Text)
				}
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("captures = %q, want %q", got, tc.want)
			}
		})
	}
}
