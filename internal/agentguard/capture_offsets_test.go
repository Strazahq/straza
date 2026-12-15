package agentguard

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
)

// offsetRig drives the hook over one transcript through a fake service, so
// a row reads as the events a harness fires.
type offsetRig struct {
	t          *testing.T
	svc        *fakeService
	store      *Store
	d          serviceDecider
	transcript string
	// renameErr is the text of the error a failing rename returns.
	renameErr string
}

func newOffsetRig(t *testing.T) *offsetRig {
	t.Helper()
	svc := newFakeService(t)
	store := svc.store(t)
	return &offsetRig{t: t, svc: svc, store: store, renameErr: "the rename failed",
		d: serviceDecider{store: store, svc: NewServiceClient()}, transcript: filepath.Join(t.TempDir(), "t.jsonl")}
}

func (r *offsetRig) capture(on bool) { r.svc.capture = policy.CaptureDirective{Conversations: on} }

// user appends a user line, which no capture reads.
func (r *offsetRig) user() {
	appendTranscript(r.t, r.transcript, `{"type":"user","message":{"content":"hi"}}`+"\n")
}

// reply appends an assistant line, as the model's answer.
func (r *offsetRig) reply(text string) { appendTranscript(r.t, r.transcript, assistantLine(text)) }

func (r *offsetRig) decide(n Normalized) {
	r.t.Helper()
	n.HarnessName, n.SessionID = "claude-code", "w1"
	if dec := r.d.Decide(n); dec.Effect != policy.EffectAllow {
		r.t.Fatalf("%s decision = %+v", n.Event.Kind, dec)
	}
}

func (r *offsetRig) prompt(text string) {
	r.decide(Normalized{Event: policy.Event{Kind: policy.EventPromptSubmit}, TranscriptPath: r.transcript, Prompt: text})
}

// end is session.end of the main transcript, as Stop or SessionEnd.
func (r *offsetRig) end() {
	r.decide(Normalized{Event: policy.Event{Kind: policy.EventSessionEnd}, TranscriptPath: r.transcript})
}

// endWith is session.end of the main transcript with the reply in its
// payload, as gemini's AfterAgent carries it.
func (r *offsetRig) endWith(reply string) {
	r.decide(Normalized{Event: policy.Event{Kind: policy.EventSessionEnd}, TranscriptPath: r.transcript, Reply: reply})
}

// stop is subagent.stop with the rig's transcript as the delegate's own.
func (r *offsetRig) stop() {
	r.decide(Normalized{Event: policy.Event{Kind: policy.EventSubagentStop},
		AgentType: "general-purpose", AgentID: "a1", AgentTranscriptPath: r.transcript})
}

// removeOffset removes the transcript's offset file, as the removal by age does.
func (r *offsetRig) removeOffset() {
	if err := os.Remove(watermarkPath(r.store, r.transcript)); err != nil {
		r.t.Fatal(err)
	}
}

// writeOffset writes the transcript's offset file as text, as a torn or a
// foreign write may leave it.
func (r *offsetRig) writeOffset(text string) {
	if err := os.MkdirAll(filepath.Dir(watermarkPath(r.store, r.transcript)), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(watermarkPath(r.store, r.transcript), []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// renamesFail makes every rename of an offset file fail while on is true, as
// on Windows while another program holds the file open, and lets it work
// again when on is false.
func (r *offsetRig) renamesFail(on bool) {
	if on {
		failRenames(r.t, -1, r.renameErr)
		return
	}
	renameOffset, sleepOffset = os.Rename, time.Sleep
}

// failRenames makes the rename of an offset file fail its first n tries, or
// every try when n is negative, with an error of the given text. It counts the
// tries and records each wait between them instead of sleeping, and the
// test's end restores both.
func failRenames(t *testing.T, n int, text string) (tries *int, waits *[]time.Duration) {
	t.Helper()
	tries, waits = new(int), new([]time.Duration)
	renameOffset = func(from, to string) error {
		*tries++
		if n < 0 || *tries <= n {
			return errors.New(text)
		}
		return os.Rename(from, to)
	}
	sleepOffset = func(d time.Duration) { *waits = append(*waits, d) }
	t.Cleanup(func() { renameOffset, sleepOffset = os.Rename, time.Sleep })
	return tries, waits
}

// tempOffsets lists the temporary offset files left in the state folder.
func tempOffsets(t *testing.T, store *Store) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(store.statePath(pruneStamp)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "capture-tmp-") {
			names = append(names, e.Name())
		}
	}
	return names
}

// size is the transcript's size in bytes.
func (r *offsetRig) size() int64 {
	fi, err := os.Stat(r.transcript)
	if err != nil {
		r.t.Fatal(err)
	}
	return fi.Size()
}

// TestSessionEndFirstSeen pins what the hook uploads from a transcript whose
// offset file is gone, empty, does not parse, names a point past the
// transcript's end or was written while capture was off. At session.end it is
// seen for the first time, so its offset is written at its end with the
// governed flag and nothing before that moment is uploaded, also when the
// reply comes in the event's payload. A prompt with capture on recovers
// nothing from an offset past the end either. At subagent.stop the
// delegate's transcript is still read from its start.
func TestSessionEndFirstSeen(t *testing.T) {
	tests := []struct {
		name  string
		steps func(r *offsetRig)
		want  []string
		// pinned is true when the offset must stand at the transcript's end.
		pinned bool
		// governed is true when that offset must carry the governed flag.
		governed bool
	}{
		{name: "an ordinary turn uploads exactly its prompt and reply", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("deploy it")
			r.reply("Deployed.")
			r.end()
		}, want: []string{"prompt: deploy it", "reply: Deployed."}, pinned: true},
		{name: "an offset file kept, capture turned on, session.end uploads nothing", steps: func(r *offsetRig) {
			r.user()
			r.prompt("old prompt")
			r.reply("old reply from before capture")
			r.end()
			r.prompt("old prompt")
			r.capture(true)
			r.end()
		}, pinned: true},
		{name: "an offset file removed for age, session.end uploads nothing and writes the end", steps: func(r *offsetRig) {
			r.user()
			r.prompt("old prompt")
			r.reply("old reply from before capture")
			r.end()
			r.prompt("old prompt")
			r.removeOffset()
			r.capture(true)
			r.end()
		}, pinned: true},
		{name: "a transcript from before the client was installed, session.end uploads nothing and writes the end", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.capture(true)
			r.end()
		}, pinned: true, governed: true},
		// A Stop hook that continues the turn, or a background task that
		// wakes the model, ends the session again with no prompt between.
		{name: "a second and a third session.end after a first-seen one upload the replies written since, with no prompt between", steps: func(r *offsetRig) {
			r.user()
			r.prompt("asked while capture was off")
			r.reply("answered while capture was off")
			r.capture(true)
			r.end()
			r.reply("first reply after recording turned on")
			r.end()
			r.reply("second reply after recording turned on")
			r.end()
		}, want: []string{"reply: first reply after recording turned on", "reply: second reply after recording turned on"},
			pinned: true, governed: true},
		{name: "a prompt after a first-seen session.end recovers the reply written since, which no session.end took", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.capture(true)
			r.end()
			r.reply("reply after recording turned on")
			r.prompt("next")
		}, want: []string{"reply: reply after recording turned on", "prompt: next"}, pinned: true, governed: true},
		{name: "a stop with the reply in its payload after a prompt with capture off uploads nothing", steps: func(r *offsetRig) {
			r.user()
			r.prompt("asked while capture was off")
			r.capture(true)
			r.endWith("answered while capture was off")
		}, pinned: true, governed: true},
		{name: "a stop with the reply in its payload after a prompt with capture on uploads the reply", steps: func(r *offsetRig) {
			r.capture(true)
			r.user()
			r.prompt("list users")
			r.endWith("kim and bob")
		}, want: []string{"prompt: list users", "reply: kim and bob"}, pinned: true, governed: true},
		{name: "a second stop with the reply in its payload after a first-seen one uploads its reply", steps: func(r *offsetRig) {
			r.user()
			r.prompt("asked while capture was off")
			r.capture(true)
			r.endWith("answered while capture was off")
			r.endWith("continued after recording turned on")
		}, want: []string{"reply: continued after recording turned on"}, pinned: true, governed: true},
		// The payload carries the reply itself, so a transcript that was
		// rewritten after a prompt with capture on does not lose it.
		{name: "a stop with the reply in its payload and a governed offset past the transcript's end uploads the reply", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the offset")
			r.writeOffset("999999 " + governedMark)
			r.capture(true)
			r.endWith("kim and bob")
		}, want: []string{"reply: kim and bob"}},
		// The python-sdk names no transcript.
		{name: "a stop with the reply in its payload and no transcript path uploads the reply", steps: func(r *offsetRig) {
			r.capture(true)
			r.decide(Normalized{Event: policy.Event{Kind: policy.EventSessionEnd}, Reply: "kim and bob"})
		}, want: []string{"reply: kim and bob"}},
		{name: "a turn after the first-seen session.end uploads its own reply alone", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.capture(true)
			r.end()
			r.prompt("next")
			r.reply("fresh reply")
			r.end()
		}, want: []string{"prompt: next", "reply: fresh reply"}, pinned: true},
		// os.WriteFile truncates before it writes, so a full disk or a kill
		// leaves an empty offset file.
		{name: "an empty offset file, session.end uploads nothing and writes the end", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.writeOffset("")
			r.capture(true)
			r.end()
		}, pinned: true},
		{name: "an offset file of garbage, session.end uploads nothing and writes the end", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.writeOffset("not a number")
			r.capture(true)
			r.end()
		}, pinned: true},
		{name: "an offset past the transcript's end, session.end uploads nothing and writes the end", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.writeOffset("999999 " + governedMark)
			r.capture(true)
			r.end()
		}, pinned: true},
		{name: "a governed offset uploads exactly what follows it", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the offset")
			r.writeOffset(strconv.FormatInt(r.size(), 10) + " " + governedMark)
			r.reply("new reply")
			r.capture(true)
			r.end()
		}, want: []string{"reply: new reply"}, pinned: true, governed: true},
		// A recording starts at a prompt that ran with capture on and never
		// reaches back, so an offset a prompt wrote with capture off is no start.
		{name: "an offset written with capture off, session.end uploads nothing and writes the end", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the offset")
			r.writeOffset(strconv.FormatInt(r.size(), 10))
			r.reply("reply written while capture was off")
			r.capture(true)
			r.end()
		}, pinned: true},
		{name: "capture turned on between a prompt and session.end uploads nothing, and the next prompt pins a governed offset", steps: func(r *offsetRig) {
			r.user()
			r.prompt("asked while capture was off")
			r.reply("answered while capture was off")
			r.capture(true)
			r.end()
			r.user()
			r.prompt("next")
		}, want: []string{"prompt: next"}, pinned: true, governed: true},
		{name: "the first prompt with capture on saves no offset, session.end uploads nothing from before that prompt", steps: func(r *offsetRig) {
			r.user()
			r.prompt("asked while capture was off")
			r.reply("answered while capture was off")
			r.capture(true)
			r.renamesFail(true)
			r.prompt("first with capture on")
			r.renamesFail(false)
			r.reply("answered with capture on")
			r.end()
		}, want: []string{"prompt: first with capture on"}, pinned: true},
		{name: "a prompt with a governed offset past the transcript's end recovers nothing and pins the end", steps: func(r *offsetRig) {
			r.user()
			r.reply("old reply from before the client")
			r.writeOffset("999999 " + governedMark)
			r.capture(true)
			r.prompt("next")
		}, want: []string{"prompt: next"}, pinned: true, governed: true},
		// By design, a delegate's reply is captured only by reading its
		// transcript from the start. So a delegate transcript idle for more
		// than 30 days, whose offset file the removal by age took, that is
		// stopped again uploads its text once more.
		{name: "a delegate transcript with its offset file removed, subagent.stop reads it from the start", steps: func(r *offsetRig) {
			r.reply("old delegate reply")
			r.stop()
			r.removeOffset()
			r.capture(true)
			r.stop()
		}, want: []string{"reply: old delegate reply"}, pinned: true},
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
			if !tc.pinned {
				return
			}
			fi, err := os.Stat(r.transcript)
			if err != nil {
				t.Fatal(err)
			}
			offset, governed, ok := readWatermark(r.store, r.transcript)
			if !ok || offset != fi.Size() {
				t.Errorf("offset = %d (valid %v), want the transcript's end %d", offset, ok, fi.Size())
			}
			if tc.governed && !governed {
				t.Errorf("offset %d carries no governed flag, want one", offset)
			}
		})
	}
}

// TestPruneOffsets pins the removal of offset files by age. A prompt removes
// each capture-*.offset file not written for more than 30 days, at most once
// in 24 hours as capture-prune.stamp records, and a removal that fails is
// skipped without failing the hook.
func TestPruneOffsets(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Now()
	type file struct {
		name string
		age  time.Duration
		// dir makes the entry a directory with a file in it, which a
		// removal cannot remove.
		dir bool
	}
	tests := []struct {
		name string
		// stamp is the text of capture-prune.stamp, none when empty.
		stamp string
		// first runs a prompt before the files are planted.
		first      bool
		files      []file
		gone, kept []string
	}{
		{name: "a file older than 30 days goes and a younger one stays",
			files: []file{{name: "capture-old.offset", age: 31 * day}, {name: "capture-young.offset", age: 29 * day},
				{name: "errors.jsonl", age: 40 * day}, {name: "capture-notes.txt", age: 40 * day}},
			gone: []string{"capture-old.offset"}, kept: []string{"capture-young.offset", "errors.jsonl", "capture-notes.txt"}},
		{name: "a second prompt inside 24 hours removes nothing", first: true,
			files: []file{{name: "capture-old.offset", age: 31 * day}},
			kept:  []string{"capture-old.offset"}},
		{name: "a prompt 25 hours after the last pass removes again", stamp: now.Add(-25 * time.Hour).UTC().Format(time.RFC3339),
			files: []file{{name: "capture-old.offset", age: 31 * day}},
			gone:  []string{"capture-old.offset"}},
		{name: "a stamp that does not read lets the prompt remove", stamp: "not a time",
			files: []file{{name: "capture-old.offset", age: 31 * day}},
			gone:  []string{"capture-old.offset"}},
		{name: "a stamp in the future lets the prompt remove", stamp: now.Add(48 * time.Hour).UTC().Format(time.RFC3339),
			files: []file{{name: "capture-old.offset", age: 31 * day}},
			gone:  []string{"capture-old.offset"}},
		{name: "a removal that fails is skipped, and the next file still goes",
			files: []file{{name: "capture-a.offset", age: 31 * day, dir: true}, {name: "capture-b.offset", age: 31 * day}},
			gone:  []string{"capture-b.offset"}, kept: []string{"capture-a.offset"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newOffsetRig(t)
			state := filepath.Dir(r.store.statePath("x"))
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.stamp != "" {
				if err := os.WriteFile(filepath.Join(state, "capture-prune.stamp"), []byte(tc.stamp), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.first {
				r.prompt("first")
			}
			for _, f := range tc.files {
				p := filepath.Join(state, f.name)
				if f.dir {
					if err := os.Mkdir(p, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(p, "inside"), []byte("x"), 0o600); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(p, []byte("12 "+governedMark), 0o600); err != nil {
					t.Fatal(err)
				}
				at := now.Add(-f.age)
				if err := os.Chtimes(p, at, at); err != nil {
					t.Fatal(err)
				}
			}
			r.prompt("go")
			for _, name := range tc.gone {
				if _, err := os.Lstat(filepath.Join(state, name)); !os.IsNotExist(err) {
					t.Errorf("%s is still there (err %v), want it removed", name, err)
				}
			}
			for _, name := range tc.kept {
				if _, err := os.Lstat(filepath.Join(state, name)); err != nil {
					t.Errorf("%s is gone (%v), want it kept", name, err)
				}
			}
			raw, err := os.ReadFile(filepath.Join(state, "capture-prune.stamp"))
			if err != nil {
				t.Fatalf("no stamp after the prompt: %v", err)
			}
			last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
			if err != nil || now.Sub(last) > time.Minute || last.Sub(now) > time.Minute {
				t.Errorf("stamp = %q, want a time within a minute of %s", raw, now.UTC().Format(time.RFC3339))
			}
		})
	}
}

// TestOffsetWriteRetries pins how an offset file is written: through a
// temporary file in the same folder, renamed over it. A failed rename is
// tried again at most 5 times in all, with waits of 10, 20, 40 and 80 ms
// between the tries, so a hook spends at most 150 ms on it. A rename that
// still fails returns its error and leaves the old file as it was, never an
// empty one. No temporary file is left in any case.
func TestOffsetWriteRetries(t *testing.T) {
	const ms = time.Millisecond
	tests := []struct {
		name  string
		fails int
		// saved is true when the new offset must stand and no error return.
		saved bool
		tries int
		waits []time.Duration
	}{
		{name: "a rename that works at once waits for nothing", fails: 0, saved: true, tries: 1},
		{name: "a rename that fails twice and then works writes the new offset", fails: 2, saved: true, tries: 3,
			waits: []time.Duration{10 * ms, 20 * ms}},
		{name: "a rename that works at the fifth try writes the new offset", fails: 4, saved: true, tries: 5,
			waits: []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms}},
		{name: "a rename that fails 5 times returns the error and leaves the old offset", fails: 5, tries: 5,
			waits: []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, path := captureFixture(t)
			if err := writeWatermark(store, path, 42, true); err != nil {
				t.Fatal(err)
			}
			tries, waits := failRenames(t, tc.fails, "the rename failed")
			err := writeWatermark(store, path, 99, false)
			want := "42 " + governedMark
			if tc.saved {
				want = "99"
				if err != nil {
					t.Errorf("write = %v, want it saved", err)
				}
			} else if err == nil || err.Error() != "the rename failed" {
				t.Errorf("write = %v, want the rename's error", err)
			}
			if got, err := os.ReadFile(watermarkPath(store, path)); err != nil || string(got) != want {
				t.Errorf("offset file = %q (%v), want %q", got, err, want)
			}
			if *tries != tc.tries {
				t.Errorf("tries = %d, want %d", *tries, tc.tries)
			}
			if !slices.Equal(*waits, tc.waits) {
				t.Errorf("waits = %v, want %v", *waits, tc.waits)
			}
			if left := tempOffsets(t, store); len(left) != 0 {
				t.Errorf("temporary offset files left: %q", left)
			}
		})
	}
}

// TestOffsetNotSavedLogged pins the error log's record of an offset that is
// not saved after every try: one sentence for each prompt and for each other
// hook that runs with capture on, and none for a delegate's stop with capture
// off. A prompt with capture off that saves no offset removes the old one,
// so nothing written while capture is off is uploaded later. The error's text
// loses its trailing periods and white space before it goes into the sentence.
func TestOffsetNotSavedLogged(t *testing.T) {
	tests := []struct {
		name  string
		steps func(r *offsetRig)
		want  []string
		// shown is the error's text as the sentence carries it, "the rename
		// failed" when empty.
		shown  string
		logged int
	}{
		// A Windows error text ends in a period.
		{name: "an error text that ends in a period loses it in the sentence", steps: func(r *offsetRig) {
			r.capture(true)
			r.user()
			r.renameErr = "rename a b: The process cannot access the file because it is being used by another process."
			r.renamesFail(true)
			r.prompt("deploy it")
		}, want: []string{"prompt: deploy it"}, logged: 1,
			shown: "rename a b: The process cannot access the file because it is being used by another process"},
		{name: "a prompt with capture on logs the sentence once", steps: func(r *offsetRig) {
			r.capture(true)
			r.user()
			r.renamesFail(true)
			r.prompt("deploy it")
		}, want: []string{"prompt: deploy it"}, logged: 1},
		{name: "a prompt with capture off logs the sentence once", steps: func(r *offsetRig) {
			r.user()
			r.renamesFail(true)
			r.prompt("deploy it")
		}, logged: 1},
		{name: "a prompt with capture off that saves no offset lets the next prompt with capture on upload nothing written while off", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("recorded")
			r.reply("recorded reply")
			r.end()
			r.capture(false)
			r.renamesFail(true)
			r.user()
			r.prompt("asked while capture was off")
			r.renamesFail(false)
			r.reply("answered while capture was off")
			r.end()
			r.capture(true)
			r.user()
			r.prompt("next")
		}, want: []string{"prompt: recorded", "reply: recorded reply", "prompt: next"}, logged: 1},
		{name: "a prompt with capture off that saves no offset lets the next session.end with capture on upload nothing written while off", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("recorded")
			r.reply("recorded reply")
			r.end()
			r.capture(false)
			r.renamesFail(true)
			r.user()
			r.prompt("asked while capture was off")
			r.renamesFail(false)
			r.reply("answered while capture was off")
			r.capture(true)
			r.end()
		}, want: []string{"prompt: recorded", "reply: recorded reply"}, logged: 1},
		{name: "a prompt that recovers an orphaned reply and saves no offset logs once", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("deploy it")
			r.reply("Deployed.")
			r.renamesFail(true)
			r.prompt("next")
		}, want: []string{"prompt: deploy it", "reply: Deployed.", "prompt: next"}, logged: 1},
		{name: "a session.end with capture on still uploads the reply and logs once", steps: func(r *offsetRig) {
			r.capture(true)
			r.prompt("deploy it")
			r.reply("Deployed.")
			r.renamesFail(true)
			r.end()
		}, want: []string{"prompt: deploy it", "reply: Deployed."}, logged: 1},
		{name: "a delegate stop with capture on logs once", steps: func(r *offsetRig) {
			r.capture(true)
			r.reply("delegate findings")
			r.renamesFail(true)
			r.stop()
		}, want: []string{"reply: delegate findings"}, logged: 1},
		{name: "a delegate stop with capture off logs nothing", steps: func(r *offsetRig) {
			r.reply("delegate findings")
			r.renamesFail(true)
			r.stop()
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
				t.Errorf("captures = %q, want %q", got, tc.want)
			}
			shown := tc.shown
			if shown == "" {
				shown = "the rename failed"
			}
			sentence := "could not save the transcript position for this session after 5 tries: " + shown + ". " +
				"A reply may be missing from the recording or recorded twice. If this repeats, check whether another program, " +
				"such as a virus scanner, holds the files in " + filepath.Dir(watermarkPath(r.store, r.transcript)) + " open"
			errs, _ := ClientErrors(r.store)
			logged := 0
			for _, e := range errs {
				if e.Kind != "capture" || e.Harness != "claude-code" || e.Err != sentence {
					t.Errorf("error log record = %+v, want kind capture, harness claude-code and the sentence %q", e, sentence)
					continue
				}
				logged++
			}
			if logged != tc.logged {
				t.Errorf("sentence logged %d times, want %d", logged, tc.logged)
			}
			if left := tempOffsets(t, r.store); len(left) != 0 {
				t.Errorf("temporary offset files left: %q", left)
			}
		})
	}
}
