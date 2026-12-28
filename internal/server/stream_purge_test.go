package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// TestStreamPurgeOnOneReplica pins that of two replicas on one NATS server
// one deletes the recorded text, and that the other finishes the work once
// the lease of a replica that died in its pass has ended.
func TestStreamPurgeOnOneReplica(t *testing.T) {
	t.Parallel()
	forEachGapRig(t, func(t *testing.T, r *gapRig) {
		r.insertPrompt(t, "p", "q", "r")
		r.insert(t, "tool")
		r.publish(t)
		r.chain(t)
		left := func() uint64 {
			s, err := r.js.Stream(t.Context(), "STRAZA_AUDIT")
			if err != nil {
				t.Fatal(err)
			}
			return s.CachedInfo().State.Msgs
		}
		if n := left(); n != 4 {
			t.Fatalf("setup: the stream holds %d messages, want 4", n)
		}
		replica := func(name string) *App {
			return &App{instance: name, store: r.app.store, bus: r.app.bus, log: r.app.log}
		}
		a, b := replica("strazad/a"), replica("strazad/b")
		t0 := time.Now().Add(a.cfg.EffectiveCaptureRetention() + time.Hour)

		// The first replica is killed after its first delete.
		if !leasedPass(t.Context(), a.store.Leases(), leaseStreamPurge, a.instance, t0, streamPurgeEvery, func(context.Context) { r.lose(t, "p") }) {
			t.Fatal("the first replica did not run")
		}
		steps := []struct {
			name  string
			app   *App
			after time.Duration
			runs  bool
			left  uint64
		}{
			{"the second replica, a minute later", b, time.Minute, false, 3},
			{"the second replica, an hour later", b, streamPurgeEvery, false, 3},
			{"the second replica, after the lease ended", b, streamPurgeEvery + leaseSlack + time.Second, true, 1},
			{"the first replica, started again", a, streamPurgeEvery + leaseSlack + 2*time.Second, false, 1},
			{"the second replica, at its next hour", b, 2*streamPurgeEvery + leaseSlack, true, 1},
		}
		for _, st := range steps {
			if ran := st.app.streamPurgeTurn(t.Context(), t0.Add(st.after)); ran != st.runs {
				t.Errorf("%s: the pass ran = %v, want %v", st.name, ran, st.runs)
			}
			if n := left(); n != st.left {
				t.Errorf("%s: the stream holds %d messages, want %d", st.name, n, st.left)
			}
		}
		r.wantLog(t, "INFO audit stream retention purge")
	})
}

// TestStreamPurgeCutOff pins that a pass which its lease ends says what it
// left, and that one which the stop of strazad ends says nothing.
func TestStreamPurgeCutOff(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		end  func(context.Context) (context.Context, context.CancelFunc)
		want []string
	}{
		"the time of the pass is up": {func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, 0) },
			[]string{"WARN " + streamPurgeFailedMsg, "WARN " + parkedPurgeFailedMsg}},
		"strazad stops": {func(ctx context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			return ctx, cancel
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGapRig(t, config.DriverSQLite)
			ctx, cancel := tt.end(t.Context())
			defer cancel()
			r.app.purgeStreams(ctx, time.Now())
			r.wantLog(t, tt.want...)
		})
	}
}

// TestRunStreamPurge pins that strazad runs the pass over NATS under its
// lease from the start, and gives the lease up when it stops.
func TestRunStreamPurge(t *testing.T) {
	t.Parallel()
	app, cfg, st, buf, ctx, cancel := spoolApp(t)
	done := runUntilStopped(t, app, ctx)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		// It writes only while this replica has the lease.
		if held, err := st.Leases().SetWhileHeld(t.Context(), leaseStreamPurge, app.instance, "test.probe", "x"); err == nil && held {
			break
		}
		if time.Now().After(end) {
			t.Fatal("strazad did not take the lease within 20 s of the start")
		}
	}
	cancel()
	waitStopped(t, done)
	reopened, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	now := time.Now()
	if held, err := reopened.Leases().Acquire(t.Context(), leaseStreamPurge, "strazad/b", now, now.Add(time.Minute)); err != nil || !held {
		t.Errorf("another replica gets the lease after the stop = %v, %v", held, err)
	}
	if strings.Contains(buf.String(), streamPurgeFailedMsg) || strings.Contains(buf.String(), parkedPurgeFailedMsg) {
		t.Errorf("the pass of a sound start logged a fault:\n%s", buf.String())
	}
}
