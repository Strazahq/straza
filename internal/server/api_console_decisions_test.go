package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/store"
)

// decisionSeed is one chained record the overview decision block reads: a
// decision record, or with ceType straza.audit.approval a request record
// whose summary names the call, or the resolution record that ends a hold.
type decisionSeed struct {
	ceType  string
	when    time.Time
	app     string
	tool    string
	effect  string
	reason  string
	summary string
	// rule is the rule id the record carries; empty means r1, the rule the
	// held pairs share.
	rule  string
	count int
	// event is the event kind of a list or view record, which names no tool:
	// tools.list, resources.list or resources.read. Empty means tool.pre.
	event string
	// noEvent leaves data.event out of the record.
	noEvent bool
	// state is how a resolution record says its hold ended: approved,
	// denied or expired. Empty makes the approval record a request.
	state string
	// hold names the approval ids of an approval record, hold-1 to hold-n
	// for count n, so a resolution seed with the same hold ends the holds a
	// request seed opened. Empty gives each request its record id.
	hold string
}

// seedDecisions chains the seeds as the emitters write them: a hook-lane
// record is straza.audit.tool with the data keys pdp.go spools, a gateway
// record is straza.audit.mcp with the keys gateway_tools.go spools.
func seedDecisions(t *testing.T, app *App, seeds []decisionSeed) {
	t.Helper()
	ctx := context.Background()
	var events []store.ChainEvent
	// The chain dedupes by CE id, so every call mints its own id space.
	batch := time.Now().UnixNano()
	n := 0
	flush := func() {
		t.Helper()
		if len(events) == 0 {
			return
		}
		if _, err := app.store.Audit().AppendChained(ctx, events, audit.Genesis, audit.Link); err != nil {
			t.Fatalf("AppendChained: %v", err)
		}
		events = events[:0]
	}
	for _, s := range seeds {
		rule := s.rule
		if rule == "" {
			rule = "r1"
		}
		for i := 0; i < s.count; i++ {
			n++
			id := fmt.Sprintf("ce-dec-%d-%05d", batch, n)
			if s.ceType == "straza.audit.approval" {
				approvalID, phase, state := id, "request", "pending"
				if s.hold != "" {
					approvalID = fmt.Sprintf("%s-%d", s.hold, i+1)
				}
				if s.state != "" {
					phase, state = "resolution", s.state
				}
				events = append(events, store.ChainEvent{CEID: id, CE: fmt.Sprintf(
					`{"specversion":"1.0","id":%q,"type":"straza.audit.approval","source":"strazad","time":%q,`+
						`"data":{"phase":%q,"approvalId":%q,"state":%q,"session":"s1","user":"u1",`+
						`"rule":%q,"set":"baseline","lane":"gateway","summary":%q}}`,
					id, s.when.Format(time.RFC3339Nano), phase, approvalID, state, rule, s.summary)})
				if len(events) == 500 {
					flush()
				}
				continue
			}
			// A gateway record names the event kind in tool and the resolved
			// tool in toolName; a hook record names its tool in tool alone.
			tool, toolName := s.tool, ""
			if s.ceType == "straza.audit.mcp" {
				tool, toolName = "mcp.call", s.tool
			}
			event := `"event":"tool.pre",`
			switch {
			case s.noEvent:
				event = ""
			case s.event != "":
				event, tool, toolName = fmt.Sprintf(`"event":%q,`, s.event), "", ""
			}
			events = append(events, store.ChainEvent{CEID: id, CE: fmt.Sprintf(
				`{"specversion":"1.0","id":%q,"type":%q,"source":"strazad","time":%q,`+
					`"data":{"session":"s1","user":"u1","harness":"claude-code/2.1.0",%s`+
					`"tool":%q,"app":%q,"toolName":%q,"effect":%q,"ruleId":%q,`+
					`"setName":"baseline","reason":%q,"snapshot":"snap-1"}}`,
				id, s.ceType, s.when.Format(time.RFC3339Nano), event, tool, s.app, toolName, s.effect, rule, s.reason)})
			if len(events) == 500 {
				flush()
			}
		}
	}
	flush()
}

// TestOverviewDecisionBlock drives GET /v1/admin/overview: the decision
// block is 24 hour-aligned buckets ending with the current hour, empty
// hours carry zeros, the effect words map to the three outcomes the console
// reads, an allowed catalog read counts apart from them, the stopped list is
// the busiest five groups with the reason of their newest record verbatim
// and that record's seq, and the whole block is cached
// for a minute so a 30 second poll costs one read. The reads come from the
// hourly count once it caught up with the trail.
func TestOverviewDecisionBlock(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")

	hour := time.Now().UTC().Truncate(time.Hour)
	since := hour.Add(-23 * time.Hour)
	at := func(bucket int) time.Time { return since.Add(time.Duration(bucket)*time.Hour + time.Minute) }

	seeds := []decisionSeed{
		// Records the block must not count: the wrong type, a decision from
		// before the window, and one dated after it.
		{ceType: "straza.audit.admin", when: at(4), effect: "allow", count: 1},
		{ceType: "straza.audit.mcp", when: since.Add(-90 * time.Minute), app: "files", tool: "mcp.call", effect: "deny", reason: "too old", count: 3},
		{ceType: "straza.audit.mcp", when: hour.Add(2 * time.Hour), app: "files", tool: "mcp.call", effect: "deny", reason: "from the future", count: 3},
		// A held gateway call is its approval request record and then its
		// decision record; a held hook call is the request and then the hold
		// recorded as deny. With no resolution record found for their holds
		// both are approval and both land in the same app and tool group.
		{ceType: "straza.audit.approval", when: at(3), summary: "mcp.call github:read", count: 4},
		{ceType: "straza.audit.mcp", when: at(3).Add(90 * time.Second), app: "github", tool: "mcp.call", effect: "allow", reason: "Straza: a human decides", count: 4},
		{ceType: "straza.audit.approval", when: at(10), summary: "mcp.call github:read", count: 3},
		{ceType: "straza.audit.tool", when: at(10).Add(2 * time.Second), app: "github", tool: "mcp.call", effect: "deny", reason: "Straza: approval requested", count: 3},
		// A request no decision record answered: counted by its own time
		// and named by its summary.
		{ceType: "straza.audit.approval", when: at(15), summary: "mcp.call db:write", count: 1},
		// A request older than the match window does not re-label the
		// decision that follows it.
		{ceType: "straza.audit.approval", when: at(17), summary: "mcp.call db:write", count: 1},
		{ceType: "straza.audit.mcp", when: at(17).Add(11 * time.Minute), app: "db", tool: "mcp.call", effect: "allow", reason: "Straza: allowed late", count: 1},
		// The hook lane records no app; the empty name is its own group.
		{ceType: "straza.audit.tool", when: at(3), tool: "shell.exec", effect: "deny", reason: "Straza: rm is blocked", rule: "r-deny", count: 5},
		{ceType: "straza.audit.tool", when: at(3), tool: "shell.exec", effect: "deny", reason: "Straza: no rule allows it", rule: "r-deny", count: 2},
		{ceType: "straza.audit.mcp", when: at(20), app: "db", tool: "mcp.call", effect: "deny", reason: "Straza: writes are denied", rule: "r-deny", count: 2},
		// Three single denies: the sixth group falls off the list of five,
		// and the survivors are ordered by app name.
		{ceType: "straza.audit.mcp", when: at(23), app: "aaa", tool: "mcp.call", effect: "deny", reason: "Straza: aaa", rule: "r-deny", count: 1},
		{ceType: "straza.audit.mcp", when: at(23), app: "mmm", tool: "mcp.call", effect: "deny", reason: "Straza: mmm", rule: "r-deny", count: 1},
		{ceType: "straza.audit.mcp", when: at(23), app: "zzz", tool: "mcp.call", effect: "deny", reason: "Straza: zzz", rule: "r-deny", count: 1},
		// A catalog read is the gateway's record of a tools/list or a
		// resources/list answer. It counts apart from the allowed calls.
		{ceType: "straza.audit.mcp", when: at(5), event: "tools.list", effect: "allow", reason: "catalog served", rule: "r-none", count: 6},
		{ceType: "straza.audit.mcp", when: at(5), app: "files", event: "resources.list", effect: "allow", reason: "views served", rule: "r-none", count: 3},
		// A view read serves one view and can be refused, so an allowed one
		// counts with the allowed calls. A record with no event key does too.
		{ceType: "straza.audit.mcp", when: at(7), app: "files", event: "resources.read", effect: "allow", reason: "view served", rule: "r-none", count: 2},
		{ceType: "straza.audit.mcp", when: at(7), app: "files", tool: "mcp.call", effect: "allow", reason: "Straza: allowed by rule", rule: "r-files", noEvent: true, count: 4},
		// Only the gateway writes a catalog read: a hook-lane record that
		// names the event counts as any other allowed decision.
		{ceType: "straza.audit.tool", when: at(8), event: "tools.list", effect: "allow", reason: "catalog served", rule: "r-none", count: 2},
		// A denied or a held record is never a catalog read. Both groups
		// sort after the five the stopped list keeps.
		{ceType: "straza.audit.mcp", when: at(8), app: "zzzz", event: "tools.list", effect: "deny", reason: "Straza: zzzz", rule: "r-deny", count: 1},
		{ceType: "straza.audit.approval", when: at(9), summary: "tools.list zzzz", count: 1},
		{ceType: "straza.audit.mcp", when: at(9).Add(time.Second), app: "zzzz", event: "tools.list", effect: "allow", reason: "catalog served", count: 1},
	}
	// 200 allows an hour from a plain allow rule: the bulk of the window,
	// and the reason every bucket carries the same floor.
	for b := 0; b < 24; b++ {
		seeds = append(seeds, decisionSeed{ceType: "straza.audit.mcp", when: at(b),
			app: "files", tool: "mcp.call", effect: "allow", reason: "Straza: allowed by rule", rule: "r-files", count: 200})
	}
	seedDecisions(t, app, seeds)
	countCaughtUp(t, app)

	type bucket struct {
		Start    time.Time `json:"start"`
		Allowed  int       `json:"allowed"`
		Approval int       `json:"approval"`
		Denied   int       `json:"denied"`
		Catalog  int       `json:"catalog"`
	}
	type stopped struct {
		App     string `json:"app"`
		Tool    string `json:"tool"`
		Outcome string `json:"outcome"`
		Count   int    `json:"count"`
		Reason  string `json:"reason"`
		Seq     int64  `json:"seq"`
	}
	var out struct {
		Decisions struct {
			Since   time.Time `json:"since"`
			Buckets []bucket  `json:"buckets"`
			Stopped []stopped `json:"stopped"`
		} `json:"decisions"`
	}
	get := func() {
		t.Helper()
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview", idToken, nil, &out); code != http.StatusOK {
			t.Fatalf("overview = %d", code)
		}
	}
	get()
	if !out.Decisions.Since.Equal(since) {
		// The seeds are placed against the hour the test started in. A roll
		// over that boundary is not a failure of the handler.
		t.Skipf("the hour rolled during the test: since = %s, seeded against %s", out.Decisions.Since, since)
	}
	if len(out.Decisions.Buckets) != 24 {
		t.Fatalf("buckets = %d, want 24", len(out.Decisions.Buckets))
	}

	wantApproval := map[int]int{3: 4, 9: 1, 10: 3, 15: 1, 17: 1}
	wantDenied := map[int]int{3: 7, 8: 1, 20: 2, 23: 3}
	wantAllowed := map[int]int{7: 206, 8: 202, 17: 201}
	wantCatalog := map[int]int{5: 9}
	for i, b := range out.Decisions.Buckets {
		if want := since.Add(time.Duration(i) * time.Hour); !b.Start.Equal(want) {
			t.Errorf("bucket %d starts %s, want %s", i, b.Start, want)
		}
		allowed, ok := wantAllowed[i]
		if !ok {
			allowed = 200
		}
		if b.Allowed != allowed {
			t.Errorf("bucket %d allowed = %d, want %d", i, b.Allowed, allowed)
		}
		if b.Approval != wantApproval[i] {
			t.Errorf("bucket %d approval = %d, want %d", i, b.Approval, wantApproval[i])
		}
		if b.Denied != wantDenied[i] {
			t.Errorf("bucket %d denied = %d, want %d", i, b.Denied, wantDenied[i])
		}
		if b.Catalog != wantCatalog[i] {
			t.Errorf("bucket %d catalog = %d, want %d", i, b.Catalog, wantCatalog[i])
		}
	}

	want := []stopped{
		{App: "", Tool: "shell.exec", Outcome: "denied", Count: 7, Reason: "Straza: no rule allows it"},
		{App: "github", Tool: "mcp.call", Outcome: "approval", Count: 7, Reason: "Straza: approval requested"},
		{App: "", Tool: "mcp.call db:write", Outcome: "approval", Count: 2, Reason: ""},
		{App: "db", Tool: "mcp.call", Outcome: "denied", Count: 2, Reason: "Straza: writes are denied"},
		{App: "aaa", Tool: "mcp.call", Outcome: "denied", Count: 1, Reason: "Straza: aaa"},
	}
	if len(out.Decisions.Stopped) != len(want) {
		t.Fatalf("stopped = %+v, want %d entries", out.Decisions.Stopped, len(want))
	}
	// Each row's seq is the newest chained record of its group that carries
	// its reason. A held call that no decision answered is its request.
	recs, err := app.store.Audit().ListSince(context.Background(), since, 0, 10000)
	if err != nil {
		t.Fatalf("ListSince: %v", err)
	}
	newest := func(w stopped) int64 {
		var seq int64
		for _, rec := range recs {
			var ce decisionCE
			if json.Unmarshal([]byte(rec.CE), &ce) != nil {
				continue
			}
			name := ce.Data.Tool
			if ce.Data.ToolName != "" {
				name = ce.Data.ToolName
			}
			decision := (ce.Type == "straza.audit.tool" || ce.Type == "straza.audit.mcp") &&
				ce.Data.App == w.App && name == w.Tool && ce.Data.Reason == w.Reason
			request := ce.Type == "straza.audit.approval" && ce.Data.Phase == "request" &&
				w.App == "" && w.Reason == "" && ce.Data.Summary == w.Tool
			if decision || request {
				seq = max(seq, rec.Seq)
			}
		}
		return seq
	}
	for i, w := range want {
		w.Seq = newest(w)
		if w.Seq == 0 {
			t.Fatalf("no chained record matches %+v", w)
		}
		if out.Decisions.Stopped[i] != w {
			t.Errorf("stopped[%d] = %+v, want %+v", i, out.Decisions.Stopped[i], w)
		}
	}
	// The console opens a row's record with the audit read after seq-1.
	first := out.Decisions.Stopped[0]
	var page []struct {
		Seq int64  `json:"seq"`
		CE  string `json:"ce"`
	}
	if code := adminReq(t, http.MethodGet, fmt.Sprintf("%s/v1/admin/audit?after=%d&limit=1", base, first.Seq-1), idToken, nil, &page); code != http.StatusOK {
		t.Fatalf("audit read = %d", code)
	}
	if len(page) != 1 || page[0].Seq != first.Seq || !strings.Contains(page[0].CE, first.Reason) {
		t.Errorf("audit read after %d = %+v, want record %d with reason %q", first.Seq-1, page, first.Seq, first.Reason)
	}

	// The cache: records chained after the first read stay invisible until
	// the entry ages out, and show up on the first read after it does and
	// the count holds them.
	seedDecisions(t, app, []decisionSeed{{ceType: "straza.audit.mcp", when: at(23),
		app: "files", tool: "mcp.call", effect: "deny", reason: "Straza: late", rule: "r-deny", count: 40}})
	get()
	if got := out.Decisions.Buckets[23].Denied; got != 3 {
		t.Errorf("bucket 23 denied = %d after a cached read, want the cached 3", got)
	}
	countCaughtUp(t, app)
	get()
	if got := out.Decisions.Buckets[23].Denied; got != 43 {
		t.Errorf("bucket 23 denied = %d after the cache aged out, want 43", got)
	}
	if len(out.Decisions.Stopped) == 0 || out.Decisions.Stopped[0].Reason != "Straza: late" {
		t.Errorf("stopped[0] = %+v, want the 40 late denials first", out.Decisions.Stopped)
	}
}

// TestOverviewHeldCallEnding pins how a held call counts by how its hold
// ended. Allowed once a person approved it and it ran, denied once a person
// denied it or it expired, and approval while no resolution record says it
// ended. Each count lands in the hour of the call's record, or of the
// request when no call record answered it, and the stopped groups follow
// the same rule. The seeds are chained in the order the lanes write them:
// the gateway writes its call record after the resolution, the hook lane
// writes the hold as a deny before it and the retry's allow after it.
func TestOverviewHeldCallEnding(t *testing.T) {
	t.Parallel()
	since := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	at := func(bucket, seconds int) time.Time {
		return since.Add(time.Duration(bucket)*time.Hour + time.Minute + time.Duration(seconds)*time.Second)
	}
	const (
		gw, hook, held = "straza.audit.mcp", "straza.audit.tool", "straza.audit.approval"
		sum            = "mcp.call demo-tools:get-sum"
	)
	request := func(when time.Time, hold string) decisionSeed {
		return decisionSeed{ceType: held, when: when, hold: hold, summary: sum, count: 1}
	}
	ended := func(when time.Time, hold, state string) decisionSeed {
		return decisionSeed{ceType: held, when: when, hold: hold, state: state, count: 1}
	}
	call := func(ceType string, when time.Time, effect, reason string) decisionSeed {
		if ceType == hook {
			return decisionSeed{ceType: hook, when: when, tool: "shell.exec", effect: effect, reason: reason, count: 1}
		}
		return decisionSeed{ceType: gw, when: when, app: "demo-tools", tool: "get-sum", effect: effect, reason: reason, count: 1}
	}
	type counts struct{ allowed, approval, denied int }
	type group struct {
		app, tool, outcome string
		count              int
		reason             string
	}
	const (
		asked    = "Straza: approval requested"
		approved = "Straza: a person approved it"
		refused  = "Straza: approval denied by a person"
		lapsed   = "Straza: approval request expired with no decision"
		waits    = "Straza: approval pending"
	)
	for _, tc := range []struct {
		name    string
		seeds   []decisionSeed
		buckets map[int]counts
		stopped []group
	}{
		{
			name: "one gateway tool with a policy deny, two holds approved, one denied, one expired and one waiting",
			seeds: []decisionSeed{
				{ceType: gw, when: at(1, 0), app: "demo-tools", tool: "get-sum", effect: "allow", reason: "Straza: allowed by rule", rule: "r-allow", count: 3},
				{ceType: gw, when: at(2, 0), app: "demo-tools", tool: "get-sum", effect: "deny", reason: "Straza: get-sum is blocked", rule: "r-deny", count: 1},
				request(at(4, 0), "ok-a"), ended(at(4, 60), "ok-a", "approved"), call(gw, at(4, 61), "allow", approved),
				request(at(6, 0), "ok-b"), ended(at(6, 60), "ok-b", "approved"), call(gw, at(6, 61), "allow", approved),
				request(at(8, 0), "no"), ended(at(8, 60), "no", "denied"), call(gw, at(8, 61), "deny", refused),
				request(at(10, 0), "late"), ended(at(10, 90), "late", "expired"), call(gw, at(10, 91), "deny", lapsed),
				// The hold cap answered pending, and no person has decided yet.
				request(at(12, 0), "wait"), call(gw, at(12, 120), "deny", waits),
			},
			buckets: map[int]counts{1: {allowed: 3}, 2: {denied: 1}, 4: {allowed: 1}, 6: {allowed: 1}, 8: {denied: 1}, 10: {denied: 1}, 12: {approval: 1}},
			stopped: []group{
				{"demo-tools", "get-sum", outcomeDenied, 3, lapsed},
				{"demo-tools", "get-sum", outcomeApproval, 1, waits},
			},
		},
		{
			name:    "a hook hold a person approved adds nothing beside the retry's allow",
			seeds:   []decisionSeed{request(at(3, 0), "h"), call(hook, at(3, 1), "deny", asked), ended(at(3, 60), "h", "approved"), call(hook, at(3, 70), "allow", approved)},
			buckets: map[int]counts{3: {allowed: 1}},
		},
		{
			name:    "a hook hold a person denied counts as denied once",
			seeds:   []decisionSeed{request(at(3, 0), "h"), call(hook, at(3, 1), "deny", asked), ended(at(3, 60), "h", "denied")},
			buckets: map[int]counts{3: {denied: 1}},
			stopped: []group{{"", "shell.exec", outcomeDenied, 1, asked}},
		},
		{
			name:    "a hook hold that expired counts as denied once",
			seeds:   []decisionSeed{request(at(3, 0), "h"), call(hook, at(3, 1), "deny", asked), ended(at(3, 90), "h", "expired")},
			buckets: map[int]counts{3: {denied: 1}},
			stopped: []group{{"", "shell.exec", outcomeDenied, 1, asked}},
		},
		{
			name:    "a hook hold that waits counts as approval",
			seeds:   []decisionSeed{request(at(3, 0), "h"), call(hook, at(3, 1), "deny", asked)},
			buckets: map[int]counts{3: {approval: 1}},
			stopped: []group{{"", "shell.exec", outcomeApproval, 1, asked}},
		},
		{
			// A retry while the hold waits is another deny with no request of
			// its own, so it counts as denied whatever the hold's ending.
			name: "a hook retry while its hold waits counts as denied",
			seeds: []decisionSeed{
				request(at(3, 0), "h"), call(hook, at(3, 1), "deny", asked), call(hook, at(3, 30), "deny", asked),
				ended(at(3, 60), "h", "approved"), call(hook, at(3, 70), "allow", approved),
			},
			buckets: map[int]counts{3: {allowed: 1, denied: 1}},
			stopped: []group{{"", "shell.exec", outcomeDenied, 1, asked}},
		},
		{
			name: "two overlapping holds of one session on one rule that end in request order",
			seeds: []decisionSeed{
				request(at(5, 0), "a"), request(at(5, 5), "b"),
				ended(at(5, 30), "a", "approved"), call(gw, at(5, 31), "allow", approved),
				ended(at(5, 40), "b", "denied"), call(gw, at(5, 41), "deny", refused),
			},
			buckets: map[int]counts{5: {allowed: 1, denied: 1}},
			stopped: []group{{"demo-tools", "get-sum", outcomeDenied, 1, refused}},
		},
		{
			// A call pairs with the oldest request of its session and rule, so
			// when the later hold ends first the endings swap: the call that
			// ran takes the denial, and the denied call takes the approval,
			// which a call that did not run counts nowhere.
			name: "two overlapping holds of one session on one rule that end out of request order",
			seeds: []decisionSeed{
				request(at(5, 0), "a"), request(at(5, 5), "b"),
				ended(at(5, 30), "b", "approved"), call(gw, at(5, 31), "allow", approved),
				ended(at(5, 40), "a", "denied"), call(gw, at(5, 41), "deny", refused),
			},
			buckets: map[int]counts{5: {denied: 1}},
			stopped: []group{{"demo-tools", "get-sum", outcomeDenied, 1, approved}},
		},
		{
			name:    "a resolution outside the window leaves the call as approval",
			seeds:   []decisionSeed{request(at(20, 0), "h"), call(hook, at(20, 1), "deny", asked), ended(at(24, 60), "h", "approved")},
			buckets: map[int]counts{20: {approval: 1}},
			stopped: []group{{"", "shell.exec", outcomeApproval, 1, asked}},
		},
		{
			// A request no call record answered counts by its own time and
			// is named by its summary. Once approved it adds nothing, because
			// the call that runs on it writes its own allow.
			name: "a request with no call record counts by how its hold ended",
			seeds: []decisionSeed{
				request(at(14, 0), "ok"), ended(at(14, 60), "ok", "approved"),
				request(at(15, 0), "no"), ended(at(15, 60), "no", "denied"),
				request(at(16, 0), "late"), ended(at(16, 90), "late", "expired"),
				request(at(17, 0), "wait"),
			},
			buckets: map[int]counts{15: {denied: 1}, 16: {denied: 1}, 17: {approval: 1}},
			stopped: []group{{"", sum, outcomeDenied, 2, ""}, {"", sum, outcomeApproval, 1, ""}},
		},
		{
			// A record is stored after the time it carries, so one dated
			// less than a bucket before the window can be read with it.
			// The store cuts a page at its byte bound, so the count reads on
			// until a page is empty.
			name:    "calls whose records fill more than one page are all counted",
			seeds:   []decisionSeed{{ceType: gw, when: at(5, 0), app: "demo-tools", tool: "get-sum", effect: "allow", reason: strings.Repeat("x", 200<<10), rule: "r-allow", count: 100}},
			buckets: map[int]counts{5: {allowed: 100}},
		},
		{
			name: "a call and a request dated just before the window count nowhere",
			seeds: []decisionSeed{
				call(gw, since.Add(-time.Nanosecond), "allow", "Straza: allowed by rule"),
				call(hook, since.Add(-59*time.Minute), "deny", "Straza: shell.exec is blocked"),
				request(since.Add(-time.Nanosecond), "early"),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := testApp(t)
			seedDecisions(t, app, tc.seeds)
			buckets, groups, _, err := app.countDecisions(context.Background(), since, time.Hour, decisionHours)
			if err != nil {
				t.Fatalf("countDecisions: %v", err)
			}
			var total, want counts
			for i, b := range buckets {
				got, w := counts{b.Allowed, b.Approval, b.Denied}, tc.buckets[i]
				if got != w {
					t.Errorf("hour %d = %+v, want %+v", i, got, w)
				}
				total = counts{total.allowed + got.allowed, total.approval + got.approval, total.denied + got.denied}
				want = counts{want.allowed + w.allowed, want.approval + w.approval, want.denied + w.denied}
			}
			if total != want {
				t.Errorf("totals = %+v, want %+v", total, want)
			}
			var stopped []group
			for _, s := range topStopped(groups) {
				stopped = append(stopped, group{s.App, s.Tool, s.Outcome, s.Count, s.Reason})
			}
			if fmt.Sprint(stopped) != fmt.Sprint(tc.stopped) {
				t.Errorf("stopped = %+v, want %+v", stopped, tc.stopped)
			}
		})
	}
}

// TestOverviewDecisionMinutes drives GET /v1/admin/overview?window=hour: the
// decisions block then also carries 60 minute-aligned buckets ending with
// the current minute, counted by the rules of the day block, the read
// without the parameter carries no minutes key, any other window is refused
// with a sentence, and the minutes are cached for five seconds so many
// viewers cost one scan.
func TestOverviewDecisionMinutes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")

	minute := time.Now().UTC().Truncate(time.Minute)
	since := minute.Add(-59 * time.Minute)
	at := func(bucket int) time.Time { return since.Add(time.Duration(bucket)*time.Minute + time.Second) }
	seedDecisions(t, app, []decisionSeed{
		// A record dated before the hour and one dated after it stay out.
		{ceType: "straza.audit.mcp", when: since.Add(-90 * time.Second), app: "files", tool: "mcp.call", effect: "allow", reason: "too old", rule: "r-files", count: 3},
		{ceType: "straza.audit.mcp", when: minute.Add(2 * time.Minute), app: "files", tool: "mcp.call", effect: "allow", reason: "from the future", rule: "r-files", count: 3},
		// A record lands in the minute of its time.
		{ceType: "straza.audit.mcp", when: at(0), app: "files", tool: "mcp.call", effect: "allow", reason: "Straza: allowed by rule", rule: "r-files", count: 2},
		{ceType: "straza.audit.mcp", when: at(30), app: "files", tool: "mcp.call", effect: "allow", reason: "Straza: allowed by rule", rule: "r-files", count: 5},
		{ceType: "straza.audit.tool", when: at(30), tool: "shell.exec", effect: "deny", reason: "Straza: rm is blocked", rule: "r-deny", count: 2},
		// A catalog read counts apart in its minute, and a held call is
		// paired with its request, as in the day block.
		{ceType: "straza.audit.mcp", when: at(30), event: "tools.list", effect: "allow", reason: "catalog served", rule: "r-none", count: 4},
		{ceType: "straza.audit.approval", when: at(45), summary: "mcp.call github:read", count: 1},
		{ceType: "straza.audit.mcp", when: at(45).Add(2 * time.Second), app: "github", tool: "mcp.call", effect: "allow", reason: "Straza: a human decides", count: 1},
		{ceType: "straza.audit.mcp", when: at(59), app: "files", tool: "mcp.call", effect: "allow", reason: "Straza: allowed by rule", rule: "r-files", count: 7},
	})

	// Without the parameter the block is the day alone.
	var plain struct {
		Decisions map[string]json.RawMessage `json:"decisions"`
	}
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview", idToken, nil, &plain); code != http.StatusOK {
		t.Fatalf("overview = %d", code)
	}
	if _, ok := plain.Decisions["minutes"]; ok || plain.Decisions["buckets"] == nil {
		t.Errorf("decisions without window = %v, want buckets and no minutes key", plain.Decisions)
	}

	type bucket struct {
		Start    time.Time `json:"start"`
		Allowed  int       `json:"allowed"`
		Approval int       `json:"approval"`
		Denied   int       `json:"denied"`
		Catalog  int       `json:"catalog"`
	}
	var out struct {
		Decisions struct {
			Buckets []bucket          `json:"buckets"`
			Stopped []json.RawMessage `json:"stopped"`
			Minutes []bucket          `json:"minutes"`
		} `json:"decisions"`
	}
	get := func() {
		t.Helper()
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview?window=hour", idToken, nil, &out); code != http.StatusOK {
			t.Fatalf("overview?window=hour = %d", code)
		}
		if len(out.Decisions.Minutes) != 60 {
			t.Fatalf("minutes = %d, want 60", len(out.Decisions.Minutes))
		}
	}
	get()
	if !out.Decisions.Minutes[59].Start.Equal(minute) {
		// The seeds are placed against the minute the test started in. A
		// roll over that boundary is not a failure of the handler.
		t.Skipf("the minute rolled during the test: the last minute starts %s, seeded against %s", out.Decisions.Minutes[59].Start, minute)
	}
	want := map[int]bucket{
		0:  {Allowed: 2},
		30: {Allowed: 5, Denied: 2, Catalog: 4},
		45: {Approval: 1},
		59: {Allowed: 7},
	}
	for i, b := range out.Decisions.Minutes {
		w := want[i]
		w.Start = since.Add(time.Duration(i) * time.Minute)
		if !b.Start.Equal(w.Start) || b.Allowed != w.Allowed || b.Approval != w.Approval || b.Denied != w.Denied || b.Catalog != w.Catalog {
			t.Errorf("minute %d = %+v, want %+v", i, b, w)
		}
	}
	// The day's block rides along unchanged, the stopped list included.
	if len(out.Decisions.Buckets) != 24 || len(out.Decisions.Stopped) != 2 {
		t.Errorf("buckets = %d and stopped = %d on a window=hour read, want 24 and 2", len(out.Decisions.Buckets), len(out.Decisions.Stopped))
	}

	for _, window := range []string{"day", "minute", "HOUR", "60", "7D", "7", "week", "30days", "24h"} {
		var refusal struct {
			Error string `json:"error"`
		}
		code := adminReq(t, http.MethodGet, base+"/v1/admin/overview?window="+window, idToken, nil, &refusal)
		const sentence = "window takes hour, 7d or 30d, and this request sent another. " +
			"Send window=hour to add the last hour counted by the minute, window=7d or window=30d to read the last 7 or 30 days, " +
			"or leave window out to read the last 24 hours."
		if code != http.StatusBadRequest || refusal.Error != sentence {
			t.Errorf("window=%s = %d %q, want 400 and the sentence that names hour, 7d and 30d", window, code, refusal.Error)
		}
	}

	// The cache: records chained after the first read stay invisible until
	// the entry ages out. The minute is found by its start, because the
	// window may have moved on by then.
	seedDecisions(t, app, []decisionSeed{{ceType: "straza.audit.mcp", when: at(59),
		app: "files", tool: "mcp.call", effect: "allow", reason: "Straza: late", rule: "r-files", count: 40}})
	allowedThen := func() int {
		t.Helper()
		get()
		for _, b := range out.Decisions.Minutes {
			if b.Start.Equal(minute) {
				return b.Allowed
			}
		}
		t.Fatalf("no minute starts %s in %+v", minute, out.Decisions.Minutes)
		return 0
	}
	if got := allowedThen(); got != 7 {
		t.Errorf("the seeded minute allowed = %d after a cached read, want the cached 7", got)
	}
	app.decisions.minutes.mu.Lock()
	app.decisions.minutes.at = time.Now().UTC().Add(-2 * minutesCacheTTL)
	app.decisions.minutes.mu.Unlock()
	if got := allowedThen(); got != 47 {
		t.Errorf("the seeded minute allowed = %d after the cache aged out, want 47", got)
	}
}

// TestDecisionOutcomeWords pins the effect word each outcome counts. allow
// and deny are what the engine writes today; approve and confirm are the
// mode words a held call carries, the pair web/ui/src/lib/audit-words.ts
// reads as held. An effect the server does not know is counted nowhere.
func TestDecisionOutcomeWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ effect, want string }{
		{"allow", outcomeAllowed},
		{"deny", outcomeDenied},
		{"approve", outcomeApproval},
		{"confirm", outcomeApproval},
		{"", ""},
		{"maybe", ""},
	} {
		if got := decisionOutcome(tc.effect); got != tc.want {
			t.Errorf("decisionOutcome(%q) = %q, want %q", tc.effect, got, tc.want)
		}
	}
}

// TestOverviewDecisionAggregates drives GET /v1/admin/overview for the holds
// that ended and the busiest servers. Without a window both describe the 24
// hours, and with window=hour they and the stopped list describe the last 60
// minutes while the buckets stay the day's. A server's calls are its
// allowed, held and denied calls, its failed calls are its outcome records
// error, timeout and tool_error, the hook lane is the row with no server, at
// most six rows are listed by calls and then name, and a stopped row quotes
// the reason of its group's newest record. An empty window lists no server
// as an empty array. The 24 hours come from the hourly count once it caught
// up with the trail.
func TestOverviewDecisionAggregates(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")

	var empty struct {
		Decisions map[string]json.RawMessage `json:"decisions"`
	}
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview?window=hour", idToken, nil, &empty); code != http.StatusOK {
		t.Fatalf("overview = %d", code)
	}
	if got := string(empty.Decisions["servers"]); got != "[]" {
		t.Errorf("servers of an empty window = %s, want []", got)
	}
	if got := string(empty.Decisions["approvals"]); got != `{"approved":0,"denied":0,"expired":0}` {
		t.Errorf("approvals of an empty window = %s, want three zeros", got)
	}
	app.decisions.mu.Lock()
	app.decisions.at = time.Time{}
	app.decisions.mu.Unlock()
	app.decisions.minutes.mu.Lock()
	app.decisions.minutes.at = time.Time{}
	app.decisions.minutes.mu.Unlock()

	now := time.Now().UTC()
	recent, earlier := now.Add(-30*time.Minute), now.Add(-3*time.Hour)
	call := func(when time.Time, server, effect, reason string, count int) decisionSeed {
		rule := "r-allow"
		if effect == "deny" {
			rule = "r-deny"
		}
		return decisionSeed{ceType: "straza.audit.mcp", when: when, app: server, tool: "get", effect: effect, reason: reason, rule: rule, count: count}
	}
	const allowed = "Straza: allowed by rule"
	seedDecisions(t, app, []decisionSeed{
		call(recent, "a1", "allow", allowed, 10),
		call(recent, "a1", "deny", "Straza: first", 1),
		call(recent.Add(time.Second), "a1", "deny", "Straza: second", 1),
		call(earlier, "a2", "allow", allowed, 8),
		call(earlier, "a2", "deny", "Straza: a2 is blocked", 3),
		call(earlier, "a3", "allow", allowed, 7),
		call(earlier, "a4", "allow", allowed, 5),
		call(recent, "a5", "allow", allowed, 3),
		call(earlier, "a6", "allow", allowed, 2),
		call(earlier, "a7", "allow", allowed, 1),
		call(recent, "demo-tools", "allow", allowed, 6),
		call(recent, "demo-tools", "deny", "Straza: get is blocked", 1),
		{ceType: "straza.audit.tool", when: recent, tool: "shell.exec", effect: "deny", reason: "Straza: rm is blocked", rule: "r-deny", count: 4},
		// Resolutions whose requests lie before the window count as
		// approvals all the same.
		{ceType: "straza.audit.approval", when: recent, hold: "ok-now", state: "approved", count: 1},
		{ceType: "straza.audit.approval", when: earlier, hold: "ok-then", state: "approved", count: 1},
		{ceType: "straza.audit.approval", when: earlier, hold: "no-then", state: "denied", count: 1},
		{ceType: "straza.audit.approval", when: recent, hold: "late-now", state: "expired", count: 1},
	})
	// One outcome record of each word, and a second ok: three failed calls.
	seedOutcomeRecords(t, app, []time.Time{recent, recent, recent, recent, recent, recent},
		[][2]string{{"ok", ""}, {"tool_error", ""}, {"error", "upstream_failed"}, {"timeout", ""}, {"unknown", "no_answer"}})
	countCaughtUp(t, app)

	type server struct {
		App    string `json:"app"`
		Calls  int    `json:"calls"`
		Denied int    `json:"denied"`
		Failed int    `json:"failed"`
	}
	type approvals struct {
		Approved int `json:"approved"`
		Denied   int `json:"denied"`
		Expired  int `json:"expired"`
	}
	type stopped struct {
		App     string `json:"app"`
		Tool    string `json:"tool"`
		Outcome string `json:"outcome"`
		Count   int    `json:"count"`
		Reason  string `json:"reason"`
	}
	type block struct {
		Buckets   []json.RawMessage `json:"buckets"`
		Stopped   []stopped         `json:"stopped"`
		Approvals approvals         `json:"approvals"`
		Servers   []server          `json:"servers"`
	}
	for _, tc := range []struct {
		name, query string
		want        block
	}{
		{
			name: "the 24 hours",
			want: block{
				Stopped: []stopped{
					{"", "shell.exec", "denied", 4, "Straza: rm is blocked"},
					{"a2", "get", "denied", 3, "Straza: a2 is blocked"},
					{"a1", "get", "denied", 2, "Straza: second"},
					{"demo-tools", "get", "denied", 1, "Straza: get is blocked"},
				},
				Approvals: approvals{Approved: 2, Denied: 1, Expired: 1},
				Servers:   []server{{"a1", 12, 2, 0}, {"a2", 11, 3, 0}, {"a3", 7, 0, 0}, {"demo-tools", 7, 1, 3}, {"a4", 5, 0, 0}, {"", 4, 4, 0}},
			},
		},
		{
			name:  "the last 60 minutes",
			query: "?window=hour",
			want: block{
				Stopped: []stopped{
					{"", "shell.exec", "denied", 4, "Straza: rm is blocked"},
					{"a1", "get", "denied", 2, "Straza: second"},
					{"demo-tools", "get", "denied", 1, "Straza: get is blocked"},
				},
				Approvals: approvals{Approved: 1, Expired: 1},
				Servers:   []server{{"a1", 12, 2, 0}, {"demo-tools", 7, 1, 3}, {"", 4, 4, 0}, {"a5", 3, 0, 0}},
			},
		},
	} {
		var out struct {
			Decisions block `json:"decisions"`
		}
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/overview"+tc.query, idToken, nil, &out); code != http.StatusOK {
			t.Fatalf("%s: overview = %d", tc.name, code)
		}
		got := out.Decisions
		if len(got.Buckets) != 24 {
			t.Errorf("%s: buckets = %d, want the day's 24", tc.name, len(got.Buckets))
		}
		if fmt.Sprint(got.Stopped) != fmt.Sprint(tc.want.Stopped) {
			t.Errorf("%s: stopped = %+v, want %+v", tc.name, got.Stopped, tc.want.Stopped)
		}
		if got.Approvals != tc.want.Approvals {
			t.Errorf("%s: approvals = %+v, want %+v", tc.name, got.Approvals, tc.want.Approvals)
		}
		if fmt.Sprint(got.Servers) != fmt.Sprint(tc.want.Servers) {
			t.Errorf("%s: servers = %+v, want %+v", tc.name, got.Servers, tc.want.Servers)
		}
	}
}
