package store

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/config"
)

// releaseStores are the public releases whose stores the jump test takes to
// the head. Each has a folder under testdata/releases that
// tools/release-stores wrote with that release's own binaries, and
// migration is the newest migration the release ships.
var releaseStores = []struct {
	release   string
	migration int64
}{
	{"v1.1.2", 37},
	{"v2.0.0", 41},
	{"v2.0.1", 41},
	{"v2.1.0", 41},
	{"v2.2.0", 42},
	{"v2.3.0", 47},
	{"v2.4.0", 52},
	{"v2.5.0", 55},
}

// rowCountChanges are the tables whose row count a migration of the head
// changes on purpose. An entry applies to a store older than its migration
// and names the count the table has after the jump. Every other table that
// exists before and after the jump keeps its count.
var rowCountChanges = []struct {
	migration int64
	table     string
	reason    string
	after     func(before map[string]int64) int64
}{
	{59, "audit_hourly", "the hours are counted again with the approved requests by tool", emptied},
	{59, "audit_hourly_cursor", "the hours are counted again with the approved requests by tool", emptied},
}

// emptied is the count of a table that a migration empties.
func emptied(map[string]int64) int64 { return 0 }

// releaseManifest is manifest.json of one release store folder.
type releaseManifest struct {
	Release   string                  `json:"release"`
	Migration int64                   `json:"migration"`
	Stores    map[string]releaseStore `json:"stores"`
}

type releaseStore struct {
	File   string           `json:"file"`
	Tables map[string]int64 `json:"tables"`
	Seeded releaseSeeded    `json:"seeded"`
}

// releaseSeeded names what the seeding steps made. Devices names the
// people whose device stays enrolled. A revocation of kind device names the
// person whose session ran on the revoked device.
type releaseSeeded struct {
	Users       []string `json:"users"`
	Roles       []string `json:"roles"`
	Assignments []struct {
		User string `json:"user"`
		Role string `json:"role"`
	} `json:"assignments"`
	PolicySets []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"policySets"`
	APITokens []string `json:"apiTokens"`
	Servers   []struct {
		Name       string `json:"name"`
		Credential bool   `json:"credential"`
	} `json:"servers"`
	Devices   []string `json:"devices"`
	Sessions  []string `json:"sessions"`
	ToolCalls []struct {
		User    string `json:"user"`
		Tool    string `json:"tool"`
		Allowed bool   `json:"allowed"`
	} `json:"toolCalls"`
	Approvals []struct {
		User      string `json:"user"`
		Tool      string `json:"tool"`
		State     string `json:"state"`
		DecidedBy string `json:"decidedBy"`
	} `json:"approvals"`
	Revocations []struct {
		Kind string `json:"kind"`
		User string `json:"user"`
	} `json:"revocations"`
}

// TestReleaseStoresMigrateToHead restores the store each public release
// wrote, on SQLite and on Postgres, runs the head's Migrate on it and checks
// that the database is clean at the head, that no table lost or gained rows
// no migration names, and that the head's repos read what was seeded.
func TestReleaseStoresMigrateToHead(t *testing.T) {
	head := headMigration(t)
	for _, rs := range releaseStores {
		t.Run(rs.release, func(t *testing.T) {
			dir := filepath.Join("testdata", "releases", rs.release)
			m := readReleaseManifest(t, dir)
			if m.Release != rs.release || m.Migration != rs.migration {
				t.Fatalf("%s/manifest.json is release %s at migration %d, want %s at %d", dir, m.Release, m.Migration, rs.release, rs.migration)
			}
			for _, dialect := range []string{"sqlite", "postgres"} {
				part, ok := m.Stores[dialect]
				if !ok {
					t.Fatalf("%s/manifest.json lists no %s store", dir, dialect)
				}
				raw := readGzip(t, filepath.Join(dir, part.File))
				t.Run(dialect, func(t *testing.T) {
					s := restoreReleaseStore(t, dialect, rs.release, raw)
					jumpReleaseStore(t, s, rs.migration, head, part)
				})
			}
		})
	}
}

// jumpReleaseStore checks the restored store against its manifest, runs
// the head's Migrate and checks what came across.
func jumpReleaseStore(t *testing.T, s *sqlStore, from, head int64, part releaseStore) {
	ctx := context.Background()
	if v, dirty := releaseStoreVersion(t, s); v != from || dirty {
		t.Fatalf("restored store is at migration %d, dirty %v, want %d and clean", v, dirty, from)
	}
	before := tableCounts(t, s)
	if !maps.Equal(before, part.Tables) {
		t.Fatalf("restored store does not match its manifest:\nrestored %v\nmanifest %v", before, part.Tables)
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate from migration %d: %v", from, err)
	}
	if v, dirty := releaseStoreVersion(t, s); v != head || dirty {
		t.Fatalf("after Migrate the store is at migration %d, dirty %v, want %d and clean", v, dirty, head)
	}
	if s.d == dialectSQLite {
		foreignKeyCheck(t, s)
	}

	after := tableCounts(t, s)
	compared := 0
	for table, n := range before {
		got, ok := after[table]
		if !ok {
			continue
		}
		compared++
		want, reason := n, ""
		for _, c := range rowCountChanges {
			if c.table == table && from < c.migration {
				want, reason = c.after(before), fmt.Sprintf(" (migration %d: %s)", c.migration, c.reason)
			}
		}
		if got != want {
			t.Errorf("table %s holds %d rows after the jump from migration %d, want %d%s", table, got, from, want, reason)
		}
	}
	t.Logf("migrated from %d to %d: %d tables before, %d after, %d compared, %d audit records",
		from, head, len(before), len(after), compared, after["audit_log"])
	checkSeeded(t, s, part.Seeded)
}

// checkSeeded reads every seeded thing back by name through the head's
// repos.
func checkSeeded(t *testing.T, s *sqlStore, sd releaseSeeded) {
	ctx := context.Background()
	users := map[string]User{}
	for _, name := range sd.Users {
		u, err := s.Users().GetByUsername(ctx, name)
		if err != nil {
			t.Errorf("user %s: %v", name, err)
			continue
		}
		users[name] = u
	}
	roles := map[string]Role{}
	for _, name := range sd.Roles {
		r, err := s.Roles().GetByName(ctx, name)
		if err != nil {
			t.Errorf("role %s: %v", name, err)
			continue
		}
		roles[name] = r
	}
	for _, a := range sd.Assignments {
		as, err := s.Roles().ListAssignments(ctx, SubjectUser, users[a.User].ID)
		if err != nil {
			t.Errorf("assignments of %s: %v", a.User, err)
			continue
		}
		if !slices.ContainsFunc(as, func(x RoleAssignment) bool { return x.RoleID == roles[a.Role].ID && x.RoleID != "" }) {
			t.Errorf("%s does not hold the role %s after the jump", a.User, a.Role)
		}
	}
	for _, p := range sd.PolicySets {
		ps, err := s.Policies().GetByName(ctx, p.Name)
		if err != nil {
			t.Errorf("policy set %s: %v", p.Name, err)
			continue
		}
		if ps.Status != p.Status || ps.YAMLSource == "" {
			t.Errorf("policy set %s is %q with %d bytes of YAML, want %q with its YAML", p.Name, ps.Status, len(ps.YAMLSource), p.Status)
		}
	}
	checkAPITokens(t, s, sd.APITokens)
	for _, srv := range sd.Servers {
		app, err := s.Apps().GetByName(ctx, srv.Name)
		if err != nil {
			t.Errorf("server %s: %v", srv.Name, err)
			continue
		}
		creds, err := s.Credentials().ListByApp(ctx, app.ID)
		if err != nil {
			t.Errorf("credentials of %s: %v", srv.Name, err)
		}
		if srv.Credential && len(creds) == 0 {
			t.Errorf("server %s has no credential after the jump", srv.Name)
		}
	}
	for _, name := range sd.Devices {
		ds, err := s.Devices().ListByUser(ctx, users[name].ID)
		if err != nil || !slices.ContainsFunc(ds, func(d Device) bool { return d.Status == "active" }) {
			t.Errorf("%s has no active device after the jump: %d devices, %v", name, len(ds), err)
		}
	}
	sessions := map[string][]Session{}
	for _, name := range sd.Sessions {
		ss, err := s.Sessions().ListByUser(ctx, users[name].ID)
		if err != nil || len(ss) == 0 {
			t.Errorf("%s has no session after the jump: %v", name, err)
		}
		sessions[name] = ss
	}
	checkToolCalls(t, s, sd, users)
	checkApprovals(t, s, sd, users)
	checkRevocations(t, s, sd, users, sessions)
}

func checkAPITokens(t *testing.T, s *sqlStore, names []string) {
	settings, err := s.Settings().List(context.Background())
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	var have []string
	for key, value := range settings {
		if !strings.HasPrefix(key, "admin.token.") {
			continue
		}
		var meta struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(value), &meta); err != nil {
			t.Errorf("API token %s does not read as JSON: %v", key, err)
		}
		have = append(have, meta.Name)
	}
	for _, name := range names {
		if !slices.Contains(have, name) {
			t.Errorf("API token %s is gone after the jump, the store holds %v", name, have)
		}
	}
}

// checkToolCalls verifies the audit chain with the head's hash and finds a
// gateway decision for each seeded tool call: a tool.pre record of the
// caller whose effect is allow for a call that ran and deny for one that
// did not.
func checkToolCalls(t *testing.T, s *sqlStore, sd releaseSeeded, users map[string]User) {
	recs, err := s.Audit().List(context.Background(), 0, 10000)
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}
	chain := make([]audit.Record, 0, len(recs))
	decisions := map[string]int{}
	for _, r := range recs {
		chain = append(chain, audit.Record{Seq: r.Seq, CE: r.CE, PrevHash: r.PrevHash, Hash: r.Hash})
		var ce struct {
			Data struct {
				Event  string `json:"event"`
				Effect string `json:"effect"`
				User   string `json:"user"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(r.CE), &ce) == nil && ce.Data.Event == "tool.pre" {
			decisions[ce.Data.User+" "+ce.Data.Effect]++
		}
	}
	if ok, broken := audit.Verify(chain, audit.Genesis); !ok {
		t.Errorf("the audit chain breaks at seq %d after the jump", broken)
	}
	for _, c := range sd.ToolCalls {
		effect := "deny"
		if c.Allowed {
			effect = "allow"
		}
		key := users[c.User].ID + " " + effect
		if decisions[key] == 0 {
			t.Errorf("no %s decision of %s's call of %s is on the audit chain after the jump", effect, c.User, c.Tool)
			continue
		}
		decisions[key]--
	}
}

func checkApprovals(t *testing.T, s *sqlStore, sd releaseSeeded, users map[string]User) {
	for _, want := range sd.Approvals {
		as, err := s.Approvals().List(context.Background(), want.State)
		if err != nil {
			t.Errorf("approvals %s: %v", want.State, err)
			continue
		}
		if !slices.ContainsFunc(as, func(a Approval) bool {
			return a.UserID == users[want.User].ID && a.DecidedByName == want.DecidedBy && strings.Contains(a.Summary, want.Tool)
		}) {
			t.Errorf("no %s approval of %s's call of %s decided by %s after the jump", want.State, want.User, want.Tool, want.DecidedBy)
		}
	}
}

func checkRevocations(t *testing.T, s *sqlStore, sd releaseSeeded, users map[string]User, sessions map[string][]Session) {
	revs, err := s.Revocations().List(context.Background())
	if err != nil {
		t.Fatalf("revocations: %v", err)
	}
	for _, want := range sd.Revocations {
		targets := []string{users[want.User].ID}
		if want.Kind == "device" {
			targets = nil
			for _, ses := range sessions[want.User] {
				targets = append(targets, ses.DeviceID)
			}
		}
		if !slices.ContainsFunc(revs, func(r Revocation) bool {
			return r.Kind == want.Kind && r.TargetID != "" && slices.Contains(targets, r.TargetID)
		}) {
			t.Errorf("no %s revocation of %s after the jump", want.Kind, want.User)
		}
	}
}

// headMigration is the newest migration the head embeds, the same in both
// dialects.
func headMigration(t *testing.T) int64 {
	t.Helper()
	var head [2]int64
	for i, dir := range []string{"migrations/sqlite", "migrations/postgres"} {
		entries, err := fs.ReadDir(migrationsFS, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			n, err := strconv.ParseInt(strings.SplitN(e.Name(), "_", 2)[0], 10, 64)
			if err == nil && n > head[i] {
				head[i] = n
			}
		}
	}
	if head[0] != head[1] || head[0] == 0 {
		t.Fatalf("the newest migration is %d on SQLite and %d on Postgres", head[0], head[1])
	}
	return head[0]
}

func readReleaseManifest(t *testing.T, dir string) releaseManifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json")) // #nosec G304 -- test data path
	if err != nil {
		t.Fatalf("the store of a listed release is missing: %v. Run tools/release-stores for it", err)
	}
	var m releaseManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s/manifest.json: %v", dir, err)
	}
	return m
}

func readGzip(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path) // #nosec G304 -- test data path
	if err != nil {
		t.Fatalf("the store file is missing: %v", err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return raw
}

// restoreReleaseStore opens a store on the restored bytes: a SQLite file
// in a temporary folder, or the SQL dump run in a Postgres database of its
// own, made on the server of STRAZA_TEST_POSTGRES_DSN and dropped after.
func restoreReleaseStore(t *testing.T, dialect, release string, raw []byte) *sqlStore {
	t.Helper()
	var cfg config.Config
	switch dialect {
	case "sqlite":
		path := filepath.Join(t.TempDir(), "straza.db")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.Store = config.Store{Driver: config.DriverSQLite, DSN: path}
	case "postgres":
		cfg.Store = config.Store{Driver: config.DriverPostgres, DSN: restorePostgresDump(t, release, raw)}
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s.(*sqlStore)
}

func restorePostgresDump(t *testing.T, release string, dump []byte) string {
	t.Helper()
	base := os.Getenv("STRAZA_TEST_POSTGRES_DSN")
	if base == "" {
		t.Skip("STRAZA_TEST_POSTGRES_DSN not set")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := fmt.Sprintf("straza_release_%s_%d", strings.NewReplacer(".", "_", "v", "").Replace(release), time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE " + name + " WITH (FORCE)") })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	// The dump sets an empty search_path for its session, so it runs on a
	// pool of its own that is closed before the store opens.
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatalf("restore the %s dump: %v", release, err)
	}
	return u.String()
}

// releaseStoreVersion reads the one row of schema_migrations.
func releaseStoreVersion(t *testing.T, s *sqlStore) (int64, bool) {
	t.Helper()
	var v int64
	var dirty bool
	if err := s.db.QueryRow("SELECT version, dirty FROM schema_migrations").Scan(&v, &dirty); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return v, dirty
}

// tableCounts answers the row count of every table of the store.
func tableCounts(t *testing.T, s *sqlStore) map[string]int64 {
	t.Helper()
	q := "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'"
	if s.d == dialectPostgres {
		q = "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'"
	}
	rows, err := s.db.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, n := range names {
		var c int64
		if err := s.db.QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&c); err != nil {
			t.Fatalf("count %s: %v", n, err)
		}
		counts[n] = c
	}
	return counts
}

// foreignKeyCheck fails on every row PRAGMA foreign_key_check reports.
func foreignKeyCheck(t *testing.T, s *sqlStore) {
	t.Helper()
	rows, err := s.db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			t.Fatal(err)
		}
		t.Errorf("foreign key check: row %v of %s points at a missing row of %s", rowid.Int64, table, parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
