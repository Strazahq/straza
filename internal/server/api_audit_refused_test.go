package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// refusedReason is the reason of the audit.refused record for a named
// session, with why in the words of its log line.
func refusedReason(why string) string {
	return "strazad refused these records because the session they name " + why + ". The client has deleted them, so this record is their only trace."
}

// chainedRefusal is one audit.refused record as the chain holds it.
type chainedRefusal struct {
	ID     string         `json:"id"`
	Type   string         `json:"type"`
	Source string         `json:"source"`
	Data   map[string]any `json:"data"`
}

// chainedRefusals answers the audit.refused records on the chain, oldest
// first, once a control record of uploader has landed behind them.
func (r spoolRig) chainedRefusals(t *testing.T, uploader store.Session) []chainedRefusal {
	t.Helper()
	control := "control-" + uuid.NewString()
	if code, out := r.upload(t, uploader, spooled{control, control, ""}); code != http.StatusOK {
		t.Fatalf("control upload = %d %v", code, out)
	}
	waitChainData(t, r.app, control)
	recs, err := r.app.store.Audit().List(context.Background(), 0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	var out []chainedRefusal
	for _, rec := range recs {
		var ce chainedRefusal
		if json.Unmarshal([]byte(rec.CE), &ce) == nil && ce.Data["event"] == "audit.refused" {
			out = append(out, ce)
		}
	}
	return out
}

// forEachSpoolRig runs fn over a spoolRig on SQLite and, when
// STRAZA_TEST_POSTGRES_DSN is set, on a Postgres database of its own.
func forEachSpoolRig(t *testing.T, fn func(t *testing.T, r spoolRig)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		fn(t, newSpoolRig(t))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		dsn := freshPostgresDSN(t)
		fn(t, newSpoolRig(t, func(cfg *config.Config) { cfg.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn} }))
	})
}

// TestRefusedUploadIsOnTheChain pins the audit.refused record: an upload
// with records that strazad refused leaves one record for each session they
// name, for each of the five reasons, under the uploader, with the count and
// the first record's id, also when every record of the upload was refused.
// The upload answers as before, the refused records reach the chain in no
// form, and the same upload sent again adds no record.
func TestRefusedUploadIsOnTheChain(t *testing.T) {
	t.Parallel()
	forEachSpoolRig(t, func(t *testing.T, r spoolRig) {
		kim, joe := seedIdentity(t, r.app), r.user(t, "joe", store.UserTypeHuman)
		kimB := r.session(t, kim.ID, "dev-kim")
		laptop, console, joeA := r.session(t, kim.ID, "dev-kim-laptop"), r.session(t, kim.ID, ""), r.session(t, joe.ID, "dev-joe")
		unknown, long := uuid.NewString(), strings.Repeat("x", 200)
		// bad names a session that is refused, and why it is.
		type bad struct{ session, why string }
		reasons := []bad{
			{"no-such-session", refusedMalformed.why}, {unknown, refusedUnknown.why}, {joeA.ID, refusedOtherUser.why},
			{console.ID, refusedNoDevice.why}, {laptop.ID, refusedOtherDevice.why},
		}
		seen := 0
		check := func(name string, accepted, refused int, recs []spooled, want ...map[string]any) {
			t.Helper()
			for sent := range 2 {
				code, out := r.upload(t, kimB, recs...)
				if code != http.StatusOK || len(out) != 2 || out["accepted"] != float64(accepted) || out["refused"] != float64(refused) {
					t.Fatalf("%s, sent %d times before = %d %v, want 200 with accepted %d and refused %d", name, sent, code, out, accepted, refused)
				}
			}
			got := r.chainedRefusals(t, kimB)
			if len(got) != seen+len(want) {
				t.Fatalf("%s, sent twice, left %d refusal records, want %d: %v", name, len(got)-seen, len(want), got[seen:])
			}
			for i, w := range want {
				w["event"], w["session"], w["user"], w["harness"] = "audit.refused", kimB.ID, kim.ID, "claude-code"
				rec := got[seen+i]
				if g := string(mustJSON(rec.Data)); g != string(mustJSON(w)) {
					t.Errorf("%s: record %d\n got %s\nwant %s", name, i, g, mustJSON(w))
				}
				if rec.Type != "straza.audit.tool" || rec.Source != r.app.instance || rec.ID == "" {
					t.Errorf("%s: the record is %s of %s with the id %q, want a straza.audit.tool of %s", name, rec.Type, rec.Source, rec.ID, r.app.instance)
				}
			}
			seen = len(got)
		}
		refusal := func(b bad, count int, first string) map[string]any {
			return map[string]any{"namedSession": b.session, "refusedRecords": count, "firstRecord": first, "reason": refusedReason(b.why)}
		}
		for i, b := range reasons {
			id := fmt.Sprintf("only-%d", i)
			check("an upload of one record of a session that "+b.why, 0, 1, []spooled{{id, id, b.session}}, refusal(b, 1, id))
		}
		check("good and bad records", 2, 3, []spooled{{"mix-1", "mix-1", ""}, {"mix-2", "mix-2", joeA.ID}, {"mix-3", "mix-3", unknown}, {"mix-4", "mix-4", kimB.ID}, {"mix-5", "mix-5", joeA.ID}},
			refusal(reasons[2], 2, "mix-2"), refusal(reasons[1], 1, "mix-3"))
		check("a later upload that names the same session", 0, 1, []spooled{{"later-1", "later-1", joeA.ID}}, refusal(reasons[2], 1, "later-1"))
		cut := strings.Repeat("x", 64) + "..."
		check("a long session name and a long id", 0, 1, []spooled{{long, "long-1", long}}, refusal(bad{cut, refusedMalformed.why}, 1, cut))
		check("no refused record", 1, 0, []spooled{{"good-1", "good-1", ""}})
		for _, command := range []string{"only-0", "only-4", "mix-2", "mix-5", "later-1", "long-1"} {
			if chainData(r.app, command) != nil {
				t.Errorf("the refused record %s is on the chain", command)
			}
		}
	})
}

// TestRefusedUploadRecordCannotBeTaken pins that no client can keep a
// refusal off the chain. The chain holds one record of an id, and the id of
// a refusal follows from what the client sends, so an uploaded record
// never keeps an id of that form. Records without an id cannot be told
// apart, so each of their uploads has a record.
func TestRefusedUploadRecordCannotBeTaken(t *testing.T) {
	t.Parallel()
	r := newSpoolRig(t)
	kim, joe := seedIdentity(t, r.app), r.user(t, "joe", store.UserTypeHuman)
	kimB, joeA := r.session(t, kim.ID, "dev-kim"), r.session(t, joe.ID, "dev-joe")

	taken := refusedUploadID(kimB.ID, joeA.ID, "evil-1")
	if code, out := r.upload(t, kimB, spooled{taken, "takes-the-id", ""}, spooled{"evil-1", "evil-1", joeA.ID}); code != http.StatusOK || out["accepted"] != 1.0 {
		t.Fatalf("upload = %d %v, want 200 with accepted 1", code, out)
	}
	got := r.chainedRefusals(t, kimB)
	if len(got) != 1 || got[0].ID != taken || got[0].Data["firstRecord"] != "evil-1" {
		t.Errorf("the refusal records are %v, want the one of evil-1 under its own id", got)
	}
	if chainData(r.app, "takes-the-id") == nil {
		t.Error("the accepted record is gone with the id it asked for")
	}

	for range 2 {
		if code, _ := r.upload(t, kimB, spooled{"", "no-id", joeA.ID}); code != http.StatusOK {
			t.Fatalf("upload = %d", code)
		}
	}
	got = r.chainedRefusals(t, kimB)
	if len(got) != 3 {
		t.Fatalf("%d refusal records after two uploads of a record without an id, want 3: %v", len(got), got)
	}
	if _, has := got[2].Data["firstRecord"]; has {
		t.Errorf("the record names a first record without an id: %v", got[2].Data)
	}
}

// TestRefusedUploadIDs pins that the id of a refusal is one and the same
// for the same upload and differs with each of its three parts, wherever
// the text of one ends and the next begins.
func TestRefusedUploadIDs(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, part := range [][3]string{{"ses-1", "ses-0", "rec-1"}, {"ses-2", "ses-0", "rec-1"}, {"ses-1", "ses-9", "rec-1"}, {"ses-1", "ses-0", "rec-2"}, {"ses-1", "ses-0rec-1", ""}, {"ses-1", "ses-0r", "ec-1"}} {
		id := refusedUploadID(part[0], part[1], part[2])
		if seen[id] || !strings.HasPrefix(id, "audit.refused:") {
			t.Errorf("the id of %v is %s, want one of its own that starts with audit.refused:", part, id)
		}
		if again := refusedUploadID(part[0], part[1], part[2]); part[2] != "" && again != id {
			t.Errorf("the id of %v is %s and then %s", part, id, again)
		}
		seen[id] = true
	}
}

// batchFault is a store whose InsertBatch fails while fail is set, before it
// writes or, with lost, after the rows were committed.
type batchFault struct {
	store.Store
	mu         sync.Mutex
	fail, lost bool
}

func (s *batchFault) Outbox() store.OutboxRepo { return batchFaultOutbox{s.Store.Outbox(), s} }

type batchFaultOutbox struct {
	store.OutboxRepo
	s *batchFault
}

func (o batchFaultOutbox) InsertBatch(ctx context.Context, events []store.OutboxEvent) (int, error) {
	o.s.mu.Lock()
	fail, lost := o.s.fail, o.s.lost
	o.s.mu.Unlock()
	if !fail {
		return o.OutboxRepo.InsertBatch(ctx, events)
	}
	if lost {
		if _, err := o.OutboxRepo.InsertBatch(ctx, events); err != nil {
			return 0, err
		}
	}
	return 0, context.DeadlineExceeded
}

// TestRefusedUploadWhoseInsertFails pins that the refusal records are stored
// with the accepted records or not at all: an upload whose insert failed
// answers 503 and leaves nothing, and once it is sent again the chain
// holds each record once, also when the failed insert had committed.
func TestRefusedUploadWhoseInsertFails(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	fault := &batchFault{}
	app, base := testAppPreRun(t, []func(*App){func(a *App) {
		a.log = log
		fault.Store, a.store = a.store, fault
	}})
	r := spoolRig{app: app, base: base, logs: logs}
	kim, joe := seedIdentity(t, app), r.user(t, "joe", store.UserTypeHuman)
	kimB, joeA := r.session(t, kim.ID, "dev-kim"), r.session(t, joe.ID, "dev-joe")
	for i, lost := range []bool{false, true} {
		name := fmt.Sprintf("fault-%d", i)
		batch := []spooled{{name + "-good", name + "-good", ""}, {name + "-bad", name + "-bad", joeA.ID}}
		fault.mu.Lock()
		fault.fail, fault.lost = true, lost
		fault.mu.Unlock()
		if code, _ := r.upload(t, kimB, batch...); code != http.StatusServiceUnavailable {
			t.Fatalf("an upload over a failed insert = %d, want 503 so the spool keeps it", code)
		}
		if n := warnLines(logs, "record="+name+"-bad"); n != 0 {
			t.Errorf("%d WARN lines for the refusal of an upload that failed, want none", n)
		}
		fault.mu.Lock()
		fault.fail = false
		fault.mu.Unlock()
		if !lost {
			if got := r.chainedRefusals(t, kimB); len(got) != 0 {
				t.Errorf("a failed insert left the refusal records %v, want none", got)
			}
		}
		if code, out := r.upload(t, kimB, batch...); code != http.StatusOK || out["accepted"] != 1.0 || out["refused"] != 1.0 {
			t.Fatalf("the upload sent again = %d %v, want 200 with one accepted and one refused", code, out)
		}
		got := r.chainedRefusals(t, kimB)
		if len(got) != i+1 || got[i].Data["firstRecord"] != name+"-bad" {
			t.Errorf("the refusal records are %v, want one for each upload", got)
		}
	}
}

// TestRefusedUploadWritesNoMoreThanItSent pins the most a client gets
// written with refusals: one record for each session it names, so never
// more records than the 1000 one upload may hold, each of a bounded size.
func TestRefusedUploadWritesNoMoreThanItSent(t *testing.T) {
	t.Parallel()
	r := newSpoolRig(t)
	kim := seedIdentity(t, r.app)
	kimB := r.session(t, kim.ID, "dev-kim")
	recs := make([]spooled, maxBatchEvents)
	for i := range recs {
		// The worst text there is: JSON writes each of these bytes as six.
		name := strings.Repeat("\x01", 60) + fmt.Sprintf("%04d", i)
		recs[i] = spooled{name, "flood", name}
	}
	began := time.Now()
	code, out := r.upload(t, kimB, recs...)
	if code != http.StatusOK || out["accepted"] != 0.0 || out["refused"] != float64(len(recs)) {
		t.Fatalf("upload = %d %v", code, out)
	}
	rows, err := r.app.store.Outbox().ListRecent(t.Context(), 5000)
	if err != nil {
		t.Fatal(err)
	}
	n, longest := 0, 0
	for _, row := range rows {
		if strings.Contains(row.CE, `"audit.refused"`) {
			n++
			longest = max(longest, len(row.CE))
		}
	}
	t.Logf("%d records, the longest %d bytes, in %s", n, longest, time.Since(began))
	if n != len(recs) || longest > 2048 {
		t.Errorf("%d refusal records of at most %d bytes, want %d of at most 2048", n, longest, len(recs))
	}
}
