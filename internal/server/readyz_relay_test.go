package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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
	relayDownLine = `readiness: the audit relay has failed for 30 seconds and got no record through, so /readyz answers 503 until it does. No new audit record reaches the chain until then. The lines that start with "relay: drain" name the cause and the record that waits. When /readyz shows bus as ok and every such line names the same record, NATS works and refuses that record, so restart strazad, which makes its streams again when it starts`
	relayUpLine   = `readiness: the audit relay works again`
)

// relayLines counts the relay's two readiness lines in a JSON log and fails
// the test on a relay line at another level, without component=relay or
// with an error, because the relay's lines point at "relay: drain" instead.
func relayLines(t *testing.T, log string) (down, up int) {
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
		if msg != relayDownLine && msg != relayUpLine && rec["component"] != "relay" {
			continue
		}
		_, hasErr := rec["err"]
		switch {
		case msg == relayDownLine && rec["level"] == "WARN" && rec["component"] == "relay" && !hasErr:
			down++
		case msg == relayUpLine && rec["level"] == "INFO" && rec["component"] == "relay" && !hasErr:
			up++
		default:
			t.Errorf("unexpected relay line: %s", line)
		}
	}
	return down, up
}

// TestReadyzRelay pins the relay component of /readyz: 503 with relay
// unavailable while the relay's check fails, 200 again once it passes, and
// the relay's own two lines once for each turn however many probes run in
// between, also when they run at once.
func TestReadyzRelay(t *testing.T) {
	t.Parallel()
	failing := errors.New("relay: a drain lane has failed for 30 seconds without getting a record through")
	cases := []struct {
		name      string
		relay     Pinger
		parallel  int
		wantCodes []int
		wantDown  int
		wantUp    int
	}{
		{name: "ok, fail, fail, fail, ok, ok, fail, ok",
			relay:     &seqPinger{seq: []error{nil, failing, failing, failing, nil, nil, failing, nil}},
			wantCodes: []int{200, 503, 503, 503, 200, 200, 503, 200}, wantDown: 2, wantUp: 2},
		{name: "the first probe fails",
			relay:     &seqPinger{seq: []error{failing}},
			wantCodes: []int{503}, wantDown: 1},
		{name: "a relay that works",
			relay:     &seqPinger{seq: []error{nil, nil, nil}},
			wantCodes: []int{200, 200, 200}},
		{name: "20 probes at once while it fails",
			relay:    &gatePinger{n: 20, err: failing, all: make(chan struct{})},
			parallel: 20, wantDown: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf syncBuffer
			h := handleReadyz(slog.New(slog.NewJSONHandler(&buf, nil)), map[string]Pinger{
				"store": fakePinger{}, "bus": fakePinger{}, "relay": tc.relay,
			})
			probe := func() (int, wire.ReadyStatus) {
				rec := httptest.NewRecorder()
				h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
				if strings.Contains(rec.Body.String(), "drain") {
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
						if code, body := probe(); code != http.StatusServiceUnavailable || body.Components["relay"] != "unavailable" {
							t.Errorf("code %d, components %v, want 503 with relay unavailable", code, body.Components)
						}
					})
				}
				wg.Wait()
			}
			for i, want := range tc.wantCodes {
				code, body := probe()
				wantRelay, wantStatus := "ok", "ok"
				if want == http.StatusServiceUnavailable {
					wantRelay, wantStatus = "unavailable", "degraded"
				}
				if code != want || body.Status != wantStatus || body.Components["relay"] != wantRelay ||
					body.Components["store"] != "ok" || body.Components["bus"] != "ok" {
					t.Fatalf("probe %d: code %d, body %+v, want %d with relay %s", i, code, body, want, wantRelay)
				}
			}
			if down, up := relayLines(t, buf.String()); down != tc.wantDown || up != tc.wantUp {
				t.Fatalf("relay lines: %d Warn and %d Info, want %d and %d:\n%s", down, up, tc.wantDown, tc.wantUp, buf.String())
			}
		})
	}
}

// relayFaultStore is a store whose outbox drain fails while fail is set, as
// a disk that refuses writes does. Each drain first waits until the test
// takes its turn from calls, so the test knows that every drain before it
// ended and the relay recorded how.
type relayFaultStore struct {
	store.Store
	out *relayFaultOutbox
}

func (s relayFaultStore) Outbox() store.OutboxRepo { return s.out }

type relayFaultOutbox struct {
	store.OutboxRepo
	fail  atomic.Bool
	calls chan struct{}
}

func (o *relayFaultOutbox) DrainClaimed(ctx context.Context, controlOnly bool, limit int, publish func(store.OutboxEvent) error) (int, []store.OutboxEvent, error) {
	select {
	case o.calls <- struct{}{}:
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
	if o.fail.Load() {
		return 0, nil, errors.New("disk I/O error")
	}
	return o.OutboxRepo.DrainClaimed(ctx, controlOnly, limit, publish)
}

// TestReadyzRelayBothListeners pins the relay component on a booted strazad
// with the dedicated approver listener: when the outbox drain fails on every
// pass for 31 seconds of the relay's clock, /readyz answers 503 with relay
// unavailable on both listeners while store and bus answer ok, and after the
// first pass that works it answers 200 on both. The two lines come once for
// each turn, although both listeners probe.
func TestReadyzRelayBothListeners(t *testing.T) {
	t.Parallel()
	dir := eventstest.Dir(t)
	cfg := config.Config{
		Profile: config.ProfileStandalone,
		DataDir: dir,
		Server: config.Server{Listen: "127.0.0.1:0", ApproverTLS: config.ApproverTLS{
			AutoMint: ptrBool(true), Listen: "127.0.0.1:0",
		}},
		Log:    config.Log{Level: "error", Format: "json"},
		Store:  config.Store{Driver: config.DriverSQLite, DSN: filepath.Join(dir, "straza.db")},
		Events: config.Events{Embedded: true},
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
	out := &relayFaultOutbox{OutboxRepo: raw.Outbox(), calls: make(chan struct{})}
	var logBuf syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	app, err := build(ctx, cfg, slog.New(slog.NewJSONHandler(&logBuf, nil)), relayFaultStore{Store: raw, out: out})
	if err != nil {
		cancel()
		t.Fatalf("build: %v", err)
	}
	clk := &edgeClock{t: time.Now()}
	app.relay.SetClock(clk.now)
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

	// drains lets n drains of the outbox start, so the ones before the
	// last have ended and the relay recorded how.
	drains := func(n int) {
		t.Helper()
		for range n {
			app.relay.Nudge()
			select {
			case <-out.calls:
			case <-time.After(10 * time.Second):
				t.Fatal("the relay did not drain the outbox")
			}
		}
	}
	certPEM, err := os.ReadFile(app.cfg.Server.ApproverTLS.CertFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	approver := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12,
	}}}
	listeners := map[string]func() (*http.Response, error){
		"main": func() (*http.Response, error) { return http.Get("http://" + app.Addr() + "/readyz") },
		"approver": func() (*http.Response, error) {
			return approver.Get("https://" + app.approverLn.Addr().String() + "/readyz")
		},
	}
	expect := func(step string, wantCode int, wantRelay string) {
		t.Helper()
		for name, get := range listeners {
			for range 2 {
				resp, err := get()
				if err != nil {
					t.Fatalf("%s: %s listener: %v", step, name, err)
				}
				var body wire.ReadyStatus
				err = json.NewDecoder(resp.Body).Decode(&body)
				_ = resp.Body.Close()
				if err != nil {
					t.Fatalf("%s: %s listener: %v", step, name, err)
				}
				if resp.StatusCode != wantCode || body.Components["relay"] != wantRelay ||
					body.Components["store"] != "ok" || body.Components["bus"] != "ok" {
					t.Fatalf("%s: %s listener answered %d %+v, want %d with relay %s and store and bus ok",
						step, name, resp.StatusCode, body, wantCode, wantRelay)
				}
			}
		}
	}

	drains(3)
	expect("before the fault", http.StatusOK, "ok")

	out.fail.Store(true)
	drains(3)
	expect("the drain just failed", http.StatusOK, "ok")
	clk.set(clk.now().Add(31 * time.Second))
	expect("31 seconds of failed drains", http.StatusServiceUnavailable, "unavailable")

	out.fail.Store(false)
	drains(3)
	expect("after a drain that works", http.StatusOK, "ok")

	if down, up := relayLines(t, logBuf.String()); down != 1 || up != 1 {
		t.Fatalf("relay lines: %d Warn and %d Info, want 1 and 1", down, up)
	}
}
