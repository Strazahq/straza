package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/logging"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/store/storetest"
)

// countRig is a bare App over a migrated store with no job running, the log
// it writes, and a raw handle on the store's database for the records and
// cursor states the store's own calls do not write.
type countRig struct {
	app  *App
	logs *syncBuffer
	db   *sql.DB
	pg   bool
}

// forEachCountStore runs fn on a SQLite store and, when
// STRAZA_TEST_POSTGRES_DSN is set, on a Postgres database of its own.
func forEachCountStore(t *testing.T, fn func(t *testing.T, r countRig)) {
	t.Helper()
	open := func(t *testing.T, cfg config.Store, driver, dsn string) {
		t.Helper()
		st, err := store.Open(config.Config{Store: cfg})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		if err := st.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		r := countRig{logs: &syncBuffer{}, db: db, pg: driver == "pgx"}
		r.app = &App{store: st, log: logging.New(config.Log{Level: "info", Format: "json"}, r.logs)}
		fn(t, r)
	}
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "straza.db")
		storetest.SeedSQLite(t, path)
		open(t, config.Store{Driver: config.DriverSQLite, DSN: path}, "sqlite",
			"file:"+url.PathEscape(filepath.ToSlash(path))+"?_pragma=busy_timeout(5000)")
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		dsn := freshPostgresDSN(t)
		open(t, config.Store{Driver: config.DriverPostgres, DSN: dsn}, "pgx", dsn)
	})
}

// rawIDs numbers the records the count tests write themselves.
var rawIDs atomic.Int64

// write adds ce to audit_log as written at written, the way a record written
// long ago sits in the trail, and answers its seq. It links no chain, which
// the count does not read.
func (r countRig) write(t *testing.T, ce string, written time.Time) int64 {
	t.Helper()
	id := fmt.Sprintf("raw-%d", rawIDs.Add(1))
	if r.pg {
		var seq int64
		if err := r.db.QueryRow(`INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at, ce_type) VALUES ($1, $2, '', $3, $4, $5) RETURNING seq`,
			id, ce, "h-"+id, written.UTC(), audit.TypeOf(ce)).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	res, err := r.db.Exec(`INSERT INTO audit_log (ce_id, ce, prev_hash, hash, created_at, ce_type) VALUES (?, ?, '', ?, ?, ?)`,
		id, ce, "h-"+id, written.UTC().Format(time.RFC3339Nano), audit.TypeOf(ce))
	if err != nil {
		t.Fatal(err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// exec runs a statement written with ? placeholders on the rig's database.
func (r countRig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if r.pg {
		for i := 1; strings.Contains(q, "?"); i++ {
			q = strings.Replace(q, "?", fmt.Sprintf("$%d", i), 1)
		}
	}
	if _, err := r.db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// timeArg encodes at as the rig's database keeps a time.
func (r countRig) timeArg(at time.Time) any {
	if r.pg {
		return at.UTC()
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// cursor reads the count's cursor.
func (r countRig) cursor(t *testing.T) store.HourlyCursor {
	t.Helper()
	cur, err := r.app.store.AuditHourly().Cursor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

// head answers the seq of the newest record, 0 on an empty trail.
func (r countRig) head(t *testing.T) int64 {
	t.Helper()
	seq, _, err := r.app.store.Audit().LastHash(context.Background())
	if errors.Is(err, store.ErrNotFound) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// gatewayCE is the record of a gateway call to the tool get of server at
// at, with effect.
func gatewayCE(at time.Time, server, effect string) string {
	return fmt.Sprintf(`{"specversion":"1.0","type":"straza.audit.mcp","source":"strazad","time":%q,`+
		`"data":{"session":"s9","event":"tool.pre","tool":"mcp.call","app":%q,"toolName":"get","effect":%q,"ruleId":"r-plain","reason":"Straza: %s"}}`,
		at.Format(time.RFC3339Nano), server, effect, effect)
}

// countFixture chains a day of records that reaches every counter: plain
// calls of seven servers, hook-lane calls, catalog reads, held calls of each
// ending on both lanes, a request no call answered, the outcome records of a
// server's calls and the outcome record of a server that was asked nothing.
func countFixture(t *testing.T, app *App, since time.Time) {
	t.Helper()
	at := func(bucket, seconds int) time.Time {
		return since.Add(time.Duration(bucket)*time.Hour + time.Minute + time.Duration(seconds)*time.Second)
	}
	const (
		gw, hook, held = "straza.audit.mcp", "straza.audit.tool", "straza.audit.approval"
		sum            = "mcp.call demo-tools:get-sum"
		asked          = "Straza: approval requested"
	)
	plain := func(when time.Time, server, effect, reason string, count int) decisionSeed {
		rule := "r-allow"
		if effect == "deny" {
			rule = "r-deny"
		}
		return decisionSeed{ceType: gw, when: when, app: server, tool: "get", effect: effect, reason: reason, rule: rule, count: count}
	}
	request := func(when time.Time, hold string) decisionSeed {
		return decisionSeed{ceType: held, when: when, hold: hold, summary: sum, count: 1}
	}
	ended := func(when time.Time, hold, state string) decisionSeed {
		return decisionSeed{ceType: held, when: when, hold: hold, state: state, summary: sum, count: 1}
	}
	call := func(ceType string, when time.Time, effect, reason string) decisionSeed {
		if ceType == hook {
			return decisionSeed{ceType: hook, when: when, tool: "shell.exec", effect: effect, reason: reason, count: 1}
		}
		return decisionSeed{ceType: gw, when: when, app: "demo-tools", tool: "get-sum", effect: effect, reason: reason, count: 1}
	}
	seedDecisions(t, app, []decisionSeed{
		plain(at(1, 0), "a1", "allow", "Straza: allowed by rule", 5),
		plain(at(2, 0), "a2", "allow", "Straza: allowed by rule", 4),
		plain(at(3, 0), "a3", "allow", "Straza: allowed by rule", 3),
		plain(at(4, 0), "a4", "allow", "Straza: allowed by rule", 2),
		plain(at(5, 0), "a5", "allow", "Straza: allowed by rule", 2),
		plain(at(6, 0), "a6", "allow", "Straza: allowed by rule", 1),
		plain(at(7, 0), "a1", "deny", "Straza: a1 is blocked", 2),
		plain(at(8, 0), "a2", "deny", "Straza: a2 is blocked", 1),
		{ceType: hook, when: at(9, 0), tool: "shell.exec", effect: "allow", reason: "Straza: allowed by rule", rule: "r-allow", count: 3},
		{ceType: hook, when: at(9, 0), tool: "shell.exec", effect: "deny", reason: "Straza: rm is blocked", rule: "r-deny", count: 4},
		{ceType: gw, when: at(19, 0), app: "a1", event: "tools.list", effect: "allow", reason: "catalog served", rule: "r-none", count: 3},
		request(at(10, 0), "ok"), ended(at(10, 60), "ok", "approved"), call(gw, at(10, 61), "allow", "Straza: a person approved it"),
		request(at(11, 0), "no"), ended(at(11, 60), "no", "denied"), call(gw, at(11, 61), "deny", "Straza: approval denied by a person"),
		request(at(12, 0), "late"), ended(at(12, 90), "late", "expired"), call(gw, at(12, 91), "deny", "Straza: approval request expired"),
		request(at(13, 0), "wait"), call(gw, at(13, 120), "deny", "Straza: approval pending"),
		request(at(14, 0), "h-ok"), call(hook, at(14, 1), "deny", asked), ended(at(14, 60), "h-ok", "approved"), call(hook, at(14, 70), "allow", "Straza: a person approved it"),
		request(at(15, 0), "h-no"), call(hook, at(15, 1), "deny", asked), ended(at(15, 60), "h-no", "denied"),
		request(at(16, 0), "h-late"), call(hook, at(16, 1), "deny", asked), ended(at(16, 90), "h-late", "expired"),
		request(at(17, 0), "h-wait"), call(hook, at(17, 1), "deny", asked),
		request(at(18, 0), "r-no"), ended(at(18, 60), "r-no", "denied"),
	})
	seedOutcomeRecords(t, app, []time.Time{at(10, 62), at(10, 63), at(10, 64), at(10, 65), at(10, 66), at(10, 67)},
		[][2]string{{"ok", ""}, {"tool_error", ""}, {"error", "upstream_failed"}, {"timeout", ""}, {"unknown", "no_answer"}})
	chainCEs(t, app, fmt.Sprintf(`{"specversion":"1.0","type":"straza.audit.mcp","source":"strazad","time":%q,`+
		`"data":{"session":"s1","event":"tool.post","tool":"mcp.call","app":"ghost","toolName":"get","outcome":"error","call":"ce-x"}}`,
		at(20, 0).Format(time.RFC3339Nano)))
}

// resetCounted empties every cached counted view of app.
func resetCounted(app *App) {
	app.decisions.own.mu.Lock()
	app.decisions.own.held = nil
	app.decisions.own.mu.Unlock()
	app.decisions.counted.Range(func(_, v any) bool {
		c := v.(*countedCache)
		c.mu.Lock()
		c.at = time.Time{}
		c.mu.Unlock()
		return true
	})
}

// walkAndCount answers the walk's 24 hours and the counted 24 hours, both
// read fresh. A roll of the hour between the two skips the test.
func walkAndCount(t *testing.T, app *App) (walk, counted decisionsPayload) {
	t.Helper()
	ctx := context.Background()
	app.decisions.mu.Lock()
	app.decisions.at = time.Time{}
	app.decisions.mu.Unlock()
	walk, err := app.decisionsBlock(ctx)
	if err != nil {
		t.Fatalf("decisionsBlock: %v", err)
	}
	resetCounted(app)
	if counted, err = app.countedBlock(ctx, decisionHours); err != nil {
		t.Fatalf("countedBlock: %v", err)
	}
	if !walk.Since.Equal(counted.Since) {
		t.Skipf("the hour rolled during the test: the walk starts %s and the count %s", walk.Since, counted.Since)
	}
	return walk, counted
}

// sameAsWalk fails the test when the counted 24 hours of app answer other
// buckets, stopped or approved rows, approvals or servers than the walk.
func sameAsWalk(t *testing.T, app *App) decisionsPayload {
	t.Helper()
	walk, counted := walkAndCount(t, app)
	if !reflect.DeepEqual(counted.Buckets, walk.Buckets) {
		t.Errorf("counted buckets = %+v\nwant the walk's %+v", counted.Buckets, walk.Buckets)
	}
	if !reflect.DeepEqual(counted.Stopped, walk.Stopped) {
		t.Errorf("counted stopped = %+v\nwant the walk's %+v", counted.Stopped, walk.Stopped)
	}
	if !reflect.DeepEqual(counted.Approved, walk.Approved) || counted.ApprovedOther != walk.ApprovedOther {
		t.Errorf("counted approved = %+v and %d others\nwant the walk's %+v and %d", counted.Approved, counted.ApprovedOther, walk.Approved, walk.ApprovedOther)
	}
	if counted.Approvals != walk.Approvals {
		t.Errorf("counted approvals = %+v, want the walk's %+v", counted.Approvals, walk.Approvals)
	}
	if !reflect.DeepEqual(counted.Servers, walk.Servers) {
		t.Errorf("counted servers = %+v\nwant the walk's %+v", counted.Servers, walk.Servers)
	}
	return counted
}

// countUntilHead runs passes of app until its cursor reaches the newest
// record, and answers how many it ran.
func countUntilHead(t *testing.T, r countRig, app *App) int {
	t.Helper()
	head := r.head(t)
	for n := 1; ; n++ {
		app.decisionCountPass(context.Background())
		if cur := r.cursor(t); cur.Found && cur.Seq >= head {
			return n
		}
		if n > 10000 {
			t.Fatalf("the cursor stopped at %d after %d passes, the newest record is %d", r.cursor(t).Seq, n, head)
		}
	}
}

// logLines answers the lines of logs at level WARN or above.
func logLines(logs *syncBuffer) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, `"level":"WARN"`) || strings.Contains(line, `"level":"ERROR"`) {
			out = append(out, line)
		}
	}
	return out
}

// TestDecisionCountMatchesTheWalk pins that the job and the counted 24 hour
// view answer what the walk answers for the same trail: the buckets, the
// stopped rows with their reason and seq, the holds that ended and the
// busiest servers.
func TestDecisionCountMatchesTheWalk(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		countFixture(t, r.app, time.Now().UTC().Truncate(time.Hour).Add(-23*time.Hour))
		r.app.decisionCountPass(context.Background())
		counted := sameAsWalk(t, r.app)
		// The fixture reaches the counters it names.
		if want := (approvalsPayload{Approved: 2, Denied: 3, Expired: 2}); counted.Approvals != want {
			t.Errorf("approvals = %+v, want %+v", counted.Approvals, want)
		}
		if len(counted.Approved) != 1 || counted.Approved[0].Tool != "get-sum" || counted.Approved[0].Count != 2 {
			t.Errorf("approved = %+v, want get-sum of demo-tools twice", counted.Approved)
		}
		if len(counted.Stopped) != decisionStoppedMax || len(counted.Servers) != decisionServersMax {
			t.Errorf("stopped = %d rows and servers = %d rows, want %d and %d", len(counted.Stopped), len(counted.Servers), decisionStoppedMax, decisionServersMax)
		}
		if lines := logLines(r.logs); len(lines) != 0 {
			t.Errorf("the pass logged %v, want nothing", lines)
		}
	})
}

// TestDecisionCountPages pins that the count holds across pages, passes and
// restarts: a trail longer than a page is counted in one pass that reads two
// pages, a second pass adds what came after it and closes a hold the first
// left open, a hold whose resolution ends one page and whose call record
// starts the next counts once, and a fold started again from the stored
// holds after every single record counts what one pass counts.
func TestDecisionCountPages(t *testing.T) {
	t.Parallel()
	since := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	at := func(bucket, seconds int) time.Time {
		return since.Add(time.Duration(bucket)*time.Hour + time.Minute + time.Duration(seconds)*time.Second)
	}
	t.Run("across pages and passes", func(t *testing.T) {
		t.Parallel()
		forEachCountStore(t, func(t *testing.T, r countRig) {
			seedDecisions(t, r.app, []decisionSeed{
				{ceType: "straza.audit.mcp", when: at(5, 0), app: "a1", tool: "get", effect: "allow", rule: "r-allow", count: 1500},
				{ceType: "straza.audit.approval", when: at(6, 0), hold: "p", summary: "mcp.call demo-tools:get-sum", count: 1},
			})
			seen := &sinceReads{}
			pages := &App{store: windowStore{r.app.store, seen}, log: r.app.log}
			pages.decisionCountPass(context.Background())
			if len(seen.after) != 2 {
				t.Errorf("the first pass read from %v, want two pages", seen.after)
			}
			if holds := r.cursor(t).Holds; !strings.Contains(holds, `"id":"p-1"`) {
				t.Errorf("holds after the first pass = %s, want the open hold p-1", holds)
			}
			seedDecisions(t, r.app, []decisionSeed{
				{ceType: "straza.audit.approval", when: at(6, 20), hold: "p", state: "approved", count: 1},
				{ceType: "straza.audit.mcp", when: at(6, 30), app: "demo-tools", tool: "get-sum", effect: "allow", count: 1},
				{ceType: "straza.audit.mcp", when: at(7, 0), app: "a2", tool: "get", effect: "allow", rule: "r-allow", count: 700},
			})
			r.app.decisionCountPass(context.Background())
			if cur := r.cursor(t); cur.Seq != r.head(t) || cur.Holds != "[]" {
				t.Errorf("cursor after the second pass = %d with holds %s, want the newest record %d and none", cur.Seq, cur.Holds, r.head(t))
			}
			counted := sameAsWalk(t, r.app)
			allowed, approval := 0, 0
			for _, b := range counted.Buckets {
				allowed, approval = allowed+b.Allowed, approval+b.Approval
			}
			if allowed != 2201 || approval != 0 {
				t.Errorf("allowed = %d and approval = %d, want 2201 and 0", allowed, approval)
			}
		})
	})
	t.Run("a hold whose call record starts the page after its resolution", func(t *testing.T) {
		t.Parallel()
		forEachCountStore(t, func(t *testing.T, r countRig) {
			// The first page is the first 1,000 records: 998 calls, the
			// request and its resolution. The gateway's call record of the
			// hold is the first record of the second page.
			seedDecisions(t, r.app, []decisionSeed{
				{ceType: "straza.audit.mcp", when: at(3, 0), app: "a1", tool: "get", effect: "allow", rule: "r-allow", count: decisionScanBatch - 2},
				{ceType: "straza.audit.approval", when: at(4, 0), hold: "b", summary: "mcp.call demo-tools:get-sum", count: 1},
				{ceType: "straza.audit.approval", when: at(4, 60), hold: "b", state: "denied", count: 1},
				{ceType: "straza.audit.mcp", when: at(4, 61), app: "demo-tools", tool: "get-sum", effect: "deny", count: 1},
			})
			seen := &sinceReads{}
			(&App{store: windowStore{r.app.store, seen}, log: r.app.log}).decisionCountPass(context.Background())
			if len(seen.after) != 2 {
				t.Fatalf("the pass read from %v, want two pages", seen.after)
			}
			sameAsWalk(t, r.app)
		})
	})
	t.Run("a restart after every record", func(t *testing.T) {
		t.Parallel()
		forEachCountStore(t, func(t *testing.T, r countRig) {
			countFixture(t, r.app, since)
			short := &App{store: countFaults{Store: r.app.store, page: 1}, log: r.app.log}
			if n := countUntilHead(t, r, short); n < 50 {
				t.Errorf("the count took %d passes, want one per record", n)
			}
			sameAsWalk(t, r.app)
			if lines := logLines(r.logs); len(lines) != 0 {
				t.Errorf("the passes logged %v, want nothing", lines)
			}
		})
	})
}

// holdCE is the approval record of the hold id at at, on session s1 and
// rule r1: its request, which names the call demo-tools:get-sum, or with a
// state its resolution.
func holdCE(at time.Time, id, state string) string {
	phase := "resolution"
	if state == "" {
		phase, state = "request", "pending"
	}
	return fmt.Sprintf(`{"specversion":"1.0","type":"straza.audit.approval","source":"strazad","time":%q,`+
		`"data":{"phase":%q,"approvalId":%q,"state":%q,"session":"s1","user":"u1","rule":"r1","set":"baseline",`+
		`"lane":"gateway","summary":"mcp.call demo-tools:get-sum"}}`, at.Format(time.RFC3339Nano), phase, id, state)
}

// heldCallCE is the decision record of a call at at on session s1 and rule
// r1, which answers a hold of holdCE: a gateway record of the tool of app
// for straza.audit.mcp, and a hook record of the tool for
// straza.audit.tool.
func heldCallCE(ceType string, at time.Time, app, tool, effect string) string {
	name := tool
	if ceType == "straza.audit.mcp" {
		tool = "mcp.call"
	} else {
		name = ""
	}
	return fmt.Sprintf(`{"specversion":"1.0","type":%q,"source":"strazad","time":%q,`+
		`"data":{"session":"s1","event":"tool.pre","tool":%q,"app":%q,"toolName":%q,"effect":%q,"ruleId":"r1","reason":"Straza: %s"}}`,
		ceType, at.Format(time.RFC3339Nano), tool, app, name, effect, effect)
}

// countRec is a record a count test writes, with the time it was written.
type countRec struct {
	ce      string
	written time.Time
}

// TestDecisionCountEdges pins trails on which the counted 24 hours could
// part from the walk: each row writes its batches of records, counts each
// to the newest record, and then the counted view must answer what the
// walk answers, and no row of a capped kind may sit at zero.
func TestDecisionCountEdges(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	since := now.Truncate(time.Hour).Add(-23 * time.Hour)
	at := func(bucket, seconds int) time.Time {
		return since.Add(time.Duration(bucket)*time.Hour + time.Minute + time.Duration(seconds)*time.Second)
	}
	next := since.Add(decisionHours * time.Hour)
	const gw, hook = "straza.audit.mcp", "straza.audit.tool"
	// fresh writes records as written now.
	fresh := func(ces ...string) []countRec {
		out := make([]countRec, len(ces))
		for i, ce := range ces {
			out[i] = countRec{ce, now}
		}
		return out
	}
	tests := []struct {
		name    string
		batches [][]countRec
		// page caps the pages of the count to page records, 0 for none.
		page int
	}{
		{
			name: "a held call waiting in one hour and an answered hold of the same summary in a later hour",
			batches: [][]countRec{fresh(holdCE(at(3, 0), "w", ""), holdCE(at(5, 0), "x", ""), holdCE(at(5, 60), "x", "approved"),
				heldCallCE(gw, at(5, 61), "demo-tools", "get-sum", "allow"))},
		},
		{
			name: "a denied call, its outcome record and an ended hold dated in the next hour",
			batches: [][]countRec{fresh(heldCallCE(gw, at(20, 0), "a1", "get", "allow"), heldCallCE(gw, next, "a1", "get", "deny"),
				fmt.Sprintf(`{"specversion":"1.0","type":"straza.audit.mcp","source":"strazad","time":%q,`+
					`"data":{"session":"s1","event":"tool.post","tool":"mcp.call","app":"a1","toolName":"get","outcome":"error","call":"ce-x"}}`,
					next.Format(time.RFC3339Nano)),
				holdCE(next, "n", "approved"))},
		},
		{
			name: "a hold that moves from approval to allowed across two passes",
			batches: [][]countRec{
				fresh(holdCE(at(4, 0), "m", "")),
				fresh(holdCE(at(4, 60), "m", "approved"), heldCallCE(gw, at(4, 61), "demo-tools", "get-sum", "allow")),
			},
		},
		{
			// The client record is dated now and written with its
			// neighbours three hours ago, so the hold ages by the time it
			// was written, and the call that answers the hold pairs with it.
			name: "a client record dated ahead of its neighbours while the count catches up a record at a time",
			batches: [][]countRec{{
				{holdCE(at(20, 0), "c", ""), at(20, 0)},
				{holdCE(at(20, 60), "c", "denied"), at(20, 60)},
				{heldCallCE(hook, now, "", "shell.exec", "allow"), at(20, 120)},
				{heldCallCE(gw, at(20, 180), "demo-tools", "get-sum", "deny"), at(20, 180)},
			}},
			page: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				counter := r.app
				if tt.page > 0 {
					counter = &App{store: countFaults{Store: r.app.store, page: tt.page}, log: r.app.log}
				}
				for _, batch := range tt.batches {
					for _, rec := range batch {
						r.write(t, rec.ce, rec.written)
					}
					countUntilHead(t, r, counter)
				}
				sameAsWalk(t, r.app)
				var zero int
				if err := r.db.QueryRow(`SELECT count(*) FROM audit_hourly WHERE kind IN ('call', 'catalog', 'result') AND n = 0`).Scan(&zero); err != nil {
					t.Fatal(err)
				}
				if zero != 0 {
					t.Errorf("%d rows of a capped kind sit at zero, want none", zero)
				}
				if lines := logLines(r.logs); len(lines) != 0 {
					t.Errorf("the passes logged %v, want nothing", lines)
				}
			})
		})
	}
}

// TestDecisionCountSkips pins the records a pass counts nowhere: one that
// does not decode, and one dated more than 62 days before now or more than
// an hour after it. The cursor moves past them all the same.
func TestDecisionCountSkips(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	day := 24 * time.Hour
	// Each record is an allowed call of the server app, so the count's rows
	// say which records it counted. The last record is skipped, so the
	// cursor ends on a record the count did not count.
	tests := []struct {
		name    string
		app     string
		ce      string
		counted bool
	}{
		{"a record dated now", "now", gatewayCE(now, "now", "allow"), true},
		{"a record dated 61 days ago", "days-61", gatewayCE(now.Add(-61*day), "days-61", "allow"), true},
		{"a record dated 50 minutes ahead", "ahead-50m", gatewayCE(now.Add(50*time.Minute), "ahead-50m", "allow"), true},
		{"a record dated 90 days ago", "days-90", gatewayCE(now.Add(-90*day), "days-90", "allow"), false},
		{"a record dated in 2031", "in-2031", gatewayCE(time.Date(2031, 3, 1, 12, 0, 0, 0, time.UTC), "in-2031", "allow"), false},
		{"a record dated 2 hours ahead", "ahead-2h", gatewayCE(now.Add(2*time.Hour), "ahead-2h", "allow"), false},
		{"a record with no time", "no-time", strings.Replace(gatewayCE(now, "no-time", "allow"), `"time":`, `"when":`, 1), false},
		{"a record that does not decode", "broken", `{"type":"straza.audit.mcp","data":{"app":"broken","effect":"allow"`, false},
	}
	forEachCountStore(t, func(t *testing.T, r countRig) {
		ces := make([]string, len(tests))
		for i, tt := range tests {
			ces[i] = tt.ce
		}
		chainCEs(t, r.app, ces...)
		r.app.decisionCountPass(context.Background())
		if cur := r.cursor(t); cur.Seq != r.head(t) {
			t.Errorf("cursor = %d, want the newest record %d, which the count skipped", cur.Seq, r.head(t))
		}
		counted := map[string]bool{}
		rows, err := r.db.Query(`SELECT DISTINCT app FROM audit_hourly WHERE kind = 'call'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var app string
			if err := rows.Scan(&app); err != nil {
				t.Fatal(err)
			}
			counted[app] = true
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
		for _, tt := range tests {
			if counted[tt.app] != tt.counted {
				t.Errorf("%s: counted = %v, want %v", tt.name, counted[tt.app], tt.counted)
			}
		}
		if lines := logLines(r.logs); len(lines) != 0 {
			t.Errorf("the pass logged %v, want nothing", lines)
		}
	})
}

// TestDecisionCountStart pins where a first pass starts the cursor: one
// below the first record written in the last 62 days, at the newest record
// when none was, and at 0 on an empty trail. A record written before the
// span is not counted even when the time it carries is recent.
func TestDecisionCountStart(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	old := now.Add(-70 * 24 * time.Hour)
	tests := []struct {
		name string
		// old and recent are how many records were written 70 days ago and
		// now, in that order. Each carries a recent time.
		old, recent int
		// start answers the seq the cursor should start at from the seqs
		// written.
		start func(seqs []int64) int64
	}{
		{"records in the span", 2, 2, func(seqs []int64) int64 { return seqs[2] - 1 }},
		{"no record in the span", 2, 0, func(seqs []int64) int64 { return seqs[1] }},
		{"an empty trail", 0, 0, func([]int64) int64 { return 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				var seqs []int64
				for i := 0; i < tt.old+tt.recent; i++ {
					written := now
					if i < tt.old {
						written = old
					}
					seqs = append(seqs, r.write(t, gatewayCE(now.Add(-time.Hour), "a1", "allow"), written))
				}
				seen := &sinceReads{}
				(&App{store: windowStore{r.app.store, seen}, log: r.app.log}).decisionCountPass(context.Background())
				want := tt.start(seqs)
				if len(seen.after) == 0 || seen.after[0] != want {
					t.Errorf("the first read started after %v, want %d", seen.after, want)
				}
				if cur := r.cursor(t); !cur.Found || cur.Seq != max(want, r.head(t)) {
					t.Errorf("cursor = %+v, want it found at %d", cur, max(want, r.head(t)))
				}
				sums, err := r.app.store.AuditHourly().Sums(context.Background(), "total", time.Time{}, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				if sums[outcomeAllowed] != int64(tt.recent) {
					t.Errorf("allowed = %d, want the %d records written in the span", sums[outcomeAllowed], tt.recent)
				}
			})
		})
	}
}

// TestDecisionCountBadHolds pins a stored holds state that does not decode:
// the pass logs one error line, drops the holds and counts on. The request
// of a dropped hold stays counted as approval under its summary, and the
// call that answers it counts as a call of its own.
func TestDecisionCountBadHolds(t *testing.T) {
	t.Parallel()
	since := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	at := since.Add(3*time.Hour + time.Minute)
	for _, bad := range []string{"{", "not json", `{"id":"h"}`, `[{"at":"yesterday"}]`} {
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				ctx := context.Background()
				seedDecisions(t, r.app, []decisionSeed{{ceType: "straza.audit.approval", when: at, hold: "h", summary: "mcp.call demo-tools:get-sum", count: 1}})
				r.app.decisionCountPass(ctx)
				cur := r.cursor(t)
				if err := r.app.store.AuditHourly().Apply(ctx, cur.Seq, cur.Seq, nil, bad); err != nil {
					t.Fatal(err)
				}
				seedDecisions(t, r.app, []decisionSeed{
					{ceType: "straza.audit.approval", when: at.Add(time.Minute), hold: "h", state: "approved", count: 1},
					{ceType: "straza.audit.mcp", when: at.Add(61 * time.Second), app: "demo-tools", tool: "get-sum", effect: "allow", count: 1},
				})
				r.app.decisionCountPass(ctx)
				lines := logLines(r.logs)
				if len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) || !strings.Contains(lines[0], countHoldsDroppedMsg) {
					t.Errorf("the pass logged %v, want one ERROR line that says the holds were dropped", lines)
				}
				if cur := r.cursor(t); cur.Seq != r.head(t) || cur.Holds != "[]" {
					t.Errorf("cursor = %d with holds %s, want the newest record %d and none", cur.Seq, cur.Holds, r.head(t))
				}
				sums, err := r.app.store.AuditHourly().Sums(ctx, "total", since, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				if sums[outcomeApproval] != 1 || sums[outcomeAllowed] != 1 {
					t.Errorf("totals = %v, want the request as approval 1 and the call as allowed 1", sums)
				}
			})
		})
	}
}

// countFaults wraps a store for the count tests. page caps every trail read
// the count makes, list runs before each such read and answers its error,
// and apply, cursor and prune do the same before a write, a cursor read and
// a prune.
type countFaults struct {
	store.Store
	page                       int
	list, apply, cursor, prune func() error
}

func (f countFaults) Audit() store.AuditRepo { return faultAudit{f.Store.Audit(), f} }
func (f countFaults) AuditHourly() store.AuditHourlyRepo {
	return faultHourly{f.Store.AuditHourly(), f}
}

type faultAudit struct {
	store.AuditRepo
	f countFaults
}

func (a faultAudit) ListSince(ctx context.Context, since time.Time, afterSeq int64, limit int) ([]store.AuditRecord, error) {
	if a.f.list != nil {
		if err := a.f.list(); err != nil {
			return nil, err
		}
	}
	if a.f.page > 0 {
		limit = min(limit, a.f.page)
	}
	return a.AuditRepo.ListSince(ctx, since, afterSeq, limit)
}

type faultHourly struct {
	store.AuditHourlyRepo
	f countFaults
}

func (h faultHourly) Apply(ctx context.Context, from, to int64, deltas []store.HourlyDelta, holds string) error {
	if h.f.apply != nil {
		if err := h.f.apply(); err != nil {
			return err
		}
	}
	return h.AuditHourlyRepo.Apply(ctx, from, to, deltas, holds)
}

func (h faultHourly) Cursor(ctx context.Context) (store.HourlyCursor, error) {
	if h.f.cursor != nil {
		if err := h.f.cursor(); err != nil {
			return store.HourlyCursor{}, err
		}
	}
	return h.AuditHourlyRepo.Cursor(ctx)
}

func (h faultHourly) Prune(ctx context.Context, before time.Time) (int64, error) {
	if h.f.prune != nil {
		if err := h.f.prune(); err != nil {
			return 0, err
		}
	}
	return h.AuditHourlyRepo.Prune(ctx, before)
}

// once answers a hook that runs fn on its first call alone.
func once(fn func() error) func() error {
	var done atomic.Bool
	return func() error {
		if done.Swap(true) {
			return nil
		}
		return fn()
	}
}

// TestDecisionCountStops pins how a pass ends early. A second job that
// counted from the same cursor first ends the pass with no line, and
// nothing is counted twice. A store error ends it with one warning, and the
// next pass starts again from the stored cursor and holds. Either way the
// count then matches the walk.
func TestDecisionCountStops(t *testing.T) {
	t.Parallel()
	since := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	refused := errors.New("disk full")
	tests := []struct {
		name string
		// faults answers the store the second job counts through, given the
		// first job.
		faults func(first *App) countFaults
		// warned says the second job logs one warning that names the error.
		warned bool
	}{
		{"another job counted from the same cursor first", func(first *App) countFaults {
			return countFaults{list: once(func() error { first.decisionCountPass(context.Background()); return nil })}
		}, false},
		{"the store refuses the write", func(*App) countFaults { return countFaults{apply: once(func() error { return refused })} }, true},
		{"the trail read fails", func(*App) countFaults { return countFaults{list: once(func() error { return refused })} }, true},
		{"the cursor read fails", func(*App) countFaults { return countFaults{cursor: once(func() error { return refused })} }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				countFixture(t, r.app, since)
				faults := tt.faults(r.app)
				faults.Store = r.app.store
				logs := &syncBuffer{}
				second := &App{store: faults, log: logging.New(config.Log{Level: "info", Format: "json"}, logs)}
				second.decisionCountPass(context.Background())
				lines := logLines(logs)
				switch {
				case tt.warned && (len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) ||
					!strings.Contains(lines[0], countFailedMsg) || !strings.Contains(lines[0], "disk full")):
					t.Errorf("the pass logged %v, want one WARN line that names the error", lines)
				case !tt.warned && len(lines) != 0:
					t.Errorf("the pass logged %v, want nothing", lines)
				}
				countUntilHead(t, r, second)
				sameAsWalk(t, r.app)
				if lines := logLines(r.logs); len(lines) != 0 {
					t.Errorf("the first job logged %v, want nothing", lines)
				}
			})
		})
	}
}

// TestDecisionCountPrune pins the prune of the hourly count: it deletes the
// hours older than 63 days and logs no warning, and when the store refuses
// the delete it logs one warning that names the error, and the hours stay.
func TestDecisionCountPrune(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		prune  func() error
		warned bool
		// hours is how many hours the count holds after the prune.
		hours int
	}{
		{"the hours older than 63 days are deleted", nil, false, 1},
		{"the store refuses the delete", func() error { return errors.New("disk full") }, true, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				ctx := context.Background()
				h := r.app.store.AuditHourly()
				if err := h.Start(ctx, 0); err != nil {
					t.Fatal(err)
				}
				hour := time.Now().UTC().Truncate(time.Hour)
				if err := h.Apply(ctx, 0, 2, []store.HourlyDelta{
					{Kind: foldCall, Hour: hour.Add(-64 * 24 * time.Hour), App: "a1", Outcome: outcomeAllowed, N: 1, LastSeq: 1},
					{Kind: foldCall, Hour: hour, App: "a1", Outcome: outcomeAllowed, N: 1, LastSeq: 2},
				}, ""); err != nil {
					t.Fatal(err)
				}
				logs := &syncBuffer{}
				(&App{store: countFaults{Store: r.app.store, prune: tt.prune}, log: logging.New(config.Log{Level: "info", Format: "json"}, logs)}).pruneDecisionCount(ctx)
				lines := logLines(logs)
				switch {
				case tt.warned && (len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) ||
					!strings.Contains(lines[0], countPruneFailedMsg) || !strings.Contains(lines[0], "disk full")):
					t.Errorf("the prune logged %v, want one WARN line that names the error", lines)
				case !tt.warned && len(lines) != 0:
					t.Errorf("the prune logged %v, want nothing", lines)
				}
				var hours int
				if err := r.db.QueryRow(`SELECT count(DISTINCT hour) FROM audit_hourly`).Scan(&hours); err != nil {
					t.Fatal(err)
				}
				if hours != tt.hours {
					t.Errorf("the count holds %d hours, want %d", hours, tt.hours)
				}
			})
		})
	}
}

// TestFoldServers pins the servers the walk lists, as the hourly count
// lists them: a server only when its calls are above zero, by calls and
// then by name, at most six, with the hook lane as the row with no app.
func TestFoldServers(t *testing.T) {
	t.Parallel()
	call := func(app, outcome string) foldKey { return foldKey{Kind: foldCall, App: app, Outcome: outcome} }
	result := func(app, outcome string) foldKey { return foldKey{Kind: foldResult, App: app, Outcome: outcome} }
	tests := []struct {
		name   string
		counts map[foldKey]foldCount
		want   []serverCallsPayload
	}{
		{"no count lists no server", map[foldKey]foldCount{}, []serverCallsPayload{}},
		{"a server whose calls failed and that was asked nothing is left out",
			map[foldKey]foldCount{result("ghost", "error"): {N: 2}, call("a1", outcomeAllowed): {N: 1}},
			[]serverCallsPayload{{App: "a1", Calls: 1}}},
		{"a server whose calls moved away is left out",
			map[foldKey]foldCount{call("a1", outcomeApproval): {N: 0}, result("a1", "timeout"): {N: 1}},
			[]serverCallsPayload{}},
		{"calls, denied calls and failed results add up per server",
			map[foldKey]foldCount{
				call("demo", outcomeAllowed): {N: 3}, call("demo", outcomeDenied): {N: 1}, call("demo", outcomeApproval): {N: 1},
				result("demo", "error"): {N: 1}, result("demo", "tool_error"): {N: 1}, result("demo", "ok"): {N: 4},
				{Kind: foldCatalog, App: "demo", Outcome: outcomeAllowed}: {N: 9},
			},
			[]serverCallsPayload{{App: "demo", Calls: 5, Denied: 1, Failed: 2}}},
		{"the busiest six by calls and then by name, the hook lane among them",
			map[foldKey]foldCount{
				call("", outcomeDenied): {N: 4}, call("b", outcomeAllowed): {N: 4}, call("a", outcomeAllowed): {N: 4},
				call("c", outcomeAllowed): {N: 3}, call("d", outcomeAllowed): {N: 2}, call("f", outcomeAllowed): {N: 1}, call("e", outcomeAllowed): {N: 1},
			},
			[]serverCallsPayload{{App: "", Calls: 4, Denied: 4}, {App: "a", Calls: 4}, {App: "b", Calls: 4}, {App: "c", Calls: 3}, {App: "d", Calls: 2}, {App: "e", Calls: 1}}},
	}
	for _, tt := range tests {
		if got := foldServers(tt.counts); !slices.Equal(got, tt.want) {
			t.Errorf("%s: servers = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}
