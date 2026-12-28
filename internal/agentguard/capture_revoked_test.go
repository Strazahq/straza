package agentguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// revokedRig plays the events of one window whose session the server revokes.
// Its delegate has a transcript of its own.
type revokedRig struct {
	*offsetRig
	delegate string
}

// play runs one step:
//   - "says X" and "delegate says X", an assistant line in the transcript of
//     the window or of its delegate, "task X", the delegate's first line, and
//     "half X", a line that the harness has not finished
//   - "prompt X", "stop", "stop with X" of a harness whose event carries the
//     reply, "delegate stop" and "delegate stop with X"
//   - "nameless delegate stop", which a harness fires for its own work, and
//     "stop of no transcript with X"
//   - "revoke", "start", which is a session start of the window again, "race",
//     a start between the refusal of an event and its text, and "recording
//     on" and "recording off"
//   - "full disk" and "disk free"
func (r *revokedRig) play(step string) {
	r.t.Helper()
	rest := func(prefix string) (string, bool) { return strings.CutPrefix(step, prefix) }
	fire := func(n Normalized) {
		r.t.Helper()
		n.HarnessName, n.SessionID = "claude-code", "w1"
		if dec := r.d.Decide(n); (dec.Effect == policy.EffectAllow) != (r.svc.refuse == "") {
			r.t.Fatalf("%q was decided as %+v", step, dec)
		}
	}
	ends := policy.Event{Kind: policy.EventSessionEnd}
	delegate := Normalized{Event: policy.Event{Kind: policy.EventSubagentStop}, TranscriptPath: r.transcript,
		AgentType: "general-purpose", AgentID: "a1", AgentTranscriptPath: r.delegate}
	if text, ok := rest("says "); ok {
		r.reply(text)
	} else if text, ok := rest("delegate says "); ok {
		appendTranscript(r.t, r.delegate, assistantLine(text))
	} else if text, ok := rest("task "); ok {
		appendTranscript(r.t, r.delegate, userRecord(r.t, text, nil)+"\n")
	} else if text, ok := rest("half "); ok {
		appendTranscript(r.t, r.transcript, strings.TrimSuffix(assistantLine(text), "\n"))
	} else if text, ok := rest("prompt "); ok {
		r.user()
		fire(Normalized{Event: policy.Event{Kind: policy.EventPromptSubmit}, TranscriptPath: r.transcript, Prompt: text})
	} else if text, ok := rest("stop with "); ok {
		fire(Normalized{Event: ends, TranscriptPath: r.transcript, Reply: text})
	} else if text, ok := rest("stop of no transcript with "); ok {
		fire(Normalized{Event: ends, Reply: text})
	} else if text, ok := rest("delegate stop with "); ok {
		delegate.AgentReply = text
		fire(delegate)
	} else {
		switch step {
		case "the end of the line":
			appendTranscript(r.t, r.transcript, "\n")
		case "stop":
			fire(Normalized{Event: ends, TranscriptPath: r.transcript})
		case "delegate stop":
			fire(delegate)
		case "nameless delegate stop":
			delegate.AgentType = ""
			fire(delegate)
		case "revoke":
			r.svc.refuse = "session revoked (kill-switch push from the server)."
		case "race":
			r.svc.takesText = true
		case "start":
			r.svc.refuse, r.svc.takesText = "", false
		case "recording on", "recording off":
			r.capture(step == "recording on")
		case "full disk", "disk free":
			r.renamesFail(step == "full disk")
		default:
			r.t.Fatalf("no step %q", step)
		}
	}
}

// TestReplyLostToARevoke pins the reply of a turn whose session is revoked
// before the turn ends. The hook gets the refusal for the end of that turn and
// hands the text to the service all the same, which refuses it and counts it.
// It does so once for a turn, whatever the harness fires after it, and the
// text stays in reach, so the next prompt that is allowed still records it.
// Text that no recording covers is neither counted nor sent.
func TestReplyLostToARevoke(t *testing.T) {
	rows := []struct {
		name     string
		steps    string // one step after another, split at " | "
		lost     []string
		recorded []string
	}{
		{"a reply", "prompt go | says part | revoke | says rest | stop", []string{"reply part\nrest"}, []string{"prompt go"}},
		{"the end of the session after the turn's", "prompt go | says done | revoke | stop | stop | stop", []string{"reply done"}, []string{"prompt go"}},
		{"a line that comes after the turn's end", "prompt go | says done | revoke | stop | says late | stop", []string{"reply done"}, []string{"prompt go"}},
		{"a line that is not whole at the turn's end", "prompt go | half done | revoke | stop | the end of the line | stop | stop", []string{"reply done"}, []string{"prompt go"}},
		{"no text", "prompt go | revoke | stop", nil, []string{"prompt go"}},
		{"a reply that is recorded", "prompt go | says done | stop | revoke | stop", nil, []string{"prompt go", "reply done"}},
		{"the next prompt after a new start", "prompt go | says done | revoke | stop | stop | start | prompt more | says more | stop | stop",
			[]string{"reply done"}, []string{"prompt go", "reply done", "prompt more", "reply more"}},
		{"the end of the turn after a new start", "prompt go | says done | revoke | stop | start | stop | stop", []string{"reply done"}, []string{"prompt go", "reply done"}},
		{"a second revoke", "prompt go | says one | revoke | stop | start | prompt more | says two | revoke | stop | stop",
			[]string{"reply one", "reply two"}, []string{"prompt go", "reply one", "prompt more"}},
		{"a prompt that is refused too", "prompt go | says done | revoke | stop | prompt more | stop", []string{"reply done"}, []string{"prompt go"}},
		{"a start between the refusal and the text", "prompt go | says done | revoke | race | stop | start | stop | prompt more", nil, []string{"prompt go", "reply done", "prompt more"}},
		{"the recording is off", "recording off | prompt go | says done | revoke | stop", nil, nil},
		{"the recording goes off after the revoke", "prompt go | says done | revoke | stop | start | recording off | prompt more | says off | stop | recording on | stop",
			[]string{"reply done"}, []string{"prompt go"}},
		{"a transcript that no prompt named", "says old | revoke | stop", nil, nil},
		{"a reply in the event", "prompt go | revoke | stop with done | stop", []string{"reply done"}, []string{"prompt go"}},
		{"a reply in the event and no transcript", "prompt go | revoke | stop of no transcript with done", nil, []string{"prompt go"}},
		{"an offset that cannot be saved", "prompt go | says done | revoke | full disk | stop | stop | disk free | stop | stop", []string{"reply done"}, []string{"prompt go"}},
		{"a delegate's task and reply", "prompt go | task look | delegate says found | revoke | delegate stop | delegate stop",
			[]string{"prompt look", "reply found"}, []string{"prompt go"}},
		{"a delegate's reply after its first stop", "prompt go | task look | delegate says one | delegate stop | delegate says two | revoke | delegate stop | delegate stop",
			[]string{"reply two"}, []string{"prompt go", "prompt look", "reply one"}},
		{"a delegate's stop that comes twice", "prompt go | task look | delegate says one | delegate stop | revoke | delegate stop with one", nil, []string{"prompt go", "prompt look", "reply one"}},
		{"a delegate's reply in the event", "prompt go | revoke | delegate stop with found | delegate stop with found", []string{"reply found"}, []string{"prompt go"}},
		{"a delegate that stops again after a new start", "prompt go | task look | delegate says found | revoke | delegate stop | start | delegate stop | delegate stop",
			[]string{"prompt look", "reply found"}, []string{"prompt go", "prompt look", "reply found"}},
		{"a delegate and its window", "prompt go | task look | delegate says found | says done | revoke | delegate stop | stop | stop",
			[]string{"prompt look", "reply found", "reply done"}, []string{"prompt go"}},
		{"a delegate while the recording is off", "recording off | prompt go | task look | delegate says found | revoke | delegate stop", nil, nil},
		{"a delegate that wrote before the recording", "recording off | prompt go | task look | delegate says old | revoke | delegate stop | start | recording on | delegate stop", nil, nil},
		{"a harness's own work", "prompt go | task look | delegate says ghost | revoke | nameless delegate stop", nil, []string{"prompt go"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := &revokedRig{offsetRig: newOffsetRig(t)}
			r.delegate = filepath.Join(filepath.Dir(r.transcript), "delegate.jsonl")
			r.capture(true)
			for step := range strings.SplitSeq(row.steps, " | ") {
				r.play(step)
			}
			texts := func(reqs []localapi.CaptureRequest) (out []string) {
				for _, c := range reqs {
					out = append(out, c.Kind+" "+c.Text)
				}
				return out
			}
			if got := texts(r.svc.lost); !slices.Equal(got, row.lost) {
				t.Errorf("the service counted %q, want %q", got, row.lost)
			}
			if got := texts(r.svc.captured()); !slices.Equal(got, row.recorded) {
				t.Errorf("the service recorded %q, want %q", got, row.recorded)
			}
		})
	}
}

// TestCountedOffsetReadsAsBefore pins the offset file of a counted turn for a
// client that knows no such mark: it reads the offset and the flag it read
// before, so an older client neither skips nor repeats a text.
func TestCountedOffsetReadsAsBefore(t *testing.T) {
	for _, content := range []string{"", "12", "12 capturing", "torn"} {
		store, path := captureFixture(t)
		file := watermarkPath(store, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		n, governed, ok := readWatermark(store, path)
		if counted(store, path) {
			t.Errorf("%q reads as counted", content)
		}
		if err := markCounted(store, path); err != nil || !counted(store, path) {
			t.Fatalf("%q was not marked: %v", content, err)
		}
		raw, _ := os.ReadFile(file) // #nosec G304 -- the test's own file
		old := strings.Fields(string(raw))
		if wantOld := strings.Fields(content); !slices.Equal(old[:len(old)-1], wantOld) {
			t.Errorf("%q became %q, want its fields and one more", content, raw)
		}
		if n2, governed2, ok2 := readWatermark(store, path); n2 != n || governed2 != governed || ok2 != ok {
			t.Errorf("%q reads as %d, %v, %v once it is marked, want %d, %v, %v", content, n2, governed2, ok2, n, governed, ok)
		}
		pruneWatermarks(store, time.Now().Add(watermarkMaxAge+time.Hour))
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("the removal by age left the file of %q", content)
		}
	}
}
