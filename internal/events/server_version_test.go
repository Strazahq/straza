package events

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
)

// syncBuffer is a buffer that the client library's goroutines write while a
// test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestFillsMemory(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]bool{
		"2.9.25": true, "2.10.29": true, "2.11.17": true, "2.12.0": true, "2.12.12": true,
		"2.12.14": false, "2.12.15": false,
		"2.14.0": true, "2.14.3": true,
		"2.14.4": false, "2.14.7": false, "2.14.11": false, "2.15.0": false, "2.15.4": false, "3.0.0": false,
		"2.14.3-RC.1": true, "2.14.4-RC.1": false, "2.15.0-beta.2": false,
		"": false, "devel": false, "2": false, "2.14": false, "2.14.3.1": false, "2.x.3": false, "2.14.": false, "v2.14.3": false,
	} {
		if got := fillsMemory(version); got != want {
			t.Errorf("fillsMemory(%q) = %v, want %v", version, got, want)
		}
	}
}

// oldNATS runs a NATS server behind a proxy that gives its version as
// version. It answers the URL and a func that cuts every connection.
func oldNATS(t *testing.T, version string) (string, func()) {
	t.Helper()
	ns, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: eventstest.Dir(t), NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var open []net.Conn
	cut := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range open {
			_ = c.Close()
		}
		open = nil
	}
	t.Cleanup(func() { _ = l.Close(); cut() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", ns.Addr().String())
			if err != nil {
				_ = client.Close()
				return
			}
			mu.Lock()
			open = append(open, client, server)
			mu.Unlock()
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			go func() {
				defer func() { _ = client.Close() }()
				buf := make([]byte, 64<<10)
				for {
					n, err := server.Read(buf)
					if err != nil {
						return
					}
					said := bytes.ReplaceAll(buf[:n], []byte(`"version":"`+natsserver.VERSION+`"`), []byte(`"version":"`+version+`"`))
					if _, err := client.Write(said); err != nil {
						return
					}
				}
			}()
		}
	}()
	return "nats://" + l.Addr().String(), cut
}

// TestWarnsOfAnAffectedServer pins one Warn line for each connection to a
// NATS server that can run out of memory, also when strazad connects again,
// and none for a fixed one, one whose version does not read and the embedded
// one.
func TestWarnsOfAnAffectedServer(t *testing.T) {
	t.Parallel()
	const line = "The NATS server runs version 2.14.3, which can run out of memory while strazad deletes old copies of recorded text, and may then not start again. " +
		"Upgrade it to 2.14.4 or newer, and stop it the normal way for that, not with a hard kill."
	for _, tt := range []struct {
		version string
		want    []string
	}{
		{"2.14.3", []string{line, line}},
		{"2.14.4", nil},
		{"a build of our own", nil},
	} {
		t.Run(tt.version, func(t *testing.T) {
			t.Parallel()
			url, cut := oldNATS(t, tt.version)
			log, warns := warnLog(t)
			b, err := Start(t.Context(), externalCfg(url), log)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(b.Close)
			if got := warns(); !slices.Equal(got, tt.want[:len(tt.want)/2]) {
				t.Errorf("Warn lines after the start = %q, want %q", got, tt.want[:len(tt.want)/2])
			}
			if got := b.nc.ConnectedServerVersion(); got != tt.version {
				t.Fatalf("setup: the server gives its version as %q", got)
			}
			cut()
			for end := time.Now().Add(20 * time.Second); b.nc.Stats().Reconnects == 0 || len(warns()) < len(tt.want); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("20 s after the cut: %d reconnects, Warn lines %q", b.nc.Stats().Reconnects, warns())
				}
			}
			time.Sleep(100 * time.Millisecond)
			if got := warns(); !slices.Equal(got, tt.want) {
				t.Errorf("Warn lines after the reconnect = %q, want %q", got, tt.want)
			}
		})
	}
	t.Run("embedded", func(t *testing.T) {
		t.Parallel()
		log, warns := warnLog(t)
		b, err := Start(context.Background(), config.Config{DataDir: eventstest.Dir(t), Events: config.Events{Embedded: true}}, log)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		if got := warns(); len(got) != 0 {
			t.Errorf("Warn lines of the embedded server = %q, want none", got)
		}
	})
}

// TestShippedServerVersions pins the NATS servers that strazad ships: each
// file under deploy that names the NATS image names the same exact version,
// because a node that once pulled a tag such as nats:2 keeps running the
// server of that day, and neither that version nor the embedded one can run
// out of memory on a delete.
func TestShippedServerVersions(t *testing.T) {
	t.Parallel()
	image := regexp.MustCompile(`(?m)\bimage:\s*["']?(?:[\w.-]+/)*nats(?:[:@]([^\s"']*))?`)
	exact := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	named := map[string][]string{}
	root := filepath.Join("..", "..")
	if err := filepath.WalkDir(filepath.Join(root, "deploy"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range image.FindAllStringSubmatch(string(raw), -1) {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			named[m[1]] = append(named[m[1]], filepath.ToSlash(rel))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(named) != 1 {
		t.Errorf("the files under deploy name %d versions of the NATS image, want the same one: %v", len(named), named)
	}
	var files []string
	for version, in := range named {
		files = append(files, in...)
		if !exact.MatchString(version) {
			t.Errorf("%v name the NATS image as %q, want an exact version", in, version)
		}
		if fillsMemory(version) {
			t.Errorf("%v name NATS %s, which can run out of memory on a delete", in, version)
		}
	}
	for _, file := range []string{"deploy/helm/straza/values.yaml", "deploy/compose/docker-compose.yaml", "deploy/compose/eval-stack/compose.yaml"} {
		if !slices.Contains(files, file) {
			t.Errorf("%s names no NATS image", file)
		}
	}

	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*github\.com/nats-io/nats-server/v2 v(\S+)`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("go.mod names no nats-server")
	}
	embedded := string(m[1])
	if !exact.MatchString(embedded) || fillsMemory(embedded) {
		t.Errorf("go.mod embeds NATS %s, want an exact version that does not run out of memory on a delete", embedded)
	}
	if embedded != natsserver.VERSION {
		t.Errorf("go.mod names NATS %s and the server in this build is %s", embedded, natsserver.VERSION)
	}
	if msg := fmt.Sprintf(serverFillsMemoryMsg, "x"); !strings.Contains(msg, "2.14.4 or newer") || fillsMemory("2.14.4") {
		t.Errorf("the Warn line names an affected version as the way out: %s", msg)
	}
}
