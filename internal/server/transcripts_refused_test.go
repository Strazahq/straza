package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/server/metrics"
)

// notRecordedSentence is what a reader is told when the record of their read
// could not be written.
const notRecordedSentence = "strazad could not write the audit record of this read, so it did not send the recorded text. Check that the database takes writes, then try again."

// errDiskFull is what a Postgres without disk space answers an insert.
var errDiskFull = errors.New("could not extend file: No space left on device (SQLSTATE 53100)")

// refuseRecords makes every insert of an admin record fail, or work again.
func (rig *readRig) refuseRecords(refuse bool) {
	rig.fake.set(func() {
		rig.fake.onRecord = nil
		if refuse {
			rig.fake.onRecord = func() error { return errDiskFull }
		}
	})
}

// wantRefusedRead checks that a read answered 503 with the sentence and with
// nothing beside it but the correlation id.
func wantRefusedRead(t *testing.T, what string, code int, body []byte) {
	t.Helper()
	var out map[string]any
	err := json.Unmarshal(body, &out)
	id, _ := out["correlation_id"].(string)
	if err != nil || code != http.StatusServiceUnavailable || len(out) != 2 || out["error"] != notRecordedSentence || id == "" {
		t.Errorf("%s answered %d %s, want 503 with the sentence and the correlation id alone", what, code, body)
	}
}

// TestTranscriptReadIsRefusedWithoutItsRecord pins that no route sends
// recorded text whose record could not be stored, on SQLite: it answers 503
// with one sentence and no part of the text, and the same read works and is
// recorded once the store takes writes again. A read that needs no record,
// because it searched for nothing and its answer holds no text or because
// its record is there already, is answered all the same.
func TestTranscriptReadIsRefusedWithoutItsRecord(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	get := func(path string) (int, []byte) {
		code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, rig.admin, "", nil)
		return code, body
	}
	for _, read := range rig.recordedReads() {
		rig.forgetReads()
		rig.refuseRecords(true)
		if got := recordsDuring(t, rig.app, func() {
			for range 2 {
				code, body := get(read.path)
				wantRefusedRead(t, read.name, code, body)
			}
		}); len(got) != 0 {
			t.Errorf("%s wrote %v, want no record", read.name, got)
		}
		rig.refuseRecords(false)
		if got := recordsDuring(t, rig.app, func() {
			if code, body := get(read.path); code != http.StatusOK {
				t.Errorf("%s after the store took writes again = %d %s", read.name, code, body)
			}
		}); len(got) != 1 {
			t.Errorf("%s wrote %v after the store took writes again, want its record", read.name, got)
		}
		rig.refuseRecords(true)
		if code, body := get(read.path); code != http.StatusOK {
			t.Errorf("%s, whose record is there already, = %d %s, want 200", read.name, code, body)
		}
	}
	rig.fake.set(func() { rig.fake.rows, rig.fake.users, rig.fake.turns = nil, rig.fake.users[1:], rig.fake.turns[1:2] })
	for _, path := range []string{"/v1/admin/sessions/rec-gone/transcript", "/v1/admin/transcripts/search?user=nobody", "/v1/admin/conversations", "/v1/admin/conversations/users"} {
		if code, body := get(path); code != http.StatusOK {
			t.Errorf("GET %s, whose answer holds no text, = %d %s, want 200", path, code, body)
		}
	}
}

// TestTranscriptReadIsRefusedOnAFullPostgres pins the same against a
// Postgres that refuses the insert as one without disk space does, with
// SQLSTATE 53100.
func TestTranscriptReadIsRefusedOnAFullPostgres(t *testing.T) {
	t.Parallel()
	dsn := freshPostgresDSN(t)
	rig := newReadRig(t, func(c *config.Config) { c.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn} })
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	exec := func(statement string) {
		t.Helper()
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/v1/admin/transcripts/search?user=lin"
	exec(`CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = '53100'; END $$`)
	exec(`CREATE TRIGGER full_disk BEFORE INSERT ON events_outbox FOR EACH ROW EXECUTE FUNCTION full_disk()`)
	code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, rig.admin, "", nil)
	wantRefusedRead(t, "a read on a full disk", code, body)
	exec(`DROP TRIGGER full_disk ON events_outbox`)
	if got := recordsDuring(t, rig.app, func() {
		if code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, rig.admin, "", nil); code != http.StatusOK || !strings.Contains(string(body), searchedText) {
			t.Errorf("the read after the disk has room again = %d %s, want 200 with the text", code, body)
		}
	}); len(got) != 1 {
		t.Errorf("the read after the disk has room again wrote %v, want its record", got)
	}
}

// TestTranscriptReadsAtTheSameTime pins that a second read of the same text
// does not go out on the word of a record that is still being written: both
// write their own, and neither is sent when none could be stored.
func TestTranscriptReadsAtTheSameTime(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t)
	for _, path := range []string{"/v1/admin/sessions/rec-1/transcript", "/v1/admin/transcripts/search"} {
		for _, stored := range []bool{true, false} {
			rig.forgetReads()
			writing, hold := make(chan struct{}, 8), make(chan struct{})
			rig.fake.set(func() {
				rig.fake.onRecord = func() error {
					writing <- struct{}{}
					<-hold
					if !stored {
						return errDiskFull
					}
					return nil
				}
			})
			type answer struct {
				code int
				body []byte
			}
			answers := make(chan answer, 2)
			got := recordsDuring(t, rig.app, func() {
				for range 2 {
					go func() {
						code, body, _ := adminBytes(t, http.MethodGet, rig.base+path, rig.admin, "", nil)
						answers <- answer{code, body}
					}()
				}
				for range 2 {
					select {
					case <-writing:
					case a := <-answers:
						t.Errorf("a read of %s answered %d while no record of it was stored", path, a.code)
						answers <- a
					case <-time.After(20 * time.Second):
						t.Fatal("a read neither wrote its record nor answered")
					}
				}
				close(hold)
				for range 2 {
					switch a := <-answers; {
					case !stored:
						wantRefusedRead(t, "a read of "+path, a.code, a.body)
					case a.code != http.StatusOK:
						t.Errorf("a read of %s = %d %s, want 200", path, a.code, a.body)
					}
				}
			})
			if want := map[bool]int{true: 2}[stored]; len(got) != want {
				t.Errorf("two reads of %s at the same time, with the record stored %v, left %d records, want %d", path, stored, len(got), want)
			}
		}
		rig.refuseRecords(false)
	}
}

// TestTranscriptReadWithoutItsRecordIsLogged pins what an operator sees of a
// refused read: one Error line with the sentence and the cause, and no word
// of a change that stands without its record, because nothing was changed
// and no text was sent. So the counter of lost records stays. The next read
// tries again, and a read whose record is there writes none.
func TestTranscriptReadWithoutItsRecordIsLogged(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	outbox := &flakyOutbox{failures: 2} // the insert and its one retry
	app := &App{store: flakyOutboxStore{outbox: outbox}, log: log, metrics: metrics.New(func() float64 { return 0 }, func() float64 { return 0 })}
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/sessions/rec-1/transcript", nil)
	req = req.WithContext(withActor(req.Context(), auditActor{Name: "kim", ID: "u-kim", Via: "session"}))
	for i, want := range []struct {
		sent bool
		code int
		rows int
	}{{false, http.StatusServiceUnavailable, 0}, {true, http.StatusOK, 1}, {true, http.StatusOK, 1}} {
		w := httptest.NewRecorder()
		if sent := app.auditTranscriptRead(w, req, readSession, "rec-1", "u-lin", "lin"); sent != want.sent || w.Code != want.code || len(outbox.rows) != want.rows {
			t.Errorf("read %d may go out %v with the answer %d and %d records, want %+v", i+1, sent, w.Code, len(outbox.rows), want)
		}
	}
	lines := errorRecords(logs)
	if len(lines) != 1 || !strings.Contains(lines[0], notRecordedSentence) || !strings.Contains(lines[0], pgDown.Error()) || !strings.Contains(lines[0], "status=503") {
		t.Errorf("the Error lines are %q, want one with the sentence, the status and the cause", lines)
	}
	if got := counterValue(t, app, "straza_outbox_records_lost_total"); got != 0 {
		t.Errorf("straza_outbox_records_lost_total = %v, want 0", got)
	}
}
