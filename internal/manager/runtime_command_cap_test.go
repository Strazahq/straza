package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestCommandRuntimeAnswerTooLarge pins a call whose answer is one line over
// the cap on a command server, while a call of another session is in
// flight. The line ends both calls, and each fails with the error of a call
// that may have run, as a broken stream ends them, wrapping
// AnswerTooLargeError. The supervisor restarts the process once and the
// next call works. An answer far over the cap fills the pipe while the
// process writes it, and the closed stdout breaks the pipe, so the server
// is back well before childExitWait. A process that wrote its whole line
// and still runs the other call's handler exits at SIGTERM after
// childExitWait, as after any broken stream.
func TestCommandRuntimeAnswerTooLarge(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		size    int
		maxAway time.Duration
	}{
		{"an answer just over the cap", 16 << 20, childExitWait + 2*time.Second},
		{"an answer far over the cap, which fills the pipe", 64 << 20, childExitWait / 2},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startCommandRuntime(t, helperSpec(t, EnvVar{Name: "STRAZA_HELPER_BIG", Value: "1"}, EnvVar{Name: "STRAZA_HELPER_SLOW", Value: "1"}))
			ctx := context.Background()
			bystander := make(chan error, 1)
			// The other call is still in flight when the line comes, however
			// slow the machine.
			go func() {
				_, err := r.Call(ctx, CallInput{Tool: "slow", Session: "ses-other", Args: json.RawMessage(`{"ms":30000}`)})
				bystander <- err
			}()
			time.Sleep(300 * time.Millisecond)
			_, err := r.Call(ctx, CallInput{Tool: "big", Session: "ses-big", Args: json.RawMessage(fmt.Sprintf(`{"size":%d}`, row.size))})
			tripped := time.Now()
			for who, err := range map[string]error{"the oversized call": err, "the other session's call": <-bystander} {
				if !errors.Is(err, ErrMayHaveRun) || !errors.As(err, new(*AnswerTooLargeError)) {
					t.Errorf("%s = %v, want a may-have-run error that wraps AnswerTooLargeError", who, err)
				}
			}
			for {
				cctx, cancel := context.WithTimeout(ctx, time.Second)
				res, err := r.Call(cctx, CallInput{Tool: "echo", Args: json.RawMessage(`{"text":"hi"}`)})
				cancel()
				if err == nil && textOf(res) == "echo: hi" {
					break
				}
				if time.Since(tripped) > 3*childExitWait {
					t.Fatalf("the server is not back %s after the oversized line: %v", time.Since(tripped), err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			away := time.Since(tripped)
			t.Logf("the server was away for %s after a line of %d bytes", away.Round(time.Millisecond), row.size)
			if away > row.maxAway {
				t.Errorf("the server was away for %s after the oversized line, want at most %s", away, row.maxAway)
			}
			if got := r.Restarts(); got != 1 {
				t.Errorf("the supervisor restarted the process %d times, want once", got)
			}
		})
	}
}

// TestCommandTransportClose pins how a session on commandTransport ends its
// process, in the order of the SDK's CommandTransport: stdin closes, a
// process that exits then is reaped at once, and one that ignores its closed
// stdin is sent SIGTERM after childExitWait and reaped. Neither is left
// behind.
func TestCommandTransportClose(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name     string
		extra    []EnvVar
		min, max time.Duration
	}{
		{"a process that exits when its stdin closes", nil, 0, childExitWait / 2},
		{"a process that ignores its closed stdin", []EnvVar{{Name: "STRAZA_HELPER_IGNORE_STDIN", Value: "1"}}, childExitWait, 2 * childExitWait},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			spec := helperSpec(t, row.extra...)
			cmd := exec.Command(spec.Exec)
			cmd.Env = childEnv(os.Environ(), nil, spec.Env, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s, err := newClient(false).Connect(ctx, &commandTransport{cmd: cmd}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Ping(ctx, nil); err != nil {
				t.Fatalf("ping: %v", err)
			}
			start := time.Now()
			_ = s.Close()
			took := time.Since(start)
			if cmd.ProcessState == nil {
				t.Fatal("Close returned and the process was not reaped")
			}
			if took < row.min || took > row.max {
				t.Errorf("Close took %s, want between %s and %s", took, row.min, row.max)
			}
		})
	}
}
