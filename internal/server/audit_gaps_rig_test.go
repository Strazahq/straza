package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/server/metrics"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// gapRig is a store, a NATS server and the real relay and chain consumer
// between them, which a test starts and stops by hand.
type gapRig struct {
	app  *App
	gaps *auditGaps
	logs *syncBuffer
	js   jetstream.JetStream
	nats *natsserver.Server
	dir  string // the folder of the NATS server's streams
	url  string
}

func newGapRig(t *testing.T, driver string) *gapRig {
	t.Helper()
	r := &gapRig{logs: &syncBuffer{}, dir: eventstest.Dir(t)}
	r.startNATS(t, -1)
	r.url = r.nats.ClientURL()
	nc, err := nats.Connect(r.url, nats.MaxReconnects(-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	if r.js, err = jetstream.New(nc); err != nil {
		t.Fatal(err)
	}
	r.app = &App{instance: "strazad/a", store: spoolTestStore(t, driver), log: slog.New(slog.NewJSONHandler(r.logs, nil)), audit: &auditSpool{}}
	r.app.metrics = metrics.New(func() float64 { return 0 }, func() float64 { return float64(r.app.audit.lost.Load()) })
	r.app.bus = r.startBus(t)
	r.app.relay = spine.NewRelay(r.app.store, r.app.bus, slog.New(slog.DiscardHandler), nil, 8<<20)
	// The consumer exists from the start and takes nothing before chain runs.
	if _, err := r.app.bus.AuditConsumer(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.gaps = r.app.newAuditGaps()
	r.gaps.wait = 10 * time.Second
	// A pass stores its mark only under the lease, which runLeased takes. A
	// test that hands it on gives it up first with release.
	if held, err := r.app.store.Leases().Acquire(t.Context(), leaseAuditGaps, r.gaps.holder, time.Now(), time.Now().Add(10_000*time.Hour)); err != nil || !held {
		t.Fatal(held, err)
	}
	return r
}

// startNATS starts a NATS server on the folder of the rig.
func (r *gapRig) startNATS(t *testing.T, port int) {
	t.Helper()
	ns, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: port, JetStream: true, StoreDir: r.dir, NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	r.nats = ns
}

// release gives up the lease that newGapRig took.
func (r *gapRig) release(t *testing.T) {
	t.Helper()
	if err := r.app.store.Leases().Release(t.Context(), leaseAuditGaps, r.gaps.holder); err != nil {
		t.Fatal(err)
	}
}

// startBus connects to the NATS server as strazad does at its start, which
// makes the streams that are missing.
func (r *gapRig) startBus(t *testing.T) *events.Bus {
	t.Helper()
	bus, err := events.Start(t.Context(), config.Config{Events: config.Events{URL: r.url}}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	return bus
}

// insert writes one audit row for each name, whose record id is ce-<name>.
func (r *gapRig) insert(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := r.app.store.Outbox().Insert(t.Context(), store.OutboxEvent{ID: name, Subject: "straza.audit.tool",
			CE: `{"id":"ce-` + name + `","type":"straza.audit.tool"}`}); err != nil {
			t.Fatal(err)
		}
	}
}

// insertPrompt writes one recorded prompt of the session s for each name.
func (r *gapRig) insertPrompt(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := r.app.store.Outbox().Insert(t.Context(), store.OutboxEvent{ID: name, Subject: "straza.audit.prompt",
			CE: `{"id":"ce-` + name + `","type":"straza.audit.prompt","data":{"session":"s","content":"` + name + `"}}`}); err != nil {
			t.Fatal(err)
		}
	}
}

// until runs work beside cond until cond holds, then stops work and waits
// for its end.
func (r *gapRig) until(t *testing.T, what string, work func(context.Context), cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); work(ctx) }()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(20 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s took more than 20 s", what)
		}
	}
}

// publish runs the relay until no row waits.
func (r *gapRig) publish(t *testing.T) {
	t.Helper()
	r.until(t, "the relay", func(ctx context.Context) { r.app.relay.Nudge(); r.app.relay.Run(ctx) }, func() bool {
		n, err := r.app.store.Outbox().CountUnpublished(t.Context(), 1)
		return err == nil && n == 0
	})
}

// chain runs the chain consumer until it has taken the whole stream.
func (r *gapRig) chain(t *testing.T) {
	t.Helper()
	cons := spine.NewAuditConsumer(r.app.store, r.app.bus, slog.New(slog.DiscardHandler))
	r.until(t, "the chain consumer", func(ctx context.Context) { _ = cons.Run(ctx) }, func() bool {
		ok, err := r.app.bus.AuditChained(t.Context(), 0)
		return err == nil && ok
	})
}

// lose deletes the messages of the named rows from the stream, or every
// message when none is named.
func (r *gapRig) lose(t *testing.T, names ...string) {
	t.Helper()
	s, err := r.js.Stream(t.Context(), "STRAZA_AUDIT")
	if err != nil {
		t.Fatal(err)
	}
	info := s.CachedInfo().State
	for seq := info.FirstSeq; seq <= info.LastSeq; seq++ {
		m, err := s.GetMsg(t.Context(), seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if name := strings.TrimPrefix(audit.IDOf(m.Data), "ce-"); len(names) == 0 || slices.Contains(names, name) {
			if err := s.DeleteMsg(t.Context(), seq); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// remake deletes the stream and starts a second bus, which makes it again.
func (r *gapRig) remake(t *testing.T) {
	t.Helper()
	if err := r.js.DeleteStream(t.Context(), "STRAZA_AUDIT"); err != nil {
		t.Fatal(err)
	}
	r.startBus(t)
}

// chained answers the names of the records in audit_log, in its order, and
// fails when the chain does not verify.
func (r *gapRig) chained(t *testing.T) []string {
	t.Helper()
	recs, err := r.app.store.Audit().List(t.Context(), 0, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	links := make([]audit.Record, len(recs))
	for i, rec := range recs {
		names = append(names, strings.TrimPrefix(audit.IDOf([]byte(rec.CE)), "ce-"))
		links[i] = audit.Record{Seq: rec.Seq, CE: rec.CE, PrevHash: rec.PrevHash, Hash: rec.Hash}
	}
	if ok, broken := audit.Verify(links, audit.Genesis); !ok {
		t.Errorf("the chain breaks at seq %d", broken)
	}
	return names
}

// unpublished answers the names of the rows that wait, in the relay's order.
func (r *gapRig) unpublished(t *testing.T) []string {
	t.Helper()
	rows, err := r.app.store.Outbox().ListUnpublished(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range rows {
		names = append(names, e.ID)
	}
	return names
}

// createdAt answers when the row name was created.
func (r *gapRig) createdAt(t *testing.T, name string) time.Time {
	t.Helper()
	rows, err := r.app.store.Outbox().ListRecent(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rows {
		if e.ID == name {
			return e.CreatedAt
		}
	}
	t.Fatalf("no row %s", name)
	return time.Time{}
}

// mark answers the stored mark, and false when nothing was compared yet.
func (r *gapRig) mark(t *testing.T) (store.OutboxMark, bool) {
	t.Helper()
	mark, err := storedOutboxMark(t.Context(), r.app.store.Settings())
	if err != nil {
		t.Fatal(err)
	}
	return mark, !mark.At.IsZero()
}

func (r *gapRig) setMark(t *testing.T, at time.Time) {
	t.Helper()
	setOutboxMark(t, r.app, at)
}

// wantLog fails unless the log since the last call holds exactly the lines
// want, each as its level, its message and the fields a test names.
func (r *gapRig) wantLog(t *testing.T, want ...string) {
	t.Helper()
	got := []string{}
	for _, l := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line %q: %v", l, err)
		}
		line := fmt.Sprint(m["level"], " ", m["msg"])
		for _, field := range []string{"records", "outbox", "type"} {
			if v, ok := m[field]; ok {
				line += fmt.Sprint(" ", field, "=", v)
			}
		}
		got = append(got, line)
	}
	r.logs.Reset()
	if !slices.Equal(got, want) {
		t.Errorf("the log holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// wantCounts pins the two counters since the start of the test.
func (r *gapRig) wantCounts(t *testing.T, resent, lost float64) {
	t.Helper()
	if got := counterValue(t, r.app, "straza_audit_resent_total"); got != resent {
		t.Errorf("straza_audit_resent_total = %v, want %v", got, resent)
	}
	if got := counterValue(t, r.app, "straza_audit_lost_total"); got != lost {
		t.Errorf("straza_audit_lost_total = %v, want %v", got, lost)
	}
}

// pass runs one pass as of after from now.
func (r *gapRig) pass(t *testing.T, after time.Duration) time.Time {
	t.Helper()
	now := time.Now().Add(after)
	r.gaps.pass(t.Context(), now)
	return now
}

// The lines a pass may log, with the fields that wantLog adds.
func resentLine(n int) string {
	return "WARN The event bus lost audit records that it had confirmed, so strazad sent them again from its database. " +
		"This happens after a power failure of the NATS node, when its volume was replaced, or when the audit stream was full (events.auditStreamMaxBytes). " +
		"The records land at the end of the audit log with their own time. records=" + fmt.Sprint(n)
}

func gaveUpLine(name string) string {
	return "ERROR An audit record does not reach the audit log. strazad sent it three times and gave up. " +
		"NATS lost it each time, so check the NATS server, its volume and events.auditStreamMaxBytes. outbox=" + name + " type=straza.audit.tool"
}

const compareFailedLine = "WARN The audit log could not be compared with the records that strazad sent. " +
	"The next pass, five minutes on, tries again. If this line repeats, check that the database and NATS answer."

func forEachGapRig(t *testing.T, fn func(t *testing.T, r *gapRig)) {
	t.Helper()
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		t.Run(driver, func(t *testing.T) {
			t.Parallel()
			fn(t, newGapRig(t, driver))
		})
	}
}

// setOutboxMark stores a mark at at, whoever holds the lease.
func setOutboxMark(t *testing.T, app *App, at time.Time) {
	t.Helper()
	raw, err := json.Marshal(store.OutboxMark{At: at})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.Settings().Set(t.Context(), auditGapMarkKey, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// gapReads is an outbox that notes the row after which each batch was read,
// and calls before, when it is set, with the number of the read.
type gapReads struct {
	store.OutboxRepo
	before func(ctx context.Context, read int)
	from   []string
}

func (r *gapReads) UnchainedAfter(ctx context.Context, after store.OutboxMark, until time.Time, limit int) (store.UnchainedPage, error) {
	r.from = append(r.from, after.ID)
	if r.before != nil {
		r.before(ctx, len(r.from))
	}
	return r.OutboxRepo.UnchainedAfter(ctx, after, until, limit)
}

// gapsOver answers the pass of the rig's replica over the outbox reads.
func (r *gapRig) gapsOver(reads *gapReads) *auditGaps {
	reads.OutboxRepo = r.app.store.Outbox()
	app := &App{instance: r.app.instance, store: gapReadsStore{r.app.store, reads}, bus: r.app.bus, log: r.app.log,
		metrics: r.app.metrics, audit: r.app.audit}
	return app.newAuditGaps()
}

// gapReadsStore is a store whose outbox is reads.
type gapReadsStore struct {
	store.Store
	reads *gapReads
}

func (s gapReadsStore) Outbox() store.OutboxRepo { return s.reads }
