package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/spool"
)

// answerHold holds strazad's answer to the first request for path that the
// service sends once the hold is armed. It reads the answer whole, closes
// entered, and hands the answer on only once release closes, as a slow
// network hands on an answer the server already sent. Every other request
// goes straight through.
type answerHold struct {
	base    http.RoundTripper
	path    string
	armed   atomic.Bool
	first   sync.Once
	entered chan struct{}
	release chan struct{}
	freed   sync.Once
}

// holdAnswer puts a hold for path between r's service and strazad. It must
// run before the service sends anything, and the hold is freed when the
// test ends, before the rig stops.
func holdAnswer(t *testing.T, r *credRig, path string) *answerHold {
	h := &answerHold{base: r.sent.base, path: path, entered: make(chan struct{}), release: make(chan struct{})}
	r.sent.base = h
	t.Cleanup(h.free)
	return h
}

// free hands the held answer on.
func (h *answerHold) free() { h.freed.Do(func() { close(h.release) }) }

func (h *answerHold) RoundTrip(req *http.Request) (*http.Response, error) {
	held := false
	if req.URL.Path == h.path && h.armed.Load() {
		h.first.Do(func() { held = true })
	}
	resp, err := h.base.RoundTrip(req)
	if !held || err != nil {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	close(h.entered)
	<-h.release
	return resp, nil
}

// closed reports whether ch has closed.
func closed(ch <-chan struct{}) func() bool {
	return func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
}

// stateListing returns the mode, size and modification time of every entry
// under dir, by its path in dir.
func stateListing(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[rel] = fmt.Sprintf("%v %d %d", fi.Mode(), fi.Size(), fi.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestCredCloseWaitsForDrain pins that close returns only once a drain
// that was uploading when the service stopped has ended. The drain's
// last write, the last-drain marker, is there when close returns, and the
// state directory, which the next service may own by then, does not change
// afterwards.
func TestCredCloseWaitsForDrain(t *testing.T) {
	r := newCredRig(t)
	hold := holdAnswer(t, r, "/v1/audit/batch")
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	hold.armed.Store(true)
	if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the drain's upload to be answered", closed(hold.entered))
	stopped := make(chan struct{})
	go func() {
		r.stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("close returned while a drain was still uploading")
	case <-time.After(200 * time.Millisecond):
	}
	hold.free()
	waitFor(t, "close to return once the drain ended", closed(stopped))
	user := filepath.Join(r.dir, "u", alice.UID)
	if _, err := os.Stat(filepath.Join(user, spool.LastDrainMarkerName)); err != nil {
		t.Fatalf("the drain's last write was not there when close returned: %v", err)
	}
	before := stateListing(t, r.dir)
	time.Sleep(100 * time.Millisecond)
	if after := stateListing(t, r.dir); !maps.Equal(before, after) {
		t.Fatalf("the state directory changed after close returned:\n%v\nto\n%v", before, after)
	}
}

// TestCredNoDrainAfterClose pins that a record or a refused call that
// reaches a service after it stopped still lands in the spool, and starts
// no drain: no spool file is parked and no loss report is claimed in the
// state directory the next service may own. The account is first used
// after the stop, so its drain loop would start then, and its saved session
// is live and its loss ledger holds a refused call, so a drain would claim
// a report. Each row stops ten services whose drain period is a
// nanosecond, because a drain loop that started after the stop would find
// a tick ready beside the stop and drain or not at random.
func TestCredNoDrainAfterClose(t *testing.T) {
	const tries = 10
	rows := []struct {
		name   string
		note   func(s *credStore) error
		landed func(user string) int // what the notes left in the spool or the ledger
	}{
		{"a record", func(s *credStore) error {
			return s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"})
		}, func(user string) int {
			n, _ := spool.NewSpool(filepath.Join(user, spoolFile)).Pending()
			return n
		}},
		{"a refused call", func(s *credStore) error {
			s.NoteRefused(alice, "decide")
			return nil
		}, func(user string) int { return spool.Dropped(user).Events - 1 }},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.stop()
			user := filepath.Join(r.dir, "u", alice.UID)
			spool.NewSpool(filepath.Join(user, spoolFile)).NoteRefused("capture")
			var last *credStore
			for range tries {
				ctx, cancel := context.WithCancel(context.Background())
				s, err := newCredentials(ctx, Options{StateDir: r.dir, Log: slog.New(slog.DiscardHandler)})
				if err != nil {
					cancel()
					t.Fatal(err)
				}
				s.now, s.drainEvery = r.clock.Now, time.Nanosecond
				cancel()
				s.close()
				if err := row.note(s); err != nil {
					t.Fatalf("%s on a stopped service: %v", row.name, err)
				}
				last = s
			}
			time.Sleep(100 * time.Millisecond)
			if got := row.landed(user); got != tries {
				t.Fatalf("%d of %d notes landed, want every one", got, tries)
			}
			if st := last.Status(alice); len(st.Sessions) != 1 || st.Sessions[0].Revoked != "" || !r.clock.Now().Before(st.Sessions[0].ExpiresAt) {
				t.Fatalf("positive control: the stopped service holds %+v, want one live session a drain would upload with", st.Sessions)
			}
			for _, pattern := range []string{spool.DroppedMarkerName + spool.DroppedReportingSuffix + "*", "audit-pending-*.jsonl"} {
				if found, _ := filepath.Glob(filepath.Join(user, pattern)); len(found) != 0 {
					t.Fatalf("a drain ran after the stop and wrote %v", found)
				}
			}
		})
	}
}

// TestCredStopWinsOverReadyDrain pins that the drain loop of a service that
// has stopped runs no drain, even when a kick or a tick was ready beside
// the stop. The account holds a count of unwritten records, which a drain
// would move into its loss ledger. Each row runs the loop twenty times,
// because the loop's wait picks among ready cases at random.
func TestCredStopWinsOverReadyDrain(t *testing.T) {
	rows := []struct {
		name  string
		every time.Duration // the drain period
		kick  bool          // a kick is ready when the loop starts
	}{
		{"a kick ready beside the stop", time.Hour, true},
		{"a tick ready beside the stop", time.Nanosecond, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			s := &credStore{ctx: ctx, now: time.Now, drainEvery: row.every, log: slog.New(slog.DiscardHandler)}
			for i := range 20 {
				dir := t.TempDir()
				a := &account{dir: dir, spool: spool.NewSpool(filepath.Join(dir, spoolFile)), kick: make(chan struct{}, 1)}
				a.unwritten.add(time.Now())
				if row.kick {
					a.kickDrain()
				}
				s.drains.Add(1)
				s.drainLoop(a)
				if a.unwritten.n != 1 || spool.Dropped(dir).Events != 0 {
					t.Fatalf("run %d: a drain ran after the stop and moved the unwritten count into the ledger", i+1)
				}
			}
		})
	}
}

// TestCredSnapshotNotWrittenAfterClose pins that a service that has begun
// to stop does not keep a fetched snapshot on disk, because the next
// service may already own the state directory, whether the fetch runs on a
// request after the stop or is a pulse whose answer lands after it. The
// stopping service still holds the newer policy in memory, which shows the
// fetch landed.
func TestCredSnapshotNotWrittenAfterClose(t *testing.T) {
	rows := []struct {
		name  string
		fetch func(t *testing.T, r *credRig, hold *answerHold, old *credStore, a *account, hs *heldSession)
	}{
		{"a fetch on a request after the stop", func(t *testing.T, r *credRig, _ *answerHold, old *credStore, a *account, hs *heldSession) {
			r.stop()
			if _, err := old.fetchAndAdopt(context.Background(), a, a.tokenOf(hs), a.heldID()); err != nil {
				t.Fatalf("the fetch after the stop: %v", err)
			}
		}},
		{"a renewal on a request after the stop", func(t *testing.T, r *credRig, _ *answerHold, old *credStore, a *account, hs *heldSession) {
			r.stop()
			old.renew(context.Background(), a, hs, true)
		}},
		{"a pulse whose answer lands after the stop", func(t *testing.T, r *credRig, hold *answerHold, old *credStore, a *account, hs *heldSession) {
			r.clock.Advance(snapshotLag() + time.Second)
			hold.armed.Store(true)
			old.pulse(a, a.tokenOf(hs))
			waitFor(t, "the pulse's fetch to be answered", closed(hold.entered))
			r.stop()
			hold.free()
			waitFor(t, "the pulse to end", func() bool {
				a.mu.Lock()
				defer a.mu.Unlock()
				return !a.pulsing
			})
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			hold := holdAnswer(t, r, "/v1/snapshot")
			r.enroll(alice)
			ses, err := r.start(alice, "w1")
			if err != nil {
				t.Fatal(err)
			}
			old := r.s
			a, hs, err := old.held(ses)
			if err != nil {
				t.Fatal(err)
			}
			blob := filepath.Join(r.dir, "u", alice.UID, snapshotFile)
			before, err := os.ReadFile(blob)
			if err != nil {
				t.Fatal(err)
			}
			serveDenyAll(t, r)
			row.fetch(t, r, hold, old, a, hs)
			if a.heldID() != r.srv.snapID() {
				t.Fatalf("positive control: the stopping service holds %.12s, want the newer %.12s it fetched", a.heldID(), r.srv.snapID())
			}
			if after, err := os.ReadFile(blob); err != nil || !bytes.Equal(after, before) {
				t.Fatalf("the stopped service wrote the snapshot it fetched: %v", err)
			}
		})
	}
}

// TestCredLoadAfterCloseWritesNothing pins that an account a service first
// loads after it has begun to stop changes nothing in the state directory,
// which the next service may already own: no file is removed, rewritten or
// added, no modification time moves, and no push stream starts. Each row
// leaves a state that load acts on in a running service, and its control
// checks that the stopped service still read that state and holds it.
func TestCredLoadAfterCloseWritesNothing(t *testing.T) {
	rows := []struct {
		name    string
		setup   func(t *testing.T, r *credRig, user string)
		control func(st localapi.Status) bool
	}{
		{"a temp file a crash left beside the saved sessions", func(t *testing.T, _ *credRig, user string) {
			if err := os.WriteFile(filepath.Join(user, "."+sessionsFile+".tmp-left-by-a-crash"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, func(st localapi.Status) bool { return len(st.Sessions) == 1 }},
		{"a machine cloned after the enrollment", func(t *testing.T, r *credRig, _ string) {
			if err := os.WriteFile(r.machine, []byte("machine-two\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, func(st localapi.Status) bool { return st.Enrollment != nil && st.Enrollment.MachineChanged }},
		{"a key check-in left in flight", func(t *testing.T, r *credRig, user string) {
			path := filepath.Join(user, recordFile)
			rec, err := readRecord(path)
			if err != nil || rec == nil {
				t.Fatalf("read the record: %v", err)
			}
			rec.InFlight, rec.InFlightNonceAt = rec.Counter+1, r.clock.Now()
			if err := writeRecord(path, *rec); err != nil {
				t.Fatal(err)
			}
		}, func(st localapi.Status) bool { return st.Enrollment != nil && !st.Enrollment.WaitUntil.IsZero() }},
		{"a live saved session, whose push stream would start", func(*testing.T, *credRig, string) {},
			func(st localapi.Status) bool { return len(st.Sessions) == 1 && st.Sessions[0].Push == localapi.PushOff }},
		{"a saved session past the forget rule", func(_ *testing.T, r *credRig, _ string) {
			r.clock.Advance(300*time.Second + forgetAfter + time.Second)
		}, func(st localapi.Status) bool { return st.Enrollment != nil && len(st.Sessions) == 0 }},
		{"a saved session pinned to another snapshot", func(t *testing.T, r *credRig, _ string) {
			raw, err := os.ReadFile(r.savedPath(alice))
			var saved savedSessions
			if err != nil || json.Unmarshal(raw, &saved) != nil || len(saved.Sessions) != 1 {
				t.Fatalf("read the saved sessions: %v", err)
			}
			saved.Sessions[0].SnapshotID = "an-older-snapshot"
			if raw, err = json.Marshal(saved); err != nil {
				t.Fatal(err)
			}
			if err := writeFileAtomic(r.savedPath(alice), raw); err != nil {
				t.Fatal(err)
			}
		}, func(st localapi.Status) bool {
			return len(st.Sessions) == 1 && st.Sessions[0].SnapshotID != "an-older-snapshot"
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.stop()
			row.setup(t, r, filepath.Join(r.dir, "u", alice.UID))
			ctx, cancel := context.WithCancel(context.Background())
			s, err := newCredentials(ctx, Options{StateDir: r.dir, Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			s.now = r.clock.Now
			cancel()
			s.close()
			before := stateListing(t, r.dir)
			st := s.Status(alice)
			if after := stateListing(t, r.dir); !maps.Equal(before, after) {
				t.Fatalf("the account first loaded after the stop changed the state directory:\n%v\nto\n%v", before, after)
			}
			if !row.control(st) {
				t.Fatalf("the stopped service holds %+v, want what load read and no push stream", st)
			}
		})
	}
}
