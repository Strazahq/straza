package store

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// holdInChild starts this test binary as a second process that takes the
// lock of the database at path and keeps it until it is killed, and
// answers once the child holds it. The child is killed when the test ends.
func holdInChild(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDatabaseLockChild$", "-test.count=1") // #nosec G204 -- the test binary itself
	cmd.Env = append(os.Environ(), "STRAZA_TEST_LOCK_CHILD="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(stdout).ReadString('\n')
		line <- s
		_, _ = io.Copy(io.Discard, stdout)
	}()
	select {
	case s := <-line:
		if s != "locked\n" {
			t.Fatalf("the child answered %q, want it to hold the lock", s)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the child did not take the lock within 30 seconds")
	}
	return cmd
}

// TestDatabaseLockChild is the child of holdInChild. It takes the lock of
// the database STRAZA_TEST_LOCK_CHILD names, says so on stdout and keeps it
// until its stdin closes or it is killed.
func TestDatabaseLockChild(t *testing.T) {
	path := os.Getenv("STRAZA_TEST_LOCK_CHILD")
	if path == "" {
		t.Skip("runs only as the child of holdInChild")
	}
	_, release, err := LockDatabase(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := os.Stdout.WriteString("locked\n"); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// hold takes the lock of the database at path for the rest of the test.
func hold(t *testing.T, path string) {
	t.Helper()
	_, release, err := LockDatabase(path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// lockFileWithMode makes the lock file of the database at path, as serve
// would, frees it and gives it mode, as another user's file looks to this
// one. The mode goes back to 0644 when the test ends, so the file can be
// removed on every system.
func lockFileWithMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	resolved, release, err := LockDatabase(path, true)
	if err != nil {
		t.Fatal(err)
	}
	release()
	lock := resolved + DatabaseLockSuffix
	if err := os.Chmod(lock, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lock, 0o644) })
}

// symlink makes name a symbolic link to target, which need not exist.
func symlink(t *testing.T, target, name string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link on Windows needs a privilege the test does not assume")
	}
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// TestLockDatabase pins the lock that keeps one strazad on a SQLite
// database: its file is the database's real path with DatabaseLockSuffix added, so
// every spelling of one database meets at one lock, through links to the
// file, linked folders and links to a file not made yet, and two databases
// in one folder take two. A second lock is refused while the first is held,
// in the same process and in another, and the database is free again once
// the holder releases it or its process dies, so no stale lock is left. A
// folder the operating system refuses for another reason answers that
// reason and not the refusal of a holder. A new lock file is 0644, and one
// this user may only read is still taken, so a file that root made for
// strazad migrate does not keep the service user out. A lock without
// making folders, as migrate takes it, makes the lock file and no folder,
// so a second migrate and a serve are both refused while it runs.
func TestLockDatabase(t *testing.T) {
	cases := []struct {
		name string
		// prepare readies the folder dir and answers the path to lock.
		prepare func(t *testing.T, dir string) string
		// noFolder locks as migrate does, without making a missing folder.
		noFolder bool
		wantReal func(resolved string) string
		wantHeld bool
		wantErr  bool
		// wantNoFolder says the folder of the path is still missing after
		// the refusal.
		wantNoFolder bool
		// wantMode is the lock file's mode afterwards, 0644 when zero.
		wantMode os.FileMode
	}{
		{
			name:     "a database whose lock file was never made, without making folders",
			prepare:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "straza.db") },
			noFolder: true,
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
		},
		{
			name:         "a database in a folder not made yet, without making folders",
			prepare:      func(_ *testing.T, dir string) string { return filepath.Join(dir, "new", "data", "straza.db") },
			noFolder:     true,
			wantErr:      true,
			wantNoFolder: true,
		},
		{
			name: "a held database, without making folders",
			prepare: func(t *testing.T, dir string) string {
				hold(t, filepath.Join(dir, "straza.db"))
				return filepath.Join(dir, "straza.db")
			},
			noFolder: true,
			wantHeld: true,
		},
		{
			name: "a lock file no one holds, without making folders",
			prepare: func(t *testing.T, dir string) string {
				_, release, err := LockDatabase(filepath.Join(dir, "straza.db"), true)
				if err != nil {
					t.Fatal(err)
				}
				release()
				return filepath.Join(dir, "straza.db")
			},
			noFolder: true,
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
		},
		{
			name: "a folder where the lock file should be, without making folders",
			prepare: func(t *testing.T, dir string) string {
				if err := os.Mkdir(filepath.Join(dir, "straza.db"+DatabaseLockSuffix), 0o700); err != nil {
					t.Fatal(err)
				}
				return filepath.Join(dir, "straza.db")
			},
			noFolder: true,
			wantErr:  true,
		},
		{
			name: "a lock file this user may only read",
			prepare: func(t *testing.T, dir string) string {
				lockFileWithMode(t, filepath.Join(dir, "straza.db"), 0o444)
				return filepath.Join(dir, "straza.db")
			},
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
			wantMode: 0o444,
		},
		{
			name: "a lock file this user may only read, without making folders",
			prepare: func(t *testing.T, dir string) string {
				lockFileWithMode(t, filepath.Join(dir, "straza.db"), 0o444)
				return filepath.Join(dir, "straza.db")
			},
			noFolder: true,
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
			wantMode: 0o444,
		},
		{
			name: "a lock file this user may not read",
			prepare: func(t *testing.T, dir string) string {
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("the owner's mode bits bind only a user other than root on Unix")
				}
				lockFileWithMode(t, filepath.Join(dir, "straza.db"), 0)
				return filepath.Join(dir, "straza.db")
			},
			wantErr: true,
		},
		{
			name:     "a database no one holds",
			prepare:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "straza.db") },
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
		},
		{
			name:     "a database in a folder not made yet",
			prepare:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "new", "data", "straza.db") },
			wantReal: func(resolved string) string { return filepath.Join(resolved, "new", "data", "straza.db") },
		},
		{
			name: "a second database in the folder of a held one",
			prepare: func(t *testing.T, dir string) string {
				hold(t, filepath.Join(dir, "straza.db"))
				return filepath.Join(dir, "other.db")
			},
			wantReal: func(resolved string) string { return filepath.Join(resolved, "other.db") },
		},
		{
			name: "a database this process holds already",
			prepare: func(t *testing.T, dir string) string {
				hold(t, filepath.Join(dir, "straza.db"))
				return filepath.Join(dir, "straza.db")
			},
			wantHeld: true,
		},
		{
			name: "a database this process held and released",
			prepare: func(t *testing.T, dir string) string {
				_, release, err := LockDatabase(filepath.Join(dir, "straza.db"), true)
				if err != nil {
					t.Fatal(err)
				}
				release()
				return filepath.Join(dir, "straza.db")
			},
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
		},
		{
			name: "a database another process holds",
			prepare: func(t *testing.T, dir string) string {
				holdInChild(t, filepath.Join(dir, "straza.db"))
				return filepath.Join(dir, "straza.db")
			},
			wantHeld: true,
		},
		{
			name: "a database whose holder was killed",
			prepare: func(t *testing.T, dir string) string {
				child := holdInChild(t, filepath.Join(dir, "straza.db"))
				if err := child.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = child.Wait()
				return filepath.Join(dir, "straza.db")
			},
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
		},
		{
			name: "a held database under another spelling",
			prepare: func(t *testing.T, dir string) string {
				hold(t, filepath.Join(dir, "straza.db"))
				return dir + string(filepath.Separator) + "." + string(filepath.Separator) + "straza.db"
			},
			wantHeld: true,
		},
		{
			name: "a link from another folder to a held database",
			prepare: func(t *testing.T, dir string) string {
				if err := os.WriteFile(filepath.Join(dir, "straza.db"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				hold(t, filepath.Join(dir, "straza.db"))
				other := t.TempDir()
				symlink(t, filepath.Join(dir, "straza.db"), filepath.Join(other, "straza.db"))
				return filepath.Join(other, "straza.db")
			},
			wantHeld: true,
		},
		{
			name: "a held database through a linked folder",
			prepare: func(t *testing.T, dir string) string {
				hold(t, filepath.Join(dir, "straza.db"))
				other := t.TempDir()
				symlink(t, dir, filepath.Join(other, "linked"))
				return filepath.Join(other, "linked", "straza.db")
			},
			wantHeld: true,
		},
		{
			name: "a link to a held database not made yet",
			prepare: func(t *testing.T, dir string) string {
				hold(t, filepath.Join(dir, "straza.db"))
				other := t.TempDir()
				target, err := filepath.Rel(other, filepath.Join(dir, "straza.db"))
				if err != nil {
					t.Fatal(err)
				}
				symlink(t, target, filepath.Join(other, "straza.db"))
				return filepath.Join(other, "straza.db")
			},
			wantHeld: true,
		},
		{
			name: "a link to a database not made yet",
			prepare: func(t *testing.T, dir string) string {
				other := t.TempDir()
				symlink(t, filepath.Join(dir, "straza.db"), filepath.Join(other, "straza.db"))
				return filepath.Join(other, "straza.db")
			},
			wantReal: func(resolved string) string { return filepath.Join(resolved, "straza.db") },
		},
		{
			name: "a file where the folder should be",
			prepare: func(t *testing.T, dir string) string {
				if err := os.WriteFile(filepath.Join(dir, "data"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return filepath.Join(dir, "data", "straza.db")
			},
			wantErr: true,
		},
		{
			name: "a folder where the lock file should be",
			prepare: func(t *testing.T, dir string) string {
				if err := os.Mkdir(filepath.Join(dir, "straza.db"+DatabaseLockSuffix), 0o700); err != nil {
					t.Fatal(err)
				}
				return filepath.Join(dir, "straza.db")
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "db")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			realDir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			path := tc.prepare(t, dir)
			resolved, release, err := LockDatabase(path, !tc.noFolder)
			switch {
			case tc.wantHeld:
				if !errors.Is(err, ErrDatabaseLocked) {
					t.Fatalf("LockDatabase = %v, want ErrDatabaseLocked", err)
				}
				if want := filepath.Join(realDir, "straza.db"); resolved != want {
					t.Errorf("the database's resolved path is %s, want %s", resolved, want)
				}
				return
			case tc.wantErr:
				if err == nil || errors.Is(err, ErrDatabaseLocked) {
					t.Fatalf("LockDatabase = %v, want the operating system's reason", err)
				}
				if _, statErr := os.Stat(filepath.Dir(path)); tc.wantNoFolder && !os.IsNotExist(statErr) {
					t.Errorf("a lock without making folders made %s: %v", filepath.Dir(path), statErr)
				}
				return
			case err != nil:
				t.Fatalf("LockDatabase = %v, want the lock", err)
			}
			if tc.wantReal != nil && resolved != tc.wantReal(realDir) {
				t.Errorf("the database's resolved path is %s, want %s", resolved, tc.wantReal(realDir))
			}
			fi, err := os.Stat(resolved + DatabaseLockSuffix)
			if err != nil {
				t.Fatalf("the lock file: %v", err)
			}
			wantMode := tc.wantMode
			if wantMode == 0 {
				wantMode = 0o644
			}
			if runtime.GOOS != "windows" && fi.Mode().Perm() != wantMode {
				t.Errorf("the lock file has mode %v, want %v", fi.Mode().Perm(), wantMode)
			}
			// A second migrate, which makes no folder, and a serve, which may.
			for _, makeFolder := range []bool{false, true} {
				if _, _, err := LockDatabase(path, makeFolder); !errors.Is(err, ErrDatabaseLocked) {
					t.Errorf("a second lock (makeFolder %v) while the first is held = %v, want ErrDatabaseLocked", makeFolder, err)
				}
			}
			release()
			_, again, err := LockDatabase(path, true)
			if err != nil {
				t.Fatalf("a lock after the release = %v, want the lock", err)
			}
			again()
		})
	}
}
