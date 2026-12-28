package agentguard

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestWindowsPaths pins how the bridge reads the paths of Windows, on every
// system, because these functions are text alone.
func TestWindowsPaths(t *testing.T) {
	for _, tc := range []struct {
		name, final, want string
		ok                bool
	}{
		{"a drive", `\\?\C:\proj\app.aab`, `C:\proj\app.aab`, true},
		{"a file share", `\\?\UNC\files\team\app.aab`, `\\files\team\app.aab`, true},
		{"a volume without a letter", `\\?\Volume{0f1e}\app.aab`, `Volume{0f1e}\app.aab`, false},
		{"a drive and no path", `\\?\C:`, `C:`, false},
		{"no prefix", `C:\proj\app.aab`, `C:\proj\app.aab`, false},
		{"nothing", ``, ``, false},
	} {
		if got, ok := dosPath(tc.final); got != tc.want || ok != tc.ok {
			t.Errorf("%s: dosPath(%q) = %q, %v, want %q, %v", tc.name, tc.final, got, ok, tc.want, tc.ok)
		}
	}
	folders := []string{`Z:\proj`, `\\files\team\proj`}
	for _, tc := range []struct {
		name, path string
		outside    bool
		stream     bool
	}{
		{"the folder's drive", `Z:\proj\a.png`, false, false},
		{"the drive in lower case", `z:\proj\a.png`, false, false},
		{"the share of the drive", `\\FILES\Team\proj\a.png`, false, false},
		{"the share with slashes", `//files/team/proj/a.png`, false, false},
		{"another drive", `C:\proj\a.png`, true, false},
		{"another share of the server", `\\files\press\a.png`, true, false},
		{"another server", `\\evil\team\proj\a.png`, true, false},
		{"a device path", `\\.\Z:\proj\a.png`, true, false},
		{"a long path", `\\?\Z:\proj\a.png`, true, false},
		{"a hidden stream", `Z:\proj\a.png:key`, false, true},
		{"the default stream", `Z:\proj\.env::$DATA`, false, true},
		{"a stream of a folder", `Z:\proj:x\a.png`, false, true},
	} {
		if got := windowsOutside(tc.path, folders...); got != tc.outside {
			t.Errorf("%s: windowsOutside(%q) = %v, want %v", tc.name, tc.path, got, tc.outside)
		}
		if got := windowsStream(tc.path); got != tc.stream {
			t.Errorf("%s: windowsStream(%q) = %v, want %v", tc.name, tc.path, got, tc.stream)
		}
	}
}

// TestOpenedPath pins that the system names an open file by its true place
// behind a link, whichever goroutine asks.
func TestOpenedPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "a", "plain.txt"), "x")
	link := filepath.Join(dir, "link")
	symlink(t, filepath.Join("a", "plain.txt"), link)
	f, err := os.Open(link)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	want := filepath.Join(dir, "a", "plain.txt")
	if got, err := openedPath(f); err != nil || got != want {
		t.Errorf("openedPath = %q, %v, want the file behind the link", got, err)
	}
	// Each goroutine begins with a small stack, which moves as it grows, and
	// the answer must land in a buffer that does not move with it.
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if got, err := openedPath(f); err != nil || got != want {
				t.Errorf("openedPath on a new goroutine = %q, %v, want %q", got, err, want)
			}
		})
	}
	wg.Wait()
}

// write puts text into a new file at path and makes its folders.
func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// symlink makes link point to target, and skips the test where the account
// may not make links, as on a Windows without developer mode.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this account cannot make links: %v", err)
	}
}
