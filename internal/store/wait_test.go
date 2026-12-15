package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/strazahq/straza/internal/config"
)

const (
	dbWarnHead = "strazad cannot reach its database at %s yet ("
	dbWarnTail = "). It tries again every 2 seconds for up to 60 seconds and then stops."
	dbStopHead = "the database at %s did not answer for 60 seconds ("
	dbStopTail = "), so strazad stopped. Check that Postgres runs and that store.dsn names it, then start strazad again"
	dbAuthLine = "the database at %s refused strazad's sign-in (%v), so strazad stopped. Check the user and password in store.dsn, then start strazad again"
)

var refusedErr = &net.OpError{Op: "dial", Net: "tcp",
	Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}

// TestDatabaseCanHeal pins which ping errors the start waits out and which
// stop it at once: only a database that does not answer yet is waited for.
// The rows wrap their errors the way pgconn does.
func TestDatabaseCanHeal(t *testing.T) {
	authErr := &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: `password authentication failed for user "straza"`}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"connection refused", refusedErr, true},
		{"connection refused inside a dial error", errors.Join(fmt.Errorf("dial error: %w", refusedErr)), true},
		{"unknown host", fmt.Errorf("hostname resolving error: %w",
			errors.Join(&net.DNSError{Err: "no such host", Name: "postgres", IsNotFound: true})), true},
		{"connect deadline", fmt.Errorf("timeout: %w", context.DeadlineExceeded), true},
		{"a proxy closed the connection", fmt.Errorf("failed to receive message: %w", io.EOF), true},
		{"a proxy closed the connection inside a message", fmt.Errorf("failed to receive message: %w", io.ErrUnexpectedEOF), true},
		{"wrong password", authErr, false},
		{"wrong password on one host, refused on another", errors.Join(refusedErr, fmt.Errorf("server error: %w", authErr)), false},
		{"client certificate refused by the server", errors.Join(fmt.Errorf("tls error: %w",
			&net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")})), false},
		{"TLS handshake given up by strazad", errors.Join(fmt.Errorf("tls error: %w",
			&net.OpError{Op: "local error", Err: errors.New("tls: protocol version not supported")})), false},
		{"database missing", &pgconn.PgError{Severity: "FATAL", Code: "3D000", Message: `database "straza" does not exist`}, false},
		// What a restarting Postgres answers before it is ready: waited out.
		{"database starting up", &pgconn.PgError{Severity: "FATAL", Code: "57P03", Message: "the database system is starting up"}, true},
		{"start context cancelled", context.Canceled, false},
		{"anything else", errors.New("boom"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := canHeal(tc.err); got != tc.want {
				t.Errorf("canHeal(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// shortenDBWait sets the start wait for the database for one test.
func shortenDBWait(t *testing.T, wait, every time.Duration) {
	t.Helper()
	oldWait, oldEvery := dbWait, dbRetryEvery
	dbWait, dbRetryEvery = wait, every
	t.Cleanup(func() { dbWait, dbRetryEvery = oldWait, oldEvery })
}

// shortenDBTry sets the bound of one ping of the wait for one test.
func shortenDBTry(t *testing.T, try time.Duration) {
	t.Helper()
	old := dbTryTimeout
	dbTryTimeout = try
	t.Cleanup(func() { dbTryTimeout = old })
}

// warnLog answers a logger and a reader of the messages of its Warn lines.
func warnLog(t *testing.T) (*slog.Logger, func() []string) {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	return log, func() []string {
		var warns []string
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var rec struct {
				Level string `json:"level"`
				Msg   string `json:"msg"`
			}
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("log line %q: %v", line, err)
			}
			if rec.Level == slog.LevelWarn.String() {
				warns = append(warns, rec.Msg)
			}
		}
		return warns
	}
}

// freePort answers a local TCP port that nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// TestWaitForDatabaseRefused pins the end of the wait against a real
// Postgres driver: nothing listens at the address, and the wait fails with
// the stop sentence after one Warn line. Neither names the password of the
// DSN, in either DSN form.
func TestWaitForDatabaseRefused(t *testing.T) {
	const wait = 500 * time.Millisecond
	shortenDBWait(t, wait, 100*time.Millisecond)
	port := freePort(t)
	addr := "127.0.0.1:" + port
	cases := []struct{ name, dsn string }{
		{"URL form", "postgres://straza:s3cret-pw@127.0.0.1:" + port + "/straza?sslmode=disable"},
		{"keyword form", "host=127.0.0.1 port=" + port + " user=straza password=s3cret-pw dbname=straza sslmode=disable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{Store: config.Store{Driver: config.DriverPostgres, DSN: tc.dsn}}
			st, err := Open(cfg)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			log, warns := warnLog(t)
			began := time.Now()
			err = WaitForDatabase(context.Background(), cfg, st, log)
			took := time.Since(began)
			if err == nil {
				t.Fatal("WaitForDatabase succeeded with nothing listening")
			}
			if head, tail := fmt.Sprintf(dbStopHead, addr), dbStopTail; !strings.HasPrefix(err.Error(), head) || !strings.HasSuffix(err.Error(), tail) {
				t.Errorf("error = %q\nwant    %q<cause>%q", err, head, tail)
			}
			if !errors.As(err, new(*net.OpError)) {
				t.Errorf("error = %v, want the refused dial inside it", err)
			}
			if took < wait || took > wait+3*time.Second {
				t.Errorf("the wait gave up after %v, want about %v", took, wait)
			}
			got := warns()
			if len(got) != 1 || !strings.HasPrefix(got[0], fmt.Sprintf(dbWarnHead, addr)) || !strings.HasSuffix(got[0], dbWarnTail) {
				t.Errorf("Warn lines = %q, want exactly one %q<cause>%q", got, fmt.Sprintf(dbWarnHead, addr), dbWarnTail)
			}
			for _, text := range append(got, err.Error()) {
				if strings.Contains(text, "s3cret-pw") {
					t.Errorf("the password reached %q", text)
				}
			}
		})
	}
}

// TestWaitForDatabaseWaitsOut pins two more waits against a real Postgres
// driver, each ping bounded by dbTryTimeout: a proxy in front of a database
// that is down takes each connection and closes it, and a database takes
// the connection and never answers. Each logs one Warn line, pings more than
// once and ends with the stop sentence around the driver's error.
func TestWaitForDatabaseWaitsOut(t *testing.T) {
	const wait = 1500 * time.Millisecond
	cases := []struct {
		name  string
		serve func(net.Conn)
		cause error
	}{
		{"a proxy that closes each connection", func(c net.Conn) {
			_, _ = c.Read(make([]byte, 512))
			_ = c.Close()
		}, io.ErrUnexpectedEOF},
		{"a database that never answers", func(net.Conn) {}, context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortenDBWait(t, wait, 100*time.Millisecond)
			shortenDBTry(t, 300*time.Millisecond)
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var (
				pings atomic.Int32
				mu    sync.Mutex
				conns []net.Conn
			)
			t.Cleanup(func() {
				_ = l.Close()
				mu.Lock()
				defer mu.Unlock()
				for _, c := range conns {
					_ = c.Close()
				}
			})
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					pings.Add(1)
					mu.Lock()
					conns = append(conns, c)
					mu.Unlock()
					go tc.serve(c)
				}
			}()
			addr := l.Addr().String()
			cfg := config.Config{Store: config.Store{Driver: config.DriverPostgres,
				DSN: "postgres://straza:s3cret-pw@" + addr + "/straza?sslmode=disable"}}
			st, err := Open(cfg)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			log, warns := warnLog(t)
			began := time.Now()
			err = WaitForDatabase(context.Background(), cfg, st, log)
			took := time.Since(began)
			if err == nil {
				t.Fatal("WaitForDatabase succeeded")
			}
			if head, tail := fmt.Sprintf(dbStopHead, addr), dbStopTail; !strings.HasPrefix(err.Error(), head) || !strings.HasSuffix(err.Error(), tail) {
				t.Errorf("error = %q\nwant    %q<cause>%q", err, head, tail)
			}
			if !errors.Is(err, tc.cause) {
				t.Errorf("error = %v, want %v inside it", err, tc.cause)
			}
			if took < wait || took > wait+3*time.Second {
				t.Errorf("the wait gave up after %v, want about %v", took, wait)
			}
			got := warns()
			if len(got) != 1 || !strings.HasPrefix(got[0], fmt.Sprintf(dbWarnHead, addr)) || !strings.HasSuffix(got[0], dbWarnTail) {
				t.Errorf("Warn lines = %q, want exactly one %q<cause>%q", got, fmt.Sprintf(dbWarnHead, addr), dbWarnTail)
			}
			if n := pings.Load(); n < 2 {
				t.Errorf("%d pings in the wait, want more than one", n)
			}
			for _, text := range append(got, err.Error()) {
				if strings.Contains(text, "s3cret-pw") {
					t.Errorf("the password reached %q", text)
				}
			}
		})
	}
}

// pingStore is a Store whose Ping answers the errors of pings in turn, nil
// once they run out, or always the last one when forever is set.
type pingStore struct {
	Store
	mu      sync.Mutex
	pings   []error
	forever bool
	calls   int
}

func (p *pingStore) Ping(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	switch {
	case len(p.pings) == 0:
		return nil
	case p.forever && len(p.pings) == 1:
		return p.pings[0]
	}
	err := p.pings[0]
	p.pings = p.pings[1:]
	return err
}

// TestWaitForDatabase pins the wait's other outcomes over a store double: a
// database that answers late, a refused sign-in, which stops at once with
// the sentence that names store.dsn, another error that fails at once with
// its own words, a cancel during the wait and a SQLite store, which is never
// waited for. No outcome names the password of the DSN.
func TestWaitForDatabase(t *testing.T) {
	authErr := &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: `password authentication failed for user "straza"`}
	hbaErr := &pgconn.PgError{Severity: "FATAL", Code: "28000",
		Message: `no pg_hba.conf entry for host "172.18.0.4", user "straza", database "straza", no encryption`}
	missingErr := &pgconn.PgError{Severity: "FATAL", Code: "3D000", Message: `database "straza" does not exist`}
	oneHostRefused := errors.Join(refusedErr, fmt.Errorf("server error: %w", authErr))
	signInRefused := func(cause error) func(error) bool {
		return func(err error) bool {
			return err != nil && err.Error() == fmt.Sprintf(dbAuthLine, "postgres:5432", cause) && errors.Is(err, cause)
		}
	}
	postgres := config.Config{Store: config.Store{Driver: config.DriverPostgres,
		DSN: "postgres://straza:s3cret-pw@postgres:5432/straza"}}
	sqlite := config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: "straza.db"}}
	cases := []struct {
		name        string
		cfg         config.Config
		st          *pingStore
		wait, every time.Duration
		cancelAfter time.Duration
		wantErr     func(error) bool
		wantWarns   []string
		wantCalls   int
		maxTook     time.Duration
	}{
		{
			name: "answers on the fourth ping", cfg: postgres,
			st:   &pingStore{pings: []error{refusedErr, refusedErr, refusedErr}},
			wait: 10 * time.Second, every: 50 * time.Millisecond,
			wantErr:   func(err error) bool { return err == nil },
			wantWarns: []string{fmt.Sprintf(dbWarnHead, "postgres:5432") + refusedErr.Error() + dbWarnTail},
			wantCalls: 4, maxTook: 2 * time.Second,
		},
		{
			name: "wrong password stops at once with the sign-in sentence", cfg: postgres,
			st:   &pingStore{pings: []error{authErr}, forever: true},
			wait: 10 * time.Second, every: 50 * time.Millisecond,
			wantErr:   signInRefused(authErr),
			wantCalls: 1, maxTook: time.Second,
		},
		{
			name: "no pg_hba entry stops at once with the sign-in sentence", cfg: postgres,
			st:   &pingStore{pings: []error{hbaErr}, forever: true},
			wait: 10 * time.Second, every: 50 * time.Millisecond,
			wantErr:   signInRefused(hbaErr),
			wantCalls: 1, maxTook: time.Second,
		},
		{
			name: "a sign-in refused on one host and a dial refused on another", cfg: postgres,
			st:   &pingStore{pings: []error{oneHostRefused}, forever: true},
			wait: 10 * time.Second, every: 50 * time.Millisecond,
			wantErr:   signInRefused(oneHostRefused),
			wantCalls: 1, maxTook: time.Second,
		},
		{
			name: "a missing database stops at once in its own words", cfg: postgres,
			st:   &pingStore{pings: []error{missingErr}, forever: true},
			wait: 10 * time.Second, every: 50 * time.Millisecond,
			wantErr:   func(err error) bool { return err == error(missingErr) },
			wantCalls: 1, maxTook: time.Second,
		},
		{
			name: "cancel during the wait", cfg: postgres,
			st:   &pingStore{pings: []error{refusedErr}, forever: true},
			wait: 30 * time.Second, every: 10 * time.Second, cancelAfter: 100 * time.Millisecond,
			wantErr: func(err error) bool {
				return err.Error() == "strazad was asked to stop while it waited for its database at postgres:5432"
			},
			wantWarns: []string{fmt.Sprintf(dbWarnHead, "postgres:5432") + refusedErr.Error() + dbWarnTail},
			wantCalls: 1, maxTook: 2 * time.Second,
		},
		{
			name: "SQLite is not waited for", cfg: sqlite,
			st:   &pingStore{pings: []error{refusedErr}, forever: true},
			wait: 10 * time.Second, every: 50 * time.Millisecond,
			wantErr:   func(err error) bool { return err == nil },
			wantCalls: 0, maxTook: time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortenDBWait(t, tc.wait, tc.every)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelAfter > 0 {
				time.AfterFunc(tc.cancelAfter, cancel)
			}
			log, warns := warnLog(t)
			began := time.Now()
			err := WaitForDatabase(ctx, tc.cfg, tc.st, log)
			if took := time.Since(began); took > tc.maxTook {
				t.Errorf("the wait took %v, want at most %v", took, tc.maxTook)
			}
			if !tc.wantErr(err) {
				t.Errorf("error = %v", err)
			}
			got := warns()
			if len(got) != len(tc.wantWarns) || (len(got) > 0 && got[0] != tc.wantWarns[0]) {
				t.Errorf("Warn lines = %q, want %q", got, tc.wantWarns)
			}
			if err != nil {
				got = append(got, err.Error())
			}
			for _, text := range got {
				if strings.Contains(text, "s3cret-pw") {
					t.Errorf("the password reached %q", text)
				}
			}
			if tc.st.calls != tc.wantCalls {
				t.Errorf("pings = %d, want %d", tc.st.calls, tc.wantCalls)
			}
		})
	}
}
