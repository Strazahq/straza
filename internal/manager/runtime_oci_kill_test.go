package manager

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// dockerCalls answers the run and kill commands of the fake docker's
// argument log, each as its verb, and a kill with its container id.
func dockerCalls(t *testing.T, log string) []string {
	t.Helper()
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for line := range strings.SplitSeq(string(argv), "\n") {
		switch {
		case strings.HasPrefix(line, "run "):
			calls = append(calls, "run")
		case strings.HasPrefix(line, "kill "):
			calls = append(calls, line)
		}
	}
	return calls
}

// TestOCIRespawnKillsTheOldContainer pins the guard before an oci server's
// process starts again. A docker CLI that ended on a broken pipe, after a
// line over the cap, may leave its container running, so the container the
// cidfile names is killed before the next docker run. With no cidfile there
// is no container to name, and no kill runs.
func TestOCIRespawnKillsTheOldContainer(t *testing.T) {
	rows := []struct {
		name  string
		end   func(t *testing.T, rt *OCIRuntime)
		calls []string
	}{
		{"a respawn after an answer over the cap", func(t *testing.T, rt *OCIRuntime) {
			if _, err := rt.Call(context.Background(), CallInput{Tool: "big", Args: json.RawMessage(`{"size":16777216}`)}); err == nil {
				t.Fatal("the oversized call passed")
			}
		}, []string{"run", "kill cid-fake-0001", "run"}},
		{"a respawn with no cidfile", func(t *testing.T, rt *OCIRuntime) {
			if err := os.Remove(rt.cidfile); err != nil {
				t.Fatal(err)
			}
			if _, err := rt.Call(context.Background(), CallInput{Tool: "die"}); err != nil {
				t.Fatal(err)
			}
		}, []string{"run", "run"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			log := fakeDocker(t)
			rt, err := NewOCIRuntime("respawn", OCISpec{Image: "img", Sandbox: "none", Env: []EnvVar{{Name: "STRAZA_HELPER_BIG", Value: "1"}}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			rt.BackoffBase = 50 * time.Millisecond
			t.Cleanup(rt.Stop)
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 10*time.Second, "fake container ready", rt.Ready)
			row.end(t, rt)
			waitFor(t, 10*time.Second, "the respawn", func() bool { return rt.Restarts() == 1 && rt.Ready() })
			if got := dockerCalls(t, log); strings.Join(got, ", ") != strings.Join(row.calls, ", ") {
				t.Errorf("docker ran %q, want %q", got, row.calls)
			}
		})
	}
}

// TestKillContainerGone pins what a kill of the cidfile's container writes
// to the server's log ring: nothing when it succeeds or the container is
// gone, as after every normal exit under --rm, and one line for any other
// failure. The docker CLI exits 1 for each.
func TestKillContainerGone(t *testing.T) {
	rows := []struct {
		name, answer string
		lines        int
	}{
		{"the kill succeeds", "", 0},
		{"the container is gone, in the text of docker 29", "gone", 0},
		{"the container is gone, in the daemon's short text", "gone-old", 0},
		{"the daemon is out of reach", "no-daemon", 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			fakeDocker(t)
			t.Setenv("DOCKER_FAKE_KILL", row.answer)
			rt, err := NewOCIRuntime("gone", OCISpec{Image: "img", Sandbox: "none"}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(rt.dir) })
			if err := os.WriteFile(rt.cidfile, []byte("cid-gone-0001\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			rt.killContainer()
			if got := rt.Logs(0); len(got) != row.lines {
				t.Errorf("the ring holds %q, want %d lines", got, row.lines)
			}
		})
	}
}
