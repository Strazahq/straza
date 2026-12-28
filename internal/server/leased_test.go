package server

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestLeasedPass pins that of two replicas only the one that holds a job's
// lease runs its pass, that the other takes over once the holder stops
// renewing, and that a pass gets a deadline before the lease ends.
func TestLeasedPass(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	ctx := context.Background()
	t0 := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	const interval = time.Minute
	steps := []struct {
		name   string
		holder string
		after  time.Duration
		want   bool
	}{
		{"the first replica runs", "strazad/a", 0, true},
		{"the second replica does not", "strazad/b", time.Second, false},
		{"the first replica runs again", "strazad/a", interval, true},
		{"the second still does not, a tick later", "strazad/b", 2 * interval, false},
		{"the second takes over after the holder's lease ended", "strazad/b", 2*interval + leaseSlack + time.Second, true},
		{"the first is refused now", "strazad/a", 2*interval + leaseSlack + 2*time.Second, false},
	}
	for _, st := range steps {
		now := t0.Add(st.after)
		ran := false
		got := leasedPass(ctx, app.store.Leases(), "test-job", st.holder, now, interval, func(pctx context.Context) {
			ran = true
			deadline, ok := pctx.Deadline()
			if !ok {
				t.Errorf("%s: the pass has no deadline", st.name)
			}
			if lease := time.Now().Add(interval + leaseSlack); !deadline.Before(lease) {
				t.Errorf("%s: the pass may run until %v, at or past its lease of about %v", st.name, deadline, lease)
			}
		})
		if got != st.want || ran != st.want {
			t.Errorf("%s: leasedPass = %v, pass ran = %v, want %v", st.name, got, ran, st.want)
		}
	}
}

// TestLeasedLoop pins that a turn with work left is followed by the next one
// at once, that a turn without waits out the interval, that no two run at a
// time, and that the lease is free once the loop ended.
func TestLeasedLoop(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	more := []bool{true, true, false}
	var turns []int
	idle := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.leasedLoop(ctx, "test-loop", time.Hour, func() bool {
			n := len(turns)
			turns = append(turns, n)
			if held, err := app.store.Leases().Acquire(ctx, "test-loop", app.instance, time.Now(), time.Now().Add(time.Hour)); err != nil || !held {
				t.Errorf("turn %d does not hold the lease: %v", n, err)
			}
			if n == len(more)-1 {
				close(idle)
			}
			return more[n]
		})
	}()
	select {
	case <-idle:
	case <-time.After(20 * time.Second):
		t.Fatal("three turns with work left between them did not run within 20 s of an hourly loop")
	}
	select {
	case <-done:
		t.Fatal("the loop ended without a stop")
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	<-done
	if !slices.Equal(turns, []int{0, 1, 2}) {
		t.Errorf("the turns %v ran, want three and then the pause", turns)
	}
	if held, err := app.store.Leases().Acquire(t.Context(), "test-loop", "strazad/other", time.Now(), time.Now().Add(time.Hour)); err != nil || !held {
		t.Errorf("another replica gets the lease after the stop = %v, %v, want true", held, err)
	}
}
