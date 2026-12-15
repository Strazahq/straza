//go:build !windows

package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestStateDirErrSentences pins that a permission refusal on the state
// directory and a read-only file system under it read as sentences that
// name the folder that has to take the directory, and a remedy: to set
// STRAZA_HOME when it is not set, and to point it elsewhere when it chose
// that folder. Any other failure keeps its cause.
func TestStateDirErrSentences(t *testing.T) {
	const dir = "/var/lib/straza-service"
	const homeDir = "/opt/straza-x/service" // the state directory of STRAZA_HOME=/opt/straza-x
	eio := &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.EIO}
	create := func(dir string, errno syscall.Errno) func() error {
		return func() error { return createStateDirErr(dir, &fs.PathError{Op: "mkdir", Path: dir, Err: errno}) }
	}
	cases := []struct {
		name    string
		home    string // STRAZA_HOME, unset when empty
		got     func() error
		exact   string
		want    []string
		wrapped error
	}{
		{
			name: "create refused, STRAZA_HOME not set",
			got:  create(dir, syscall.EACCES),
			exact: fmt.Sprintf("`straza service` cannot create its state directory %s, because the account it runs as (uid %d) may not write to %s. "+
				"To run it as your own user, set STRAZA_HOME to a folder you own, for example `export STRAZA_HOME=\"$HOME/.straza\"`, and start it again. "+
				"For the installed service, make that directory writable for the account.", dir, os.Getuid(), "/var/lib"),
		},
		{
			name: "create refused, STRAZA_HOME set",
			home: "/opt/straza-x",
			got:  create(homeDir, syscall.EACCES),
			exact: fmt.Sprintf("`straza service` cannot create its state directory %s, because the account it runs as (uid %d) may not write to %s. "+
				"STRAZA_HOME points there. Point it at a folder you own, for example `export STRAZA_HOME=\"$HOME/.straza\"`, and start it again.",
				homeDir, os.Getuid(), "/opt/straza-x"),
		},
		{
			name: "create on a read-only file system, STRAZA_HOME not set",
			got:  create(dir, syscall.EROFS),
			exact: "`straza service` cannot create its state directory /var/lib/straza-service, because /var/lib is on a read-only file system. " +
				"Set STRAZA_HOME to a folder you can write, for example `export STRAZA_HOME=\"$HOME/.straza\"`, and start it again.",
		},
		{
			name: "create on a read-only file system, STRAZA_HOME set",
			home: "/opt/straza-x",
			got:  create(homeDir, syscall.EROFS),
			exact: "`straza service` cannot create its state directory /opt/straza-x/service, because /opt/straza-x is on a read-only file system. " +
				"STRAZA_HOME points there. Point it at a folder you can write, for example `export STRAZA_HOME=\"$HOME/.straza\"`, and start it again.",
		},
		{
			name: "restrict refused",
			got: func() error {
				return restrictStateDirErr(dir, &fs.PathError{Op: "chmod", Path: dir, Err: syscall.EPERM})
			},
			want: []string{"cannot use " + dir + " as its state directory", "belongs to another account", "mount the volume one level above", "start the service again"},
		},
		{name: "create fails otherwise", got: func() error { return createStateDirErr(dir, eio) }, want: []string{"create the state directory " + dir}, wrapped: eio},
		{name: "restrict fails otherwise", got: func() error { return restrictStateDirErr(dir, eio) }, want: []string{"restrict the state directory " + dir}, wrapped: eio},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("STRAZA_HOME", c.home)
			got := c.got()
			if c.exact != "" && got.Error() != c.exact {
				t.Errorf("got %q, want %q", got, c.exact)
			}
			for _, part := range c.want {
				if !strings.Contains(got.Error(), part) {
					t.Errorf("got %q, want it to contain %q", got, part)
				}
			}
			if c.wrapped != nil && !errors.Is(got, c.wrapped) {
				t.Errorf("got %q, want it to wrap %v", got, c.wrapped)
			}
		})
	}
}

// TestPrepareStateDirParentNotWritable pins that the service names the
// remedy when its account may not create the state directory.
func TestPrepareStateDirParentNotWritable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write to any directory")
	}
	parent := filepath.Join(t.TempDir(), "parent")
	if err := os.Mkdir(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	err := prepareStateDir(filepath.Join(parent, "state"))
	if err == nil || !strings.Contains(err.Error(), "may not write to "+parent) {
		t.Fatalf("got %v, want the sentence that names %s", err, parent)
	}
}
