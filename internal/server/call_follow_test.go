package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/logging"
	"github.com/strazahq/straza/internal/store"
)

// fakeCallStore is a store that holds what the call follower reads and
// writes in memory: an audit log, a cursor, the stored calls, sessions that
// wait for a conversation and conversations that wait for a recount.
// Every call is noted in log, and a hook in fail runs before the call it
// names and answers its error.
type fakeCallStore struct {
	store.Store
	recs     []store.AuditRecord
	oldest   time.Time // of the recorded turns, zero when none is
	unfiled  int
	recounts int
	cursor   int64
	found    bool
	calls    callTable
	page     int // the most records one read answers, 0 for no bound
	log      []string
	fail     map[string]func() error
}

func (f *fakeCallStore) note(name string, args ...any) error {
	f.log = append(f.log, strings.TrimSpace(fmt.Sprintln(append([]any{name}, args...)...)))
	if hook := f.fail[name]; hook != nil {
		return hook()
	}
	return nil
}

func (f *fakeCallStore) Audit() store.AuditRepo                       { return fakeCallAudit{f: f} }
func (f *fakeCallStore) ConversationList() store.ConversationListRepo { return fakeCallList{f: f} }
func (f *fakeCallStore) SessionCalls() store.SessionCallRepo          { return fakeCallRepo{f: f} }
func (f *fakeCallStore) Conversations() store.ConversationRepo        { return fakeCallTurns{f: f} }

type fakeCallTurns struct {
	store.ConversationRepo
	f *fakeCallStore
}

func (c fakeCallTurns) PurgeBefore(_ context.Context, cutoff time.Time) (int64, error) {
	if err := c.f.note("purge", stamp(cutoff)); err != nil {
		return 0, err
	}
	return 0, nil
}

type fakeCallAudit struct {
	store.AuditRepo
	f *fakeCallStore
}

func (a fakeCallAudit) LastHash(context.Context) (int64, string, error) {
	if err := a.f.note("last"); err != nil {
		return 0, "", err
	}
	if len(a.f.recs) == 0 {
		return 0, "", store.ErrNotFound
	}
	return a.f.recs[len(a.f.recs)-1].Seq, "", nil
}

func (a fakeCallAudit) FirstSeqSince(_ context.Context, since time.Time) (int64, error) {
	if err := a.f.note("first"); err != nil {
		return 0, err
	}
	for _, r := range a.f.recs {
		if !r.CreatedAt.Before(since) {
			return r.Seq, nil
		}
	}
	return 0, nil
}

func (a fakeCallAudit) ListSince(_ context.Context, since time.Time, after int64, limit int) ([]store.AuditRecord, error) {
	if err := a.f.note("list", after, limit); err != nil {
		return nil, err
	}
	if !since.IsZero() {
		return nil, fmt.Errorf("ListSince was asked since %s, want no bound", since)
	}
	if a.f.page > 0 {
		limit = min(limit, a.f.page)
	}
	return a.after(after, limit), nil
}

func (a fakeCallAudit) ListFiltered(_ context.Context, _ store.AuditFilter, after int64, limit int) ([]store.AuditRecord, error) {
	return a.after(after, limit), nil
}

func (a fakeCallAudit) after(after int64, limit int) []store.AuditRecord {
	var out []store.AuditRecord
	for _, r := range a.f.recs {
		if r.Seq > after && len(out) < limit {
			out = append(out, r)
		}
	}
	return out
}

type fakeCallList struct {
	store.ConversationListRepo
	f *fakeCallStore
}

func (l fakeCallList) File(_ context.Context, limit int) (int, error) {
	if err := l.f.note("file", limit); err != nil {
		return 0, err
	}
	n := min(limit, l.f.unfiled)
	l.f.unfiled -= n
	return n, nil
}

func (l fakeCallList) OldestTurn(context.Context) (time.Time, bool, error) {
	err := l.f.note("oldest")
	return l.f.oldest, !l.f.oldest.IsZero(), err
}

type fakeCallRepo struct {
	store.SessionCallRepo
	f *fakeCallStore
}

func (c fakeCallRepo) Cursor(context.Context) (int64, bool, error) {
	err := c.f.note("cursor")
	return c.f.cursor, c.f.found, err
}

func (c fakeCallRepo) Start(_ context.Context, seq int64) error {
	if err := c.f.note("start", seq); err != nil {
		return err
	}
	if !c.f.found {
		c.f.cursor, c.f.found = seq, true
	}
	return nil
}

func (c fakeCallRepo) Stop(context.Context) error {
	c.f.cursor, c.f.found = 0, false
	return c.f.note("stop")
}

func (c fakeCallRepo) Stored(_ context.Context, after, to int64) ([]int64, error) {
	if err := c.f.note("stored", after, to); err != nil {
		return nil, err
	}
	var out []int64
	for seq := range c.f.calls {
		if seq > after && seq <= to {
			out = append(out, seq)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (c fakeCallRepo) Waiting(_ context.Context, since time.Time) ([]store.SessionCall, error) {
	err := c.f.note("waiting", stamp(since))
	return c.f.calls.waiting(since), err
}

func (c fakeCallRepo) Apply(_ context.Context, from, to int64, calls []store.SessionCall, answered []int64) error {
	if err := c.f.note("apply", from, to, len(calls), len(answered)); err != nil {
		return err
	}
	if !c.f.found || c.f.cursor != from {
		return store.ErrCallCursorMoved
	}
	c.f.calls.apply(calls, answered)
	c.f.cursor = to
	return nil
}

func (c fakeCallRepo) Recount(_ context.Context, limit int) (int, error) {
	if err := c.f.note("recount", limit); err != nil {
		return 0, err
	}
	n := min(limit, c.f.recounts)
	c.f.recounts -= n
	return n, nil
}

func (c fakeCallRepo) Prune(_ context.Context, before time.Time) (int64, error) {
	return 3, c.f.note("prune", stamp(before))
}

// followRig is an App over f with the log it writes.
func followRig(f *fakeCallStore) (*App, *syncBuffer) {
	if f.calls == nil {
		f.calls = callTable{}
	}
	logs := &syncBuffer{}
	return &App{store: f, log: logging.New(config.Log{Level: "info", Format: "json"}, logs)}, logs
}

// followStart lies a day back, well inside the retention.
var followStart = time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)

// followRecords answers n allowed calls of session s1, one a second from
// followStart on, under the seqs 101 and up.
func followRecords(n int) []store.AuditRecord {
	out := make([]store.AuditRecord, n)
	for i := range out {
		at := followStart.Add(time.Duration(i) * time.Second)
		out[i] = store.AuditRecord{Seq: int64(101 + i), CreatedAt: at,
			CE: `{"type":"straza.audit.mcp","time":"` + stamp(at) + `","data":{"session":"s1","event":"tool.pre","effect":"allow"}}`}
	}
	return out
}

// TestCallFollowPass pins what one pass asks of the store, in order: the
// sessions that wait for a conversation, whether anything is recorded, the
// cursor and where a first one starts, the pages of the audit log until a
// short one, and the recounts.
func TestCallFollowPass(t *testing.T) {
	t.Parallel()
	since := "waiting " + stamp(followStart.Add(-10*time.Minute))
	tests := []struct {
		name string
		f    *fakeCallStore
		want []string
		sums callSums
	}{
		{"nothing is recorded", &fakeCallStore{recs: followRecords(3)},
			[]string{"file 500", "oldest", "cursor"}, callSums{}},
		{"nothing is recorded any more", &fakeCallStore{recs: followRecords(3), cursor: 102, found: true},
			[]string{"file 500", "oldest", "cursor", "stop"}, callSums{}},
		{"sessions wait for a conversation, more than one read files", &fakeCallStore{unfiled: 1200},
			[]string{"file 500", "file 500", "file 500", "oldest", "cursor"}, callSums{}},
		{"a first pass starts an hour before the oldest turn", &fakeCallStore{recs: followRecords(3), oldest: followStart.Add(time.Hour + 500*time.Millisecond)},
			[]string{"file 500", "oldest", "cursor", "last", "first", "start 101", "cursor", "list 101 1000", "stored 101 103",
				"waiting " + stamp(followStart.Add(time.Second-10*time.Minute)), "apply 101 103 2 0", "recount 500"}, callSums{Calls: 2}},
		{"a first pass goes back no further than the retention, however old the turn", &fakeCallStore{oldest: time.Unix(0, 0).UTC(),
			recs: append([]store.AuditRecord{{Seq: 50, CE: followRecords(1)[0].CE, CreatedAt: followStart.AddDate(0, 0, -40)}}, followRecords(3)...)},
			[]string{"file 500", "oldest", "cursor", "last", "first", "start 100", "cursor", "list 100 1000", "stored 100 103",
				since, "apply 100 103 3 0", "recount 500"}, callSums{Calls: 3}},
		{"a first pass with no record since then", &fakeCallStore{recs: followRecords(3), oldest: followStart.Add(2 * time.Hour)},
			[]string{"file 500", "oldest", "cursor", "last", "first", "start 103", "cursor", "list 103 1000", "recount 500"}, callSums{}},
		{"a first pass on an empty audit log", &fakeCallStore{oldest: followStart},
			[]string{"file 500", "oldest", "cursor", "last", "first", "start 0", "cursor", "list 0 1000", "recount 500"}, callSums{}},
		{"a later pass goes on from the cursor", &fakeCallStore{recs: followRecords(3), oldest: followStart, cursor: 100, found: true},
			[]string{"file 500", "oldest", "cursor", "list 100 1000", "stored 100 103", since, "apply 100 103 3 0", "recount 500"}, callSums{Calls: 3}},
		{"a full page is followed by the next", &fakeCallStore{recs: followRecords(1001), oldest: followStart, cursor: 100, found: true},
			[]string{"file 500", "oldest", "cursor", "list 100 1000", "stored 100 1100", since, "apply 100 1100 1000 0", "list 1100 1000", "stored 1100 1101",
				"waiting " + stamp(followStart.Add(1000*time.Second-10*time.Minute)), "apply 1100 1101 1 0", "recount 500"}, callSums{Calls: 1001}},
		{"a page without a call moves the cursor and reads no request", &fakeCallStore{oldest: followStart, cursor: 100, found: true,
			recs: []store.AuditRecord{{Seq: 101, CE: `{"type":"straza.audit.admin","data":{}}`, CreatedAt: followStart}}},
			[]string{"file 500", "oldest", "cursor", "list 100 1000", "stored 100 101", "apply 100 101 0 0", "recount 500"}, callSums{}},
		{"conversations wait for a recount, more than one read counts", &fakeCallStore{oldest: followStart, cursor: 100, found: true, recounts: 500},
			[]string{"file 500", "oldest", "cursor", "list 100 1000", "recount 500", "recount 500"}, callSums{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			app, logs := followRig(tt.f)
			app.callFollowPass(context.Background())
			if !slices.Equal(tt.f.log, tt.want) {
				t.Errorf("the pass asked\n%s\nwant\n%s", strings.Join(tt.f.log, "\n"), strings.Join(tt.want, "\n"))
			}
			if got := tt.f.calls.sums("s1"); got != tt.sums {
				t.Errorf("sums = %+v, want %+v", got, tt.sums)
			}
			if lines := logLines(logs); len(lines) != 0 {
				t.Errorf("the pass logged %v, want nothing", lines)
			}
		})
	}
}

// TestCallFollowReadsOnPastTheByteBound pins that a page the store ended at
// its byte bound is not taken for the last one.
func TestCallFollowReadsOnPastTheByteBound(t *testing.T) {
	t.Parallel()
	f := &fakeCallStore{recs: followRecords(3), oldest: followStart, cursor: 100, found: true, page: 1}
	f.recs[0].CE = strings.Replace(f.recs[0].CE, `"s1"`, `"s1","command":"`+strings.Repeat("x", store.AuditPageBytes)+`"`, 1)
	app, _ := followRig(f)
	app.callFollowPass(context.Background())
	if f.cursor != 102 {
		t.Errorf("cursor = %d, want 102: the pass reads on after the full page and ends at the short one", f.cursor)
	}
}

// TestCallFollowStops pins how a pass ends early. Another replica that
// moved the cursor and a server that shuts down end it with no line. A
// store error ends it with one warning. The next pass goes on from the
// stored cursor, and in the end every call is counted once.
func TestCallFollowStops(t *testing.T) {
	t.Parallel()
	refused := errors.New("disk full")
	tests := []struct {
		name string
		at   string // the call the hook runs before
		// hook runs once, given the store and the cancel of the pass.
		hook   func(f *fakeCallStore, cancel func()) error
		warned bool
	}{
		{"another replica took the page", "apply", func(f *fakeCallStore, _ func()) error {
			f.cursor = 102
			f.calls.apply(classifyCalls(readCalls(f.recs[:2]), nil))
			return nil
		}, false},
		{"the cursor went away", "apply", func(f *fakeCallStore, _ func()) error { f.cursor, f.found = 0, false; return nil }, false},
		{"the server stops between two pages", "list", func(_ *fakeCallStore, cancel func()) error { cancel(); return context.Canceled }, false},
		{"filing fails", "file", func(*fakeCallStore, func()) error { return refused }, true},
		{"the oldest turn is not read", "oldest", func(*fakeCallStore, func()) error { return refused }, true},
		{"the cursor is not read", "cursor", func(*fakeCallStore, func()) error { return refused }, true},
		{"the audit log is not read", "list", func(*fakeCallStore, func()) error { return refused }, true},
		{"the stored calls are not read", "stored", func(*fakeCallStore, func()) error { return refused }, true},
		{"the open requests are not read", "waiting", func(*fakeCallStore, func()) error { return refused }, true},
		{"the page is not stored", "apply", func(*fakeCallStore, func()) error { return refused }, true},
		{"the recount fails", "recount", func(*fakeCallStore, func()) error { return refused }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeCallStore{recs: followRecords(5), oldest: followStart, cursor: 100, found: true}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.fail = map[string]func() error{tt.at: once(func() error { return tt.hook(f, cancel) })}
			app, logs := followRig(f)
			app.callFollowPass(ctx)
			lines := logLines(logs)
			switch {
			case tt.warned && (len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) ||
				!strings.Contains(lines[0], callFollowFailedMsg) || !strings.Contains(lines[0], "disk full")):
				t.Errorf("the pass logged %v, want one WARN line that names the error", lines)
			case !tt.warned && len(lines) != 0:
				t.Errorf("the pass logged %v, want nothing", lines)
			}
			app.callFollowPass(context.Background())
			if got, want := f.calls.sums("s1"), (callSums{Calls: 5}); got != want || f.cursor != 105 {
				t.Errorf("after the next pass the sums are %+v at the cursor %d, want %+v at 105", got, f.cursor, want)
			}
		})
	}
}

// TestCallsBehind pins when a list says that its counts of calls can still
// grow: something is recorded, and the follower has no cursor or left a
// record older than 30 seconds unread.
func TestCallsBehind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		recorded bool
		cursor   int64         // 0 for none
		age      time.Duration // of the newest of the two records, 7 and 8
		want     bool
	}{
		{"nothing is recorded and there is no cursor", false, 0, time.Hour, false},
		{"something is recorded and there is no cursor", true, 0, time.Hour, true},
		{"the cursor is at the newest record", true, 8, time.Hour, false},
		{"the next record is younger than 30 seconds", true, 7, 0, false},
		{"the next record is older than 30 seconds", true, 7, time.Minute, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			f := &fakeCallStore{cursor: tt.cursor, found: tt.cursor != 0,
				recs: []store.AuditRecord{{Seq: 7, CreatedAt: now.Add(-2 * time.Hour)}, {Seq: 8, CreatedAt: now.Add(-tt.age)}}}
			if tt.recorded {
				f.oldest = now
			}
			app, _ := followRig(f)
			got, err := app.callsBehind(context.Background())
			if err != nil || got != tt.want {
				t.Errorf("callsBehind = %v, %v, want %v", got, err, tt.want)
			}
		})
	}
}

// TestPurgeTranscripts pins a retention pass: the calls go before the turns,
// one of the two that the store refuses does not stop the other, and each
// refusal is a warning that names the error.
func TestPurgeTranscripts(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ refused, line string }{{"", ""}, {"prune", callPruneFailedMsg}, {"purge", turnPurgeFailedMsg}} {
		f := &fakeCallStore{fail: map[string]func() error{tt.refused: func() error { return errors.New("disk full") }}}
		app, logs := followRig(f)
		app.purgeTranscripts(context.Background(), followStart)
		if want := []string{"prune " + stamp(followStart), "purge " + stamp(followStart)}; !slices.Equal(f.log, want) {
			t.Errorf("the pass asked %v, want %v", f.log, want)
		}
		lines := logLines(logs)
		if tt.refused == "" && len(lines) != 0 {
			t.Errorf("the pass logged %v, want nothing", lines)
		}
		if tt.refused != "" && (len(lines) != 1 || !strings.Contains(lines[0], tt.line) || !strings.Contains(lines[0], "disk full")) {
			t.Errorf("with %s refused the pass logged %v, want one warning that names the error", tt.refused, lines)
		}
	}
}
