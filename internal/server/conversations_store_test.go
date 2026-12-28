package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// forEachBootedStore runs fn over a booted strazad on SQLite and, when
// STRAZA_TEST_POSTGRES_DSN is set, on a Postgres database of its own.
func forEachBootedStore(t *testing.T, fn func(t *testing.T, app *App, base string)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		app, base := testApp(t)
		fn(t, app, base)
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		dsn := freshPostgresDSN(t)
		app, base := testApp(t, func(cfg *config.Config) { cfg.Store = config.Store{Driver: config.DriverPostgres, DSN: dsn} })
		fn(t, app, base)
	})
}

// sumOf answers the content hash of text as a client writes it.
func sumOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// clientCE is one record of a client's upload.
func clientCE(ceType string, at time.Time, data map[string]any) map[string]any {
	return map[string]any{"specversion": "1.0", "id": uuid.NewString(), "type": ceType, "source": "straza", "time": stamp(at), "data": data}
}

func spooledTurn(kind string, at time.Time, text string) map[string]any {
	return clientCE("straza.audit."+kind, at, map[string]any{"content": text, "mode": "verbatim", "contentHash": sumOf(text)})
}

func spooledCall(at time.Time, effect, rule string) map[string]any {
	return clientCE("straza.audit.tool", at, map[string]any{"event": "tool.pre", "tool": "shell.exec", "command": "make", "effect": effect, "ruleId": rule})
}

// TestConversationsEndToEnd records two conversations as clients do, one of
// them over two sessions, with allowed, denied and held calls, lets the
// follower read them, and reads every route.
func TestConversationsEndToEnd(t *testing.T) {
	t.Parallel()
	forEachBootedStore(t, func(t *testing.T, app *App, base string) {
		ctx := t.Context()
		user := seedIdentity(t, app)
		grantAdmin(t, app, user.ID)
		admin := loginDeviceFlow(t, base, "kim", "hunter2!")
		open := func(host, folder, conversation string) (token, id string) {
			t.Helper()
			code, out := postJSON(t, base+"/v1/checkin", map[string]any{"id_token": loginDeviceFlow(t, base, "kim", "hunter2!"),
				"harness": map[string]string{"name": "claude-code", "version": "2.1.0"}, "host": host, "folder": folder, "conversation": conversation,
				"attestation": map[string]any{"managed": false, "hashes": map[string]string{}}})
			if code != http.StatusOK {
				t.Fatalf("check-in = %d %v", code, out)
			}
			return out["session_token"].(string), out["session_id"].(string)
		}
		upload := func(token string, events ...map[string]any) {
			t.Helper()
			if code, out := postJSONAuth(t, base+"/v1/audit/batch", token, map[string]any{"events": events}); code != http.StatusOK {
				t.Fatalf("upload = %d %v", code, out)
			}
		}
		// approval writes a record of an approval as the approval service does.
		// The relay publishes the outbox in the order of its rows, so the audit
		// log holds the uploads and these records in the order of this test.
		approval := func(session, phase, state string, at time.Time) {
			t.Helper()
			raw, _ := json.Marshal(clientCE("straza.audit.approval", at,
				map[string]any{"phase": phase, "approvalId": "apr-1", "state": state, "session": session, "user": user.ID, "rule": "push-needs-yes"}))
			if _, err := app.store.Outbox().Insert(ctx, store.OutboxEvent{Subject: "straza.audit.approval", CE: string(raw)}); err != nil {
				t.Fatal(err)
			}
		}

		t0 := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
		at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
		const firstText = "Why does the   build fail?\nSee the log."
		tok1, s1 := open("altair", "/srv/pay-api", "conv-1")
		upload(tok1, spooledTurn("prompt", at(0), firstText), spooledCall(at(10), "allow", ""), spooledCall(at(20), "deny", "no-rm"))
		approval(s1, "request", "pending", at(30))
		upload(tok1, spooledCall(at(31), "deny", "push-needs-yes"))
		approval(s1, "resolution", "approved", at(50))
		upload(tok1, spooledCall(at(60), "allow", "push-needs-yes"), spooledTurn("reply", at(70), "It was the cache, "+strings.Repeat("really ", 80)+"the CACHE."))
		tok2, s2 := open("altair", "/srv/pay-api", "conv-1")
		upload(tok2, spooledTurn("prompt", at(100), "And now?"), spooledCall(at(110), "allow", ""), spooledTurn("reply", at(120), "Green."))
		tok3, s3 := open("otto", "/srv/web", "")
		upload(tok3, spooledTurn("prompt", at(-3600), "Deploy staging."))

		get := func(path string) map[string]any {
			t.Helper()
			code, body, _ := adminBytes(t, http.MethodGet, base+path, admin, "", nil)
			var out map[string]any
			if err := json.Unmarshal(body, &out); err != nil || code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", path, code, body)
			}
			return out
		}
		const list = "/v1/admin/conversations"
		var got map[string]any
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			app.callFollowPass(ctx)
			got = get(list)
			items := got["items"].([]any)
			if len(items) == 2 && items[0].(map[string]any)["calls"] == 5.0 && items[0].(map[string]any)["preview"] == "Green." {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the list never read as expected: %v", got)
			}
		}

		// The list: two conversations, and the one over two sessions is one.
		if walked := ids(got, "id"); !slices.Equal(walked, []string{s1, s3}) {
			t.Errorf("the list holds %v, want %s and %s", walked, s1, s3)
		}
		row := got["items"].([]any)[0].(map[string]any)
		for k, want := range map[string]any{"user_id": user.ID, "username": "kim", "kind": "person", "harness": "claude-code", "host": "altair", "folder": "/srv/pay-api",
			"question": "Why does the build fail? See the log.", "first_at": stamp(at(0)), "last_at": stamp(at(120)), "live": true, "calls": 5.0, "denied": 1.0, "approvals": 1.0} {
			if row[k] != want {
				t.Errorf("%s = %v, want %v", k, row[k], want)
			}
		}
		if counts := fmt.Sprint(got["counts"]); counts != "map[all:2 approval:1 denied:1 live:2]" || got["indexing"] != nil {
			t.Errorf("counts = %s and indexing = %v", counts, got["indexing"])
		}
		for query, want := range map[string][]string{
			"order=asc": {s3, s1}, "had=denied": {s1}, "had=approval": {s1}, "had=live": {s1, s3}, "host=otto": {s3}, "folder=/srv/pay-api": {s1},
			"user=kim": {s1, s3}, "user=" + user.ID: {s1, s3}, "user=nobody": {}, "kind=agent": {}, "kind=person&harness=claude-code": {s1, s3},
			"since=" + url.QueryEscape(stamp(at(-60))): {s1}, "none=sponsor": {},
			// The searches: by text whatever its case, by hash, and with a filter.
			"q=CACHE": {s1}, "q=deploy": {s3}, "q=e&host=otto": {s3}, "q=absent": {}, "hash=" + sumOf(firstText): {s1},
			"hash=sha256:" + strings.ToUpper(sumOf(firstText)[7:]): {s1},
		} {
			if walked := ids(get(list+"?"+query), "id"); !slices.Equal(walked, want) {
				t.Errorf("?%s holds %v, want %v", query, walked, want)
			}
		}
		// Postgres takes no NUL character and no broken UTF-8. SQLite takes both
		// and finds nothing.
		for _, path := range []string{list + "?q=%00", list + "?q=%ff", list + "?host=%00", list + "?user=%00", "/v1/admin/audit?conversation=%00"} {
			want := http.StatusOK
			if app.cfg.Store.Driver == config.DriverPostgres {
				want = http.StatusBadRequest
			}
			if code, body, _ := adminBytes(t, http.MethodGet, base+path, admin, "", nil); code != want {
				t.Errorf("GET %s answered %d %s, want %d", path, code, body, want)
			}
		}
		hit := get(list + "?q=the+cache.")["items"].([]any)[0].(map[string]any)["hit"].(map[string]any)
		if text := hit["text"].(string); !strings.HasSuffix(text, "the CACHE.") || !strings.HasPrefix(text, "…") || len(text) > 240 || hit["kind"] != "reply" || hit["at"] != stamp(at(70)) {
			t.Errorf("hit = %v, want the end of the reply", hit)
		}

		// The users, the groups and the values.
		users := get(list + "/users?sort=denied")
		kim := users["items"].([]any)[0].(map[string]any)
		for k, want := range map[string]any{"username": "kim", "host": "altair", "hosts": 2.0, "latest": "Why does the build fail? See the log.", "conversations": 2.0,
			"denied": 1.0, "approvals": 1.0, "live": true, "last_at": stamp(at(120)), "calls": nil} {
			if kim[k] != want {
				t.Errorf("the user's %s = %v, want %v", k, kim[k], want)
			}
		}
		if len(users["items"].([]any)) != 1 || users["conversations"] != 2.0 || fmt.Sprint(users["counts"]) != "map[all:1 approval:1 denied:1 live:1]" {
			t.Errorf("users = %v", users)
		}
		if groups := get(list + "/groups?by=sponsor"); fmt.Sprint(groups) != "map[items:[map[approvals:1 conversations:2 denied:1 kind:person live:1 name: users:1]] total:1]" {
			t.Errorf("groups = %v", groups)
		}
		if values := get(list + "/values?field=host&find=OT&host=altair"); fmt.Sprint(values) != "map[items:[map[count:1 value:otto]] total:1]" {
			t.Errorf("values = %v", values)
		}

		// One conversation, by the id of either session.
		for _, id := range []string{s1, s2} {
			one := get(list + "/" + id)
			if one["id"] != s1 || fmt.Sprint(sessionIDs(one)) != fmt.Sprint([]string{s1, s2}) || one["calls"] != 5.0 {
				t.Errorf("GET %s = %v, want the conversation %s with both sessions", id, one, s1)
			}
		}

		// Its turns by the page, and the calls between the pages: each turn and
		// each record comes once.
		var turns []string
		var records []int64
		calls := func(from, to string) {
			t.Helper()
			q := url.Values{"conversation": {s2}}
			if from != "" {
				q.Set("from", from)
			}
			if to != "" {
				q.Set("to", to)
			}
			var rows []auditListRow
			if code := adminReq(t, http.MethodGet, base+"/v1/admin/audit?"+q.Encode(), admin, nil, &rows); code != http.StatusOK {
				t.Fatalf("the audit list = %d", code)
			}
			for _, r := range rows {
				if session := ceMeta(r.CE).session; session != s1 && session != s2 {
					t.Errorf("the record %d is of the session %s", r.Seq, session)
				}
				if r.Username != "kim" {
					t.Errorf("the record %d reads as %q, want kim", r.Seq, r.Username)
				}
				records = append(records, r.Seq)
			}
		}
		from, cursor := "", ""
		for n := 0; n < 9; n++ {
			page := get(list + "/" + s1 + "/turns?limit=1" + cursor)
			for _, item := range page["items"].([]any) {
				turn := item.(map[string]any)
				turns = append(turns, turn["session_id"].(string)+" "+turn["kind"].(string))
			}
			until, _ := page["until"].(string)
			calls(from, until)
			if until == "" {
				break
			}
			from, cursor = until, "&cursor="+page["next_cursor"].(string)
		}
		if want := []string{s1 + " prompt", s1 + " reply", s2 + " prompt", s2 + " reply"}; !slices.Equal(turns, want) {
			t.Errorf("the turns are %v, want %v", turns, want)
		}
		if len(records) != 7 || !slices.IsSorted(records) || len(slices.Compact(slices.Clone(records))) != 7 {
			t.Errorf("the pages of calls hold the records %v, want seven, each once and in order", records)
		}
	})
}

// sessionIDs answers the ids of the sessions of one conversation.
func sessionIDs(one map[string]any) []string {
	var out []string
	for _, s := range one["sessions"].([]any) {
		out = append(out, s.(map[string]any)["id"].(string))
	}
	return out
}

// recordTurns stores turns of session, a prompt first and replies after it,
// at the times given.
func recordTurns(t *testing.T, app *App, session string, at ...time.Time) {
	t.Helper()
	turns := make([]store.ConversationTurn, len(at))
	for i, when := range at {
		kind := "reply"
		if i == 0 {
			kind = "prompt"
		}
		text := fmt.Sprintf("%s says %d", session, i)
		turns[i] = store.ConversationTurn{CEID: session + "-" + stamp(when), SessionID: session, UserID: "u-altair", Kind: kind, Mode: "verbatim", Content: text, ContentHash: sumOf(text), At: when}
	}
	if n, err := app.store.Conversations().InsertBatch(t.Context(), turns); err != nil || n != len(at) {
		t.Fatalf("InsertBatch = %d, %v", n, err)
	}
}

// storedSums reads the counts of the conversation of session.
func storedSums(t *testing.T, app *App, session string) callSums {
	t.Helper()
	c, _, err := app.store.ConversationList().Get(context.Background(), session)
	if err != nil {
		t.Fatalf("read the conversation of %s: %v", session, err)
	}
	return callSums{Calls: c.Calls, Denied: c.Denied, Approvals: c.Approvals}
}

// followToHead runs passes of app until the cursor is at the newest record.
func followToHead(t *testing.T, r countRig, app *App) {
	t.Helper()
	for n := 0; ; n++ {
		app.callFollowPass(context.Background())
		if seq, found, err := r.app.store.SessionCalls().Cursor(context.Background()); err == nil && found && seq >= r.head(t) {
			return
		}
		if n > 5000 {
			t.Fatal("the follower never reached the newest record")
		}
	}
}

func (r countRig) storedCalls(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.db.QueryRow(`SELECT count(*) FROM session_calls`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestCallFollowOutcomesOnTheStore reads the cases of call-outcomes.json
// through the store: the counts of each conversation are what the case
// wants, as one page and with a restart after every record.
func TestCallFollowOutcomesOnTheStore(t *testing.T) {
	t.Parallel()
	for _, page := range []int{0, 1} {
		t.Run(fmt.Sprintf("pages of %d", page), func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				cases := callOutcomeCases(t)
				now := time.Now().UTC()
				named := func(i int) string { return fmt.Sprintf("case-%02d", i) }
				for i, c := range cases {
					recordTurns(t, r.app, named(i), now.Add(-90*24*time.Hour))
					for _, rec := range c.records(t) {
						r.write(t, strings.ReplaceAll(rec.CE, `"ses-1"`, `"`+named(i)+`"`), rec.CreatedAt)
					}
				}
				follower := &App{store: countFaults{Store: r.app.store, page: page}, log: r.app.log}
				// The console knows no setting of the hold, so none changes a count.
				follower.cfg.Approval.GatewayHoldSeconds = 900
				followToHead(t, r, follower)
				for i, c := range cases {
					if got := storedSums(t, r.app, named(i)); got != c.Want {
						t.Errorf("%s: %+v, want %+v", c.Name, got, c.Want)
					}
				}
				if lines := logLines(r.logs); len(lines) != 0 {
					t.Errorf("the passes logged %v, want nothing", lines)
				}
			})
		})
	}
}

// TestCallFollowCountsOnce pins that a call counts once whatever ends a
// pass: a server that stops between two pages, and two replicas that follow
// the same log at the same time.
func TestCallFollowCountsOnce(t *testing.T) {
	t.Parallel()
	const n = 2500
	seed := func(t *testing.T, r countRig) {
		t.Helper()
		recordTurns(t, r.app, "s1", time.Now().UTC().Add(-time.Hour))
		seedDecisions(t, r.app, []decisionSeed{{ceType: "straza.audit.mcp", when: time.Now().UTC(), app: "a1", tool: "get", effect: "deny", rule: "r-deny", count: n}})
	}
	check := func(t *testing.T, r countRig) {
		t.Helper()
		if got, want := storedSums(t, r.app, "s1"), (callSums{Calls: n, Denied: n}); got != want || r.storedCalls(t) != n {
			t.Errorf("the conversation counts %+v over %d stored calls, want %+v", got, r.storedCalls(t), want)
		}
		if lines := logLines(r.logs); len(lines) != 0 {
			t.Errorf("the passes logged %v, want nothing", lines)
		}
	}
	t.Run("a server that stops between two pages", func(t *testing.T) {
		t.Parallel()
		forEachCountStore(t, func(t *testing.T, r countRig) {
			seed(t, r)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads := 0
			dying := &App{log: r.app.log, store: countFaults{Store: r.app.store, list: func() error {
				if reads++; reads == 2 {
					cancel()
				}
				return ctx.Err()
			}}}
			dying.callFollowPass(ctx)
			if got := r.storedCalls(t); got != 1000 {
				t.Fatalf("the pass that died stored %d calls, want one page of 1000", got)
			}
			r.app.callFollowPass(context.Background())
			check(t, r)
		})
	})
	t.Run("two replicas at the same time", func(t *testing.T) {
		t.Parallel()
		forEachCountStore(t, func(t *testing.T, r countRig) {
			seed(t, r)
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					for range 5 {
						(&App{store: r.app.store, log: r.app.log}).callFollowPass(context.Background())
					}
				})
			}
			wg.Wait()
			r.app.callFollowPass(context.Background())
			check(t, r)
		})
	})
}

// TestCallFollowStartsBeforeTheFirstTurn pins that the calls of the very
// first recorded conversation count, although its laptop's clock is fast and
// dates the first turn after them.
func TestCallFollowStartsBeforeTheFirstTurn(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		now := time.Now().UTC().Truncate(time.Second)
		recordTurns(t, r.app, "s1", now.Add(3*time.Minute))
		r.write(t, heldCallCE("straza.audit.mcp", now.Add(time.Second), "a1", "get", "deny"), now.Add(time.Second))
		r.app.callFollowPass(t.Context())
		r.write(t, heldCallCE("straza.audit.mcp", now.Add(9*time.Second), "a1", "get", "allow"), now.Add(9*time.Second))
		r.app.callFollowPass(t.Context())
		if got, want := storedSums(t, r.app, "s1"), (callSums{Calls: 2, Denied: 1}); got != want {
			t.Errorf("the conversation counts %+v, want %+v", got, want)
		}
	})
}

// TestCallFollowReadsAgain pins that records which are stored already count
// as they did when their page is read a second time. The follower lets go of
// its cursor once the last recorded turn is purged, and the next turn starts
// it before them.
func TestCallFollowReadsAgain(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Millisecond)
	ask := func(approval string, ago time.Duration) auditAt {
		return auditAt{holdCE(now.Add(-ago), approval, ""), now.Add(-ago)}
	}
	decide := func(effect string, ago time.Duration) auditAt {
		return auditAt{heldCallCE("straza.audit.mcp", now.Add(-ago), "a1", "get", effect), now.Add(-ago)}
	}
	const second = time.Second
	tests := []struct {
		name          string
		before, after []auditAt // the cursor goes away
		want          callSums
		open          int // the requests that still wait
	}{
		{"a request is answered after it", []auditAt{ask("a", 120*second)}, []auditAt{decide("allow", 60*second)},
			callSums{Calls: 1, Approvals: 1}, 0},
		{"a request takes one of two decisions", []auditAt{ask("a", 300*second)}, []auditAt{decide("allow", 240*second), decide("deny", 180*second)},
			callSums{Calls: 2, Denied: 1, Approvals: 1}, 0},
		{"one of two requests was answered before it", []auditAt{ask("a", 180*second), ask("b", 170*second), decide("allow", 120*second)}, nil,
			callSums{Calls: 2, Approvals: 2}, 1},
		{"and the other one after it", []auditAt{ask("a", 180*second), ask("b", 170*second), decide("allow", 120*second)}, []auditAt{decide("deny", 60*second)},
			callSums{Calls: 2, Approvals: 2}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			forEachCountStore(t, func(t *testing.T, r countRig) {
				ctx := t.Context()
				recordTurns(t, r.app, "old", now.Add(-40*24*time.Hour))
				for _, rec := range tt.before {
					r.write(t, rec.ce, rec.at)
				}
				r.app.callFollowPass(ctx)
				if got := r.storedCalls(t); got != len(tt.before) {
					t.Fatalf("%d records are stored, want %d", got, len(tt.before))
				}
				r.app.purgeTranscripts(ctx, now.Add(-30*24*time.Hour))
				r.app.callFollowPass(ctx)
				if _, found, err := r.app.store.SessionCalls().Cursor(ctx); err != nil || found {
					t.Fatalf("with nothing recorded the cursor is there: %v, %v", found, err)
				}
				recordTurns(t, r.app, "s1", now.Add(-6*time.Minute))
				for _, rec := range tt.after {
					r.write(t, rec.ce, rec.at)
				}
				r.app.callFollowPass(ctx)
				if got := storedSums(t, r.app, "s1"); got != tt.want {
					t.Errorf("the conversation counts %+v, want %+v", got, tt.want)
				}
				waiting, err := r.app.store.SessionCalls().Waiting(ctx, now.Add(-time.Hour))
				if err != nil || len(waiting) != tt.open {
					t.Errorf("%d requests wait, %v; want %d", len(waiting), err, tt.open)
				}
			})
		})
	}
}

// auditAt is an audit record and the time it is chained at.
type auditAt struct {
	ce string
	at time.Time
}

// TestConversationsFarTimes pins that a turn whose client names a time no
// clock shows stops nothing: the next turn of somebody else is stored, and
// every list still answers, with a time of today for each row.
func TestConversationsFarTimes(t *testing.T) {
	t.Parallel()
	forEachBootedStore(t, func(t *testing.T, app *App, base string) {
		user := seedIdentity(t, app)
		grantAdmin(t, app, user.ID)
		mkHuman(t, app, "mallory")
		admin := loginDeviceFlow(t, base, "kim", "hunter2!")
		upload := func(who string, events ...map[string]any) {
			t.Helper()
			code, out := postJSON(t, base+"/v1/checkin", map[string]any{"id_token": loginDeviceFlow(t, base, who, "hunter2!"),
				"harness": map[string]string{"name": "claude-code", "version": "2.1.0"}, "attestation": map[string]any{"managed": false, "hashes": map[string]string{}}})
			if code != http.StatusOK {
				t.Fatalf("check-in = %d %v", code, out)
			}
			if code, out := postJSONAuth(t, base+"/v1/audit/batch", out["session_token"].(string), map[string]any{"events": events}); code != http.StatusOK {
				t.Fatalf("upload = %d %v", code, out)
			}
		}
		began := time.Now()
		for _, far := range []string{"9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+14:00", "2126-01-01T00:00:00Z"} {
			ev := spooledTurn("prompt", began, "far "+far)
			ev["time"] = far
			upload("mallory", ev)
		}
		upload("kim", spooledTurn("prompt", began, "an honest turn"))
		var items []any
		for deadline := time.Now().Add(15 * time.Second); len(items) < 4; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("after 15 seconds the list holds %v, want the four conversations", items)
			}
			code, body, _ := adminBytes(t, http.MethodGet, base+"/v1/admin/conversations", admin, "", nil)
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil || code != http.StatusOK {
				t.Fatalf("the list answered %d %q", code, body)
			}
			items = got["items"].([]any)
		}
		for _, item := range items {
			row := item.(map[string]any)
			at, err := time.Parse(time.RFC3339Nano, row["last_at"].(string))
			if d := at.Sub(began).Abs(); err != nil || d > time.Minute {
				t.Errorf("%v ends at %v, want a time of this test", row["question"], row["last_at"])
			}
		}
		for _, path := range []string{"/v1/admin/conversations/users", "/v1/admin/transcripts"} {
			if code, body, _ := adminBytes(t, http.MethodGet, base+path, admin, "", nil); code != http.StatusOK || !json.Valid(body) {
				t.Errorf("GET %s answered %d %q", path, code, body)
			}
		}
	})
}

// TestCallFollowAfterAnUpgrade pins the first pass over a database that an
// older strazad wrote: turns and records are there, no conversation, no call
// and no cursor. One pass files the sessions and reads the calls made since
// the oldest turn, and none from before it.
func TestCallFollowAfterAnUpgrade(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		now := time.Now().UTC()
		recordTurns(t, r.app, "s1", now.Add(-3*24*time.Hour), now.Add(-time.Hour))
		recordTurns(t, r.app, "s2", now.Add(-2*24*time.Hour))
		r.exec(t, `UPDATE conversation_sessions SET conversation_id = ''`)
		r.exec(t, `DELETE FROM conversations`)
		early, made := now.Add(-5*24*time.Hour), now.Add(-2*24*time.Hour)
		r.write(t, heldCallCE("straza.audit.tool", early, "", "shell.exec", "allow"), early)
		r.write(t, holdCE(made, "a", ""), made)
		r.write(t, holdCE(made.Add(time.Minute), "a", "denied"), made.Add(time.Minute))
		r.write(t, heldCallCE("straza.audit.mcp", made.Add(time.Minute), "a1", "get", "deny"), made.Add(time.Minute))
		r.write(t, heldCallCE("straza.audit.tool", now, "", "shell.exec", "deny"), now)
		if behind, err := r.app.callsBehind(t.Context()); err != nil || !behind {
			t.Errorf("before the pass callsBehind = %v, %v, want true", behind, err)
		}
		r.app.callFollowPass(t.Context())
		if got, want := storedSums(t, r.app, "s1"), (callSums{Calls: 2, Denied: 1, Approvals: 1}); got != want {
			t.Errorf("s1 counts %+v, want %+v", got, want)
		}
		if got := storedSums(t, r.app, "s2"); got != (callSums{}) {
			t.Errorf("s2 counts %+v, want none", got)
		}
		if got := r.storedCalls(t); got != 4 {
			t.Errorf("%d calls are stored, want the 4 records since the oldest turn", got)
		}
		if behind, err := r.app.callsBehind(t.Context()); err != nil || behind {
			t.Errorf("after the pass callsBehind = %v, %v, want false", behind, err)
		}
	})
}

// readAsRoot reads path from the handlers of the conversations and the audit
// list of an App that serves no listener, as a holder of straza-admin.
func readAsRoot(t *testing.T, app *App, path string, out any) int {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/conversations", app.handleConversationsList)
	mux.HandleFunc("GET /v1/admin/conversations/users", app.handleConversationUsers)
	mux.HandleFunc("GET /v1/admin/conversations/{id}", app.handleConversationGet)
	mux.HandleFunc("GET /v1/admin/conversations/{id}/turns", app.handleConversationTurns)
	mux.HandleFunc("GET /v1/admin/audit", app.handleAuditList)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil).WithContext(context.WithValue(t.Context(), readRightsCtxKey{}, readRights{root: true})))
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		t.Fatalf("GET %s answered %d %q", path, w.Code, w.Body)
	}
	return w.Code
}

// TestConversationsAfterAPurge pins what the routes answer after the
// retention took the old turns and the old calls: a conversation with
// nothing left is gone, one that goes on has its new turns, calls and
// counts, and no text of a purged turn is left in any list.
func TestConversationsAfterAPurge(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		now := time.Now().UTC().Truncate(time.Millisecond)
		old, cutoff := now.Add(-40*24*time.Hour), now.Add(-30*24*time.Hour)
		// Under a longer retention the first pass goes back to the old calls,
		// as if they had been stored when they were new.
		r.app.cfg.Governance.CaptureRetention = 60 * 24 * time.Hour
		call := func(session, effect string, at time.Time) int64 {
			return r.write(t, strings.ReplaceAll(heldCallCE("straza.audit.tool", at, "", "shell.exec", effect), `"s1"`, `"`+session+`"`), at)
		}
		recordTurns(t, r.app, "gone", old)
		recordTurns(t, r.app, "kept", old.Add(time.Minute), now.Add(-time.Hour))
		call("gone", "allow", old)
		call("kept", "deny", old.Add(time.Minute))
		call("kept", "allow", old.Add(2*time.Minute))
		last := call("kept", "deny", now.Add(-time.Hour))
		r.app.callFollowPass(t.Context())
		if got, want := storedSums(t, r.app, "kept"), (callSums{Calls: 3, Denied: 2}); got != want {
			t.Fatalf("before the purge the conversation counts %+v, want %+v", got, want)
		}

		r.app.purgeTranscripts(t.Context(), cutoff)
		r.app.callFollowPass(t.Context())

		var list, users, one, turns, missing map[string]any
		readAsRoot(t, r.app, "/v1/admin/conversations", &list)
		if walked := ids(list, "id"); !slices.Equal(walked, []string{"kept"}) {
			t.Errorf("the list holds %v, want the kept conversation alone", walked)
		}
		if code := readAsRoot(t, r.app, "/v1/admin/conversations/gone", &missing); code != http.StatusNotFound || missing["error"] != noConversationMsg {
			t.Errorf("the purged conversation answered %d %v, want 404", code, missing)
		}
		readAsRoot(t, r.app, "/v1/admin/conversations/kept", &one)
		if one["calls"] != 1.0 || one["denied"] != 1.0 || one["question"] != nil || one["first_at"] != stamp(now.Add(-time.Hour)) || one["preview"] != "kept says 1" {
			t.Errorf("the kept conversation reads %v, want its new turn, its new call and no question", one)
		}
		readAsRoot(t, r.app, "/v1/admin/conversations/kept/turns", &turns)
		if items := turns["items"].([]any); len(items) != 1 || items[0].(map[string]any)["content"] != "kept says 1" {
			t.Errorf("the turns are %v, want the new one alone", turns)
		}
		readAsRoot(t, r.app, "/v1/admin/conversations/users", &users)
		if raw := fmt.Sprint(list, users, one); strings.Contains(raw, "says 0") || strings.Contains(raw, "gone") {
			t.Errorf("a list still holds a purged text: %s", raw)
		}
		var records []auditListRow
		readAsRoot(t, r.app, "/v1/admin/audit?conversation=kept", &records)
		if len(records) != 1 || records[0].Seq != last {
			t.Errorf("the calls are %+v, want the record %d alone", records, last)
		}
		if lines := logLines(r.logs); len(lines) != 0 {
			t.Errorf("the passes logged %v, want nothing", lines)
		}

		// The last turn goes too, and the follower lets go of its cursor.
		r.app.purgeTranscripts(t.Context(), now.Add(time.Hour))
		r.app.callFollowPass(t.Context())
		if _, found, err := r.app.store.SessionCalls().Cursor(t.Context()); err != nil || found {
			t.Errorf("with nothing recorded the cursor is there: %v, %v", found, err)
		}
		if behind, err := r.app.callsBehind(t.Context()); err != nil || behind {
			t.Errorf("with nothing recorded callsBehind = %v, %v, want false", behind, err)
		}
	})
}

// TestConversationsWalkTheStore pins that the cursors of the handlers and
// those of the store fit: every paged route walks a stored set in pages of
// one and of three and answers each row once, in the order of one big page.
func TestConversationsWalkTheStore(t *testing.T) {
	t.Parallel()
	forEachCountStore(t, func(t *testing.T, r countRig) {
		now := time.Now().UTC()
		var turns []store.ConversationTurn
		for i := range 12 {
			// Two conversations share each time, down to the nanosecond.
			at := now.Add(-time.Duration(i/2) * time.Hour)
			turns = append(turns, store.ConversationTurn{CEID: fmt.Sprintf("t-%d", i), SessionID: fmt.Sprintf("s-%02d", i), UserID: fmt.Sprintf("u-%d", i%7),
				Kind: "prompt", Mode: "verbatim", Content: "the needle", ContentHash: sumOf("the needle"), At: at})
		}
		for i := range 7 {
			turns = append(turns, store.ConversationTurn{CEID: fmt.Sprintf("more-%d", i), SessionID: "s-00", UserID: "u-0", Kind: "reply", Mode: "verbatim",
				Content: "more", ContentHash: sumOf("more"), At: now.Add(-time.Duration(i/2) * time.Minute)})
		}
		if _, err := r.app.store.Conversations().InsertBatch(t.Context(), turns); err != nil {
			t.Fatal(err)
		}
		const base = "/v1/admin/conversations"
		tests := []struct {
			path, key string
			rows      int
		}{
			{base + "?", "id", 12}, {base + "?order=asc&", "id", 12}, {base + "?q=NEEDLE&", "id", 12}, {base + "?hash=" + sumOf("the needle") + "&", "id", 12},
			{base + "/s-00/turns?", "id", 8},
		}
		for _, sort := range []string{"last", "name", "sponsor", "conversations", "denied", "approvals"} {
			for _, order := range []string{"asc", "desc"} {
				tests = append(tests, struct {
					path, key string
					rows      int
				}{base + "/users?sort=" + sort + "&order=" + order + "&", "user_id", 7})
			}
		}
		for _, tt := range tests {
			var whole map[string]any
			if code := readAsRoot(t, r.app, tt.path+"limit=200", &whole); code != http.StatusOK || len(ids(whole, tt.key)) != tt.rows {
				t.Errorf("GET %slimit=200 answered %d %v, want %d rows", tt.path, code, whole, tt.rows)
				continue
			}
			for _, limit := range []int{1, 3} {
				var walked []string
				cursor := ""
				for range 20 {
					var page map[string]any
					if code := readAsRoot(t, r.app, fmt.Sprintf("%slimit=%d%s", tt.path, limit, cursor), &page); code != http.StatusOK {
						t.Fatalf("GET %s answered %d %v", tt.path, code, page)
					}
					walked = append(walked, ids(page, tt.key)...)
					next, _ := page["next_cursor"].(string)
					if next == "" {
						break
					}
					cursor = "&cursor=" + next
				}
				if want := ids(whole, tt.key); !slices.Equal(walked, want) {
					t.Errorf("GET %s in pages of %d walked %v, want %v", tt.path, limit, walked, want)
				}
			}
		}
	})
}
