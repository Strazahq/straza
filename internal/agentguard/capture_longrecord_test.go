package agentguard

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// longLine is an assistant record of n bytes, its newline not counted.
func longLine(n int) string {
	empty := len(assistantLine("")) - 1
	return assistantLine(strings.Repeat("x", n-empty))
}

// TestTranscriptDeltaSkipsLongRecord pins that a transcript record of more
// than 8 MiB costs that record alone: the records around it are read, the
// offset moves past it, and the client error log gets one entry for each
// read that skipped any. A record of exactly 8 MiB is read. A long record
// whose newline is not written yet is left for the next read, which skips it.
func TestTranscriptDeltaSkipsLongRecord(t *testing.T) {
	over, at := longLine(maxTranscriptLine+1), longLine(maxTranscriptLine)
	tests := []struct {
		name   string
		writes []string // what the harness appends before each read
		want   []string // the text of each read
		logged []int    // the entries in the error log after each read
	}{
		{name: "between two short records",
			writes: []string{assistantLine("one") + over + assistantLine("three")}, want: []string{"one\nthree"}, logged: []int{1}},
		{name: "two long records in one read",
			writes: []string{assistantLine("one") + over + assistantLine("three") + over + assistantLine("five")},
			want:   []string{"one\nthree\nfive"}, logged: []int{1}},
		{name: "a long record last, then the next turn",
			writes: []string{assistantLine("one") + over, assistantLine("three")}, want: []string{"one", "three"}, logged: []int{1, 1}},
		{name: "a long record in each of two turns",
			writes: []string{over + assistantLine("two"), over + assistantLine("four")}, want: []string{"two", "four"}, logged: []int{1, 2}},
		{name: "a long record with no newline yet",
			writes: []string{assistantLine("one") + strings.TrimSuffix(over, "\n"), "\n" + assistantLine("three")},
			want:   []string{"one", "three"}, logged: []int{0, 1}},
		{name: "a record of exactly 8 MiB",
			writes: []string{assistantLine("one") + at + assistantLine("three")},
			want:   []string{"one\n" + strings.Repeat("x", maxTranscriptLine-len(assistantLine(""))+1) + "\nthree"}, logged: []int{0}},
		{name: "a long record that is no reply",
			writes: []string{assistantLine("one") + `{"type":"user","message":{"content":"` + strings.Repeat("x", maxTranscriptLine) + `"}}` + "\n" + assistantLine("three")},
			want:   []string{"one\nthree"}, logged: []int{1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, path := captureFixture(t)
			for i, raw := range tc.writes {
				appendTranscript(t, path, raw)
				got, err := transcriptDelta(store, path)
				if err != nil || got != tc.want[i] {
					t.Fatalf("read %d = %d bytes %.80q and %v, want %d bytes %.80q", i+1, len(got), got, err, len(tc.want[i]), tc.want[i])
				}
				errs, _ := ClientErrors(store)
				if len(errs) != tc.logged[i] {
					t.Fatalf("after read %d the error log holds %+v, want %d entries", i+1, errs, tc.logged[i])
				}
				for _, e := range errs {
					want := "skipped a record of more than 8 MiB in the transcript " + path + ", so the recording of this turn may lack part of a reply"
					if e.Kind != "capture" || e.Err != want || e.Note {
						t.Errorf("error log entry %+v, want an error of kind capture that says %q", e, want)
					}
				}
			}
			if got, err := transcriptDelta(store, path); err != nil || got != "" {
				t.Errorf("a read with nothing new = %.80q and %v, want nothing", got, err)
			}
		})
	}
}

// TestCaptureFlowSkipsLongRecord pins the skip on the events of a harness:
// the reply after a record of more than 8 MiB is uploaded at session.end, at
// a delegate's stop and when the next prompt recovers it, and with recording
// off nothing is read and nothing is logged.
func TestCaptureFlowSkipsLongRecord(t *testing.T) {
	over := longLine(maxTranscriptLine + 1)
	tests := []struct {
		name   string
		steps  func(r *offsetRig)
		want   []string
		logged int
	}{
		{name: "session.end", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("deploy it")
			appendTranscript(r.t, r.transcript, over)
			r.reply("Deployed.")
			r.end()
		}, want: []string{"prompt: deploy it", "reply: Deployed."}, logged: 1},
		{name: "a delegate's stop", steps: func(r *offsetRig) {
			r.capture(true)
			appendTranscript(r.t, r.transcript, over)
			r.reply("delegate findings")
			r.stop()
		}, want: []string{"reply: delegate findings"}, logged: 1},
		{name: "a prompt that recovers an orphaned reply", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("deploy it")
			appendTranscript(r.t, r.transcript, over)
			r.reply("Deployed.")
			r.prompt("next")
		}, want: []string{"prompt: deploy it", "reply: Deployed.", "prompt: next"}, logged: 1},
		{name: "recording off", steps: func(r *offsetRig) {
			r.prompt("deploy it")
			appendTranscript(r.t, r.transcript, over)
			r.reply("Deployed.")
			r.end()
		}},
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
				t.Errorf("captures = %.200q, want %q", got, tc.want)
			}
			if errs, _ := ClientErrors(r.store); len(errs) != tc.logged {
				t.Errorf("error log = %+v, want %d entries", errs, tc.logged)
			}
		})
	}
}

// TestTranscriptDeltaLongRecordMemory pins that skipping a record costs
// memory by maxTranscriptLine and not by the record: a record 16 times that
// long allocates less than its own size in all.
func TestTranscriptDeltaLongRecordMemory(t *testing.T) {
	store, path := captureFixture(t)
	size := int64(16 * maxTranscriptLine)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	appendTranscript(t, path, "\n"+assistantLine("after"))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := transcriptDelta(store, path)
	runtime.ReadMemStats(&after)
	if err != nil || got != "after" {
		t.Fatalf("delta of %s = %.80q and %v, want the record behind the long one", filepath.Base(path), got, err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used >= uint64(size) {
		t.Errorf("a record of %d bytes allocated %d bytes, want less than its size", size, used)
	}
}
