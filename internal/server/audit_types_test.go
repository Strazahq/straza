package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/ctl"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/logging"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// chainCEs appends ces to app's chain in batches, the way the audit consumer
// does, and fails the test when one does not land.
func chainCEs(t *testing.T, app *App, ces ...string) {
	t.Helper()
	for start := 0; start < len(ces); start += 250 {
		end := min(start+250, len(ces))
		events := make([]store.ChainEvent, 0, end-start)
		for _, ce := range ces[start:end] {
			var env struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(ce), &env)
			events = append(events, store.ChainEvent{CEID: env.ID, CE: ce})
		}
		if n, err := app.store.Audit().AppendChained(context.Background(), events, audit.Genesis, audit.Link); err != nil || n != len(events) {
			t.Fatalf("AppendChained = %d, %v; want %d", n, err, len(events))
		}
	}
}

// typedCEs builds n records of one type with ids prefix-0 and on.
func typedCEs(prefix, ceType string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`{"specversion":"1.0","id":"%s-%d","type":%q,"source":"strazad","data":{"action":"roles.assign"}}`, prefix, i, ceType)
	}
	return out
}

// rawDB opens a second connection to app's sqlite file, for a test that
// writes the table the way something outside Straza would.
func rawDB(t *testing.T, app *App) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(app.cfg.Store.DSN))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestAuditListTypeNarrowsInTheStore pins the audit list's type parameter:
// a full record type this server writes narrows in the store before the
// limit, so its records come back from beyond the window of the newest or
// oldest records, in both orders. Any other value is a prefix, which narrows
// to the record types it starts the same way.
func TestAuditListTypeNarrowsInTheStore(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)

	chainCEs(t, app, typedCEs("tn-before", "straza.audit.tool", 500)...)
	chainCEs(t, app, typedCEs("tn-admin", "straza.audit.admin", 3)...)
	chainCEs(t, app, typedCEs("tn-after", "straza.audit.tool", 500)...)

	tests := []struct {
		name      string
		query     string
		wantAdmin int
		onlyType  string
	}{
		{"newest first, past 500 newer records of another type", "order=desc&limit=200&type=straza.audit.admin", 3, "straza.audit.admin"},
		{"oldest first, past 500 older records of another type", "after=0&limit=200&type=straza.audit.admin", 3, "straza.audit.admin"},
		{"newest first without a type", "order=desc&limit=200", 0, ""},
		{"a prefix narrows in the store too", "order=desc&limit=200&type=straza.audit.adm", 3, "straza.audit.adm"},
		{"a value that starts no record type this server writes answers an empty page", "order=desc&limit=200&type=straza.identity", 0, "straza.identity"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body := getJSONAuth(t, base+"/v1/admin/audit?"+tt.query, adminTok)
			if code != http.StatusOK {
				t.Fatalf("%s = %d %s", tt.query, code, body)
			}
			var recs []audit.Record
			if err := json.Unmarshal([]byte(body), &recs); err != nil {
				t.Fatal(err)
			}
			admins := 0
			for _, r := range recs {
				if strings.Contains(r.CE, `"id":"tn-admin-`) {
					admins++
				}
				if got := audit.TypeOf(r.CE); tt.onlyType != "" && !strings.HasPrefix(got, tt.onlyType) {
					t.Errorf("%s returned a record of type %q", tt.query, got)
				}
			}
			if admins != tt.wantAdmin {
				t.Errorf("%s returned %d of the three admin records, want %d (%d rows)", tt.query, admins, tt.wantAdmin, len(recs))
			}
		})
	}
}

// TestStoreType pins how the audit list's type parameter becomes the store's
// filter: a record type is an exact type, a prefix of every record type is
// no type filter at all, a prefix of some record types is exactly those
// types, and a value that starts no record type, such as one that is no valid
// UTF-8, matches nothing, so no store read is needed.
func TestStoreType(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		v     string
		exact string
		types []string
		none  bool
	}{
		{"no value", "", "", nil, false},
		{"a record type", "straza.audit.admin", "straza.audit.admin", nil, false},
		{"a prefix of every record type", "straza.audit", "", nil, false},
		{"a prefix of every record type that ends in a dot", "straza.audit.", "", nil, false},
		{"a shorter prefix of every record type", "straza", "", nil, false},
		{"a prefix of three record types", "straza.audit.a", "", []string{"straza.audit.authn", "straza.audit.admin", "straza.audit.approval"}, false},
		{"a prefix of one record type", "straza.audit.adm", "", []string{"straza.audit.admin"}, false},
		{"a prefix of no record type", "straza.identity", "", nil, true},
		{"longer than a record type", "straza.audit.admins", "", nil, true},
		{"a record type in another case", "STRAZA.AUDIT.ADMIN", "", nil, true},
		{"no valid UTF-8", "\xff", "", nil, true},
		{"a prefix of record types with a byte that is no UTF-8", "straza.audit.a\xff", "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exact, types, none := storeType(tt.v)
			if exact != tt.exact || !slices.Equal(types, tt.types) || none != tt.none {
				t.Errorf("storeType(%q) = %q, %q, %v; want %q, %q, %v", tt.v, exact, types, none, tt.exact, tt.types, tt.none)
			}
		})
	}
}

// TestAuditListTypePrefixWalk pins a type prefix on the audit list: a walk
// by after with a small page over a trail in which 1,900 of 6,000 records
// match returns every match once, in seq order, and ends on an empty page,
// although 410 records that do not match follow each run of matches. The
// prefix composes with q, effect and user, and the newest window of a
// prefix is a window of matches. A prefix of every record type reads as an
// unfiltered read does, a record that is not filed yet included, and a value
// that starts no record type answers an empty page.
func TestAuditListTypePrefixWalk(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	// The check-in's record reaches the chain later, and its append would
	// file the record this test leaves unfiled.
	waitForCE(t, app, "straza.audit.authn")

	rec := func(id, ceType, data string) string {
		return fmt.Sprintf(`{"specversion":"1.0","id":%q,"type":%q,"source":"strazad","data":%s}`, id, ceType, data)
	}
	var ces []string
	for b := 0; b < 10; b++ {
		for i := 0; i < 95; i++ {
			ces = append(ces, rec(fmt.Sprintf("pw-adm-%d-%d", b, i), "straza.audit.admin",
				fmt.Sprintf(`{"user":%q,"effect":"allow","command":"rm -rf /tmp/%d"}`, user.ID, i)))
		}
		for i := 0; i < 95; i++ {
			ces = append(ces, rec(fmt.Sprintf("pw-apr-%d-%d", b, i), "straza.audit.approval", `{"user":"u-other","effect":"deny","command":"ls"}`))
		}
		ces = append(ces, typedCEs(fmt.Sprintf("pw-tool-%d", b), "straza.audit.tool", 410)...)
	}
	ces = append(ces, rec("pw-old", "straza.audit.admin", `{"user":"u-other"}`))
	chainCEs(t, app, ces...)
	db := rawDB(t, app)
	if _, err := db.Exec(`UPDATE audit_log SET ce_type = NULL WHERE ce_id = 'pw-old'`); err != nil {
		t.Fatal(err)
	}

	read := func(t *testing.T, query string) []audit.Record {
		t.Helper()
		code, body := getJSONAuth(t, base+"/v1/admin/audit?"+query, adminTok)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", query, code, body)
		}
		var recs []audit.Record
		if err := json.Unmarshal([]byte(body), &recs); err != nil {
			t.Fatal(err)
		}
		return recs
	}
	id := func(r audit.Record) string {
		var env struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(r.CE), &env)
		return env.ID
	}
	all := []string{"pw-adm-", "pw-apr-", "pw-tool-", "pw-old"}
	tests := []struct {
		name     string
		query    string
		desc     bool
		page     int
		want     int
		idPrefix []string
	}{
		{"a prefix of three record types", "type=straza.audit.a", false, 50, 1900, []string{"pw-adm-", "pw-apr-"}},
		{"a prefix of one record type", "type=straza.audit.ap", false, 50, 950, []string{"pw-apr-"}},
		{"a record type, without the record that is not filed yet", "type=straza.audit.admin", false, 50, 950, []string{"pw-adm-"}},
		{"with q", "type=straza.audit.a&q=RM+-RF", false, 50, 950, []string{"pw-adm-"}},
		{"with effect", "type=straza.audit.a&effect=deny", false, 50, 950, []string{"pw-apr-"}},
		{"with user", "type=straza.audit.a&user=kim", false, 50, 950, []string{"pw-adm-"}},
		{"no type", "", false, 1000, 6001, all},
		{"a prefix of every record type, with the record that is not filed yet", "type=straza.audit", false, 1000, 6001, all},
		{"a prefix of no record type", "type=straza.identity", false, 50, 0, nil},
		{"a value that is no valid UTF-8", "type=%FF", false, 50, 0, nil},
		{"the newest window, past 410 newer records that do not match", "order=desc&limit=50&type=straza.audit.a", true, 0, 50, []string{"pw-apr-9-"}},
		{"the newest window of a prefix of no record type", "order=desc&limit=50&type=straza.identity", true, 0, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []audit.Record
			if tt.desc {
				got = read(t, tt.query)
			} else {
				after, ended := int64(0), false
				for page := 0; page < 100 && !ended; page++ {
					recs := read(t, fmt.Sprintf("after=%d&limit=%d&%s", after, tt.page, tt.query))
					for _, r := range recs {
						if r.Seq <= after {
							t.Fatalf("%s returned seq %d after seq %d", tt.query, r.Seq, after)
						}
						after = r.Seq
					}
					got = append(got, recs...)
					ended = len(recs) == 0
				}
				if !ended {
					t.Fatalf("the walk of %s did not end on an empty page within 100 pages", tt.query)
				}
			}
			// The check-in's own authn record is the one record of this
			// trail the test did not write, and it may match.
			seen, mine := map[string]bool{}, 0
			for _, r := range got {
				i := id(r)
				if seen[i] {
					t.Fatalf("%s returned %s twice", tt.query, i)
				}
				seen[i] = true
				if !strings.HasPrefix(i, "pw-") {
					if audit.TypeOf(r.CE) != "straza.audit.authn" {
						t.Fatalf("%s returned %s of type %q", tt.query, i, audit.TypeOf(r.CE))
					}
					continue
				}
				mine++
				if !slices.ContainsFunc(tt.idPrefix, func(p string) bool { return strings.HasPrefix(i, p) }) {
					t.Fatalf("%s returned %s, want only records whose id starts with one of %v", tt.query, i, tt.idPrefix)
				}
			}
			if mine != tt.want {
				t.Fatalf("%s returned %d of the records this test wrote, want %d", tt.query, mine, tt.want)
			}
		})
	}
	var unfiled bool
	if err := db.QueryRow(`SELECT ce_type IS NULL FROM audit_log WHERE ce_id = 'pw-old'`).Scan(&unfiled); err != nil || !unfiled {
		t.Errorf("the record pw-old was filed while the test ran (%v), so the rows that leave it out prove nothing", err)
	}
}

// TestAuditListRetypedRecord pins what a record filed under a type its text
// does not say does to the audit list: a 500 with the sentence that names
// the record, both types and the fix, and no rows, whether the read is
// unfiltered or narrowed to the stored type, and strazactl audit verify,
// which walks the list, fails with the same sentence. A record that is not
// filed yet is no mismatch, and setting ce_type back to NULL lets the next
// chain append file it again.
func TestAuditListRetypedRecord(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	chainCEs(t, app,
		`{"specversion":"1.0","id":"rt-1","type":"straza.audit.tool","source":"strazad","data":{}}`,
		`{"specversion":"1.0","id":"rt-2","type":"straza.audit.admin","source":"strazad","data":{"action":"roles.assign"}}`,
		`{"specversion":"1.0","id":"rt-3","type":"straza.audit.tool","source":"strazad","data":{}}`,
	)
	db := rawDB(t, app)
	var seq int64
	if err := db.QueryRow(`SELECT seq FROM audit_log WHERE ce_id = 'rt-2'`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	retype := func(v any) func(t *testing.T) {
		return func(t *testing.T) {
			if _, err := db.Exec(`UPDATE audit_log SET ce_type = ? WHERE seq = ?`, v, seq); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := fmt.Sprintf("Audit record %d is filed under the type %q, but its text says %q. "+
		"Something outside Straza changed the audit_log table. Set ce_type of that record to NULL, "+
		"and Straza files it again with the next record it writes. Then run strazactl audit verify to check the chain.",
		seq, "straza.audit.tool", "straza.audit.admin")
	verify := func(t *testing.T) error {
		c := ctl.NewClient(base)
		c.APIToken = adminTok
		_, _, _, err := c.VerifyAudit(context.Background())
		return err
	}

	steps := []struct {
		name    string
		setup   func(t *testing.T)
		query   string
		wantErr string
	}{
		{"every record filed as its text says", nil, "after=0&limit=1000", ""},
		{"a record not filed yet", retype(nil), "after=0&limit=1000", ""},
		{"a record filed under another type", retype("straza.audit.tool"), "after=0&limit=1000", want},
		{"the same, read newest first", nil, "order=desc&limit=1000", want},
		{"the same, narrowed to the type it is filed under", nil, "order=desc&limit=1000&type=straza.audit.tool", want},
		{"strazactl audit verify", nil, "verify", want},
		{"set back to NULL, the next append files it again", func(t *testing.T) {
			retype(nil)(t)
			chainCEs(t, app, `{"specversion":"1.0","id":"rt-4","type":"straza.audit.tool","source":"strazad","data":{}}`)
		}, "after=0&limit=1000", ""},
		{"strazactl audit verify after the fix", nil, "verify", ""},
	}
	for _, st := range steps {
		if st.setup != nil {
			st.setup(t)
		}
		if st.query == "verify" {
			err := verify(t)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != st.wantErr {
				t.Errorf("%s: VerifyAudit error = %q, want %q", st.name, got, st.wantErr)
			}
			continue
		}
		code, body := getJSONAuth(t, base+"/v1/admin/audit?"+st.query, adminTok)
		if st.wantErr == "" {
			if code != http.StatusOK || !strings.HasPrefix(body, "[") {
				t.Errorf("%s: %s = %d %s, want 200 and the rows", st.name, st.query, code, body)
			}
			continue
		}
		var answer map[string]any
		if code != http.StatusInternalServerError || json.Unmarshal([]byte(body), &answer) != nil || answer["error"] != st.wantErr {
			t.Errorf("%s: %s = %d %s, want 500 with %q and no rows", st.name, st.query, code, body, st.wantErr)
		}
	}
	var filed sql.NullString
	if err := db.QueryRow(`SELECT ce_type FROM audit_log WHERE seq = ?`, seq).Scan(&filed); err != nil || filed.String != "straza.audit.admin" {
		t.Errorf("record %d is filed under %v after the fix, %v; want straza.audit.admin", seq, filed, err)
	}
}

// TestFileAuditTypesAtStart pins the filing at start: strazad files the
// records an older server left without a type before it takes requests and
// says how many in one INFO line, a start with nothing to file says
// nothing, and a filing the store refuses stops the start with the
// sentence that says what to do.
func TestFileAuditTypesAtStart(t *testing.T) {
	t.Parallel()
	dir := eventstest.Dir(t)
	cfg := config.Config{
		Profile: config.ProfileStandalone,
		DataDir: dir,
		Server:  config.Server{Listen: "127.0.0.1:0"},
		Log:     config.Log{Level: "info", Format: "json"},
		Store:   config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(dir, "straza.db")},
		Events:  config.Events{Embedded: true},
		Governance: config.Governance{
			OfflineGraceTTL:   15 * time.Minute,
			LocalToolDefault:  config.EffectAllow,
			AuditBackpressure: config.BackpressureDrop,
		},
	}
	storetest.SeedSQLite(t, cfg.Store.DSN)
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(cfg.Store.DSN))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	prev := audit.Genesis
	for i, ce := range []string{`{"id":"old-1","type":"straza.audit.admin"}`, `an older record that is not JSON`} {
		hash := audit.Link(prev, ce)
		if _, err := db.Exec(`INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at) VALUES (?, ?, ?, ?, ?)`,
			fmt.Sprintf("old-%d", i), ce, prev, hash, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		prev = hash
	}
	_ = db.Close()

	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	app, err := New(ctx, cfg, logging.New(cfg.Log, logs))
	if err != nil {
		cancel()
		t.Fatalf("New: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("app shutdown timed out")
		}
	})

	if got := filingLines(logs.String()); len(got) != 1 || !strings.HasPrefix(got[0]["msg"].(string), "Filed 2 audit records under their type in ") ||
		got[0]["count"] != float64(2) || got[0]["level"] != "INFO" {
		t.Errorf("the start logged %v, want one INFO line that says it filed 2 records", got)
	}
	recs, err := app.store.Audit().List(ctx, 0, 2)
	if err != nil || len(recs) != 2 {
		t.Fatalf("List = %d records, %v", len(recs), err)
	}
	for _, r := range recs {
		if r.CEType == nil || *r.CEType != audit.TypeOf(r.CE) {
			t.Errorf("record %d is filed under %v after the start, want %q", r.Seq, r.CEType, audit.TypeOf(r.CE))
		}
	}

	tests := []struct {
		name    string
		st      store.Store
		wantErr string
		lines   int
	}{
		{"nothing to file", app.store, "", 0},
		{"the store refuses the filing", refusedFiling{app.store}, "filing the audit records under their type failed: disk full, so strazad did not start. " +
			"Check that its database is reachable and that its user may update the audit_log table, then start strazad again", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := &syncBuffer{}
			probe := &App{store: tt.st, log: logging.New(cfg.Log, buf)}
			err := probe.fileAuditTypes(context.Background())
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("fileAuditTypes = %q, want %q", got, tt.wantErr)
			}
			if n := len(filingLines(buf.String())); n != tt.lines {
				t.Errorf("fileAuditTypes logged %d filing lines, want %d", n, tt.lines)
			}
		})
	}
}

// TestAuditListSaysWhenAPageWasCut pins the header of a page the store cut
// at its byte bound: a client reads on from the last record, and a page
// that was not cut carries no such header.
func TestAuditListSaysWhenAPageWasCut(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	const total = 100
	pad := strings.Repeat("x", 200<<10)
	ces := make([]string, total)
	for i := range ces {
		ces[i] = fmt.Sprintf(`{"specversion":"1.0","id":"cut-%03d","type":"straza.audit.tool","source":"strazad","data":{"pad":%q}}`, i, pad)
	}
	chainCEs(t, app, ces...)
	read := func(t *testing.T, query string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, base+"/v1/admin/audit?"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+adminTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var recs []audit.Record
		if err := json.NewDecoder(resp.Body).Decode(&recs); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d, %v", query, resp.StatusCode, err)
		}
		return len(recs), resp.Header.Get("X-Straza-Page-Cut")
	}
	for _, tt := range []struct {
		name, query string
		whole       bool
	}{
		{"oldest first past the bound", "after=0&limit=1000&type=straza.audit.tool", false},
		{"newest first past the bound", "order=desc&limit=1000&type=straza.audit.tool", false},
		{"a small page", "order=desc&limit=10&type=straza.audit.tool", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n, cut := read(t, tt.query)
			if tt.whole && (n != 10 || cut != "") {
				t.Errorf("%s = %d records, header %q, want 10 and no header", tt.query, n, cut)
			}
			if !tt.whole && (n == 0 || n >= total || cut != "true") {
				t.Errorf("%s = %d records, header %q, want a cut page and the header true", tt.query, n, cut)
			}
		})
	}
	// strazactl audit verify reads pages of 1000 until one is empty, so it
	// walks the whole chain across the cut pages.
	c := ctl.NewClient(base)
	c.APIToken = adminTok
	_, count, _, err := c.VerifyAudit(context.Background())
	if err != nil || count < total {
		t.Errorf("VerifyAudit = %d records, %v, want at least %d", count, err, total)
	}
}

// TestFileAuditTypesSaysWhatItWaitsFor pins the notice of a long filing:
// one line while the filing still runs, and none for a filing that ends
// before the wait is over.
func TestFileAuditTypesSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	var cfg config.Config
	const notice = "Filing the existing audit records under their type, or waiting for another strazad process that is writing the audit trail. strazad listens when this is done."
	t.Run("a long filing", func(t *testing.T) {
		buf := &syncBuffer{}
		release := make(chan struct{})
		probe := &App{store: slowFiling{release: release}, log: logging.New(cfg.Log, buf)}
		done := make(chan error, 1)
		go func() { done <- probe.fileAuditTypesNoticing(context.Background(), 10*time.Millisecond) }()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(buf.String(), notice) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(buf.String(), notice); n != 1 {
			t.Errorf("the log holds the notice %d times, want 1:\n%s", n, buf.String())
		}
	})
	t.Run("a short filing", func(t *testing.T) {
		buf := &syncBuffer{}
		release := make(chan struct{})
		close(release)
		probe := &App{store: slowFiling{release: release}, log: logging.New(cfg.Log, buf)}
		if err := probe.fileAuditTypesNoticing(context.Background(), time.Hour); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(buf.String(), notice) {
			t.Errorf("a filing that ended at once logged the notice:\n%s", buf.String())
		}
	})
}

// slowFiling is a store whose filing waits until release closes.
type slowFiling struct {
	store.Store
	release chan struct{}
}

func (s slowFiling) Audit() store.AuditRepo { return slowFilingAudit{release: s.release} }

type slowFilingAudit struct {
	store.AuditRepo
	release chan struct{}
}

func (s slowFilingAudit) FileTypes(ctx context.Context) (int, error) {
	select {
	case <-s.release:
		return 0, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// TestFileAuditTypesStoppedByTheOperator pins the sentence of a filing that
// a stop of strazad ended: it names the stop and not the database.
func TestFileAuditTypesStoppedByTheOperator(t *testing.T) {
	t.Parallel()
	var cfg config.Config
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	probe := &App{store: slowFiling{release: make(chan struct{})}, log: logging.New(cfg.Log, &syncBuffer{})}
	err := probe.fileAuditTypesNoticing(ctx, time.Hour)
	const want = "filing the audit records under their type ended because strazad was stopped, so it did not start. The next start files the records that are left"
	if err == nil || err.Error() != want {
		t.Errorf("fileAuditTypes under a stop = %v, want %q", err, want)
	}
}

// filingLines answers the JSON log lines that report a filing.
func filingLines(logs string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(logs, "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && strings.HasPrefix(fmt.Sprint(rec["msg"]), "Filed ") {
			out = append(out, rec)
		}
	}
	return out
}

// refusedFiling is a store whose filing fails, as a database that turns
// the update away does.
type refusedFiling struct{ store.Store }

func (r refusedFiling) Audit() store.AuditRepo { return refusedFilingAudit{r.Store.Audit()} }

type refusedFilingAudit struct{ store.AuditRepo }

func (refusedFilingAudit) FileTypes(context.Context) (int, error) { return 0, errors.New("disk full") }

// TestCountDecisionsReadsOnlyItsWindow pins where the decision count starts
// its walk: just below the first record written in its window, so the
// records before the window are never read, and nowhere when the window
// holds no record. The counts are those of the window alone, and the only
// other reads are of the newest record of each stopped row, for its reason.
func TestCountDecisionsReadsOnlyItsWindow(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "straza.db")
	storetest.SeedSQLite(t, path)
	st, err := store.Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: path}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(filepath.ToSlash(path))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	hour := time.Now().UTC().Truncate(time.Hour)
	since := hour.Add(-23 * time.Hour)
	write := func(id string, at time.Time, effect string) int64 {
		t.Helper()
		ce := fmt.Sprintf(`{"id":%q,"type":"straza.audit.mcp","time":%q,"data":{"app":"files","tool":"mcp.call","effect":%q,"reason":"r"}}`,
			id, at.Format(time.RFC3339Nano), effect)
		res, err := db.Exec(`INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at, ce_type) VALUES (?, ?, '', ?, ?, 'straza.audit.mcp')`,
			id, ce, "h-"+id, at.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
		seq, _ := res.LastInsertId()
		return seq
	}
	for i := 0; i < 40; i++ {
		write(fmt.Sprintf("before-%d", i), since.Add(-time.Duration(40-i)*time.Minute), "deny")
	}
	first := write("in-1", since.Add(time.Minute), "allow")
	deny := write("in-2", since.Add(2*time.Hour), "deny")
	write("in-3", hour.Add(time.Minute), "allow")

	tests := []struct {
		name      string
		since     time.Time
		wantAfter []int64
		// wantOpened are the cursors of the one-record reads, as the Audit
		// page opens a record, one per stopped row.
		wantOpened []int64
		allowed    int
		denied     int
	}{
		{"a window after older records", since, []int64{first - 1}, []int64{deny - 1}, 2, 1},
		{"a window with no record", hour.Add(2 * time.Hour), nil, nil, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seen := &sinceReads{}
			a := &App{store: windowStore{st, seen}}
			buckets, _, _, err := a.countDecisions(context.Background(), tt.since, time.Hour, 24)
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(seen.after) != fmt.Sprint(tt.wantAfter) {
				t.Errorf("ListSince was asked from %v, want %v", seen.after, tt.wantAfter)
			}
			if fmt.Sprint(seen.opened) != fmt.Sprint(tt.wantOpened) {
				t.Errorf("ListFiltered was asked from %v, want %v", seen.opened, tt.wantOpened)
			}
			allowed, denied := 0, 0
			for _, b := range buckets {
				allowed += b.Allowed
				denied += b.Denied
			}
			if len(buckets) != 24 || allowed != tt.allowed || denied != tt.denied {
				t.Errorf("counted %d buckets, %d allowed and %d denied; want 24, %d and %d", len(buckets), allowed, denied, tt.allowed, tt.denied)
			}
		})
	}
}

// sinceReads records the afterSeq of every ListSince call, and of every
// ListFiltered call in opened.
type sinceReads struct{ after, opened []int64 }

// windowStore is a store whose audit repo records its ListSince calls.
type windowStore struct {
	store.Store
	seen *sinceReads
}

func (w windowStore) Audit() store.AuditRepo { return windowAudit{w.Store.Audit(), w.seen} }

type windowAudit struct {
	store.AuditRepo
	seen *sinceReads
}

func (w windowAudit) ListSince(ctx context.Context, since time.Time, afterSeq int64, limit int) ([]store.AuditRecord, error) {
	w.seen.after = append(w.seen.after, afterSeq)
	return w.AuditRepo.ListSince(ctx, since, afterSeq, limit)
}

func (w windowAudit) ListFiltered(ctx context.Context, f store.AuditFilter, afterSeq int64, limit int) ([]store.AuditRecord, error) {
	w.seen.opened = append(w.seen.opened, afterSeq)
	return w.AuditRepo.ListFiltered(ctx, f, afterSeq, limit)
}
