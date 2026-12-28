package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/spool"
)

// The lines the service logs about a disk it cannot write to.
const (
	spoolFailingLine = "spool: an audit record could not be written. The records that follow are counted and reported to strazad as lost until the spool can be written again"
	spoolWorksLine   = "spool: audit records are written again"
	revokeSavedLine  = "the revoked session is saved now, so a restart of the service does not resume it"
	snapshotLostLine = "the newer policy could not be stored on disk, so it is not in force on this machine. Calls go on under the policy it holds until the time that straza status shows, and then stop. Free space in the state directory or fix its ownership"
)

// loggedAt returns the attributes of every line of r's service log with the
// message msg and the level.
func loggedAt(t *testing.T, r *credRig, level, msg string) []map[string]any {
	t.Helper()
	r.logs.mu.Lock()
	defer r.logs.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.logs.buf.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg {
			if rec["level"] != level {
				t.Fatalf("log line %s, want level %s", line, level)
			}
			out = append(out, rec)
		}
	}
	return out
}

// needsFileModes skips a test that stops writes with a read-only mode where
// that does not work.
func needsFileModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || os.Getuid() == 0 {
		t.Skip("a read-only mode stops writes only on Linux and macOS, and not for root")
	}
}

// TestCredSpoolWriteFailureLogged pins the service log of a spool that
// cannot be written: one warning at the first record that fails, with the
// user and the error, and one line at the first record that is written
// again. A record refused at the cap neither starts nor ends a run of
// failures, and a spool that always works logs nothing.
func TestCredSpoolWriteFailureLogged(t *testing.T) {
	needsFileModes(t)
	rows := []struct {
		name          string
		steps         string // w a failed write, t a record taken, r one refused at the cap
		failed, again int
	}{
		{"a write error that starts, lasts and ends", "twwwtt", 1, 1},
		{"a write error that does not end", "www", 1, 0},
		{"two runs of failures", "wtwwt", 2, 2},
		{"a refusal at the cap inside a run of failures", "wrwt", 1, 1},
		{"a refusal at the cap alone", "rt", 0, 0},
		{"records taken only", "ttt", 0, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			a := r.s.account(alice.UID) // not enrolled, so no drain uploads
			if err := os.MkdirAll(a.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			live, filler := filepath.Join(a.dir, spoolFile), filepath.Join(a.dir, "audit-pending-filler.jsonl")
			modes := func(dir, file os.FileMode) {
				if err := os.Chmod(a.dir, 0o700); err != nil { // #nosec G302 -- a test's own folder
					t.Fatal(err)
				}
				if err := os.Chmod(live, file); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.Chmod(a.dir, dir); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { modes(0o700, 0o600) })
			rec := map[string]any{"session": "s", "effect": "allow", "command": "ls"}
			for i, step := range row.steps {
				var err error
				switch step {
				case 'w':
					modes(0o500, 0o400)
					err = r.s.Record(alice, "straza.audit.tool", rec)
					modes(0o700, 0o600)
				case 't':
					err = r.s.Record(alice, "straza.audit.tool", rec)
				case 'r':
					if err = os.WriteFile(filler, nil, 0o600); err == nil {
						err = os.Truncate(filler, 32<<20)
					}
					if err != nil {
						t.Fatal(err)
					}
					if err = r.s.RecordWithinCap(alice, "straza.audit.tool", rec); !errors.Is(err, spool.ErrFull) {
						t.Fatalf("step %d: a full spool answered %v, want ErrFull", i+1, err)
					}
					err = os.Remove(filler)
				}
				if (err != nil) != (step == 'w') {
					t.Fatalf("step %d, %c: the append answered %v", i+1, step, err)
				}
			}
			failed, again := loggedAt(t, r, "WARN", spoolFailingLine), loggedAt(t, r, "INFO", spoolWorksLine)
			if len(failed) != row.failed || len(again) != row.again {
				t.Fatalf("%d lines of a failed write and %d of one that works again, want %d and %d", len(failed), len(again), row.failed, row.again)
			}
			for _, rec := range failed {
				if msg, _ := rec["err"].(string); rec["uid"] != alice.UID || !strings.Contains(msg, "permission denied") {
					t.Errorf("the failed write logged %v, want the user and the error", rec)
				}
			}
			for _, rec := range again {
				if rec["uid"] != alice.UID {
					t.Errorf("the working write logged %v, want the user", rec)
				}
			}
		})
	}
}

// TestCredSnapshotStoreFailureLogged pins the warning of a snapshot that
// cannot be stored on disk: one line for each run of failures, with the
// user and the error, and none for one that is stored. While the refusal it
// starts holds, status says when the calls of the window stop, which is
// the refusal's deadline plus the offline grace of the policy it still uses.
func TestCredSnapshotStoreFailureLogged(t *testing.T) {
	needsFileModes(t)
	rows := []struct {
		name  string
		steps string // f a newer policy that cannot be stored, s one that can
		want  int
	}{
		{"one failure", "f", 1},
		{"a run of failures", "fff", 1},
		{"two runs of failures", "ffsf", 2},
		{"stored policies only", "ss", 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			dir := filepath.Join(r.dir, "u", alice.UID)
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // #nosec G302 -- a test's own folder
			grace := r.s.account(alice.UID).snap.maxAge
			for i, step := range row.steps {
				mode := os.FileMode(0o700)
				if step == 'f' {
					mode = 0o500
				}
				if err := os.Chmod(dir, mode); err != nil {
					t.Fatal(err)
				}
				maxAge := int64(1000 + i)
				r.srv.activateAt(t, maxAge, 1800000000+int64(i))
				r.clock.Advance(200 * time.Second)
				ses = r.renewNow(t, ses)
				if (ses.PolicyRefused != "") != (step == 'f') {
					t.Fatalf("step %d, %c: refusal %q", i+1, step, ses.PolicyRefused)
				}
				var stop time.Time
				if step == 'f' {
					stop = ses.PolicyDeadline.Add(time.Duration(grace) * time.Second)
				} else {
					grace = maxAge
				}
				if st := r.s.Status(alice).Sessions[0]; !st.PolicyDeadline.Equal(stop) || st.PolicyRefused != ses.PolicyRefused {
					t.Fatalf("step %d, %c: status stops the calls at %v for %q, want %v", i+1, step, st.PolicyDeadline, st.PolicyRefused, stop)
				}
			}
			lines := loggedAt(t, r, "WARN", snapshotLostLine)
			if len(lines) != row.want {
				t.Fatalf("%d lines of a snapshot that was not stored, want %d", len(lines), row.want)
			}
			for _, rec := range lines {
				if msg, _ := rec["err"].(string); rec["uid"] != alice.UID || !strings.Contains(msg, "permission denied") {
					t.Errorf("the snapshot that was not stored logged %v, want the user and the error", rec)
				}
			}
		})
	}
}

// TestCredRevokeOnAFullDisk pins a revoke the service cannot save. The
// sessions file still shows the window as live, so it goes, and the next
// service on the same directory knows no session until the window starts
// again. The log line says that the file went and why, or that it could not
// be removed and where it is. A failed save that hides no revoke keeps the
// file and the plain line.
func TestCredRevokeOnAFullDisk(t *testing.T) {
	const reason = "kill-switch push from the server"
	full := &fs.PathError{Op: "write", Path: "sessions", Err: errors.New("no space left on device")}
	rows := []struct {
		name     string
		saved    bool // a revoke saved before the disk filled
		revoke   bool // w1 is revoked on the full disk
		readOnly bool // the file cannot be removed either
		spoil    bool // the file on disk does not parse
		closed   bool // the file on disk cannot be opened
		again    bool // then another save fails
		line     string
		kept     bool // the file is still there
		after    string
	}{
		{name: "a revoke on a full disk", revoke: true, line: savedRemoved, after: "none"},
		{name: "a revoke on a full disk, then another failed save", revoke: true, again: true, line: savedRemoved, after: "none"},
		{name: "a revoke when the file cannot be removed", revoke: true, readOnly: true, line: savedStale, kept: true},
		{name: "a revoke beside a file that does not parse", revoke: true, spoil: true, line: savedUnread, after: "none"},
		{name: "a revoke saved before the disk filled, in a file that cannot be opened", saved: true, closed: true, again: true, line: savedUnread, after: "none"},
		{name: "a revoke saved before the disk filled", saved: true, again: true, line: savedNotWritten, kept: true, after: "revoked"},
		{name: "a failed save with no revoke", again: true, line: savedNotWritten, kept: true, after: "live"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.readOnly || row.closed {
				needsFileModes(t)
			}
			ctx := context.Background()
			r := newCredRig(t)
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.start(alice, "w2"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			r.waitStream(t, alice, "w2")
			a, hs, err := r.s.held(ses)
			if err != nil {
				t.Fatal(err)
			}
			if row.saved {
				r.s.revoke(a, hs, ses.ID, reason)
			}
			if row.spoil {
				if err := os.WriteFile(r.savedPath(alice), []byte("{torn"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.closed {
				if err := os.Chmod(r.savedPath(alice), 0); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Dir(r.savedPath(alice))
			old := writeSaved
			writeSaved = func(string, []byte) error { return full }
			restore := func() {
				writeSaved = old
				_ = os.Chmod(dir, 0o700) // #nosec G302 -- a test's own folder
			}
			t.Cleanup(restore)
			if row.readOnly {
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
			}
			if row.revoke {
				r.s.revoke(a, hs, ses.ID, reason)
			}
			if row.again {
				a.mu.Lock()
				r.s.saveSessions(a)
				a.mu.Unlock()
			}
			want := row.line
			if want == savedStale {
				want = fmt.Sprintf(savedStale, r.savedPath(alice))
			}
			lines := loggedAt(t, r, "ERROR", want)
			if len(lines) != 1 || lines[0]["uid"] != alice.UID || !strings.Contains(lines[0]["err"].(string), "no space left on device") {
				t.Fatalf("log lines %v, want one %q with the user and the error, in %q", lines, want, r.logs.messages())
			}
			if row.revoke && row.again && !slices.Contains(r.logs.messages(), savedNotWritten) {
				t.Fatalf("the save after the removal logged no plain line in %q", r.logs.messages())
			}
			if _, err := os.Stat(r.savedPath(alice)); (err == nil) != row.kept {
				t.Fatalf("the sessions file: %v, want it kept %v", err, row.kept)
			}
			if _, err := r.s.Session(ctx, alice, ses.Harness, false); row.revoke && err == nil {
				t.Fatal("the running service serves the revoked window")
			}
			if row.after == "" {
				return
			}

			r.stop()
			restore()
			r.open()
			var refused *Refused
			got, err := r.s.Session(ctx, alice, ses.Harness, false)
			switch row.after {
			case "none":
				if !errors.As(err, &refused) || refused.Sentence != noSessionSentence {
					t.Fatalf("the revoked window after a restart: %+v, %v, want the no-session refusal", got, err)
				}
				if st := r.s.Status(alice); len(st.Sessions) != 0 {
					t.Fatalf("status after a restart: %+v, want no session", st.Sessions)
				}
				if again, err := r.start(alice, "w1"); err != nil || again.ID == ses.ID {
					t.Fatalf("the next start of the window: %+v, %v, want a new session", again, err)
				}
			case "revoked":
				if !errors.As(err, &refused) || refused.Sentence != revokedSentence(reason) {
					t.Fatalf("the window revoked before the disk filled, after a restart: %+v, %v", got, err)
				}
			case "live":
				if err != nil || got.ID != ses.ID {
					t.Fatalf("the live window after a restart: %+v, %v, want it resumed", got, err)
				}
			}
		})
	}
}

// TestCredRevokeTriedAgain pins a revoke the service could neither save nor
// remove. Each drain tries again without another log line, and the first
// write or removal that works ends it with one line, so a restart after it
// does not bring the revoked session back. A window that started again
// meanwhile does not end the tries.
func TestCredRevokeTriedAgain(t *testing.T) {
	needsFileModes(t)
	const reason = "kill-switch push from the server"
	rows := []struct {
		name    string
		renewed bool   // the window started again before the disk worked
		heals   string // what works again: write, remove or gone, for a file someone deleted
		line    string // the line that ends the tries
		level   string
		after   string // w1 after a restart
	}{
		{"a write that works again", false, "write", revokeSavedLine, "INFO", "revoked"},
		{"a removal that works again while the write still fails", false, "remove", savedRemoved, "ERROR", "none"},
		{"a file an administrator deleted, as the line says", false, "gone", savedRemoved, "ERROR", "none"},
		{"a window that started again, then a removal that works", true, "remove", savedRemoved, "ERROR", "none"},
		{"a window that started again, then a write that works", true, "write", revokeSavedLine, "INFO", "live"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			r := newCredRig(t)
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			a, hs, err := r.s.held(ses)
			if err != nil {
				t.Fatal(err)
			}
			dir, old := filepath.Dir(r.savedPath(alice)), writeSaved
			writeSaved = func(string, []byte) error {
				return &fs.PathError{Op: "write", Path: "sessions", Err: errors.New("no space left on device")}
			}
			t.Cleanup(func() {
				writeSaved = old
				_ = os.Chmod(dir, 0o700) // #nosec G302 -- a test's own folder
			})
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			r.s.revoke(a, hs, ses.ID, reason)
			live := ses
			if row.renewed {
				// The start also needs the counter in the record, which the
				// folder does not take, so the window is put back by hand.
				a.mu.Lock()
				live.ID = "started-again"
				a.sessions[sessKey{ses.Harness.Name, ses.Harness.Session}] = &heldSession{lock: newCtxLock(), token: "t", s: live}
				a.mu.Unlock()
			}
			for range 3 {
				r.s.drainOnce(a)
			}
			stale := fmt.Sprintf(savedStale, r.savedPath(alice))
			if n := len(loggedAt(t, r, "ERROR", stale)); n != 1 || logged(r, row.line) != 0 || logged(r, savedNotWritten) != 0 {
				t.Fatalf("log %q, want the one line of a file that could not be removed", r.logs.messages())
			}
			if _, err := os.Stat(r.savedPath(alice)); err != nil {
				t.Fatalf("positive control: the sessions file is gone: %v", err)
			}
			if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a test's own folder
				t.Fatal(err)
			}
			switch row.heals {
			case "write":
				writeSaved = old
			case "gone":
				if err := os.Remove(r.savedPath(alice)); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				r.s.drainOnce(a)
			}
			if lines := loggedAt(t, r, row.level, row.line); len(lines) != 1 || lines[0]["uid"] != alice.UID {
				t.Fatalf("log %q, want one %q", r.logs.messages(), row.line)
			}
			if _, err := os.Stat(r.savedPath(alice)); (err == nil) != (row.heals == "write") {
				t.Fatalf("the sessions file: %v", err)
			}

			r.stop()
			writeSaved = old
			r.open()
			var refused *Refused
			got, err := r.s.Session(ctx, alice, ses.Harness, false)
			switch row.after {
			case "none":
				if !errors.As(err, &refused) || refused.Sentence != noSessionSentence {
					t.Fatalf("the window after a restart: %+v, %v, want the no-session refusal", got, err)
				}
			case "revoked":
				if !errors.As(err, &refused) || refused.Sentence != revokedSentence(reason) {
					t.Fatalf("the window after a restart: %+v, %v, want it revoked", got, err)
				}
			case "live":
				if st := r.s.Status(alice); len(st.Sessions) != 1 || st.Sessions[0].Revoked != "" {
					t.Fatalf("status after a restart: %+v, want the window that started again", st.Sessions)
				}
			}
		})
	}
}

// TestCredCapWithNoLiveSession pins who applies the spool's cap in the
// service. With no live session a drain uploads nothing, so it drops the
// oldest files past 32 MiB and strazad later gets a loss record that names
// no failed upload. With a live session the drain uploads first, so a spool
// past its cap loses nothing while strazad takes it.
func TestCredCapWithNoLiveSession(t *testing.T) {
	const files = 12 // of 3 MiB with one record each, so 2 are over the cap
	rows := []struct {
		name  string
		setup func(t *testing.T, r *credRig)
		drops int
	}{
		{"a user who is not enrolled", func(*testing.T, *credRig) {}, 2},
		{"an enrolled user with no session", func(_ *testing.T, r *credRig) { r.enroll(alice) }, 2},
		{"a session that lapsed", func(t *testing.T, r *credRig) {
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			r.clock.Advance(time.Hour)
		}, 2},
		{"a live session", func(t *testing.T, r *credRig) {
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
		}, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			row.setup(t, r)
			a := r.s.account(alice.UID)
			// The drain loop runs beside the test, so the files are made apart
			// and moved in with the newest first. A pass in between then drops
			// no file that the whole backlog would keep.
			made := t.TempDir()
			if err := os.MkdirAll(a.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			for i := range files {
				line := fmt.Sprintf(`{"specversion":"1.0","id":"r%d","type":"straza.audit.tool","source":"straza","data":{"session":"s"}}`, i)
				body := []byte(line + strings.Repeat(" ", 3<<20-1-len(line)) + "\n")
				if err := os.WriteFile(filepath.Join(made, fmt.Sprintf("%02d", i)), body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for i := files - 1; i >= 0; i-- {
				name := fmt.Sprintf("audit-pending-0197fa3d-0000-7abc-9def-%012d.jsonl", i)
				if err := os.Rename(filepath.Join(made, fmt.Sprintf("%02d", i)), filepath.Join(a.dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			r.s.drainOnce(a)
			waiting := files - row.drops
			if row.drops == 0 {
				waiting = 0
			}
			if st, got := spool.Dropped(a.dir), r.s.Status(alice).Spool; st.WaitedRecords != row.drops || got.Pending != waiting || got.Dropped != row.drops || got.LastError != "" {
				t.Fatalf("ledger = %+v, status = %+v, want %d records dropped and %d waiting", st, got, row.drops, waiting)
			}
		})
	}
}
