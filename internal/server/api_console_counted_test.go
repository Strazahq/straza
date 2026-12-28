package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// countCaughtUp runs count passes on app until the hourly count holds every
// record chained so far, then empties the cached counted views, so the next
// overview read answers from the count. The app's own job may count beside
// it, and the cursor's compare and set keeps each record counted once.
func countCaughtUp(t *testing.T, app *App) {
	t.Helper()
	ctx := context.Background()
	head, _, err := app.store.Audit().LastHash(ctx)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		app.decisionCountPass(ctx)
		cur, err := app.store.AuditHourly().Cursor(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Found && cur.Seq >= head {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hourly count stopped at %d, the newest record is %d", cur.Seq, head)
		}
	}
	resetCounted(app)
}

// TestCountBehind pins when the hourly count is behind the trail: when it
// has no cursor, and when the first record after its cursor was written
// more than 30 seconds ago. How many records wait and when the cursor last
// moved say nothing: a count that keeps up at 3,800 records a second has
// some 19,000 waiting between two passes, and a quiet trail leaves the
// cursor still for hours.
func TestCountBehind(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	at := func(moved time.Duration) store.HourlyCursor {
		return store.HourlyCursor{Seq: 10, UpdatedAt: now.Add(-moved), Found: true}
	}
	var none time.Time
	tests := []struct {
		name string
		cur  store.HourlyCursor
		// next is when the first record after the cursor was written, zero
		// when no record follows it.
		next   time.Time
		behind bool
	}{
		{"no cursor on an empty trail", store.HourlyCursor{}, none, true},
		{"no cursor", store.HourlyCursor{}, now, true},
		{"at the newest record, the cursor moved an hour ago", at(time.Hour), none, false},
		{"3,800 records a second, the last pass ended 5 seconds ago", at(5 * time.Second), now.Add(-5 * time.Second), false},
		{"a quiet trail with one new record", at(time.Hour), now.Add(-time.Second), false},
		{"a stalled job, 30 seconds on", at(30 * time.Second), now.Add(-30 * time.Second), false},
		{"a stalled job, over 30 seconds on", at(31 * time.Second), now.Add(-30*time.Second - time.Millisecond), true},
		{"a catch-up of records written two days ago", at(time.Second), now.Add(-48 * time.Hour), true},
		{"a record written on a clock ahead of this one", at(time.Second), now.Add(time.Second), false},
	}
	for _, tt := range tests {
		if got := countBehind(tt.cur, tt.next, now); got != tt.behind {
			t.Errorf("%s: behind = %v, want %v", tt.name, got, tt.behind)
		}
	}
}

// quietCE is a record that the count and the walk count nowhere.
const quietCE = `{"specversion":"1.0","type":"straza.audit.admin","source":"strazad","data":{"action":"roles.assign"}}`

// written answers when the record seq was written.
func (r countRig) written(t *testing.T, seq int64) time.Time {
	t.Helper()
	recs, err := r.app.store.Audit().ListFiltered(context.Background(), store.AuditFilter{}, seq-1, 1)
	if err != nil || len(recs) != 1 || recs[0].Seq != seq {
		t.Fatalf("read the record %d: %d records, %v", seq, len(recs), err)
	}
	return recs[0].CreatedAt
}

// TestOverviewCountedReads pins the block each window answers by the state
// of the hourly count. While the count keeps up, no window reads the
// counted 24 hours, 7d and 30d the counted 7 and 30 days, each with the
// period before it, and hour the counted day with the last hour's minutes.
// While it is behind, no window and hour read the walk, and 7d and 30d the
// count with how far it got and no period before. The count is told from
// the walk by two calls chained after the count's last pass. A record
// written a minute ago starts the trail and follows the count's last pass,
// so a cursor below either is behind. No read touches the cursor's holds.
func TestOverviewCountedReads(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		ctx := context.Background()
		hour := time.Now().UTC().Truncate(time.Hour)
		since := hour.Add(-23 * time.Hour)
		allowed := func(n int) decisionSeed {
			return decisionSeed{ceType: "straza.audit.mcp", when: hour.Add(-3*time.Hour + time.Minute), app: "a1", tool: "get", effect: "allow", rule: "r-allow", count: n}
		}
		r.write(t, quietCE, time.Now().Add(-time.Minute))
		// Four allowed calls in the day, a denied call and a denied hold in
		// the day before it, and an hour with one name more than the count
		// keeps apart.
		seedDecisions(t, r.app, []decisionSeed{
			allowed(4),
			{ceType: "straza.audit.mcp", when: since.Add(-5 * time.Hour), app: "a1", tool: "get", effect: "deny", rule: "r-deny", count: 1},
			{ceType: "straza.audit.approval", when: since.Add(-5 * time.Hour), hold: "old", state: "denied", count: 1},
		})
		names := make([]string, store.HourlyNamesPerHour+1)
		for i := range names {
			names[i] = strings.Replace(gatewayCE(hour.Add(-10*time.Hour), "a9", "deny"), `"toolName":"get"`, fmt.Sprintf(`"toolName":"t%03d"`, i), 1)
		}
		chainCEs(t, r.app, names...)
		r.app.decisionCountPass(ctx)
		counted := r.cursor(t).Seq
		waiting := r.write(t, quietCE, time.Now().Add(-time.Minute))
		seedDecisions(t, r.app, []decisionSeed{allowed(2)})
		head := r.head(t)
		through := r.written(t, counted)
		view := &App{store: countFaults{Store: r.app.store, cursor: func() error { return errors.New("the overview read the holds") }}, log: r.app.log}

		// none says the row deletes the cursor row.
		const none = -1
		dayBefore := &beforePayload{Denied: 1}
		noneBefore := &beforePayload{}
		type want struct {
			buckets int
			// walk says the walk answered, which counts the two late calls.
			walk     bool
			before   *beforePayload
			counting bool
			through  bool
			namesCut bool
		}
		tests := []struct {
			name string
			// cursor is the seq the cursor row is set to, and moved how long
			// ago it moved.
			cursor int64
			moved  time.Duration
			window string
			want   want
		}{
			{"caught up, the 24 hours", head, 0, "", want{buckets: 24, before: dayBefore, namesCut: true}},
			{"caught up, 7 days", head, 0, "7d", want{buckets: 168, before: noneBefore, namesCut: true}},
			{"caught up, 30 days", head, 0, "30d", want{buckets: 720, before: noneBefore, namesCut: true}},
			{"caught up, the hour", head, 0, "hour", want{buckets: 24}},
			{"caught up, the cursor moved an hour ago, 7 days", head, time.Hour, "7d", want{buckets: 168, before: noneBefore, namesCut: true}},
			{"no cursor, the 24 hours", none, 0, "", want{buckets: 24, walk: true}},
			{"no cursor, 7 days", none, 0, "7d", want{buckets: 168, counting: true, namesCut: true}},
			{"no cursor, the hour", none, 0, "hour", want{buckets: 24, walk: true}},
			{"a record written a moment ago waits and the cursor moved 3 minutes ago, 7 days", waiting, 3 * time.Minute, "7d",
				want{buckets: 168, before: noneBefore, namesCut: true}},
			{"a record written a moment ago waits and the cursor moved 3 minutes ago, the 24 hours", waiting, 3 * time.Minute, "",
				want{buckets: 24, before: dayBefore, namesCut: true}},
			{"a record written a minute ago waits, 30 days", counted, 0, "30d", want{buckets: 720, counting: true, through: true, namesCut: true}},
			{"a record written a minute ago waits, the 24 hours", counted, 0, "", want{buckets: 24, walk: true}},
			{"a record written a minute ago waits, the hour", counted, 0, "hour", want{buckets: 24, walk: true}},
			{"no record at the cursor, 7 days", 0, 0, "7d", want{buckets: 168, counting: true, namesCut: true}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				r.exec(t, `DELETE FROM audit_hourly_cursor`)
				if tt.cursor != none {
					r.exec(t, `INSERT INTO audit_hourly_cursor (id, seq, holds, updated_at, approved_seq) VALUES (1, ?, '[]', ?, ?)`, tt.cursor, r.timeArg(time.Now().Add(-tt.moved)), tt.cursor)
				}
				view.decisions.mu.Lock()
				view.decisions.at = time.Time{}
				view.decisions.mu.Unlock()
				view.decisions.minutes.mu.Lock()
				view.decisions.minutes.at = time.Time{}
				view.decisions.minutes.mu.Unlock()
				resetCounted(view)
				out, err := view.overviewDecisions(ctx, overviewPeriod{window: tt.window})
				if err != nil {
					t.Fatalf("overviewDecisions: %v", err)
				}
				if len(out.Buckets) != tt.want.buckets {
					t.Errorf("buckets = %d, want %d", len(out.Buckets), tt.want.buckets)
				}
				sum := 0
				for _, b := range out.Buckets {
					sum += b.Allowed
				}
				if wantSum := map[bool]int{false: 4, true: 6}[tt.want.walk]; sum != wantSum {
					t.Errorf("allowed = %d, want %d (walk %v)", sum, wantSum, tt.want.walk)
				}
				if !reflect.DeepEqual(out.Before, tt.want.before) {
					t.Errorf("before = %+v, want %+v", out.Before, tt.want.before)
				}
				var wantApprovals *approvalsPayload
				if tt.want.before != nil {
					wantApprovals = &approvalsPayload{Denied: tt.want.before.Denied}
				}
				if !reflect.DeepEqual(out.ApprovalsBefore, wantApprovals) {
					t.Errorf("approvalsBefore = %+v, want %+v", out.ApprovalsBefore, wantApprovals)
				}
				switch {
				case (out.Counting != nil) != tt.want.counting:
					t.Errorf("counting = %+v, want present %v", out.Counting, tt.want.counting)
				case out.Counting != nil && tt.want.through && (out.Counting.Through == nil || !out.Counting.Through.Equal(through)):
					t.Errorf("counting through = %v, want %s, the time the record at the cursor was written", out.Counting.Through, through)
				case out.Counting != nil && !tt.want.through && out.Counting.Through != nil:
					t.Errorf("counting through = %s, want none", out.Counting.Through)
				}
				if out.NamesCut != tt.want.namesCut {
					t.Errorf("namesCut = %v, want %v", out.NamesCut, tt.want.namesCut)
				}
				if wantMinutes := map[bool]int{false: 0, true: decisionMinutes}[tt.window == overviewWindowHour]; len(out.Minutes) != wantMinutes {
					t.Errorf("minutes = %d, want %d", len(out.Minutes), wantMinutes)
				}
			})
		}
	})
}

// TestOverviewCountingThrough pins that a 7 day view read while the count
// is behind holds every record up to the one counting.through names: such
// a read is neither served from the cached view nor stored in it. Each step
// chains allowed calls and counts them, and a step that reads the count
// behind then writes a record dated a minute ago after the cursor.
func TestOverviewCountingThrough(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		ctx := context.Background()
		when := time.Now().UTC().Truncate(time.Hour).Add(-3*time.Hour + time.Minute)
		steps := []struct {
			name    string
			calls   int
			behind  bool
			allowed int
		}{
			{"behind after four calls", 4, true, 4},
			{"behind after two more", 2, true, 6},
			{"caught up after one more", 1, false, 7},
		}
		for _, s := range steps {
			seedDecisions(t, r.app, []decisionSeed{{ceType: "straza.audit.mcp", when: when, app: "a1", tool: "get", effect: "allow", rule: "r-allow", count: s.calls}})
			countUntilHead(t, r, r.app)
			cur := r.cursor(t)
			if s.behind {
				r.write(t, quietCE, time.Now().Add(-time.Minute))
			}
			out, err := r.app.overviewDecisions(ctx, overviewPeriod{window: "7d"})
			if err != nil {
				t.Fatalf("%s: %v", s.name, err)
			}
			allowed := 0
			for _, b := range out.Buckets {
				allowed += b.Allowed
			}
			if allowed != s.allowed {
				t.Errorf("%s: allowed = %d, want %d", s.name, allowed, s.allowed)
			}
			switch {
			case (out.Counting != nil) != s.behind:
				t.Errorf("%s: counting = %+v, want present %v", s.name, out.Counting, s.behind)
			case s.behind && (out.Counting.Through == nil || !out.Counting.Through.Equal(r.written(t, cur.Seq))):
				t.Errorf("%s: counting through = %v, want %s, the time the record at the cursor was written", s.name, out.Counting.Through, r.written(t, cur.Seq))
			}
		}
	})
}

// TestOverviewCountedWindows drives GET /v1/admin/overview once the count
// caught up: no window reads 24 hours, 7d 168 and 30d 720, each with the
// period before it, and window=hour the day's 24 with the minutes and no
// period before. No read carries counting.
func TestOverviewCountedWindows(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	seedDecisions(t, app, []decisionSeed{{ceType: "straza.audit.mcp", when: time.Now().UTC().Add(-2 * time.Hour),
		app: "a1", tool: "get", effect: "allow", rule: "r-allow", count: 3}})
	countCaughtUp(t, app)
	tests := []struct {
		query   string
		buckets int
		before  bool
	}{
		{"", 24, true},
		{"?window=7d", 168, true},
		{"?window=30d", 720, true},
		{"?window=hour", 24, false},
	}
	for _, tt := range tests {
		var out struct {
			Decisions map[string]json.RawMessage `json:"decisions"`
		}
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview"+tt.query, idToken, nil, &out); code != http.StatusOK {
			t.Fatalf("overview%s = %d", tt.query, code)
		}
		var buckets []json.RawMessage
		if err := json.Unmarshal(out.Decisions["buckets"], &buckets); err != nil || len(buckets) != tt.buckets {
			t.Errorf("overview%s: buckets = %d (%v), want %d", tt.query, len(buckets), err, tt.buckets)
		}
		_, before := out.Decisions["before"]
		_, approvalsBefore := out.Decisions["approvalsBefore"]
		if before != tt.before || approvalsBefore != tt.before {
			t.Errorf("overview%s: before %v and approvalsBefore %v, want both %v", tt.query, before, approvalsBefore, tt.before)
		}
		if _, counting := out.Decisions["counting"]; counting {
			t.Errorf("overview%s carries counting %s, want none once the count caught up", tt.query, out.Decisions["counting"])
		}
	}
}
