package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/spine"
)

// tablesWith answers each table of app's database that holds text in any
// column, with how many rows do.
func tablesWith(t *testing.T, app *App, text string) map[string]int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(app.cfg.Store.DSN))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT m.name, c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	where := map[string][]string{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		where[table] = append(where[table], fmt.Sprintf(`instr(CAST("%s" AS TEXT), $1) > 0`, column))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for table, columns := range where {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM "`+table+`" WHERE `+strings.Join(columns, " OR "), text).Scan(&n); err != nil { //nolint:gosec // the names come from the schema
			t.Fatalf("%s: %v", table, err)
		}
		if n > 0 {
			found[table] = n
		}
	}
	return found
}

// TestRetentionDeletesEveryCopy pins that the words of a recorded prompt and
// reply are nowhere once the retention has passed: not in a table, not on
// the audit stream and not among the events a sink parked. The other audit
// records stay on the stream, and the other parked events stay parked.
func TestRetentionDeletesEveryCopy(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) { c.Governance.CaptureRetention = time.Hour })
	seedIdentity(t, app)
	token, session := checkinToken(t, app, base)
	const words = "the words that have to go"
	event := func(id, kind string, data map[string]any) map[string]any {
		return map[string]any{"specversion": "1.0", "id": id, "type": "straza.audit." + kind, "source": "straza",
			"time": time.Now().UTC().Format(time.RFC3339Nano), "data": data}
	}
	batch := map[string]any{"events": []any{
		event("p", "prompt", map[string]any{"content": words, "mode": "verbatim", "contentHash": "sha256:aaaa"}),
		event("r", "reply", map[string]any{"content": "I heard " + words, "mode": "verbatim", "contentHash": "sha256:bbbb"}),
		event("t", "tool", map[string]any{"event": "tool.pre", "tool": "shell.exec", "effect": "allow"}),
	}}
	if code, _ := postJSONAuth(t, base+"/v1/audit/batch", token, batch); code != http.StatusOK {
		t.Fatalf("the upload answered %d", code)
	}
	// onStream answers how many messages of subject the audit stream holds.
	onStream := func(subject string) uint64 {
		c, err := app.bus.SinkConsumer(t.Context(), "STRAZA_AUDIT", "probe-"+strings.ReplaceAll(subject, ".", "-"), []string{subject})
		if err != nil {
			t.Fatal(err)
		}
		return c.CachedInfo().NumPending
	}
	stored := func() bool {
		turns, err := app.store.Conversations().ListBySession(t.Context(), session, 0)
		if err != nil {
			t.Fatal(err)
		}
		chained := 0
		for _, rec := range waitForAudit(t, app, 1) {
			for _, id := range []string{`"id":"p"`, `"id":"r"`, `"id":"t"`} {
				if strings.Contains(rec.CE, id) {
					chained++
				}
			}
		}
		return len(turns) == 2 && chained == 3
	}
	for end := time.Now().Add(10 * time.Second); !stored(); time.Sleep(30 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("setup: the upload was not stored and chained in 10 s")
		}
	}
	if found := tablesWith(t, app, words); found["conversation_turns"] != 2 || found["events_outbox"] != 2 {
		t.Fatalf("setup: the words stand in %v, want both in conversation_turns and in events_outbox", found)
	}
	for _, kind := range []string{"prompt", "tool"} {
		raw, err := json.Marshal(spine.DeadLetterRecord{Sink: "siem", Subject: "straza.audit." + kind, ParkedAt: time.Now(), CE: json.RawMessage(`{"data":{"content":"` + words + `"}}`)})
		if err != nil {
			t.Fatal(err)
		}
		if err := app.bus.ParkDeadLetter(t.Context(), "siem", raw); err != nil {
			t.Fatal(err)
		}
	}

	// The outbox keeps a row until a pass found its record in audit_log.
	later := time.Now().Add(2 * time.Hour)
	app.newAuditGaps().turn(t.Context(), later)
	app.retentionPass(t.Context(), later)
	if !app.streamPurgeTurn(t.Context(), later) {
		t.Error("the one replica did not run the pass over NATS")
	}

	if found := tablesWith(t, app, words); len(found) != 0 {
		t.Errorf("after the retention the words still stand in %v", found)
	}
	for subject, want := range map[string]bool{"straza.audit.prompt": false, "straza.audit.reply": false, "straza.audit.tool": true} {
		if n := onStream(subject); (n > 0) != want {
			t.Errorf("after the retention the stream holds %d messages of %s, want any: %v", n, subject, want)
		}
	}
	if n, err := app.bus.DeadLetterCount(t.Context(), "siem"); err != nil || n != 1 {
		t.Errorf("after the retention %d events are parked, %v, want the one that is no recording", n, err)
	}
}

// TestRetentionSaysWhatItCouldNotDelete pins the lines of a pass whose
// database and message stream refuse: one for each copy of the recorded text
// that is still there.
func TestRetentionSaysWhatItCouldNotDelete(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	var logs bytes.Buffer
	pass := &App{cfg: app.cfg, store: app.store, bus: app.bus, metrics: app.metrics, log: slog.New(slog.NewJSONHandler(&logs, nil))}
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(app.cfg.Store.DSN))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`ALTER TABLE events_outbox RENAME TO events_outbox_gone`); err != nil {
		t.Fatal(err)
	}
	setOutboxMark(t, app, time.Now())
	app.bus.Close()

	pass.retentionPass(t.Context(), time.Now())
	pass.purgeStreams(t.Context(), time.Now())

	for _, line := range []string{streamPurgeFailedMsg, parkedPurgeFailedMsg, outboxPruneFailedMsg} {
		if n := strings.Count(logs.String(), line); n != 1 {
			t.Errorf("the pass logged %q %d times, want once in\n%s", line, n, logs.String())
		}
	}
}
