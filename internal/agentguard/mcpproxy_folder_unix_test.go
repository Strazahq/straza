//go:build unix

package agentguard

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestSendFolderPipe pins that a pipe in the folder is refused and that the
// bridge never waits for its other end, also when it takes the place of a
// file after the check.
func TestSendFolderPipe(t *testing.T) {
	d := newSendDirs(t)
	pipe := filepath.Join(d.project, "pipe")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("this file system has no pipes: %v", err)
	}
	// A writer waits until somebody opens the pipe to read it.
	opened := make(chan struct{})
	go func() {
		if w, err := os.OpenFile(pipe, os.O_WRONLY, 0); err == nil {
			_ = w.Close()
		}
		close(opened)
	}()
	done := make(chan error, 2)
	go func() {
		folder := folderOf(t, d.project, d.named)
		at, err := folder.here()
		if err == nil {
			_, err = folder.open("pipe", at)
		}
		select {
		case <-opened:
			err = errors.New("the bridge opened the pipe to find out what it is")
		case <-time.After(100 * time.Millisecond):
		}
		done <- err
		h, err := folder.root.OpenFile("pipe", unix.O_RDONLY|openFlags, 0)
		if err == nil {
			_, err = folder.hold(h, pipe, at)
			_ = h.Close()
		}
		done <- err
	}()
	for range 2 {
		select {
		case err := <-done:
			if !errors.Is(err, errNotPlain) {
				t.Errorf("a pipe = %v, want it refused", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the bridge waits for the other end of a pipe")
		}
	}
}

// TestSendFolderHammer swaps a file and a folder of the project against links
// that leave it, as fast as it can, while the bridge opens them. No text of
// the folder outside is ever read.
func TestSendFolderHammer(t *testing.T) {
	d := newSendDirs(t)
	folder := folderOf(t, d.project, d.named)
	write(t, filepath.Join(d.project, "x"), "inside")
	write(t, filepath.Join(d.project, "dir", "key.pem"), "inside")
	stop := make(chan struct{})
	var swappers, openers sync.WaitGroup
	for name, target := range map[string]string{"x": filepath.Join("outside", "key.pem"), "dir": "outside"} {
		name, target := filepath.Join(d.project, name), filepath.Join(d.base, target)
		swappers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = os.Symlink(target, name+".link")
				_ = os.Rename(name, name+".old")
				_ = os.Rename(name+".link", name)
				_ = os.Remove(name)
				_ = os.Rename(name+".old", name)
			}
		})
	}
	var opened, refused atomic.Int64
	until := time.Now().Add(time.Second)
	for range 3 {
		openers.Go(func() {
			for time.Now().Before(until) {
				at, err := folder.here()
				if err != nil {
					t.Error(err)
					return
				}
				for _, path := range []string{"x", "dir/key.pem", filepath.Join(d.named, "x"), "dir/../dir/key.pem"} {
					f, err := folder.open(path, at)
					if err != nil {
						refused.Add(1)
						continue
					}
					raw, _ := io.ReadAll(f.bytes())
					_ = f.f.Close()
					opened.Add(1)
					if string(raw) != "inside" || !strings.HasPrefix(f.paths[0], d.project+"/") {
						t.Errorf("%s gave %q of %q", path, raw, f.paths)
					}
				}
			}
		})
	}
	openers.Wait()
	close(stop)
	swappers.Wait()
	if opened.Load() == 0 || refused.Load() == 0 {
		t.Errorf("%d opens and %d refusals show nothing", opened.Load(), refused.Load())
	}
}

// TestSendFolderOddNames pins the names that reach a file past its path, such
// as an open descriptor or, on macOS, its number on the volume. They lead to
// no file outside.
func TestSendFolderOddNames(t *testing.T) {
	d := newSendDirs(t)
	folder := folderOf(t, d.project, d.named)
	at, err := folder.here()
	if err != nil {
		t.Fatal(err)
	}
	number := func(path string) string {
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
	}
	key := filepath.Join(d.base, "outside", "key.pem")
	h, err := os.Open(key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	for _, path := range []string{number(key), fmt.Sprintf("/dev/fd/%d", h.Fd()), "/dev/stdin", "/dev/zero", "/System/Volumes/Data" + key,
		strings.ToUpper(key), "../PROJECT/../outside/key.pem"} {
		if f, err := folder.open(path, at); !errors.Is(err, errOutside) {
			t.Errorf("open(%q) = %v, %v, want it to lie outside", path, f, err)
		}
	}
	if runtime.GOOS != "darwin" {
		return
	}
	if f, err := folder.open(number(d.project)+"/.env", at); err == nil {
		t.Errorf("a file inside opened by a number as %q", f.paths)
	}
	// Either Unicode form of a name opens the file. The service holds both
	// forms of each path against the rules.
	write(t, filepath.Join(d.project, "pri\u0301stupy", "key.txt"), "k")
	for _, path := range []string{"pr\u00edstupy/key.txt", "pri\u0301stupy/key.txt"} {
		f, text, err := d.opened(t, path)
		if err != nil || text != "k" || !strings.HasSuffix(f.paths[0], "stupy/key.txt") {
			t.Errorf("open(%+q) = %v, %q", path, err, text)
		}
	}
}
