//go:build darwin || linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestServeShowsTheFirstPasswords pins that serve shows the passwords of a
// first start as a block right after the line "strazad serving" when standard
// error is a terminal, and adds nothing to its log lines when it is not. A
// failure masks the passwords, so no test log carries one.
func TestServeShowsTheFirstPasswords(t *testing.T) {
	const block = "First start. Straza shows these passwords only now, so save them:\n" +
		"  admin         <admin>\n" +
		"  break-glass   <break-glass>\n" +
		"Sign in at http://straza.example:8420/console/ as admin.\n"
	cases := []struct {
		name string
		open func(*testing.T) (read, write *os.File)
		want string
	}{
		{"standard error is a terminal", openTerminal, block},
		{"standard error is a pipe", openPipe, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"STRAZA_CONFIG", "STRAZA_PROFILE", "STRAZA_DATA_DIR", "STRAZA_STORE_DRIVER", "STRAZA_STORE_DSN", "STRAZA_LOG_FORMAT"} {
				t.Setenv(name, "")
			}
			t.Setenv("STRAZA_PUBLIC_URL", "http://straza.example:8420")
			t.Setenv("STRAZA_APPROVER_TLS_AUTO_MINT", "false")
			dir := t.TempDir()
			t.Chdir(dir)
			read, write := tc.open(t)
			lines := serveUntilServing(t, read, write, "--profile", "standalone", "--listen", "127.0.0.1:0", "--data-dir", filepath.Join(dir, "data"))

			var shown strings.Builder
			masks := map[string]string{}
			last := ""
			for _, line := range lines {
				var rec struct{ Msg, Username, Password string }
				if json.Unmarshal([]byte(line), &rec) == nil {
					last = rec.Msg
					if rec.Password != "" {
						masks[rec.Password] = "<" + rec.Username + ">"
					}
					continue
				}
				if shown.Len() == 0 && last != "strazad serving" {
					t.Errorf("the block starts after the log line %q, want it after \"strazad serving\"", last)
				}
				shown.WriteString(line + "\n")
			}
			if len(masks) != 2 {
				t.Errorf("the log lines carry %d passwords, want the two of admin and break-glass", len(masks))
			}
			got := shown.String()
			for password, mask := range masks {
				got = strings.ReplaceAll(got, password, mask)
			}
			if got != tc.want {
				t.Errorf("beside its log lines serve printed\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// serveUntilServing runs strazad serve with args and write as its standard
// error, stops it with a SIGTERM once it serves, and answers the lines it
// printed.
func serveUntilServing(t *testing.T, read, write *os.File, args ...string) []string {
	t.Helper()
	stderr := os.Stderr
	os.Stderr = write
	defer func() { os.Stderr = stderr }()

	done := make(chan error, 1)
	go func() {
		root := rootCmd()
		root.SetArgs(append([]string{"serve"}, args...))
		done <- root.Execute()
	}()
	got := make(chan string, 1024)
	go func() {
		defer close(got)
		buf := make([]byte, 64<<10)
		for {
			n, err := read.Read(buf)
			got <- string(buf[:n])
			if err != nil {
				return
			}
		}
	}()

	var out strings.Builder
	limit := time.After(60 * time.Second)
	stopped := false
	for {
		select {
		case part, open := <-got:
			if !open {
				return strings.Split(strings.TrimSuffix(strings.ReplaceAll(out.String(), "\r\n", "\n"), "\n"), "\n")
			}
			out.WriteString(part)
			if !stopped && strings.Contains(out.String(), "strazad serving") {
				stopped = true
				if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
		case err := <-done:
			if err != nil {
				t.Fatalf("serve: %v", err)
			}
			if !stopped {
				t.Fatal("serve ended before it served")
			}
			// Closing the end serve wrote to ends the read loop.
			_ = write.Close()
			done = nil
		case <-limit:
			t.Fatal("serve did not start and stop within 60 seconds")
		}
	}
}

func openPipe(t *testing.T) (read, write *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = read.Close(), write.Close() })
	return read, write
}

// openTerminal opens a pseudo terminal. A program that holds write sees a
// terminal, and read answers what it printed, with a carriage return before
// each line break.
func openTerminal(t *testing.T) (read, write *os.File) {
	t.Helper()
	read, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = read.Close() })
	name, err := unlockTerminal(int(read.Fd()))
	if err != nil {
		t.Fatalf("unlock the pseudo terminal: %v", err)
	}
	write, err = os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = write.Close() })
	return read, write
}

// unlockTerminal lets the pseudo terminal behind fd be opened and answers
// its device name. The numbers are the ioctl requests of each system, which
// x/sys/unix names on that system only.
func unlockTerminal(fd int) (string, error) {
	if runtime.GOOS == "linux" {
		const tiocsptlck, tiocgptn = 0x40045431, 0x80045430
		if err := unix.IoctlSetPointerInt(fd, tiocsptlck, 0); err != nil {
			return "", err
		}
		n, err := unix.IoctlGetInt(fd, tiocgptn)
		return fmt.Sprintf("/dev/pts/%d", n), err
	}
	const tiocptygrant, tiocptyunlk = 0x20007454, 0x20007452
	for _, req := range []uint{tiocptygrant, tiocptyunlk} {
		if err := unix.IoctlSetInt(fd, req, 0); err != nil {
			return "", err
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return "", err
	}
	return fmt.Sprintf("/dev/ttys%03d", unix.Minor(uint64(st.Rdev))), nil //nolint:unconvert // darwin's Rdev is int32, so the conversion is needed there
}
