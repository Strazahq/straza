package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/logging"
	"github.com/strazahq/straza/internal/wire"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

func TestReadyzDegraded(t *testing.T) {
	t.Parallel()
	h := handleReadyz(slog.New(slog.DiscardHandler), map[string]Pinger{
		"store": fakePinger{},
		"bus":   fakePinger{err: errors.New("nats gone")},
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503", rec.Code)
	}
	var body wire.ReadyStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "degraded" || body.Components["store"] != "ok" || body.Components["bus"] != "unavailable" {
		t.Errorf("unexpected body: %+v", body)
	}
}

func TestReadyzOK(t *testing.T) {
	t.Parallel()
	h := handleReadyz(slog.New(slog.DiscardHandler), map[string]Pinger{"store": fakePinger{}})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("code = %d, want 200", rec.Code)
	}
}

// panicPinger is a component whose client panics on its ping.
type panicPinger struct{}

func (panicPinger) Ping(context.Context) error { panic("driver bug in ping") }

// TestReadyzPingPanicIsUnavailable pins that a ping that panics reads as
// unavailable and does not end the process: the pings run on their own
// goroutines, outside the panic recovery of the request, and /readyz answers
// without a token.
func TestReadyzPingPanicIsUnavailable(t *testing.T) {
	var buf bytes.Buffer
	h := handleReadyz(slog.New(slog.NewJSONHandler(&buf, nil)), map[string]Pinger{"store": panicPinger{}, "bus": fakePinger{}})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	var got wire.ReadyStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || got.Components["store"] != "unavailable" || got.Components["bus"] != "ok" {
		t.Fatalf("code %d, components %v, want 503 with store unavailable and bus ok", rec.Code, got.Components)
	}
	if strings.Contains(rec.Body.String(), "driver bug") {
		t.Fatalf("the body names the cause: %s", rec.Body.String())
	}
	if n := strings.Count(buf.String(), "driver bug in ping"); n != 1 {
		t.Fatalf("log names the cause %d times, want 1: %s", n, buf.String())
	}
}

// delayPinger is a healthy component that answers after d, unless the
// context of its ping ends first. It then answers the context's error, as
// database/sql and the JetStream client do.
type delayPinger struct{ d time.Duration }

func (p delayPinger) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-time.After(p.d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stuckPinger is a component that never answers, as a database behind a
// dropped route: its ping ends only with its context.
type stuckPinger struct{}

func (stuckPinger) Ping(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// readyzAnswerBound is about the 3 second deadline of one ping and stays
// under strazactl's 5 second client timeout. Pings one after the other
// would take 6 seconds when both components hang.
const readyzAnswerBound = 4500 * time.Millisecond

// TestReadyzAnswersWordsNotErrors pins that /readyz, which answers without a
// token, says ok or unavailable for each component and never a part of the
// ping error, such as an internal address or a database user. A hanging
// component does not spend the budget of the other, and the answer comes
// within readyzAnswerBound even when both hang.
func TestReadyzAnswersWordsNotErrors(t *testing.T) {
	t.Parallel()
	busErr := errors.New("nats: dial tcp 10.0.0.5:4222: connect: connection refused")
	storeErr := errors.New("failed to connect to `user=straza_app database=straza`: 10.0.0.7:5432 (db.internal): dial error: timeout")
	busLeaks := []string{busErr.Error(), "10.0.0.5", "4222", "nats", "refused"}
	storeLeaks := []string{storeErr.Error(), "straza_app", "database=", "10.0.0.7", "5432", "db.internal", "timeout"}
	hangLeaks := []string{"context", "deadline"}
	cases := []struct {
		name       string
		bus, store Pinger
		wantCode   int
		wantStatus string
		wantBus    string
		wantStore  string
		leaks      []string
	}{
		{"both answer", fakePinger{}, fakePinger{}, http.StatusOK, "ok", "ok", "ok", nil},
		{"the bus fails", fakePinger{err: busErr}, fakePinger{}, http.StatusServiceUnavailable, "degraded", "unavailable", "ok", busLeaks},
		{"the store fails", fakePinger{}, fakePinger{err: storeErr}, http.StatusServiceUnavailable, "degraded", "ok", "unavailable", storeLeaks},
		{"both fail", fakePinger{err: busErr}, fakePinger{err: storeErr}, http.StatusServiceUnavailable, "degraded", "unavailable", "unavailable", append(append([]string{}, busLeaks...), storeLeaks...)},
		{"the store hangs and the bus answers", delayPinger{}, stuckPinger{}, http.StatusServiceUnavailable, "degraded", "ok", "unavailable", hangLeaks},
		{"both hang", stuckPinger{}, stuckPinger{}, http.StatusServiceUnavailable, "degraded", "unavailable", "unavailable", hangLeaks},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := handleReadyz(slog.New(slog.DiscardHandler), map[string]Pinger{
				"bus":   tc.bus,
				"store": tc.store,
			})
			rec := httptest.NewRecorder()
			start := time.Now()
			h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if took := time.Since(start); took > readyzAnswerBound {
				t.Errorf("answered after %v, want at most %v", took, readyzAnswerBound)
			}
			if rec.Code != tc.wantCode {
				t.Errorf("code = %d, want %d", rec.Code, tc.wantCode)
			}
			var body wire.ReadyStatus
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			want := wire.ReadyStatus{Status: tc.wantStatus, Components: map[string]string{"bus": tc.wantBus, "store": tc.wantStore}}
			if !reflect.DeepEqual(body, want) {
				t.Errorf("body = %+v, want %+v", body, want)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(rec.Body.String(), leak) {
					t.Errorf("body %s carries %q of the ping error", rec.Body.String(), leak)
				}
			}
		})
	}
}

// seqPinger answers its pings in the order of seq, nil for a good ping.
type seqPinger struct {
	mu  sync.Mutex
	seq []error
}

func (p *seqPinger) Ping(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seq) == 0 {
		return errors.New("seqPinger: more pings than the script holds")
	}
	err := p.seq[0]
	p.seq = p.seq[1:]
	return err
}

// gatePinger fails every ping, and each ping waits until n pings are in
// flight, so n requests reach the handler's state at the same moment.
type gatePinger struct {
	n   int
	err error

	mu  sync.Mutex
	in  int
	all chan struct{}
}

func (p *gatePinger) Ping(ctx context.Context) error {
	p.mu.Lock()
	p.in++
	if p.in == p.n {
		close(p.all)
	}
	p.mu.Unlock()
	select {
	case <-p.all:
	case <-ctx.Done():
	}
	return p.err
}

// TestReadyzLogsOnChange pins that readiness logs a change of a component and
// not every probe: one Warn line with the error at the first failed ping
// after ok, one Info line at the first good ping after that, and nothing for
// the other component, which stays healthy. Each component starts as ok, so
// a pod whose first probe fails logs it, and parallel probes during one
// outage log once. A caller that hangs up or gives up is no outage, and a
// hanging component neither spends the other's budget nor logs the caller's
// hang-up as its cause.
func TestReadyzLogsOnChange(t *testing.T) {
	t.Parallel()
	gone := errors.New("nats: no servers available for connection")
	probe := func(ctx context.Context, h http.HandlerFunc) {
		h(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx))
	}
	waiting := func(n int) func(*testing.T, http.HandlerFunc) {
		return func(_ *testing.T, h http.HandlerFunc) {
			for range n {
				probe(context.Background(), h)
			}
		}
	}
	parallel := func(n int) func(*testing.T, http.HandlerFunc) {
		return func(_ *testing.T, h http.HandlerFunc) {
			var wg sync.WaitGroup
			for range n {
				wg.Go(func() { probe(context.Background(), h) })
			}
			wg.Wait()
		}
	}
	// hangUpFirst alternates a caller that hung up before the handler ran
	// with one that waits for its answer.
	hangUpFirst := func(n int) func(*testing.T, http.HandlerFunc) {
		return func(_ *testing.T, h http.HandlerFunc) {
			for range n {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				probe(ctx, h)
				probe(context.Background(), h)
			}
		}
	}
	// givesUpAfter is a prober that cancels its request after d, as the
	// kubelet does after its default timeout of 1 second.
	givesUpAfter := func(d time.Duration) func(*testing.T, http.HandlerFunc) {
		return func(_ *testing.T, h http.HandlerFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer time.AfterFunc(d, cancel).Stop()
			probe(ctx, h)
		}
	}
	// hangUpOverTCP sends GET /readyz on a socket and closes it while the
	// ping runs, so net/http cancels the request, then probes and waits.
	hangUpOverTCP := func(n int) func(*testing.T, http.HandlerFunc) {
		return func(t *testing.T, h http.HandlerFunc) {
			srv := httptest.NewServer(h)
			defer srv.Close() // waits for the handlers of the callers that hung up
			for range n {
				c, err := net.Dial("tcp", srv.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				_, _ = c.Write([]byte("GET /readyz HTTP/1.1\r\nHost: x\r\n\r\n"))
				time.Sleep(10 * time.Millisecond)
				_ = c.Close()
				resp, err := http.Get(srv.URL + "/readyz")
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
			}
		}
	}
	timedOut := context.DeadlineExceeded.Error()
	cases := []struct {
		name      string
		component string
		pinger    Pinger
		drive     func(*testing.T, http.HandlerFunc)
		wantWarn  int
		wantInfo  int
		wantErr   string
	}{
		{"ok, fail, fail, fail, ok, fail", "bus",
			&seqPinger{seq: []error{nil, gone, gone, gone, nil, gone}}, waiting(6), 2, 1, gone.Error()},
		{"20 parallel requests during an outage", "bus",
			&gatePinger{n: 20, err: gone, all: make(chan struct{})}, parallel(20), 1, 0, gone.Error()},
		{"the first request fails", "store",
			&seqPinger{seq: []error{gone}}, waiting(1), 1, 0, gone.Error()},
		{"callers that hang up before the ping", "store",
			delayPinger{}, hangUpFirst(5), 0, 0, ""},
		{"callers that hang up over TCP while the ping runs", "store",
			delayPinger{d: 100 * time.Millisecond}, hangUpOverTCP(3), 0, 0, ""},
		{"a prober that gives up after 1 second while the store hangs", "store",
			stuckPinger{}, givesUpAfter(time.Second), 1, 0, timedOut},
		{"12 parallel probes while the store hangs", "store",
			stuckPinger{}, parallel(12), 1, 0, timedOut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			steady := "store"
			if tc.component == "store" {
				steady = "bus"
			}
			h := handleReadyz(log, map[string]Pinger{tc.component: tc.pinger, steady: delayPinger{}})
			tc.drive(t, h)

			wantWarnMsg := "readiness: " + tc.component + " did not answer its ping, so /readyz answers 503 until it does"
			wantInfoMsg := "readiness: " + tc.component + " answers its ping again"
			var warns, infos int
			for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if line == "" {
					continue
				}
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				switch {
				case rec["level"] == "WARN" && rec["msg"] == wantWarnMsg && rec["component"] == tc.component && rec["err"] == tc.wantErr:
					warns++
				case rec["level"] == "INFO" && rec["msg"] == wantInfoMsg && rec["component"] == tc.component && rec["err"] == nil:
					infos++
				default:
					t.Errorf("unexpected log line: %s", line)
				}
			}
			if warns != tc.wantWarn || infos != tc.wantInfo {
				t.Errorf("warn lines = %d, info lines = %d, want %d and %d:\n%s", warns, infos, tc.wantWarn, tc.wantInfo, buf.String())
			}
		})
	}
}

// TestAppBoot pins the boot path: a standalone-profile strazad boots
// with sqlite + embedded NATS and answers all three operational endpoints.
func TestAppBoot(t *testing.T) {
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
	log := logging.New(cfg.Log, io.Discard)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	app, err := New(ctx, cfg, log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	// The stop is a cleanup, so a check below that fails does not leave
	// strazad writing into dir while the folder is removed.
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("graceful shutdown timed out")
		}
	})

	base := "http://" + app.Addr()
	for _, ep := range []string{"/healthz", "/readyz", "/version"} {
		resp, err := http.Get(base + ep)
		if err != nil {
			t.Fatalf("GET %s: %v", ep, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d: %s", ep, resp.StatusCode, body)
		}
	}

	resp, err := http.Get(base + "/version")
	if err != nil {
		t.Fatal(err)
	}
	var v wire.VersionStatus
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if v.Profile != config.ProfileStandalone || v.Version == "" {
		t.Errorf("unexpected version payload: %+v", v)
	}
}

func TestAppBootColdStartBudget(t *testing.T) {
	// Serial: its 5 second cold-start budget flakes under the load of parallel servers.
	// Perf budget: standalone cold start < 1 s to serving. CI machines are
	// noisy, so this enforces a soft 5 s.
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
	start := time.Now()
	app, err := New(context.Background(), cfg, logging.New(cfg.Log, io.Discard))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	elapsed := time.Since(start)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	cancel()
	// Wait for full shutdown: the embedded NATS store must be closed before
	// the cleanup of dir removes it.
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("graceful shutdown timed out")
	}
	// The budget measures the product's boot, so it holds on the build that
	// ships. Under -race every instruction is instrumented and the boot takes
	// about 8 s on a 4 core box, so the pure-Go test pass carries this check.
	if !raceEnabled && elapsed > 5*time.Second {
		t.Errorf("cold start took %s, budget is <1s (soft CI limit 5s)", elapsed)
	}
	fmt.Printf("cold start: %s\n", elapsed)
}
