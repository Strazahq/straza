package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

// cgroupFixture writes proc as the process's cgroup file, unless it is
// empty, and files under a cgroup root, and answers both paths.
func cgroupFixture(t *testing.T, proc string, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	procPath := filepath.Join(dir, "proc-self-cgroup")
	if proc != "" {
		if err := os.WriteFile(procPath, []byte(proc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(dir, "sys", "fs", "cgroup")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return procPath, root
}

// TestCgroupMemoryLimit pins how strazad finds the memory limit on its own
// cgroup: the smallest limit from the cgroup v2 leaf up to the root, the v1
// memory controller's limit, and no limit for anything it cannot read.
func TestCgroupMemoryLimit(t *testing.T) {
	const service = "0::/system.slice/strazad.service\n"
	tests := []struct {
		name   string
		proc   string
		files  map[string]string
		want   int64
		wantOK bool
	}{
		{"v2 container", "0::/\n",
			map[string]string{"memory.max": "536870912\n"}, 512 << 20, true},
		{"both mounted, memory on v1", "11:memory:/kubepods/pod1/c1\n1:name=systemd:/kubepods/pod1/c1\n0::/kubepods/pod1/c1\n",
			map[string]string{"memory/memory.limit_in_bytes": "536870912\n"}, 512 << 20, true},
		{"both mounted, no limit on either", "11:memory:/\n0::/\n",
			map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n"}, 0, false},
		{"v2 service with a limit on the service", service,
			map[string]string{"system.slice/strazad.service/memory.max": "1073741824\n", "system.slice/memory.max": "4294967296\n"}, 1 << 30, true},
		{"v2 limit only on a parent slice", service,
			map[string]string{"system.slice/strazad.service/memory.max": "max\n", "system.slice/memory.max": "2147483648\n"}, 2 << 30, true},
		{"v2 parent slice smaller than the service", service,
			map[string]string{"system.slice/strazad.service/memory.max": "4294967296\n", "system.slice/memory.max": "1073741824\n"}, 1 << 30, true},
		{"v2 max", "0::/\n",
			map[string]string{"memory.max": "max\n"}, 0, false},
		{"v2 no memory.max on any level", service, nil, 0, false},
		{"v1 with a limit", "12:memory:/docker/abc\n11:cpu,cpuacct:/docker/abc\n",
			map[string]string{"memory/docker/abc/memory.limit_in_bytes": "268435456\n"}, 256 << 20, true},
		{"v1 in a container reads the mount's own file", "12:memory:/docker/abc\n",
			map[string]string{"memory/memory.limit_in_bytes": "268435456\n"}, 256 << 20, true},
		{"v1 memory joined with another controller", "4:cpu,memory:/\n",
			map[string]string{"memory/memory.limit_in_bytes": "268435456\n"}, 256 << 20, true},
		{"v1 unlimited", "12:memory:/\n",
			map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n"}, 0, false},
		{"v1 at the unlimited bound", "12:memory:/\n",
			map[string]string{"memory/memory.limit_in_bytes": "1152921504606846976\n"}, 0, false},
		{"no files at all", "", nil, 0, false},
		{"garbage in the file", "0::/\n",
			map[string]string{"memory.max": "lots\n"}, 0, false},
		{"garbage in the service's file under a parent with a limit", service,
			map[string]string{"system.slice/strazad.service/memory.max": "lots\n", "system.slice/memory.max": "2147483648\n"}, 0, false},
		{"a directory in place of the service's file under a parent with a limit", service,
			map[string]string{"system.slice/strazad.service/memory.max/x": "", "system.slice/memory.max": "2147483648\n"}, 0, false},
		{"garbage in the v1 file", "12:memory:/\n",
			map[string]string{"memory/memory.limit_in_bytes": "-1\n"}, 0, false},
		{"zero in the file", "0::/\n",
			map[string]string{"memory.max": "0\n"}, 0, false},
		{"garbage in the process's cgroup file", "not a cgroup line\n",
			map[string]string{"memory.max": "536870912\n"}, 0, false},
		// The escaping path leads to a limit outside the cgroup root, so only
		// the refusal of the path keeps it from being read.
		{"a path that leaves the cgroup root", "0::/../../etc\n",
			map[string]string{"../../etc/memory.max": "536870912\n"}, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proc, root := cgroupFixture(t, tt.proc, tt.files)
			got, ok := cgroupMemoryLimit(proc, root)
			if got != tt.want || ok != tt.wantOK {
				t.Fatalf("cgroupMemoryLimit = %d, %v, want %d, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// TestSetMemoryLimit pins that strazad sets Go's memory limit to four
// fifths of a limit it found and logs that once, and that it changes and
// logs nothing when GOMEMLIMIT holds a value or no limit is found.
func TestSetMemoryLimit(t *testing.T) {
	const msg = "strazad found a memory limit on its container or service and set Go's memory limit to four fifths of it, " +
		"so memory is collected before that limit is reached. Set GOMEMLIMIT to choose another value."
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
	tests := []struct {
		name    string
		env     *string
		files   map[string]string
		wantSet int64 // 0 means the limit stays as it was and nothing is logged
	}{
		{"limit found", nil, map[string]string{"memory.max": "536870912\n"}, 536870912 / 5 * 4},
		{"GOMEMLIMIT set", ptr("300MiB"), map[string]string{"memory.max": "536870912\n"}, 0},
		{"GOMEMLIMIT set to empty counts as not set", ptr(""), map[string]string{"memory.max": "536870912\n"}, 536870912 / 5 * 4},
		{"no limit found", nil, map[string]string{"memory.max": "max\n"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			debug.SetMemoryLimit(prev)
			t.Setenv("GOMEMLIMIT", "")
			if tt.env == nil {
				_ = os.Unsetenv("GOMEMLIMIT")
			} else {
				t.Setenv("GOMEMLIMIT", *tt.env)
			}
			proc, root := cgroupFixture(t, "0::/\n", tt.files)
			var buf bytes.Buffer
			setMemoryLimit(slog.New(slog.NewJSONHandler(&buf, nil)), proc, root)

			got := debug.SetMemoryLimit(-1)
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if tt.wantSet == 0 {
				if got != prev || buf.Len() != 0 {
					t.Fatalf("Go's memory limit = %d with log %q, want %d unchanged and no log", got, buf.String(), prev)
				}
				return
			}
			if got != tt.wantSet {
				t.Fatalf("Go's memory limit = %d, want %d", got, tt.wantSet)
			}
			if len(lines) != 1 {
				t.Fatalf("logged %d lines, want 1:\n%s", len(lines), buf.String())
			}
			var line struct {
				Level        string `json:"level"`
				Msg          string `json:"msg"`
				LimitBytes   int64  `json:"limitBytes"`
				GoLimitBytes int64  `json:"goLimitBytes"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
				t.Fatal(err)
			}
			if line.Level != "INFO" || line.Msg != msg || line.LimitBytes != 536870912 || line.GoLimitBytes != tt.wantSet {
				t.Fatalf("logged %+v, want INFO %q with limitBytes 536870912 and goLimitBytes %d", line, msg, tt.wantSet)
			}
		})
	}
}

func ptr(s string) *string { return &s }
