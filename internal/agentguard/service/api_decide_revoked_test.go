package service

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/spool"
	"github.com/strazahq/straza/internal/policy"
)

// TestDecideRecordsCallInRevokedWindow pins that a hook call the decide
// route refuses because the server revoked its window is recorded as
// decideFor records a deny: one straza.audit.tool record per call, with the
// effect deny, the rule revoked and the revoked session, while the hook
// still gets the revoked sentence. The record's reason is
// strazad's sentence for a revoked user or device when the refusal the
// agent reads names one, and a reason with no remedy when it does not say
// what was revoked, as a push does. An event decideFor records nothing for
// gets no record here either. A record the spool cannot take is counted in
// the loss ledger instead, and a record that landed uploads once another
// window of the machine holds a live session. A flood of calls in a revoked
// window, which no drain empties, fills the spool up to its cap and no
// further: each record past it is counted in the loss ledger, and no record
// spooled before the revoke is dropped for it.
func TestDecideRecordsCallInRevokedWindow(t *testing.T) {
	const (
		identityWords = "Straza: this device or user has been revoked. Contact your administrator"
		unknownWords  = "Straza: this session's access has been revoked"
		disabled      = "this user is disabled, so Straza refuses this request. Ask your IGA owner or a Straza administrator to enable the user."
		deadline      = "Your last sign-in on this machine was more than 30 days ago, and your Straza admin requires a new one. Run straza enroll and sign in with your work account."
		spoolCap      = 32 << 20 // the spool package's maxSpoolBytes
	)
	h := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"}
	shell := policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolShellExec, Command: "ls"}
	rows := []struct {
		name    string
		event   policy.Event
		refused string // the 403 sentence of the renewal that revokes the window, a push when empty
		checkin bool   // the check-in after a refused refresh answers refused, not the refresh
		unnamed bool   // the hook names no window, so its refusal has other words
		full    bool   // the spool's folder refuses writes
		flood   bool   // 2,000 calls of 64 KiB commands after decisions a failing upload keeps spooled
		records int    // records each call spools
		reason  string // the records' reason
	}{
		{name: "a revoked session, whose push names no kind", event: shell, records: 1, reason: unknownWords},
		{name: "a permission request", event: policy.Event{Kind: policy.EventPermissionRequest, Tool: policy.ToolShellExec, Command: "ls"}, records: 1, reason: unknownWords},
		{name: "a disabled user", event: shell, refused: identityWords, records: 1, reason: identityWords},
		{name: "a revoked device at the check-in again", event: shell, refused: identityWords, checkin: true, records: 1, reason: identityWords},
		{name: "a user the store holds disabled", event: shell, refused: disabled, records: 1, reason: identityWords},
		{name: "a push, for a hook that names no window", event: shell, unnamed: true, records: 1, reason: unknownWords},
		{name: "a disabled user, for a hook that names no window", event: shell, refused: identityWords, checkin: true, unnamed: true, records: 1, reason: identityWords},
		{name: "a user the store holds disabled, for a hook that names no window", event: shell, refused: disabled, checkin: true, unnamed: true, records: 1, reason: identityWords},
		{name: "a window whose kind is not known", event: shell, refused: deadline, records: 1, reason: unknownWords},
		{name: "a prompt", event: policy.Event{Kind: policy.EventPromptSubmit}},
		{name: "a tool call with a full spool", event: shell, full: true},
		{name: "a flood of 2,000 calls", event: shell, flood: true, reason: unknownWords},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.full && (runtime.GOOS != "linux" && runtime.GOOS != "darwin" || os.Getuid() == 0) {
				t.Skip("a read-only mode stops writes into a folder only on Linux and macOS, and not for root")
			}
			r := newCredRig(t)
			r.s.pushCheck = 20 * time.Millisecond
			r.enroll(alice)
			first, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			a := newAPI(r.s, Options{Log: slog.New(slog.DiscardHandler)})
			acct := r.s.account(alice.UID)
			before := map[string]bool{}
			if row.flood {
				// strazad refuses every upload, so the window's decisions stay
				// spooled when the revoke comes.
				r.srv.with(func() { r.srv.auditFail = http.StatusInternalServerError })
				for range 3 {
					if w := serveAs(a, alice.UID, http.MethodPost, localapi.RouteDecide, localapi.DecideRequest{Harness: h, Event: shell}); w.Code != http.StatusOK {
						t.Fatalf("a decision before the revoke answered %d %q", w.Code, w.Body.String())
					}
				}
				waitFor(t, "the decisions before the revoke", func() bool { return len(spooled(t, acct.dir)) == 3 })
				for _, rec := range spooled(t, acct.dir) {
					before[rec.ID] = true
				}
			}
			h, sentence := h, revokedSentence
			if row.unnamed {
				h.Session = ""
				sentence = func(reason string) string { return revokedNamelessSentence(reason, h.Name) }
			}
			want := sentence("kill-switch push from the server")
			if row.refused != "" {
				// The first call renews the window, and the server's refusal
				// revokes it.
				r.srv.with(func() {
					if row.checkin {
						r.srv.sessions, r.srv.checkinRefuse = map[string]fakeSession{}, row.refused
					} else {
						r.srv.refreshRefuse = row.refused
					}
				})
				if row.unnamed {
					// It renews no window, so the refusal reaches it once the
					// window lapsed and a session of its own is checked in.
					r.clock.Advance(tokenLife)
				} else {
					r.clock.Advance(tokenLife - renewBefore)
				}
				want = sentence(strings.TrimPrefix(row.refused, "Straza: "))
			} else {
				r.srv.pushEvents <- "revocation"
				waitFor(t, "w1's revocation", func() bool {
					for _, ss := range r.s.Status(alice).Sessions {
						if ss.Harness.Session == "w1" {
							return ss.Revoked != ""
						}
					}
					return false
				})
			}
			if row.full {
				if err := os.Chmod(acct.dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(acct.dir, 0o700) }) // #nosec G302 -- a test's own folder
			}
			calls, ev := 2, row.event
			if row.flood {
				calls, ev.Command = 2000, strings.Repeat("x", 64<<10)
			}
			for i := range calls {
				w := serveAs(a, alice.UID, http.MethodPost, localapi.RouteDecide, localapi.DecideRequest{Harness: h, Event: ev})
				if w.Code != http.StatusForbidden || refusalOf(t, w) != want {
					t.Fatalf("call %d answered %d %q, want the revoked sentence as before", i+1, w.Code, w.Body.String())
				}
				if row.flood {
					if size := spoolBytes(t, acct.dir); size > spoolCap {
						t.Fatalf("after call %d the spool holds %d bytes, over its %d-byte cap", i+1, size, spoolCap)
					}
				} else if got := spooled(t, acct.dir); len(got) != (i+1)*row.records {
					t.Fatalf("after call %d the spool holds %d records, want %d", i+1, len(got), (i+1)*row.records)
				}
			}
			var recs []spooledRecord
			ids := map[string]bool{}
			for _, rec := range spooled(t, acct.dir) {
				ids[rec.ID] = true
				if before[rec.ID] {
					continue
				}
				recs = append(recs, rec)
				d := rec.Data
				if rec.Type != "straza.audit.tool" || d["effect"] != policy.EffectDeny || d["ruleId"] != "revoked" || d["reason"] != row.reason ||
					d["session"] != first.ID || d["event"] != ev.Kind || d["command"] != ev.Command ||
					d["harness"] != "claude-code/2.1.0" || d["snapshot"] != first.SnapshotID {
					t.Fatalf("record %s %v, want the deny of the revoked session %s", rec.Type, d, first.ID)
				}
			}
			if len(ids) != len(recs)+len(before) {
				t.Fatalf("%d records under %d ids, want one id each and the %d spooled before the revoke", len(recs), len(ids), len(before))
			}
			if row.flood {
				lost := calls - len(recs)
				if len(recs) == 0 || lost == 0 {
					t.Fatalf("%d of %d records spooled, want the spool to fill and the rest to be counted", len(recs), calls)
				}
				acct.kickDrain()
				waitFor(t, "the loss ledger", func() bool {
					st := spool.Dropped(acct.dir)
					return st.Unwritten == lost && st.Full == lost
				})
				if got := logged(r, spoolFullLine); got != 1 {
					t.Fatalf("the service log holds %d lines of a full spool, want 1 for the one fill", got)
				}
				return
			}
			if row.full {
				if got := r.s.Status(alice).Spool.Dropped; got != calls {
					t.Fatalf("status dropped = %d, want the %d records the spool could not take", got, calls)
				}
				if err := os.Chmod(acct.dir, 0o700); err != nil { // #nosec G302 -- a test's own folder
					t.Fatal(err)
				}
				acct.kickDrain()
				waitFor(t, "the loss ledger", func() bool { return spool.Dropped(acct.dir).Unwritten == calls })
				if st := spool.Dropped(acct.dir); st.Full != 0 || logged(r, spoolFullLine) != 0 {
					t.Fatalf("ledger %+v and %d lines of a full spool for writes the folder refused, want neither", st, logged(r, spoolFullLine))
				}
				return
			}
			if row.records == 0 {
				return
			}
			r.srv.with(func() { r.srv.refreshRefuse, r.srv.checkinRefuse = "", "" })
			if _, err := r.start(alice, "w2"); err != nil {
				t.Fatal(err)
			}
			r.waitDrained(t, alice)
			r.srv.with(func() {
				if r.srv.batches != len(recs) {
					t.Errorf("strazad took %d records, want the %d of the revoked window", r.srv.batches, len(recs))
				}
			})
		})
	}
}

// TestCaptureCountedInRevokedWindow pins a prompt or a reply the capture
// route refuses because the server revoked its window. The caller gets the
// revoked sentence and the spool holds no record of it. Each call
// is counted once in the loss ledger as a capture refused in a revoked
// window, and strazad gets the count in refusedCalls with its own sentence
// once another window holds a live session. A window the service holds no
// session for, and a live window, count nothing.
func TestCaptureCountedInRevokedWindow(t *testing.T) {
	rows := []struct {
		name    string
		kind    string
		window  string // the window the captures name
		revoked bool
		calls   int
		code    int
		counted int
	}{
		{"a prompt in a revoked window", localapi.CapturePrompt, "w1", true, 1, http.StatusForbidden, 1},
		{"a reply in a revoked window", localapi.CaptureReply, "w1", true, 1, http.StatusForbidden, 1},
		{"three captures in a revoked window", localapi.CapturePrompt, "w1", true, 3, http.StatusForbidden, 3},
		{"a prompt in a window with no session", localapi.CapturePrompt, "w9", true, 1, http.StatusConflict, 0},
		{"a prompt in a live window", localapi.CapturePrompt, "w1", false, 1, http.StatusNoContent, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.s.pushCheck = 20 * time.Millisecond
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			a := newAPI(r.s, Options{Log: slog.New(slog.DiscardHandler)})
			acct := r.s.account(alice.UID)
			if row.revoked {
				r.srv.pushEvents <- "revocation"
				waitFor(t, "w1's revocation", func() bool {
					for _, ss := range r.s.Status(alice).Sessions {
						if ss.Harness.Session == "w1" {
							return ss.Revoked != ""
						}
					}
					return false
				})
			}
			h := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: row.window}
			for i := range row.calls {
				w := serveAs(a, alice.UID, http.MethodPost, localapi.RouteCapture, localapi.CaptureRequest{Harness: h, Kind: row.kind, Text: "the text"})
				if w.Code != row.code || row.code == http.StatusForbidden && refusalOf(t, w) != revokedSentence("kill-switch push from the server") {
					t.Fatalf("call %d answered %d %q, want %d", i+1, w.Code, w.Body.String(), row.code)
				}
			}
			if row.code != http.StatusNoContent {
				if got := spooled(t, acct.dir); len(got) != 0 {
					t.Fatalf("the spool holds %d records of refused captures, want none", len(got))
				}
			}
			if st := spool.Dropped(acct.dir); st.Refused != row.counted || st.RevokedCaptures != row.counted || st.Events != row.counted {
				t.Fatalf("ledger = %+v, want %d captures refused in a revoked window, each counted once", st, row.counted)
			}
			if row.counted == 0 {
				return
			}
			if _, err := r.start(alice, "w2"); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the loss record taken", func() bool {
				acct.kickDrain()
				return r.s.Status(alice).Spool.Dropped == 0
			})
			losses, _ := lossUploads(r)
			if len(losses) != 1 {
				t.Fatalf("strazad took %d loss records, want 1", len(losses))
			}
			texts := "1 prompt or reply"
			if row.counted > 1 {
				texts = strconv.Itoa(row.counted) + " prompts or replies"
			}
			for _, data := range losses {
				reason, _ := data["reason"].(string)
				if data["refusedCalls"] != float64(row.counted) || data["droppedRecords"] != float64(row.counted) ||
					!strings.HasSuffix(reason, " It did not record "+texts+", because the session was revoked before the text reached it. That text is not in the recording."+
						" That audit is lost. Look for the gap in this user's other records.") ||
					strings.Contains(reason, "as many decide and capture calls running") {
					t.Errorf("loss record %v, want %d refused calls named as captures of a revoked window", data, row.counted)
				}
			}
		})
	}
}

// TestPromptCountedInRevokedWindow pins the prompt.submit event the decide
// route refuses because the server revoked its window. The hook sends no
// capture after that refusal, so the service counts the prompt itself, once
// for each event, in the loss ledger as a capture refused in a revoked
// window, when the policy it holds records the session's conversations. It
// asks strazad nothing for that. With recording off, with no policy held, for
// any other event and in a window that is live or that holds no session, it
// counts nothing, and a tool call keeps its own record.
func TestPromptCountedInRevokedWindow(t *testing.T) {
	const live, noSession = "live", "no session"
	rows := []struct {
		name     string
		mode     string // the capture mode of the policy, none when empty
		event    string
		window   string // what the window is, revoked when empty
		nameless bool   // the hook names no window
		noPolicy bool   // the service holds no snapshot
		calls    int
		counted  int
		records  int
	}{
		{name: "recording on", mode: policy.CaptureModeVerbatim, event: policy.EventPromptSubmit, calls: 1, counted: 1},
		{name: "recording on in redact mode", mode: policy.CaptureModeRedact, event: policy.EventPromptSubmit, calls: 1, counted: 1},
		{name: "three prompts", mode: policy.CaptureModeVerbatim, event: policy.EventPromptSubmit, calls: 3, counted: 3},
		{name: "a hook that names no window", mode: policy.CaptureModeVerbatim, event: policy.EventPromptSubmit, nameless: true, calls: 1, counted: 1},
		{name: "recording off", event: policy.EventPromptSubmit, calls: 1},
		{name: "no policy held", mode: policy.CaptureModeVerbatim, event: policy.EventPromptSubmit, noPolicy: true, calls: 1},
		{name: "a tool call with recording on", mode: policy.CaptureModeVerbatim, event: policy.EventToolPre, calls: 1, records: 1},
		{name: "the end of a turn", mode: policy.CaptureModeVerbatim, event: policy.EventSessionEnd, calls: 1},
		{name: "a live window", mode: policy.CaptureModeVerbatim, event: policy.EventPromptSubmit, window: live, calls: 1},
		{name: "a window with no session", mode: policy.CaptureModeVerbatim, event: policy.EventPromptSubmit, window: noSession, calls: 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.srv.serveDoc(t, captureDoc(row.mode))
			r.srv.with(func() { r.srv.roles = []string{"dev"} })
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			acct := r.s.account(alice.UID)
			h, code := localapi.Harness{Name: "claude-code", Version: "2.1.0", Session: "w1"}, http.StatusForbidden
			switch row.window {
			case live:
				code = http.StatusOK
			case noSession:
				h.Session, code = "w9", http.StatusConflict
			default:
				r.revokeWindow(t, alice, "w1")
			}
			if row.nameless {
				h.Session = ""
			}
			if row.noPolicy {
				acct.mu.Lock()
				acct.snap = nil
				acct.mu.Unlock()
			}
			a := newAPI(r.s, Options{Log: slog.New(slog.DiscardHandler)})
			sent := len(r.sent.carrying(""))
			for i := range row.calls {
				w := serveAs(a, alice.UID, http.MethodPost, localapi.RouteDecide,
					localapi.DecideRequest{Harness: h, Event: policy.Event{Kind: row.event, Tool: policy.ToolShellExec}})
				if w.Code != code {
					t.Fatalf("call %d answered %d %q, want %d", i+1, w.Code, w.Body.String(), code)
				}
			}
			if now := r.sent.carrying(""); len(now) != sent {
				t.Errorf("the decides sent strazad %q, want nothing", now[sent:])
			}
			if st := spool.Dropped(acct.dir); st.Refused != row.counted || st.RevokedCaptures != row.counted || st.Events != row.counted {
				t.Errorf("ledger = %+v, want %d captures refused in a revoked window, each counted once", st, row.counted)
			}
			if got := spooled(t, acct.dir); len(got) != row.records {
				t.Errorf("the spool holds %d records, want %d", len(got), row.records)
			}
		})
	}
}

// serveDoc makes a snapshot of the policy document doc the one strazad
// serves.
func (f *fakeStrazad) serveDoc(t *testing.T, doc string) {
	t.Helper()
	snap, err := policy.Compile(policy.CompileInput{Documents: [][]byte{[]byte(doc)}, LocalDefault: policy.EffectAllow, MaxAge: 900, CreatedUnix: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snap, _, err = snap.Sign("k1", f.snapPriv); err != nil {
		t.Fatal(err)
	}
}

// spooledRecord is one line of a spool.
type spooledRecord struct {
	ID   string         `json:"id"`
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

// spoolFiles returns the parked files of the spool in dir and then its live
// file.
func spoolFiles(t *testing.T, dir string) []string {
	t.Helper()
	parked, err := filepath.Glob(filepath.Join(dir, "audit-pending-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return append(parked, filepath.Join(dir, spoolFile))
}

// spoolBytes returns the bytes of the spool in dir, its parked files and
// its live file together.
func spoolBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	for _, p := range spoolFiles(t, dir) {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// spooled returns the records of the spool in dir, its parked files first.
// A drain may park the live file under a new name, or remove a parked file,
// while it reads, and a record would then go unread. So it reads again until
// the parked files are the same before and after one read.
func spooled(t *testing.T, dir string) []spooledRecord {
	t.Helper()
	for range 100 {
		files := spoolFiles(t, dir)
		var out []spooledRecord
		for _, p := range files {
			out = append(out, spoolRecords(t, p)...)
		}
		if slices.Equal(files, spoolFiles(t, dir)) {
			return out
		}
	}
	t.Fatalf("the spool in %s changed during each of 100 reads", dir)
	return nil
}

// spoolRecords returns the records of the spool file at path, none when it
// is gone.
func spoolRecords(t *testing.T, path string) []spooledRecord {
	t.Helper()
	f, err := os.Open(path) // #nosec G304 -- a test's own spool
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []spooledRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var rec spooledRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("spool line %q: %v", sc.Text(), err)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
