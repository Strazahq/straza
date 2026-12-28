package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// TestOverviewPeriodOf pins which periods the overview takes and the
// sentence that refuses each other one. An hour belongs to a period when it
// starts in it, and a period that ends later ends with the current hour.
func TestOverviewPeriodOf(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 10, 20, 0, 0, time.UTC)
	hour := func(day, h int) time.Time { return time.Date(2026, 12, day, h, 0, 0, 0, time.UTC) }
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339Nano) }
	const last = "2026-12-24T00:00:00Z"
	timeMsg := func(name string) string { return fmt.Sprintf(conversationTimeMsg, name) }
	tests := []struct {
		name  string
		query url.Values
		want  overviewPeriod
		msg   string
	}{
		{name: "nothing", query: url.Values{}},
		{name: "a window", query: url.Values{"window": {"30d"}}, want: overviewPeriod{window: "30d"}},
		{name: "empty from and to beside a window", query: url.Values{"window": {"7d"}, "from": {""}, "to": {""}}, want: overviewPeriod{window: "7d"}},
		{name: "whole days", query: url.Values{"from": {"2026-12-01T00:00:00Z"}, "to": {"2026-12-08T00:00:00Z"}}, want: overviewPeriod{since: hour(1, 0), until: hour(8, 0)}},
		{name: "today as the last day ends with this hour", query: url.Values{"from": {"2026-12-20T00:00:00Z"}, "to": {last}}, want: overviewPeriod{since: hour(20, 0), until: hour(23, 11)}},
		{name: "today alone", query: url.Values{"from": {"2026-12-23T00:00:00Z"}, "to": {last}}, want: overviewPeriod{since: hour(23, 0), until: hour(23, 11)}},
		{name: "a year ahead ends with this hour", query: url.Values{"from": {"2026-12-23T00:00:00Z"}, "to": {"2027-12-23T00:00:00Z"}}, want: overviewPeriod{since: hour(23, 0), until: hour(23, 11)}},
		{name: "a day in Prague", query: url.Values{"from": {"2026-12-05T00:00:00+01:00"}, "to": {"2026-12-06T00:00:00+01:00"}}, want: overviewPeriod{since: hour(4, 23), until: hour(5, 23)}},
		{name: "a day in India holds the 24 hours that start in it", query: url.Values{"from": {"2026-12-05T00:00:00+05:30"}, "to": {"2026-12-06T00:00:00+05:30"}},
			want: overviewPeriod{since: hour(4, 19), until: hour(5, 19)}},
		{name: "62 days ago", query: url.Values{"from": {at(62 * 24 * time.Hour)}, "to": {last}},
			want: overviewPeriod{since: time.Date(2026, 10, 22, 11, 0, 0, 0, time.UTC), until: hour(23, 11)}},

		{name: "an unknown window", query: url.Values{"window": {"14d"}}, msg: overviewWindowMsg},
		{name: "an unknown window beside a period", query: url.Values{"window": {"custom"}, "from": {"2026-12-01T00:00:00Z"}, "to": {last}}, msg: overviewWindowMsg},
		{name: "a window and a period", query: url.Values{"window": {"7d"}, "from": {"2026-12-01T00:00:00Z"}, "to": {last}}, msg: overviewPeriodWindowMsg},
		{name: "a window and one end", query: url.Values{"window": {"hour"}, "to": {last}}, msg: overviewPeriodWindowMsg},
		{name: "no to", query: url.Values{"from": {"2026-12-01T00:00:00Z"}}, msg: overviewPeriodPairMsg},
		{name: "no from", query: url.Values{"to": {last}}, msg: overviewPeriodPairMsg},
		{name: "reversed", query: url.Values{"from": {"2026-12-08T00:00:00Z"}, "to": {"2026-12-01T00:00:00Z"}}, msg: overviewPeriodOrderMsg},
		{name: "no length", query: url.Values{"from": {"2026-12-08T00:00:00Z"}, "to": {"2026-12-08T00:00:00Z"}}, msg: overviewPeriodOrderMsg},
		{name: "no hour starts in it", query: url.Values{"from": {"2026-12-08T10:05:00Z"}, "to": {"2026-12-08T10:55:00Z"}}, msg: overviewPeriodOrderMsg},
		{name: "ahead of now", query: url.Values{"from": {last}, "to": {"2026-12-25T00:00:00Z"}}, msg: overviewPeriodOrderMsg},
		{name: "a second over 62 days ago", query: url.Values{"from": {at(62*24*time.Hour + time.Second)}, "to": {last}}, msg: overviewPeriodOldMsg},
		{name: "the year 1", query: url.Values{"from": {"0001-01-01T00:00:00Z"}, "to": {last}}, msg: overviewPeriodOldMsg},
		{name: "a day and no time in from", query: url.Values{"from": {"2026-12-01"}, "to": {last}}, msg: timeMsg("from")},
		{name: "no time in to", query: url.Values{"from": {"2026-12-01T00:00:00Z"}, "to": {"now"}}, msg: timeMsg("to")},
	}
	for _, tt := range tests {
		w := httptest.NewRecorder()
		got, ok := overviewPeriodOf(w, httptest.NewRequest(http.MethodGet, "/v1/admin/overview?"+tt.query.Encode(), nil), now)
		if tt.msg != "" {
			var refusal struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || ok || w.Code != http.StatusBadRequest || refusal.Error != tt.msg {
				t.Errorf("%s: ok %v, %d %q, want 400 %q", tt.name, ok, w.Code, refusal.Error, tt.msg)
			}
			continue
		}
		if !ok || w.Body.Len() != 0 || got != tt.want {
			t.Errorf("%s: %+v, ok %v, body %q; want %+v", tt.name, got, ok, w.Body, tt.want)
		}
	}
	if days := int(decisionCountSpan / (24 * time.Hour)); days != 62 {
		t.Errorf("the count covers %d days, and the refusal and the console name 62", days)
	}
}

// TestOverviewOwnPeriod drives a period of the reader's own over the API:
// it holds one bucket for each of its hours and counts only them, it has
// the period before when that lies in the 62 days of the count too, and it
// is held for a minute like the 30 days, at most ownPeriodMax of them.
func TestOverviewOwnPeriod(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	hour := time.Now().UTC().Truncate(time.Hour)
	days := func(n int) time.Time { return hour.Add(-time.Duration(n) * 24 * time.Hour) }
	calls := func(at time.Time, n int) decisionSeed {
		return decisionSeed{ceType: "straza.audit.mcp", when: at, app: "a1", tool: "get", effect: "deny", rule: "r-deny", reason: "Straza: no", count: n}
	}
	seedDecisions(t, app, []decisionSeed{
		calls(days(50).Add(time.Minute), 1), calls(days(12).Add(-time.Minute), 2), calls(days(12), 4), calls(days(10).Add(-time.Minute), 8),
		calls(days(10), 16), calls(time.Now().UTC().Add(-time.Second), 32),
	})
	countCaughtUp(t, app)
	type block struct {
		Since    time.Time               `json:"since"`
		Buckets  []decisionBucketPayload `json:"buckets"`
		Stopped  []stoppedCallPayload    `json:"stopped"`
		Before   *beforePayload          `json:"before"`
		Counting json.RawMessage         `json:"counting"`
		Minutes  json.RawMessage         `json:"minutes"`
	}
	read := func(from, to time.Time) block {
		t.Helper()
		var out struct {
			Decisions block `json:"decisions"`
		}
		q := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview?"+q.Encode(), idToken, nil, &out); code != http.StatusOK {
			t.Fatalf("overview from %s to %s = %d", from, to, code)
		}
		return out.Decisions
	}
	denied := func(b block) (n int) {
		for _, h := range b.Buckets {
			n += h.Denied
		}
		return n
	}
	for _, tt := range []struct {
		name            string
		from, to        time.Time
		buckets, denied int
		before          *beforePayload
	}{
		{"two days", days(12), days(10), 48, 12, &beforePayload{Denied: 2}},
		{"the last ten days up to now", days(10), hour.Add(30 * 24 * time.Hour), 241, 48, &beforePayload{Denied: 14}},
		{"31 days of which the 31 before begin 62 days ago", days(31).Add(time.Hour), hour.Add(time.Hour), 744, 62, &beforePayload{Denied: 1}},
		{"32 days have no whole period before", days(32), hour.Add(time.Hour), 769, 62, nil},
		{"50 days", days(50), hour.Add(time.Hour), 1201, 63, nil},
	} {
		got := read(tt.from, tt.to)
		if !time.Now().UTC().Truncate(time.Hour).Equal(hour) {
			t.Skip("the hour rolled during the test")
		}
		if !got.Since.Equal(tt.from) || len(got.Buckets) != tt.buckets || !got.Buckets[0].Start.Equal(tt.from) || denied(got) != tt.denied {
			t.Errorf("%s: since %s, %d buckets, %d denied; want %s, %d and %d", tt.name, got.Since, len(got.Buckets), denied(got), tt.from, tt.buckets, tt.denied)
		}
		if len(got.Stopped) != 1 || got.Stopped[0].Count != tt.denied {
			t.Errorf("%s: stopped = %+v, want the %d denied calls", tt.name, got.Stopped, tt.denied)
		}
		if (got.Before == nil) != (tt.before == nil) || got.Before != nil && *got.Before != *tt.before {
			t.Errorf("%s: before = %+v, want %+v", tt.name, got.Before, tt.before)
		}
		if got.Counting != nil || got.Minutes != nil {
			t.Errorf("%s: counting %s and minutes %s, want neither", tt.name, got.Counting, got.Minutes)
		}
	}

	// A read of a period that is held answers what the first one read.
	seedDecisions(t, app, []decisionSeed{calls(days(11), 100)})
	for app.decisionCountPass(context.Background()); ; app.decisionCountPass(context.Background()) {
		if head, _, err := app.store.Audit().LastHash(context.Background()); err != nil {
			t.Fatal(err)
		} else if cur, err := app.store.AuditHourly().Cursor(context.Background()); err != nil || cur.Seq >= head {
			break
		}
	}
	if got := denied(read(days(12), days(10))); got != 12 {
		t.Errorf("two days = %d denied after a second read, want the 12 held", got)
	}
	if got := denied(read(days(12), days(9))); got != 128 {
		t.Errorf("three days = %d denied, want the 128 of now", got)
	}
	for i := range ownPeriodMax + 5 {
		read(days(40), days(39).Add(-time.Duration(i)*time.Hour))
	}
	app.decisions.own.mu.Lock()
	held, newest := len(app.decisions.own.held), false
	for p := range app.decisions.own.held {
		newest = newest || p.until.Equal(days(39).Add(-time.Duration(ownPeriodMax+4)*time.Hour))
	}
	app.decisions.own.mu.Unlock()
	if held != ownPeriodMax || !newest {
		t.Errorf("%d periods are held, the newest among them %v; want %d with it", held, newest, ownPeriodMax)
	}
}
