package eventstest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRemove pins how the folder of a stopped server goes: at once when
// nothing writes into it, after the last write when a writer goes on past
// the stop, and with an error that names the folder when it cannot be
// removed within the bound.
func TestRemove(t *testing.T) {
	rows := []struct {
		name    string
		late    time.Duration // how long files still land in the folder
		locked  bool          // the folder's files cannot be removed
		missing bool          // the folder is gone already
		bound   time.Duration
		fails   bool
	}{
		{name: "a folder nothing writes into", bound: time.Minute},
		{name: "a folder files still land in", late: 300 * time.Millisecond, bound: time.Minute},
		{name: "a folder that is gone already", missing: true, bound: time.Minute},
		{name: "a folder whose files stay", locked: true, bound: 50 * time.Millisecond, fails: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.locked && os.Geteuid() == 0 {
				t.Skip("root removes a file from a folder it may not write to")
			}
			dir := filepath.Join(t.TempDir(), "nats")
			consumer := filepath.Join(dir, "jetstream", "obs")
			if !row.missing {
				if err := os.MkdirAll(consumer, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(consumer, "o.dat"), []byte("state"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.locked {
				if err := os.Chmod(consumer, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(consumer, 0o700) })
			}
			// The writers put their files down as nats-server does, and like
			// it they make no folder, so they fail once the folder is gone.
			writers := make(chan struct{}, 4)
			for w := range cap(writers) {
				go func() {
					defer func() { writers <- struct{}{} }()
					for i, end := 0, time.Now().Add(row.late); time.Now().Before(end); i++ {
						_ = os.WriteFile(filepath.Join(consumer, strconv.Itoa(w)+"-"+strconv.Itoa(i)), []byte("state"), 0o600)
					}
				}()
			}
			err := remove(dir, row.bound)
			for range cap(writers) {
				<-writers
			}
			if row.fails {
				if err == nil || !strings.Contains(err.Error(), dir) {
					t.Fatalf("remove = %v, want an error that names %s", err, dir)
				}
				return
			}
			if err != nil {
				t.Fatalf("remove: %v", err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the folder is still there after its removal: %v", err)
			}
		})
	}
}

// TestDir pins that each call makes a folder of its own, that the folder
// lasts through the cleanups registered after it, where a test stops its
// server, and that it is gone once the test ended.
func TestDir(t *testing.T) {
	var first, second string
	t.Run("a test", func(t *testing.T) {
		first, second = Dir(t), Dir(t)
		t.Cleanup(func() {
			if err := os.WriteFile(filepath.Join(first, "o.dat"), []byte("state"), 0o600); err != nil {
				t.Errorf("the folder went before the server stopped: %v", err)
			}
		})
	})
	if first == second {
		t.Errorf("two calls gave one folder, %s", first)
	}
	for _, dir := range []string{first, second} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there after the test: %v", dir, err)
		}
	}
}
