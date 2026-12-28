package agentguard

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// sendDirs is a project folder beside a folder of secrets, for the tests of
// what may leave it. named is the project as the harness names it.
type sendDirs struct{ base, project, named string }

func newSendDirs(t *testing.T) sendDirs {
	t.Helper()
	base := t.TempDir()
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	d := sendDirs{base: real, project: filepath.Join(real, "Project"), named: filepath.Join(base, "Project")}
	write(t, filepath.Join(d.project, "app.aab"), "bundle")
	write(t, filepath.Join(d.project, "sub", "Deep.txt"), "deep")
	write(t, filepath.Join(d.project, ".env"), "in the project")
	write(t, filepath.Join(d.base, "outside", "key.pem"), "not-a-real-secret")
	write(t, filepath.Join(d.base, "Project-2", "key.pem"), "not-a-real-secret")
	return d
}

// folderOf is openSendFolder for a test, which closes the folder at its end.
func folderOf(t *testing.T, dir, named string) *sendFolder {
	t.Helper()
	f := openSendFolder(dir, named)
	if f.root != nil {
		t.Cleanup(func() { _ = f.root.Close() })
	}
	return f
}

// opened opens path in the project of d and returns the true path and the
// text of the file.
func (d sendDirs) opened(t *testing.T, path string) (*openFile, string, error) {
	t.Helper()
	folder := folderOf(t, d.project, d.named)
	at, err := folder.here()
	if err != nil {
		t.Fatal(err)
	}
	f, err := folder.open(path, at)
	if err != nil {
		return nil, "", err
	}
	t.Cleanup(func() { _ = f.f.Close() })
	raw, err := io.ReadAll(f.bytes())
	if err != nil {
		t.Fatal(err)
	}
	return f, string(raw), nil
}

// TestSendFolderOpens pins which path of an agent names a file that can be
// sent: a plain file that lies in the folder after every link, under a name
// that fits. What lies outside is refused, by whichever way it is named.
func TestSendFolderOpens(t *testing.T) {
	d := newSendDirs(t)
	in := func(parts ...string) string { return filepath.Join(append([]string{d.project}, parts...)...) }
	out := func(parts ...string) string { return filepath.Join(append([]string{d.base}, parts...)...) }
	for link, target := range map[string]string{
		"to-app": "app.aab", "to-app-absolute": in("app.aab"), "to-sub": "sub", "to-link": "to-app",
		"to-key": out("outside", "key.pem"), "to-outside": out("outside"), "to-key-relative": filepath.Join("..", "outside", "key.pem"),
		"to-itself": "to-itself", "to-nothing": "nothing",
	} {
		symlink(t, target, in(link))
	}
	symlink(t, d.project, out("alias"))
	long := strings.Repeat("ž", 128) // 256 bytes and fewer characters than a file system allows
	write(t, in(strings.Repeat("a", 251)+".txt"), "long")
	for _, tc := range []struct {
		name, path string
		want       string // the true path below the project
		err        error
	}{
		{"a relative path", "app.aab", "app.aab", nil},
		{"a path below a folder", filepath.Join("sub", "Deep.txt"), filepath.Join("sub", "Deep.txt"), nil},
		{"an absolute path", in("app.aab"), "app.aab", nil},
		{"the folder as the harness names it", filepath.Join(d.named, "app.aab"), "app.aab", nil},
		{"the folder behind a link from outside", out("alias", "app.aab"), "app.aab", nil},
		{"dots that stay inside", filepath.Join("sub") + "/../app.aab", "app.aab", nil},
		{"dots that leave and come back", "../Project/app.aab", "app.aab", nil},
		{"a link inside", "to-app", "app.aab", nil},
		{"an absolute link inside", "to-app-absolute", "app.aab", nil},
		{"a link to a link", "to-link", "app.aab", nil},
		{"a file below a linked folder", "to-sub/Deep.txt", filepath.Join("sub", "Deep.txt"), nil},
		{"a name of 255 bytes", strings.Repeat("a", 251) + ".txt", strings.Repeat("a", 251) + ".txt", nil},

		{"an absolute path outside", out("outside", "key.pem"), "", errOutside},
		{"dots that leave", "../outside/key.pem", "", errOutside},
		{"dots that leave from below", "sub/../../outside/key.pem", "", errOutside},
		{"a folder whose name begins like the project's", out("Project-2", "key.pem"), "", errOutside},
		{"a link that leaves", "to-key", "", errOutside},
		{"a relative link that leaves", "to-key-relative", "", errOutside},
		{"a file below a link that leaves", "to-outside/key.pem", "", errOutside},
		{"a path outside that names nothing", out("outside", "nothing"), "", errOutside},
		{"the folder above", "..", "", errOutside},

		{"the folder itself", ".", "", errNotPlain},
		{"the folder itself by its path", d.named, "", errNotPlain},
		{"a folder", "sub", "", errNotPlain},
		{"a path that names nothing", "nothing.txt", "", errNoFile},
		{"a path in a folder that is not there", "nowhere/nothing.txt", "", errNoFile},
		{"a link to nothing", "to-nothing", "", errNoFile},
		{"a link to itself", "to-itself", "", errNoFile},
		{"a file taken for a folder", "app.aab/x", "", errNoFile},
		{"a name that no file system takes", strings.Repeat("n", 5000), "", errNoFile},
		{"a NUL character", "app.aab\x00.png", "", errNoFile},
		{"bytes that are no text", "app\xff.aab", "", errNoFile},
		{"a home folder", "~/key.pem", "", errNoFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, err := d.opened(t, tc.path)
			if !errors.Is(err, tc.err) || (err == nil) != (tc.err == nil) {
				t.Fatalf("open(%q) = %v, want %v", tc.path, err, tc.err)
			}
			if err != nil {
				return
			}
			if f.paths[0] != in(tc.want) || f.name != filepath.Base(tc.want) {
				t.Errorf("open(%q) took %q with the name %q, want %q", tc.path, f.paths[0], f.name, in(tc.want))
			}
		})
	}
	if runtime.GOOS == "windows" {
		return // Windows has no such names
	}
	for _, tc := range []struct{ name, file string }{
		{"a quote", `a"b.txt`}, {"a line feed", "a\nb.txt"}, {"a carriage return", "a\rb.txt"}, {"a tab", "a\tb.txt"},
		{"a backslash", `a\b.txt`}, {"256 bytes", long},
	} {
		if err := os.WriteFile(in(tc.file), []byte("x"), 0o600); err != nil {
			t.Logf("%s: this file system has no such name: %v", tc.name, err)
			continue
		}
		symlink(t, tc.file, in("plain-name"))
		for _, path := range []string{tc.file, "plain-name"} {
			if _, _, err := d.opened(t, path); !errors.Is(err, errName) {
				t.Errorf("a file whose name holds %s, opened as %q: %v, want it refused", tc.name, path, err)
			}
		}
		_ = os.Remove(in("plain-name"))
	}
}

// TestSendFolderNames pins the names under which this machine's policy is
// asked about a file. One is always the true path with the spelling on the
// disk, so no link and, where the file system ignores the case of a name, no
// other case hides a file from its rule.
func TestSendFolderNames(t *testing.T) {
	d := newSendDirs(t)
	symlink(t, ".env", filepath.Join(d.project, "settings"))
	for _, tc := range []struct {
		name, path string
		want       []string
	}{
		{"a plain path", "app.aab", []string{"app.aab"}},
		{"a link", "settings", []string{".env", "settings"}},
		{"another case", ".ENV", []string{".env", ".ENV"}},
	} {
		if _, err := os.Stat(filepath.Join(d.project, tc.path)); err != nil {
			t.Logf("%s: this file system tells the case of a name apart", tc.name)
			continue
		}
		f, _, err := d.opened(t, tc.path)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := []string{filepath.Join(d.project, tc.want[0])}
		for _, name := range tc.want {
			if p := filepath.Join(d.named, name); !slices.Contains(want, p) {
				want = append(want, p)
			}
		}
		if !slices.Equal(f.paths, want) {
			t.Errorf("%s: the policy is asked about %q, want %q", tc.name, f.paths, want)
		}
	}
}

// TestSendFolderSwap pins what is read when somebody changes the folder
// between the check of a path and the open: never a file outside, and never
// a file under a name that is not its own.
func TestSendFolderSwap(t *testing.T) {
	d := newSendDirs(t)
	folder := folderOf(t, d.project, d.named)
	at, err := folder.here()
	if err != nil {
		t.Fatal(err)
	}
	app, key := filepath.Join(d.project, "app.aab"), filepath.Join(d.base, "outside", "key.pem")

	t.Run("a link that leaves takes the place of the file", func(t *testing.T) {
		if err := os.Remove(app); err != nil {
			t.Fatal(err)
		}
		symlink(t, key, app)
		if f, err := folder.take("app.aab", app, at); err == nil {
			t.Fatalf("the bridge took %q", f.paths)
		}
		_ = os.Remove(app)
	})
	t.Run("a link inside takes its place", func(t *testing.T) {
		symlink(t, ".env", app)
		f, err := folder.take("app.aab", app, at)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.f.Close() }()
		if want := filepath.Join(d.project, ".env"); f.paths[0] != want || f.name != ".env" {
			t.Errorf("the policy would be asked about %q and strazad told %q, want the file that is read, %q", f.paths, f.name, want)
		}
		_ = os.Remove(app)
	})
	if runtime.GOOS == "windows" {
		return // an open file keeps its name there
	}
	t.Run("the open file is replaced by another one", func(t *testing.T) {
		write(t, app, "bundle")
		h, err := os.Open(app)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Close() }()
		if err := os.Remove(app); err != nil {
			t.Fatal(err)
		}
		write(t, app, "another")
		if _, err := folder.hold(h, app, at); !errors.Is(err, errChanged) {
			t.Errorf("hold = %v, want a file that changed", err)
		}
		_ = os.Remove(app)
		if _, err := folder.hold(h, app, at); !errors.Is(err, errChanged) {
			t.Errorf("hold of a removed file = %v, want a file that changed", err)
		}
	})
	t.Run("the open file is moved out of the folder", func(t *testing.T) {
		write(t, app, "bundle")
		h, err := os.Open(app)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Close() }()
		if err := os.Rename(app, filepath.Join(d.base, "moved")); err != nil {
			t.Fatal(err)
		}
		if _, err := folder.hold(h, app, at); !errors.Is(err, errOutside) && !errors.Is(err, errChanged) {
			t.Errorf("hold = %v, want it refused", err)
		}
	})
	t.Run("another folder takes the folder's name", func(t *testing.T) {
		if err := os.Rename(d.project, d.project+"-old"); err != nil {
			t.Fatal(err)
		}
		symlink(t, filepath.Join(d.base, "outside"), d.project)
		at, err := folder.here()
		if err != nil {
			t.Fatal(err)
		}
		if f, err := folder.open("key.pem", at); err == nil {
			t.Errorf("the bridge took %q", f.paths)
		}
	})
}

// TestSendFolderRefused pins the folders that no file is sent from: the home
// folder and each one above it by any name, a root, and one that is not known.
// The home folder counts as the environment names it and as the system does.
func TestSendFolderRefused(t *testing.T) {
	d := newSendDirs(t)
	home := filepath.Join(d.base, "people", "kim")
	write(t, filepath.Join(home, "work", "a.txt"), "x")
	symlink(t, home, filepath.Join(d.base, "home-link"))
	symlink(t, filepath.Join(d.base, "people"), filepath.Join(d.base, "people-link"))
	setHome := func(t *testing.T, dir string) {
		t.Setenv("HOME", dir)
		t.Setenv("USERPROFILE", dir)
	}
	root := filepath.VolumeName(d.base) + string(filepath.Separator)
	for _, tc := range []struct {
		name, home, folder string
		want               error
	}{
		{"the home folder", home, home, errFolderHome},
		{"the home folder behind a link", home, filepath.Join(d.base, "home-link"), errFolderHome},
		{"the home folder, which the environment names by a link", filepath.Join(d.base, "home-link"), home, errFolderHome},
		{"the folder above", home, filepath.Join(d.base, "people"), errFolderHome},
		{"the folder above, and an environment that names the home folder by a link", filepath.Join(d.base, "home-link"), filepath.Join(d.base, "people"), errFolderHome},
		{"the folder above behind a link", home, filepath.Join(d.base, "people-link"), errFolderHome},
		{"two folders above", home, d.base, errFolderHome},
		{"the root", home, root, errFolderRoot},
		{"the root, and a home folder that is not there", filepath.Join(d.base, "nobody"), root, errFolderRoot},
		{"a folder below", home, filepath.Join(home, "work"), nil},
		{"a folder beside", home, d.project, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setHome(t, tc.home)
			if _, err := folderOf(t, tc.folder, tc.folder).here(); !errors.Is(err, tc.want) {
				t.Errorf("here() = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("the home folder of the system, whatever the environment says", func(t *testing.T) {
		own, err := os.UserHomeDir()
		if err != nil {
			t.Skip("this account has no home folder")
		}
		setHome(t, d.project)
		if _, err := folderOf(t, own, own).here(); !errors.Is(err, errFolderHome) {
			t.Errorf("here() = %v for the person's own home folder", err)
		}
	})
	for name, folder := range map[string]*sendFolder{
		"none": nil, "a folder that is not there": folderOf(t, filepath.Join(d.base, "gone"), filepath.Join(d.base, "gone")),
		"a folder without a name": folderOf(t, d.project, ""),
	} {
		if _, err := folder.here(); !errors.Is(err, errFolderUnknown) {
			t.Errorf("%s: here() = %v, want a folder that is not known", name, err)
		}
	}
}
