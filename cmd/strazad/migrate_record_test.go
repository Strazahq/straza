package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// stepDownRecords answers the data of each unpublished database.step-down
// record in the outbox of the database at path, oldest first.
func stepDownRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT ce FROM events_outbox WHERE subject = 'straza.audit.admin' AND published = 0 ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []map[string]any
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var ce struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &ce); err != nil {
			t.Fatal(err)
		}
		if ce.Data["action"] == "database.step-down" {
			out = append(out, ce.Data)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMigrateCommandRecordsEachStepDown pins that the command leaves one
// record for each step down it takes and none for any other run: the way
// from the newest migration to 53 leaves one for each migration, the one of
// migration 54 names the REST server that went, and a run that finds the
// database there, a run that is refused and a move up leave no more.
func TestMigrateCommandRecordsEachStepDown(t *testing.T) {
	path, head := migratedStore(t)
	st, err := store.Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: path}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Apps().Create(context.Background(), store.App{Name: "pay-api", RuntimeKind: "rest"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	migrate := func(to int) error {
		_, err := runStrazad(t, "migrate", "--store-dsn", path, "--to", strconv.Itoa(to))
		return err
	}
	for to := head - 1; to >= 53; to-- {
		if err := migrate(to); err != nil {
			t.Fatalf("migrate --to %d: %v", to, err)
		}
	}
	got := stepDownRecords(t, path)
	if len(got) != head-53 {
		t.Fatalf("%d records after %d steps down: %v", len(got), head-53, got)
	}
	for i, data := range got {
		if from := float64(head - i); data["from"] != from || data["to"] != from-1 || data["reason"] != "run on the server host with strazad migrate --to" {
			t.Errorf("record %d = %v, want the step from %v to %v", i, data, from, from-1)
		}
	}
	last := got[len(got)-1]
	if want := map[string]any{"apps": 1.0, "roles": 1.0}; !reflect.DeepEqual(last["removed"], want) ||
		!reflect.DeepEqual(last["apps"], []any{"pay-api"}) || !reflect.DeepEqual(last["roles"], []any{"mcp-admin-pay-api"}) {
		t.Errorf("the record of the step from 54 = %v, want the server pay-api and its admin role", last)
	}
	for _, run := range []struct {
		name    string
		to      int
		refused bool
	}{{"a run that finds the database there", 53, false}, {"a move of two steps down", 51, true}, {"a move up", head, false}} {
		if err := migrate(run.to); (err != nil) != run.refused {
			t.Fatalf("%s: %v", run.name, err)
		}
		if n := len(stepDownRecords(t, path)); n != len(got) {
			t.Errorf("%s left %d records, want the %d from before", run.name, n, len(got))
		}
	}
}
