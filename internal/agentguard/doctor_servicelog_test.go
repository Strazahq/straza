package agentguard

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestServiceLogCheck pins the doctor's row for the folder launchd writes
// the service's log into on macOS: a FAIL with the way out when the folder
// is missing, is a file or a link, or belongs to another account, an ok row
// when it is fine, and no row off macOS or on a Mac without a system
// installation. The sentences are the ones for /opt/straza/log and
// _straza-service, with the test's folder and account put in their place.
func TestServiceLogCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no user ID on a folder, and the check runs only on macOS")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	other := "root"
	if os.Geteuid() == 0 {
		other = "nobody"
	}
	const (
		missing = "the folder /opt/straza/log is missing, so macOS cannot start the Straza background service. A macOS upgrade can remove it"
		notOurs = "/opt/straza/log is not a folder owned by _straza-service, so macOS cannot start the Straza background service"
		hint    = "run `sudo mkdir -p -m 0755 /opt/straza/log`, then `sudo chown _straza-service:_straza-service /opt/straza/log`, " +
			"then `sudo launchctl kickstart -k system/ai.straza.service`, or install the Straza package again"
		fine = "/opt/straza/log is a folder owned by _straza-service"
	)
	tests := []struct {
		name       string
		goos       string
		present    bool
		account    string
		lay        func(t *testing.T, dir string)
		wantNil    bool
		wantStatus string
		wantDetail string
		wantHint   string
	}{
		{name: "the folder is missing", goos: "darwin", present: true, account: me.Username,
			wantStatus: checkFail, wantDetail: missing, wantHint: hint},
		{name: "a file is in its place", goos: "darwin", present: true, account: me.Username,
			lay: func(t *testing.T, dir string) {
				if err := os.WriteFile(dir, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: checkFail, wantDetail: notOurs, wantHint: "move /opt/straza/log aside, then " + hint},
		{name: "a link to a folder of the account is in its place", goos: "darwin", present: true, account: me.Username,
			lay: func(t *testing.T, dir string) {
				target := filepath.Join(filepath.Dir(dir), "elsewhere")
				layFolder(t, target)
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: checkFail, wantDetail: notOurs, wantHint: "move /opt/straza/log aside, then " + hint},
		{name: "the folder belongs to another account", goos: "darwin", present: true, account: other,
			lay: layFolder, wantStatus: checkFail, wantDetail: notOurs, wantHint: hint},
		{name: "the service's account does not exist", goos: "darwin", present: true, account: "_straza-no-such-account",
			lay: layFolder, wantStatus: checkFail, wantDetail: notOurs, wantHint: hint},
		{name: "the folder is fine", goos: "darwin", present: true, account: me.Username,
			lay: layFolder, wantStatus: checkOK, wantDetail: fine},
		{name: "not macOS", goos: "linux", present: true, account: me.Username, wantNil: true},
		{name: "no system installation", goos: "darwin", account: me.Username, wantNil: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setOSName(t, tt.goos)
			setTrust(t, tt.present, false)
			dir := filepath.Join(t.TempDir(), "log")
			if tt.lay != nil {
				tt.lay(t, dir)
			}
			got := serviceLogCheck(dir, tt.account)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("serviceLogCheck = %+v, want no row", got)
				}
				return
			}
			in := strings.NewReplacer("/opt/straza/log", dir, "_straza-service", tt.account)
			want := Check{"service-log", tt.wantStatus, in.Replace(tt.wantDetail), in.Replace(tt.wantHint)}
			if got == nil || *got != want {
				t.Fatalf("serviceLogCheck = %+v, want %+v", got, want)
			}
		})
	}
}

// TestLocalChecksLookAtTheServiceLog pins that localChecks runs the
// service-log check on a Mac with a system installation, for the folder
// and account the Straza package for macOS uses, with no service. The Mac
// that runs the test decides whether the row passes, so only the folder
// it names is compared.
func TestLocalChecksLookAtTheServiceLog(t *testing.T) {
	noService(t)
	setOSName(t, "darwin")
	setTrust(t, true, false)
	store, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	c, ok := checksByName(localChecks(store, nil))["service-log"]
	if !ok || !strings.Contains(c.Detail, "/opt/straza/log") {
		t.Fatalf("service-log row = %+v (present %v), want one that names /opt/straza/log", c, ok)
	}
}

// layFolder makes the folder dir with its parents.
func layFolder(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}
