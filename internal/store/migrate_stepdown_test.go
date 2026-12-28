package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// stepRecords collects the facts of each step down and makes one outbox
// event of each, as the function strazad migrate passes does. With fail set
// it answers that error in place of an event.
type stepRecords struct {
	got  []StepDown
	fail error
}

func (r *stepRecords) event(d StepDown) (OutboxEvent, error) {
	if r.fail != nil {
		return OutboxEvent{}, r.fail
	}
	r.got = append(r.got, d)
	raw, err := json.Marshal(map[string]any{"data": map[string]any{"from": d.From, "to": d.To}})
	return OutboxEvent{Subject: "straza.audit.admin", CE: string(raw)}, err
}

// outboxRows answers the CE of each unpublished outbox row, oldest first.
func outboxRows(t *testing.T, sq *sqlStore) []string {
	t.Helper()
	ces, err := sq.texts(context.Background(), sq.db, `SELECT ce FROM events_outbox WHERE published = FALSE AND attempts = 0 AND id <> '' ORDER BY created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	return ces
}

// stepTo moves sq down to version, one step at a time, with no record.
func stepTo(t *testing.T, sq *sqlStore, version uint) {
	t.Helper()
	SetStepDownRecord(sq, nil)
	for v, _ := schemaVersion(t, sq); v > version; v-- {
		if got, err := sq.MigrateTo(context.Background(), v-1); err != nil || got != v-1 {
			t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
		}
	}
}

// seedRestServer stores a server of the runtime kind rest with a row in
// every table its undo deletes from, a second one that was removed before,
// and a remote server with the same rows, which stays.
func seedRestServer(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	sq := s.(*sqlStore)
	seedUserIDs(t, s, "u-1")
	lead, err := s.Roles().Create(ctx, Role{Name: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, `INSERT INTO knowledge_packs (id, name, created_at, updated_at) VALUES ($1, $2, $3, $4)`,
		"pack-1", "runbook", sq.tArg(now()), sq.tArg(now()))
	for _, kind := range []string{"rest", "remote"} {
		app, err := s.Apps().Create(ctx, App{Name: kind + "-api", RuntimeKind: kind})
		if err != nil {
			t.Fatal(err)
		}
		owned, _, err := s.Roles().CreateOwned(ctx, Role{Name: kind + "-readers", OwnerAppID: app.ID}, `["get_*"]`)
		if err != nil {
			t.Fatal(err)
		}
		storeSecret(t, s, app, CredScopeApp, app.ID)
		storeSecret(t, s, app, CredScopeRole, owned.ID)
		storeSecret(t, s, app, CredScopeUser, "u-1")
		t0 := now()
		if err := s.ObjectLists().Ensure(ctx, app.ID, "repo", "h1", t0); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.ObjectLists().Claim(ctx, app.ID, "pod-a", t0, t0.Add(time.Minute)); err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		if _, err := s.ObjectLists().Replace(ctx, app.ID, "pod-a", "h1", "l1",
			[]ListedObject{{ID: "1", Value: "org/one", Attributes: "{}"}, {ID: "2", Value: "org/two", Attributes: "{}"}},
			Listing{Outcome: ObjectsOK, At: t0, Due: t0}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Roles().Assign(ctx, RoleAssignment{SubjectKind: SubjectUser, SubjectID: "u-1", RoleID: owned.ID}); err != nil {
			t.Fatal(err)
		}
		if err := s.Roles().AddImplication(ctx, lead.ID, owned.ID); err != nil {
			t.Fatal(err)
		}
		execSQL(t, s, `INSERT INTO pack_bindings (role_id, pack_id) VALUES ($1, $2)`, app.AdminRoleID, "pack-1")
		old, err := s.Apps().Create(ctx, App{Name: kind + "-old", RuntimeKind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Apps().SoftDelete(ctx, old.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// seedApproval stores one approval of the set for the arguments key, and
// answers its id.
func seedApproval(t *testing.T, s Store, class, state, set, key string, at time.Time) string {
	t.Helper()
	a, err := s.Approvals().Insert(context.Background(), Approval{Class: class, State: state, SessionID: "s-1", UserID: "u-kim", Username: "kim",
		RuleID: "r-1", SetName: set, ArgvHash: key, Lane: "hook", CreatedAt: at, ExpiresAt: at.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// TestStepDownTellsWhatWent pins on both drivers what the record of each
// step down from 59 to 53 is made of, held against rows the step deletes
// and rows it keeps: the two migrations, the rows that went from each
// table, the names that went from apps and roles, and the requests that
// were pending and are not any more. Each step leaves one unpublished row.
func TestStepDownTellsWhatWent(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		from uint
		// seed stores the rows at from and answers the approvals that go.
		seed func(t *testing.T, s Store) []string
		want StepDown
	}{
		{
			name: "59 deletes the approved requests by tool and keeps every other hourly count", from: 59,
			seed: func(t *testing.T, s Store) []string {
				h := s.AuditHourly()
				if err := h.Start(context.Background(), 0); err != nil {
					t.Fatal(err)
				}
				if err := h.Apply(context.Background(), 0, 3, []HourlyDelta{hd("call", 0, "a", "t", "denied", 1, 1), hd("approval", 0, "", "", "approved", 2, 3),
					hd("approved", 0, "a", "t", "approved", 1, 2), hd("approved", 0, "a", "u", "approved", 1, 3)}, ""); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			want: StepDown{Removed: map[string]int64{"audit_hourly": 2}},
		},
		{
			name: "58 drops the conversations and the calls, and keeps sessions and turns", from: 58,
			seed: func(t *testing.T, s Store) []string {
				ctx := context.Background()
				seedUserIDs(t, s, "u-1")
				for _, id := range []string{"s-1", "s-2"} {
					if _, err := s.Sessions().Create(ctx, Session{ID: id, UserID: "u-1", HarnessName: "claude-code", Conversation: "conv-" + id}); err != nil {
						t.Fatal(err)
					}
					if _, err := s.Conversations().InsertBatch(ctx, []ConversationTurn{
						{CEID: "ce-" + id, SessionID: id, UserID: "u-1", Kind: "prompt", Content: "a question", At: at}}); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.SessionCalls().Start(ctx, 0); err != nil {
					t.Fatal(err)
				}
				if err := s.SessionCalls().Apply(ctx, 0, 3, []SessionCall{{Seq: 1, SessionID: "s-1", At: at, Outcome: CallAllowed},
					{Seq: 2, SessionID: "s-1", At: at, Outcome: CallAllowed}, {Seq: 3, SessionID: "s-2", At: at, Outcome: CallAllowed}}, nil); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			want: StepDown{Removed: map[string]int64{"conversations": 2, "session_calls": 3, "session_calls_cursor": 1}},
		},
		{
			name: "57 deletes the devices that wait or ended", from: 57,
			seed: func(t *testing.T, s Store) []string {
				for i, state := range []string{ApproverAllowed, ApproverPending, ApproverEnded, ApproverPending} {
					insertStateDevice(t, s, "u-kim", state, state, at.Add(time.Duration(i)*time.Second))
				}
				return nil
			},
			want: StepDown{Removed: map[string]int64{"approver_devices": 3}},
		},
		{
			name: "56 drops columns and deletes nothing", from: 56,
			seed: func(t *testing.T, s Store) []string {
				seedUserIDs(t, s, "u-1")
				seedServers(t, s, "demo")
				return nil
			},
			want: StepDown{Removed: map[string]int64{}},
		},
		{
			name: "55 deletes the secrets whose kind their server no longer names", from: 55,
			seed: func(t *testing.T, s Store) []string {
				ctx := context.Background()
				plain, err := s.Apps().Create(ctx, App{Name: "plain", RuntimeKind: "remote"})
				if err != nil {
					t.Fatal(err)
				}
				token, err := s.Apps().Create(ctx, App{Name: "token", RuntimeKind: "rest",
					Manifest: `{"straza":{"runtime":{"kind":"rest"},"credential":{"kind":"service_token"}}}`})
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range []Credential{
					{AppID: plain.ID, Scope: CredScopeApp, OwnerID: plain.ID, Kind: CredServiceToken},
					{AppID: plain.ID, Scope: CredScopeRole, OwnerID: "r-1", Kind: CredStatic},
					{AppID: token.ID, Scope: CredScopeApp, OwnerID: token.ID, Kind: CredStatic},
					{AppID: token.ID, Scope: CredScopeRole, OwnerID: "r-1", Kind: CredServiceToken},
				} {
					c.EncPayload = []byte("not-a-real-secret")
					if _, err := s.Credentials().Create(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			},
			want: StepDown{Removed: map[string]int64{"credentials": 2}},
		},
		{
			name: "54 deletes every rest server with what hangs on it", from: 54,
			seed: func(t *testing.T, s Store) []string { seedRestServer(t, s); return nil },
			want: StepDown{
				Removed: map[string]int64{"apps": 2, "roles": 3, "credentials": 3, "tool_bindings": 1, "role_assignments": 1,
					"role_implications": 1, "pack_bindings": 1, "objects": 2, "object_lists": 1},
				Apps:  []string{"rest-api", "rest-old"},
				Roles: []string{"mcp-admin-rest-api", "mcp-admin-rest-old", "rest-readers"},
			},
		},
		{
			name: "54 names each of more than a hundred servers", from: 54,
			seed: func(t *testing.T, s Store) []string {
				for i := range 120 {
					if _, err := s.Apps().Create(context.Background(), App{Name: fmt.Sprintf("api-%03d", i), RuntimeKind: "rest"}); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			},
			want: StepDown{Removed: map[string]int64{"apps": 120, "roles": 120}, Apps: numbered("api-%03d", 120), Roles: numbered("mcp-admin-api-%03d", 120)},
		},
		{
			name: "53 ends the older of two requests that differ in their set", from: 53,
			seed: func(t *testing.T, s Store) []string {
				gone := []string{
					seedApproval(t, s, "ticket", "pending", "set-a", "v2:call:sha256:one", at),
					seedApproval(t, s, "hold", "pending", "set-a", "v2:call:sha256:two", at),
				}
				seedApproval(t, s, "ticket", "pending", "set-b", "v2:call:sha256:one", at.Add(time.Second))
				seedApproval(t, s, "hold", "pending", "set-b", "v2:call:sha256:two", at.Add(time.Second))
				seedApproval(t, s, "ticket", "denied", "set-a", "v2:call:sha256:three", at)
				seedApproval(t, s, "ticket", "pending", "set-a", "v2:call:sha256:four", at)
				return gone
			},
			want: StepDown{Removed: map[string]int64{}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				sq := s.(*sqlStore)
				stepTo(t, sq, tc.from)
				gone := tc.seed(t, s)
				slices.Sort(gone)
				want := tc.want
				want.From, want.To, want.Approvals = tc.from, tc.from-1, gone
				before := len(outboxRows(t, sq))
				recs := &stepRecords{}
				SetStepDownRecord(sq, recs.event)
				if got, err := sq.MigrateTo(context.Background(), tc.from-1); err != nil || got != tc.from-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", tc.from-1, got, err)
				}
				if len(recs.got) != 1 || !reflect.DeepEqual(recs.got[0], want) {
					t.Errorf("the step tells %+v, want one of %+v", recs.got, want)
				}
				rows := outboxRows(t, sq)
				if ce := fmt.Sprintf(`{"data":{"from":%d,"to":%d}}`, tc.from, tc.from-1); len(rows) != before+1 || rows[len(rows)-1] != ce {
					t.Errorf("the outbox holds %q, want %d rows from before and %s", rows, before, ce)
				}
			})
		})
	}
}

// numbered answers format filled with each number below n.
func numbered(format string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(format, i)
	}
	return out
}

// TestEachStepDownLeavesOneRecord pins on both drivers that the whole way
// down from the newest migration to the first leaves one record for each
// step, so the counting works on the schema of every migration, and that the
// way up again leaves none.
func TestEachStepDownLeavesOneRecord(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		first, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		seedUserIDs(t, s, "u-1")
		seedServers(t, s, "demo")
		recs := &stepRecords{}
		SetStepDownRecord(sq, recs.event)
		for v := head; v > first; v-- {
			if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
				t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
			}
			if n := int(head - v + 1); len(recs.got) != n || recs.got[n-1].From != v || recs.got[n-1].To != v-1 {
				t.Fatalf("after the step to %d the records are %+v, want the last from %d to %d", v-1, recs.got, v, v-1)
			}
		}
		rows := outboxRows(t, sq)
		if len(rows) != int(head-first) {
			t.Errorf("%d records in the outbox, want one for each of %d steps", len(rows), head-first)
		}
		if _, err := sq.MigrateTo(ctx, head); err != nil {
			t.Fatal(err)
		}
		if after := outboxRows(t, sq); len(after) != len(rows) || len(recs.got) != len(rows) {
			t.Errorf("the way up left %d records, want none", len(after)-len(rows))
		}
	})
}

// TestStepDownAndItsRecordLandTogether pins on both drivers that a step that
// fails leaves no record, that a record that cannot be made or stored fails
// the step, that both leave the migration and the rows as they were, that a
// store with no record function steps down and writes none, and that a table
// no migration made is not counted.
func TestStepDownAndItsRecordLandTogether(t *testing.T) {
	const good = "DROP TABLE step_%d; DELETE FROM roles;"
	cases := []struct {
		name string
		// down is the down file of the step, with its version for %d.
		down    string
		makes   error // the error of the record function
		noTable bool  // events_outbox is away
		noFunc  bool
		fails   string
		removed map[string]int64
	}{
		{name: "a step that holds", down: good, removed: map[string]int64{"roles": 2}},
		{name: "a step that also adds a row", removed: map[string]int64{"roles": 2},
			down: good + " INSERT INTO settings (key, value, updated_at) VALUES ('step-down-test', '1', '2026-12-23T09:00:00Z');"},
		{name: "a step that fails after it deleted", down: good + " DROP TABLE no_such_table;", fails: "no_such_table"},
		{name: "a step that leaves a row that points to no row", fails: "step_child",
			down: good + " CREATE TABLE step_parent (id INTEGER PRIMARY KEY); " +
				"CREATE TABLE step_child (id INTEGER PRIMARY KEY, parent INTEGER REFERENCES step_parent (id)); INSERT INTO step_child (id, parent) VALUES (1, 99);"},
		{name: "a record that cannot be made", down: good, makes: errors.New("the record would not encode"),
			fails: ": its audit record could not be written: the record would not encode. Start strazad or run the command again"},
		{name: "a record that cannot be stored", down: good, noTable: true, fails: ": its audit record could not be written: "},
		{name: "no record function", down: good, noFunc: true},
		{name: "a table no migration made", down: good + " DELETE FROM someone_elses;", removed: map[string]int64{"roles": 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				sq := s.(*sqlStore)
				top := withStepsAbove(t, sq) + 2
				if _, err := sq.MigrateTo(ctx, top); err != nil {
					t.Fatal(err)
				}
				execSQL(t, s, `DELETE FROM roles`)
				seedRoles(t, s, "developer", "writer")
				execSQL(t, s, `CREATE TABLE someone_elses (id INTEGER)`)
				t.Cleanup(func() { execSQL(t, s, `DROP TABLE someone_elses`) })
				execSQL(t, s, `INSERT INTO someone_elses (id) VALUES (1)`)
				file := sq.migrations.(fstest.MapFS)[fmt.Sprintf("%s/%06d_step.down.sql", sq.migrationsDir, top)]
				plain := file.Data
				t.Cleanup(func() { file.Data = plain })
				file.Data = []byte(strings.Replace(tc.down, "%d", fmt.Sprint(top), 1))
				before := len(outboxRows(t, sq))

				recs := &stepRecords{fail: tc.makes}
				if !tc.noFunc {
					SetStepDownRecord(sq, recs.event)
					t.Cleanup(func() { SetStepDownRecord(sq, nil) })
				}
				var at uint
				var err error
				step := func() { at, err = sq.MigrateTo(ctx, top-1) }
				if tc.noTable {
					tableAway(t, s, "events_outbox", step)
				} else {
					step()
				}

				roles, rerr := s.Roles().List(ctx)
				if rerr != nil {
					t.Fatal(rerr)
				}
				written := len(outboxRows(t, sq)) - before
				if tc.fails != "" {
					if err == nil || !strings.Contains(err.Error(), tc.fails) ||
						!strings.Contains(err.Error(), fmt.Sprintf("the undo of migration %d failed and was rolled back, so the database is at migration %d", top, top)) {
						t.Errorf("the step answered %v, want its undo refused with %q", err, tc.fails)
					}
					if v, dirty := schemaVersion(t, sq); at != top || v != top || dirty || len(roles) != 2 || written != 0 {
						t.Errorf("after the failed step the database is at %d dirty=%v, answered %d, with %d roles and %d records; want %d clean, 2 roles and no record",
							v, dirty, at, len(roles), written, top)
					}
					return
				}
				if err != nil || at != top-1 || len(roles) != 0 {
					t.Fatalf("the step answered %d, %v and left %d roles, want %d and none", at, err, len(roles), top-1)
				}
				if tc.noFunc {
					if written != 0 {
						t.Errorf("a step with no record function wrote %d records", written)
					}
					return
				}
				want := []StepDown{{From: top, To: top - 1, Removed: tc.removed, Roles: []string{"developer", "writer"}}}
				if written != 1 || !reflect.DeepEqual(recs.got, want) {
					t.Errorf("the step wrote %d records of %+v, want one of %+v", written, recs.got, want)
				}
			})
		})
	}
}

// TestNoStepDownDeletesFromAnUncountedTable pins that every table a step's
// record leaves out is a table of the schema and that no down file but the
// first migration's, which no command runs, deletes from it, drops it or
// empties it. A down file that has to must take the table off the list.
func TestNoStepDownDeletesFromAnUncountedTable(t *testing.T) {
	deletes := regexp.MustCompile(`(?i)\b(?:DELETE\s+FROM|DROP\s+TABLE(?:\s+IF\s+EXISTS)?|TRUNCATE(?:\s+TABLE)?)\s+"?(\w+)`)
	forEachStore(t, func(t *testing.T, s Store) {
		sq := s.(*sqlStore)
		have := tables(t, sq)
		for _, table := range uncounted {
			if !slices.Contains(have, table) {
				t.Errorf("the schema has no table %s, which the record leaves out", table)
			}
		}
		steps, err := sq.steps()
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, st := range steps[1:] {
			body, err := fs.ReadFile(sq.migrations, sq.migrationsDir+"/"+st.down)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range deletes.FindAllStringSubmatch(string(body), -1) {
				found[m[1]] = true
				if slices.Contains(uncounted, m[1]) {
					t.Errorf("%s deletes from %s, which the record of a step down leaves out, so its rows would go untold", st.down, m[1])
				}
			}
		}
		if !found["conversations"] || !found["session_calls"] {
			t.Errorf("the down files delete from %v, and the undo of 58 drops conversations and session_calls", slices.Sorted(maps.Keys(found)))
		}
	})
}

// TestEveryTableIsCountedOrLeftOut pins on both drivers which tables a step
// down counts. Each table of the schema is counted or stands in uncounted,
// so a table that a later migration makes is not forgotten. The two tables
// of countedIfNamed are read in the undo of 58, whose down file names them,
// and in no other step, and no foreign key leads from them to a table whose
// delete could reach them unnamed.
func TestEveryTableIsCountedOrLeftOut(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		steps, err := sq.steps()
		if err != nil {
			t.Fatal(err)
		}
		r, err := sq.beginMigration(ctx, steps)
		if err != nil {
			t.Fatal(err)
		}
		counted := map[uint][]string{}
		for _, st := range steps[1:] {
			body, err := fs.ReadFile(sq.migrations, sq.migrationsDir+"/"+st.down)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := r.beginWrite(ctx, sql.LevelDefault)
			if err != nil {
				t.Fatal(err)
			}
			// Each down file is held against the tables of the newest schema.
			counted[st.version], err = r.countedTables(ctx, tx, string(body))
			_ = tx.Rollback()
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := r.end(ctx, nil); err != nil {
			t.Fatal(err)
		}
		for _, table := range tables(t, sq) {
			if table != versionTable && !strings.HasPrefix(table, "sqlite_") && !slices.Contains(counted[58], table) && !slices.Contains(uncounted, table) {
				t.Errorf("the table %s is neither counted nor named in uncounted", table)
			}
		}
		keys := `SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND conrelid = $1::regclass`
		if sq.d == dialectSQLite {
			keys = `SELECT count(*) FROM pragma_foreign_key_list($1)`
		}
		for _, table := range countedIfNamed {
			for version, names := range counted {
				if got, want := slices.Contains(names, table), version == 58; got != want {
					t.Errorf("the undo of %d counts %s = %v, want %v", version, table, got, want)
				}
			}
			var n int
			if err := sq.queryRow(ctx, keys, table).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s has %d foreign keys, %v; want none, because a delete through one would go untold", table, n, err)
			}
		}
	})
}
