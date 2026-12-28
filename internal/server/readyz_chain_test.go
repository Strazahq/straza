package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/store"
	"github.com/strazahq/straza/internal/wire"
)

const (
	chainDownLine = `readiness: the audit consumer has failed for 30 seconds and wrote no record to the chain, so /readyz answers 503 until it does. No new audit record reaches the chain until then. The lines that start with "audit: append batch", "The audit consumer stopped" or "The audit consumer cannot start" name the cause`
	chainUpLine   = `readiness: the audit consumer works again`
)

// chainLines counts the chain's two readiness lines in a JSON log and fails
// the test on a chain line at another level, without component=chain or
// with an error, because the chain's lines point at the consumer's lines
// instead.
func chainLines(t *testing.T, log string) (down, up int) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		msg, _ := rec["msg"].(string)
		if msg != chainDownLine && msg != chainUpLine && rec["component"] != "chain" {
			continue
		}
		_, hasErr := rec["err"]
		switch {
		case msg == chainDownLine && rec["level"] == "WARN" && rec["component"] == "chain" && !hasErr:
			down++
		case msg == chainUpLine && rec["level"] == "INFO" && rec["component"] == "chain" && !hasErr:
			up++
		default:
			t.Errorf("unexpected chain line: %s", line)
		}
	}
	return down, up
}

// TestReadyzChain pins the chain component of /readyz: 503 with chain
// unavailable while the audit consumer's check fails, 200 again once it
// passes, and the chain's own two lines once for each turn however many
// probes run in between, also when they run at once.
func TestReadyzChain(t *testing.T) {
	t.Parallel()
	failing := errors.New("audit consumer: it has failed for 30 seconds without writing a record to the chain")
	cases := []struct {
		name      string
		chain     Pinger
		parallel  int
		wantCodes []int
		wantDown  int
		wantUp    int
	}{
		{name: "ok, fail, fail, ok, fail, ok",
			chain:     &seqPinger{seq: []error{nil, failing, failing, nil, failing, nil}},
			wantCodes: []int{200, 503, 503, 200, 503, 200}, wantDown: 2, wantUp: 2},
		{name: "the first probe fails",
			chain:     &seqPinger{seq: []error{failing}},
			wantCodes: []int{503}, wantDown: 1},
		{name: "20 probes at once while it fails",
			chain:    &gatePinger{n: 20, err: failing, all: make(chan struct{})},
			parallel: 20, wantDown: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf syncBuffer
			h := handleReadyz(slog.New(slog.NewJSONHandler(&buf, nil)), map[string]Pinger{
				"store": fakePinger{}, "bus": fakePinger{}, "relay": fakePinger{}, "chain": tc.chain,
			})
			probe := func() (int, wire.ReadyStatus) {
				rec := httptest.NewRecorder()
				h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
				if strings.Contains(rec.Body.String(), "30 seconds") {
					t.Errorf("the body names the cause: %s", rec.Body.String())
				}
				var body wire.ReadyStatus
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Error(err)
				}
				return rec.Code, body
			}
			if tc.parallel > 0 {
				var wg sync.WaitGroup
				for range tc.parallel {
					wg.Go(func() {
						if code, body := probe(); code != http.StatusServiceUnavailable || body.Components["chain"] != "unavailable" {
							t.Errorf("code %d, components %v, want 503 with chain unavailable", code, body.Components)
						}
					})
				}
				wg.Wait()
			}
			for i, want := range tc.wantCodes {
				code, body := probe()
				wantChain, wantStatus := "ok", "ok"
				if want == http.StatusServiceUnavailable {
					wantChain, wantStatus = "unavailable", "degraded"
				}
				if code != want || body.Status != wantStatus || body.Components["chain"] != wantChain ||
					body.Components["store"] != "ok" || body.Components["bus"] != "ok" || body.Components["relay"] != "ok" {
					t.Fatalf("probe %d: code %d, body %+v, want %d with chain %s", i, code, body, want, wantChain)
				}
			}
			if down, up := chainLines(t, buf.String()); down != tc.wantDown || up != tc.wantUp {
				t.Fatalf("chain lines: %d Warn and %d Info, want %d and %d:\n%s", down, up, tc.wantDown, tc.wantUp, buf.String())
			}
		})
	}
}

// chainFaultStore is a store whose chain writes go through chainFaultRepo.
type chainFaultStore struct {
	store.Store
	repo *chainFaultRepo
}

func (s chainFaultStore) Audit() store.AuditRepo { return s.repo }

// chainFaultRepo passes chain writes through until gate is set. From then
// on each write announces itself on entered and waits until the test lets
// it go on proceed, so the test knows that every write before it ended and
// the audit consumer recorded how. A write that goes on fails while fail is
// set, as a disk that refuses writes does.
type chainFaultRepo struct {
	store.AuditRepo
	gate    atomic.Bool
	fail    atomic.Bool
	entered chan struct{}
	proceed chan struct{}
}

func (r *chainFaultRepo) AppendChained(ctx context.Context, events []store.ChainEvent, genesis string, link func(prevHash, ce string) string) (int, error) {
	if r.gate.Load() {
		select {
		case r.entered <- struct{}{}:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		select {
		case <-r.proceed:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if r.fail.Load() {
		return 0, errors.New("disk I/O error")
	}
	return r.AuditRepo.AppendChained(ctx, events, genesis, link)
}

// TestReadyzChainBooted pins the chain component on a booted strazad: while
// every chain write fails for 31 seconds of the audit consumer's clock,
// /readyz answers 503 with chain unavailable while store, bus and relay
// answer ok, and after the first record written to the chain it answers 200.
// The two lines come once for each turn, although each step probes twice.
func TestReadyzChainBooted(t *testing.T) {
	t.Parallel()
	dir := eventstest.Dir(t)
	cfg := config.Config{
		Profile: config.ProfileStandalone,
		DataDir: dir,
		Server:  config.Server{Listen: "127.0.0.1:0"},
		Log:     config.Log{Level: "error", Format: "json"},
		Store:   config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(dir, "straza.db")},
		Events:  config.Events{Embedded: true},
		Governance: config.Governance{
			OfflineGraceTTL:   15 * time.Minute,
			LocalToolDefault:  config.EffectAllow,
			AuditBackpressure: config.BackpressureDrop,
		},
	}
	seedStoreTemplate(t, cfg)
	raw, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	repo := &chainFaultRepo{AuditRepo: raw.Audit(), entered: make(chan struct{}), proceed: make(chan struct{})}
	var logBuf syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	app, err := build(ctx, cfg, slog.New(slog.NewJSONHandler(&logBuf, nil)), chainFaultStore{Store: raw, repo: repo})
	if err != nil {
		cancel()
		t.Fatalf("build: %v", err)
	}
	clk := &edgeClock{t: time.Now()}
	app.auditCons.SetClock(clk.now)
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

	sent := 0
	publish := func() {
		t.Helper()
		sent++
		ce := fmt.Sprintf(`{"id":"ce-chain-%d","type":"straza.audit.tool"}`, sent)
		if err := app.bus.Publish(ctx, "straza.audit.tool", []byte(ce)); err != nil {
			t.Fatal(err)
		}
	}
	enter := func() {
		t.Helper()
		select {
		case <-repo.entered:
		case <-time.After(15 * time.Second):
			t.Fatal("the audit consumer did not write to the chain")
		}
	}
	// write lets the waiting chain write go on and waits until the next one
	// starts, so the consumer has recorded how the first one ended.
	write := func() {
		t.Helper()
		repo.proceed <- struct{}{}
		enter()
	}
	expect := func(step string, wantCode int, wantChain string) {
		t.Helper()
		for range 2 {
			resp, err := http.Get("http://" + app.Addr() + "/readyz")
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			var body wire.ReadyStatus
			err = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			if resp.StatusCode != wantCode || body.Components["chain"] != wantChain || body.Components["store"] != "ok" ||
				body.Components["bus"] != "ok" || body.Components["relay"] != "ok" {
				t.Fatalf("%s: answered %d %+v, want %d with chain %s and store, bus and relay ok",
					step, resp.StatusCode, body, wantCode, wantChain)
			}
		}
	}

	expect("before the fault", http.StatusOK, "ok")

	repo.fail.Store(true)
	repo.gate.Store(true)
	publish()
	enter()
	write()
	expect("the chain write just failed", http.StatusOK, "ok")
	clk.set(clk.now().Add(29 * time.Second))
	expect("29 seconds of failed chain writes", http.StatusOK, "ok")
	clk.set(clk.now().Add(2 * time.Second))
	expect("31 seconds of failed chain writes", http.StatusServiceUnavailable, "unavailable")

	// The record published while a write waits lands in the next batch,
	// whose write shows that the one before it ended.
	repo.fail.Store(false)
	publish()
	write()
	expect("after a record written to the chain", http.StatusOK, "ok")

	if down, up := chainLines(t, logBuf.String()); down != 1 || up != 1 {
		t.Fatalf("chain lines: %d Warn and %d Info, want 1 and 1", down, up)
	}
}
