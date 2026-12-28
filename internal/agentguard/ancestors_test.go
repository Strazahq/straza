package agentguard

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestHarnessAbove pins which ancestor a hook names as its harness, over a
// process table of the test's own: the nearest one that is no shell.
func TestHarnessAbove(t *testing.T) {
	table := map[int]processInfo{
		1: {start: "one", program: "launchd"},
		// A terminal, its shell, the harness, a shell and the hook.
		2: {parent: 1, start: "two", program: "Terminal"},
		3: {parent: 2, start: "three", program: "-zsh"},
		4: {parent: 3, start: "four", program: "claude"},
		5: {parent: 4, start: "five", program: "sh"},
		6: {parent: 5, start: "six", program: "straza"},
		// A hook of that harness without a shell, and one behind two.
		7: {parent: 4, start: "seven", program: "straza"},
		8: {parent: 5, start: "eight", program: "bash"},
		9: {parent: 8, start: "nine", program: "straza"},
		// A harness that an agent started in the window of the first one.
		10: {parent: 5, start: "ten", program: "claude"},
		11: {parent: 10, start: "eleven", program: "straza"},
		// A harness that starts its hooks through a program of its own.
		12: {parent: 4, start: "twelve", program: "hook-wrapper"},
		13: {parent: 12, start: "thirteen", program: "straza"},
		// A parent that is gone, behind a shell.
		20: {parent: 19, start: "twenty", program: "sh"},
		21: {parent: 20, start: "twenty-one", program: "straza"},
		// 31's parent ended, and its id went to a process that started later.
		30: {parent: 1, start: "30", began: 101, program: "claude"},
		31: {parent: 30, start: "31", began: 100, program: "straza"},
		32: {parent: 33, start: "32", began: 100, program: "straza"},
		33: {parent: 1, start: "33", began: 100, program: "claude"}, // in the same instant as its child
		40: {parent: 40, start: "forty", program: "sh"},             // a table that goes round
	}
	// More shells in a row than it looks past.
	for i := range shellsMax + 2 {
		table[50+i] = processInfo{parent: 51 + i, start: "shell", program: "sh"}
	}
	table[50+shellsMax+2] = processInfo{parent: 1, start: "far", program: "claude"}
	read := func(pid int) (processInfo, bool) { p, ok := table[pid]; return p, ok }
	for _, tc := range []struct {
		name string
		pid  int
		want string
	}{
		{"a hook behind a shell", 6, "4@four"},
		{"a hook behind no shell", 7, "4@four"},
		{"a hook behind two shells", 9, "4@four"},
		{"a hook of a harness that an agent started", 11, "10@ten"},
		{"a hook behind a program of the harness's own", 13, "12@twelve"},
		{"a hook typed in a terminal", 4, "2@two"},
		{"a parent that is gone", 21, ""},
		{"the first process", 1, ""},
		{"a process that cannot be read", 99, ""},
		{"a parent whose id is used again", 31, ""},
		{"a parent that started in the same instant", 32, "33@33"},
		{"a table that goes round", 40, ""},
		{"as many shells as it looks past", 51, fmt.Sprintf("%d@far", 50+shellsMax+2)},
		{"one shell more", 50, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := harnessAbove(tc.pid, read); got != tc.want {
				t.Errorf("harnessAbove = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestIsShell pins which programs count as a shell, as Linux, macOS and
// Windows name them.
func TestIsShell(t *testing.T) {
	for _, program := range []string{"sh", "bash", "dash", "ash", "zsh", "fish", "ksh", "mksh", "csh", "tcsh", "busybox",
		"rbash", "yash", "nu", "elvish", "xonsh", "cmd", "powershell", "pwsh", "-zsh", "-bash", "nu.exe", "cmd.exe", "powershell.exe", "PWSH.EXE", "bash.exe", "Cmd.Exe"} {
		if !isShell(program) {
			t.Errorf("%q does not count as a shell", program)
		}
	}
	for _, program := range []string{"", "-", ".exe", "claude", "codex", "node", "claude.exe", "Terminal", "tmux: server", "sshd", "fishy", "2.1.357",
		"straza-hook.sh", "bash -c"} {
		if isShell(program) {
			t.Errorf("%q counts as a shell", program)
		}
	}
}

// TestParseProcStat pins what is read from Linux's /proc/<pid>/stat: the
// parent, the start in clock ticks and the program, whatever its name holds,
// and nothing from a text of another shape.
func TestParseProcStat(t *testing.T) {
	const (
		boot = "3f0c1a52-6d3b-4a86-9a53-0c8f8d1f5b11\n"
		tail = " S 812 4711 4711 0 -1 4194560 1200 0 0 0 10 5 0 0 20 0 11 0 8412345 1234567 890 18446744073709551615 1 1 0"
	)
	want := func(program string) processInfo {
		return processInfo{parent: 812, start: "8412345/3f0c1a52-6d3b-4a86-9a53-0c8f8d1f5b11", program: program}
	}
	for _, tc := range []struct {
		name, raw, boot string
		want            processInfo
		ok              bool
	}{
		{"a process", "4711 (claude)" + tail + "\n", boot, want("claude"), true},
		{"a name with a space and parentheses", "4711 (tmux: server (1) S 1 2)" + tail, boot, want("tmux: server (1) S 1 2"), true},
		{"a name with a line break", "4711 (a\nb)" + tail, boot, want("a\nb"), true},
		{"a kernel that hides its boot id", "4711 (claude)" + tail, "", processInfo{parent: 812, start: "8412345/", program: "claude"}, true},
		{"the fields up to the start alone", "4711 (claude) S 812" + strings.Repeat(" 0", 17) + " 8412345", boot, want("claude"), true},
		{"one field short of the start", "4711 (claude) S 812" + strings.Repeat(" 0", 17), boot, processInfo{}, false},
		{"no name", "4711 S 812", boot, processInfo{}, false},
		{"a name that ends before it begins", "4711 )claude(" + tail, boot, processInfo{}, false},
		{"a parent that is no number", "4711 (claude) S x" + strings.Repeat(" 0", 17) + " 8412345", boot, processInfo{}, false},
		{"a start that is no number", "4711 (claude) S 812" + strings.Repeat(" 0", 17) + " -1", boot, processInfo{}, false},
		{"empty", "", boot, processInfo{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := parseProcStat(tc.raw, tc.boot); got != tc.want || ok != tc.ok {
				t.Errorf("parseProcStat = %+v, %v, want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// Environment of a test binary that runs one role of testRole.
const (
	roleEnv    = "STRAZA_TEST_ROLE"
	windowsEnv = "STRAZA_TEST_WINDOWS" // the windows the harness role opens, joined by commas
	shellEnv   = "STRAZA_TEST_SHELL"   // "hook" or "mcp", the child the harness role runs through a shell
	outEnv     = "STRAZA_TEST_OUT"     // the file a role writes its answer to
)

// throughShell is cmd as the child of a shell. The second command keeps the
// shell from turning into the first.
func throughShell(cmd *exec.Cmd) *exec.Cmd {
	sh := exec.Command("/bin/sh", "-c", `"$0" "$@"; exit $?`, cmd.Path, cmd.Args[1]) // #nosec G204 -- the test binary itself
	sh.Env = cmd.Env
	return sh
}

// asRole is this test binary as a child process that runs role.
func asRole(role string, env ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessRole$") // #nosec G204 -- the test binary itself
	cmd.Env = append(append(os.Environ(), roleEnv+"="+role), env...)
	return cmd
}

// TestProcessRole is no test of its own. It is what the test binary runs as a
// child process of the tests below: a process that names its harness and its
// parent, a harness's session start hook, its `straza mcp`, or the harness that starts
// both.
func TestProcessRole(t *testing.T) {
	var err error
	switch role := os.Getenv(roleEnv); role {
	case "":
		t.Skip("runs only as a child of another test")
	case "names":
		err = os.WriteFile(os.Getenv(outEnv), []byte(harnessProcess()+" "+parentProcess()), 0o600)
	case "hook":
		err = RunHook(HookIO{Harness: "claude-code", Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ})
	case "mcp":
		err = RunMCPProxy(context.Background(), "claude-code", "")
	case "harness":
		err = playHarness(strings.Split(os.Getenv(windowsEnv), ","))
	default:
		err = fmt.Errorf("unknown role %q", role)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// playHarness is a harness process: it starts `straza mcp` once and then
// opens windows one after another, as Claude Code does on a clear. Each window
// runs its session start hook and one call of the same bridge.
func playHarness(windows []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	bridge := asRole("mcp")
	if os.Getenv(shellEnv) == "mcp" {
		bridge = throughShell(bridge)
	}
	bridge.Stderr = os.Stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "test"}, nil).Connect(ctx, &mcp.CommandTransport{Command: bridge}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = cs.Close() }()
	for _, window := range windows {
		hook := asRole("hook")
		if os.Getenv(shellEnv) == "hook" {
			hook = throughShell(hook)
		}
		hook.Stdin = strings.NewReader(`{"hook_event_name":"SessionStart","cwd":"/w","session_id":"` + window + `"}`)
		if out, err := hook.CombinedOutput(); err != nil {
			return fmt.Errorf("the hook of %s: %w: %s", window, err, out)
		}
		if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "everything__echo", Arguments: map[string]any{"text": window}}); err != nil {
			return fmt.Errorf("the call in %s: %w", window, err)
		}
	}
	return nil
}

// TestNamesOfAChild pins what a real child process names on this system: this
// process as its harness and its parent when it starts it directly, and behind
// a shell this process as the harness and the shell as the parent.
func TestNamesOfAChild(t *testing.T) {
	self, ok := processReader()(os.Getpid())
	if !ok {
		t.Skip("this system says nothing about a process")
	}
	own := processName(os.Getpid(), self)
	if own == "" || len(own) > localapi.ProcessMax || strings.ContainsAny(own, " \r\n") {
		t.Fatalf("the name %q does not fit a header of at most %d bytes", own, localapi.ProcessMax)
	}
	if self.program == "" || isShell(self.program) {
		t.Fatalf("the system names this program %q", self.program)
	}
	for _, shell := range []bool{false, true} {
		if shell && runtime.GOOS == "windows" {
			continue // no /bin/sh there
		}
		out := filepath.Join(t.TempDir(), "names")
		cmd := asRole("names", outEnv+"="+out)
		if shell {
			cmd = throughShell(cmd)
		}
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the child: %v: %s", err, said)
		}
		raw, err := os.ReadFile(out)
		harness, parent, _ := strings.Cut(string(raw), " ")
		if err != nil || harness != own {
			t.Errorf("behind a shell %v the child names the harness %q and %v, want %q", shell, harness, err, own)
		}
		if parent == "" || (parent != own) != shell {
			t.Errorf("behind a shell %v the child names the parent %q beside its harness %q", shell, parent, own)
		}
	}
}

// TestHookAndBridgeShareTheirHarness runs harness processes, each with one
// real `straza mcp` and a real session start hook for each window it opens, and
// pins what joins them: every request of the bridge and its start name one
// process, its harness, and the hook of each window of that harness names the
// same one, also behind a shell. A bridge behind a shell names that shell,
// which no hook ever names, so it gets no window.
func TestHookAndBridgeShareTheirHarness(t *testing.T) {
	if parentProcess() == "" {
		t.Skip("this system says nothing about a process")
	}
	g := newFakeGateway(t)
	svc := proxyService(t, g)
	seen := map[string]bool{}
	for _, tc := range []struct {
		name, shell string
		windows     []string
		joined      bool
	}{
		{"a harness that opens two windows", "", []string{"w1", "w2"}, true},
		{"a harness that runs its hooks through a shell", "hook", []string{"w3"}, true},
		{"a bridge that a shell started", "mcp", []string{"w4"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.shell != "" && runtime.GOOS == "windows" {
				t.Skip("no /bin/sh on Windows")
			}
			svc.mu.Lock()
			svc.starts, svc.proxied = nil, nil
			svc.mu.Unlock()
			cmd := asRole("harness", windowsEnv+"="+strings.Join(tc.windows, ","), shellEnv+"="+tc.shell)
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Run(); err != nil {
				t.Fatalf("the harness: %v: %s", err, out.String())
			}
			svc.mu.Lock()
			sent := append([]http.Header(nil), svc.proxied...)
			svc.mu.Unlock()
			bridge := ""
			for _, h := range sent {
				if got := h.Values(localapi.HeaderHarnessProcess); len(got) != 1 || got[0] == "" || bridge != "" && got[0] != bridge {
					t.Fatalf("a request of the bridge names %q after %q, want one process on every request", got, bridge)
				}
				bridge = h.Get(localapi.HeaderHarnessProcess)
				// What a start or a call sends has a body.
				if h.Get(localapi.HeaderHarnessSession) != "" || h.Get("Content-Type") != "" && h.Get(localapi.HeaderPeriodic) != "" {
					t.Errorf("a request of the bridge names a window, or says that no call asked for it: %v", h)
				}
			}
			own := fmt.Sprintf("%d@", cmd.Process.Pid)
			var windows []string
			for _, s := range svc.started() {
				if s.Harness.Session == "" {
					if s.Process != bridge {
						t.Errorf("the bridge's start names %q and its requests %q", s.Process, bridge)
					}
					continue
				}
				windows = append(windows, s.Harness.Session)
				if !strings.HasPrefix(s.Process, own) || (s.Process == bridge) != tc.joined {
					t.Errorf("the hook of %s names %q beside the bridge's %q, want its harness %s, joined %v", s.Harness.Session, s.Process, bridge, own, tc.joined)
				}
			}
			if !slices.Equal(windows, tc.windows) {
				t.Errorf("the harness started %q, want %q", windows, tc.windows)
			}
			if seen[bridge] {
				t.Errorf("two harnesses are named %q", bridge)
			}
			seen[bridge] = true
		})
	}
}

// TestRenewedRefusalOfANewGatewaySession pins what the agent reads when the
// gateway session died and the gateway refuses the new one with its 401
// session state expired: the bridge's sentence where the service marked that
// it renewed the session, and the gateway's own where it did not.
func TestRenewedRefusalOfANewGatewaySession(t *testing.T) {
	expired := gatewayRefusal(http.StatusUnauthorized, SessionStateExpired, false)
	for _, tc := range []struct {
		name   string
		answer scriptedAnswer
		want   string
	}{
		{"after a renewal", afterRenewal(expired), stillRefused},
		{"with no renewal", expired, SessionStateExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t)
			svc := proxyService(t, g)
			ctx, p, harness := buildProxy(t, g, svc.store(t))
			_ = p.session().Close()
			svc.mu.Lock()
			svc.mcp = http.HandlerFunc(tc.answer)
			svc.mu.Unlock()
			_, err := echoCall(ctx, harness, "hi")
			if err == nil || !strings.HasSuffix(err.Error(), tc.want) {
				t.Errorf("the agent reads %v, want %q", err, tc.want)
			}
		})
	}
}
