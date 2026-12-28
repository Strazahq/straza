package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	neturl "net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
)

const (
	busWarnLine = "strazad cannot reach NATS at %s yet (%v). It tries again every 2 seconds for up to 60 seconds and then stops."
	busStopLine = "NATS at %s did not answer for 60 seconds (%v), so strazad stopped. Check that NATS runs and that events.url names it, then start strazad again"
	jsWarnLine  = "strazad reached NATS at %s, but its JetStream does not answer yet (%v). It tries again every 2 seconds for up to 60 seconds and then stops."
	jsStopLine  = "NATS at %s answered, but its JetStream did not for 60 seconds (%v), so strazad stopped. Check that NATS runs with JetStream enabled and that strazad's user may use it, then start strazad again"
	cancelLine  = "strazad was asked to stop while it waited for NATS at %s"
	authLine    = "NATS at %s refused strazad's credentials (%v), so strazad stopped. Check the user, password or token in events.url, then start strazad again"
	badURLLine  = "events.url does not read as a URL, so strazad stopped. Percent-encode any special character in its user or password, then start strazad again"
)

// leaderlessErr is what a JetStream cluster without a leader answers to a
// stream request.
var leaderlessErr = &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}

// timeoutError is a net.Error that is not a *net.OpError, the shape of a
// read deadline that ran out inside a client library.
type timeoutError struct{ timeout bool }

func (e timeoutError) Error() string   { return "timeout error" }
func (e timeoutError) Timeout() bool   { return e.timeout }
func (e timeoutError) Temporary() bool { return false }

// TestBusCanHeal pins which errors the start waits out and which stop it at
// once: only a NATS or a JetStream that does not answer yet is waited for.
func TestBusCanHeal(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp",
		Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	// What url.Parse answers for a password with a percent sign.
	parseErr := &neturl.Error{Op: "parse", URL: "nats://straza:s3cret%pw@127.0.0.1:4222", Err: neturl.EscapeError("%pw")}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no server answered", nats.ErrNoServers, true},
		{"connection refused", refused, true},
		{"unknown host", &net.OpError{Op: "dial", Net: "tcp",
			Err: &net.DNSError{Err: "no such host", Name: "nats", IsNotFound: true}}, true},
		{"unknown host without a dial around it", &net.DNSError{Err: "no such host", Name: "nats", IsNotFound: true}, true},
		{"a read that timed out", timeoutError{timeout: true}, true},
		{"a nats request that timed out", nats.ErrTimeout, true},
		{"a stream ensure past its deadline", fmt.Errorf("events: ensure stream STRAZA_AUDIT: %w", context.DeadlineExceeded), true},
		{"JetStream has no responder yet", fmt.Errorf("events: ensure stream STRAZA_AUDIT: %w", nats.ErrNoResponders), true},
		{"JetStream cluster without a leader", fmt.Errorf("events: ensure stream STRAZA_AUDIT: %w", leaderlessErr), true},
		{"a proxy closed the connection", io.EOF, true},
		{"a proxy closed the connection inside a message", fmt.Errorf("events: ensure stream STRAZA_AUDIT: %w", io.ErrUnexpectedEOF), true},
		{"a URL that does not parse", parseErr, false},
		{"a port out of range", &net.OpError{Op: "dial", Net: "tcp", Err: &net.AddrError{Err: "invalid port", Addr: "99999"}}, false},
		{"authorization violation", nats.ErrAuthorization, false},
		{"TLS required by the server", nats.ErrSecureConnRequired, false},
		{"client certificate refused by the server", &net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")}, false},
		{"TLS handshake given up by strazad", &net.OpError{Op: "local error", Err: errors.New("tls: protocol version not supported")}, false},
		{"stream config refused", fmt.Errorf("events: ensure stream STRAZA_AUDIT: %w",
			&jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamNameInUse, Description: "stream name already in use"}), false},
		{"start context cancelled", context.Canceled, false},
		{"a net error that is no timeout", timeoutError{timeout: false}, false},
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

// shortenBusWait sets the start wait of the external bus for one test.
func shortenBusWait(t *testing.T, wait, every time.Duration) {
	t.Helper()
	oldWait, oldEvery := busWait, busRetryEvery
	busWait, busRetryEvery = wait, every
	t.Cleanup(func() { busWait, busRetryEvery = oldWait, oldEvery })
}

// shortenBusTry sets the bound of one try of the wait for one test.
func shortenBusTry(t *testing.T, try time.Duration) {
	t.Helper()
	old := busTryTimeout
	busTryTimeout = try
	t.Cleanup(func() { busTryTimeout = old })
}

// jetStreamDeniedNATS starts a NATS that takes strazad's sign-in but whose
// user may not publish to the JetStream API, so no stream request gets an
// answer. It answers the server and the events.url of that user.
func jetStreamDeniedNATS(t *testing.T) (*natsserver.Server, string) {
	t.Helper()
	ns, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true,
		JetStream: true, StoreDir: eventstest.Dir(t),
		Users: []*natsserver.User{{Username: "app", Password: "app-pw",
			Permissions: &natsserver.Permissions{Publish: &natsserver.SubjectPermission{Deny: []string{"$JS.API.>"}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	return ns, "nats://app:app-pw@127.0.0.1:" + strconv.Itoa(ns.Addr().(*net.TCPAddr).Port)
}

// warnLog answers a logger and a reader of the messages of its Warn lines.
func warnLog(t *testing.T) (*slog.Logger, func() []string) {
	t.Helper()
	var buf syncBuffer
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
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func externalCfg(url string) config.Config {
	return config.Config{Events: config.Events{URL: url}}
}

// TestStartWaitsForLateNATS pins the restart case: NATS begins to listen
// about a second after strazad starts, and Start comes up with one Warn line.
func TestStartWaitsForLateNATS(t *testing.T) {
	shortenBusWait(t, 10*time.Second, 100*time.Millisecond)
	port := freePort(t)
	ns, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: port,
		JetStream: true, StoreDir: eventstest.Dir(t),
		NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	late := time.AfterFunc(time.Second, ns.Start)
	t.Cleanup(func() {
		late.Stop()
		ns.Shutdown()
	})

	log, warns := warnLog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url := "nats://127.0.0.1:" + strconv.Itoa(port)
	began := time.Now()
	b, err := Start(ctx, externalCfg(url), log)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()
	if took := time.Since(began); took < 900*time.Millisecond {
		t.Errorf("Start took %v, so it did not wait for the late NATS", took)
	}
	if err := b.Ping(ctx); err != nil {
		t.Errorf("Ping after the wait: %v", err)
	}
	want := []string{fmt.Sprintf(busWarnLine, url, nats.ErrNoServers)}
	if got := warns(); !slices.Equal(got, want) {
		t.Errorf("Warn lines = %q, want exactly %q", got, want)
	}
}

// TestStartStopsWhenNATSNeverAnswers pins the end of the wait: nothing ever
// listens, and Start fails with the stop sentence after the wait. A password
// in the URL reaches neither the log nor the error.
func TestStartStopsWhenNATSNeverAnswers(t *testing.T) {
	const wait = 500 * time.Millisecond
	shortenBusWait(t, wait, 100*time.Millisecond)
	port := strconv.Itoa(freePort(t))
	cases := []struct{ name, url, shown string }{
		{"plain address", "nats://127.0.0.1:" + port, "nats://127.0.0.1:" + port},
		{"address with a password", "nats://straza:s3cret-pw@127.0.0.1:" + port, "nats://127.0.0.1:" + port},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log, warns := warnLog(t)
			began := time.Now()
			b, err := Start(context.Background(), externalCfg(tc.url), log)
			took := time.Since(began)
			if err == nil {
				b.Close()
				t.Fatal("Start succeeded with nothing listening")
			}
			if want := fmt.Sprintf(busStopLine, tc.shown, nats.ErrNoServers); err.Error() != want {
				t.Errorf("error = %q\nwant    %q", err, want)
			}
			if took < wait || took > wait+3*time.Second {
				t.Errorf("Start gave up after %v, want about %v", took, wait)
			}
			got := warns()
			if want := []string{fmt.Sprintf(busWarnLine, tc.shown, nats.ErrNoServers)}; !slices.Equal(got, want) {
				t.Errorf("Warn lines = %q, want exactly %q", got, want)
			}
			for _, text := range append(got, err.Error()) {
				if strings.Contains(text, "s3cret-pw") {
					t.Errorf("the password reached %q", text)
				}
			}
		})
	}
}

// TestStartWaitsForJetStream pins that the wait covers the stream ensures:
// a NATS that takes the connection but has no JetStream is waited for like
// one that does not listen, and no try leaves its connection open.
func TestStartWaitsForJetStream(t *testing.T) {
	const wait = 500 * time.Millisecond
	shortenBusWait(t, wait, 100*time.Millisecond)
	ns, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	url := "nats://127.0.0.1:" + strconv.Itoa(ns.Addr().(*net.TCPAddr).Port)
	log, warns := warnLog(t)
	b, err := Start(context.Background(), externalCfg(url), log)
	if err == nil {
		b.Close()
		t.Fatal("Start succeeded without JetStream")
	}
	cause := "events: ensure stream STRAZA_AUDIT: " + nats.ErrNoResponders.Error()
	if want := fmt.Sprintf(jsStopLine, url, cause); err.Error() != want {
		t.Errorf("error = %q\nwant    %q", err, want)
	}
	if got, want := warns(), []string{fmt.Sprintf(jsWarnLine, url, cause)}; !slices.Equal(got, want) {
		t.Errorf("Warn lines = %q, want exactly %q", got, want)
	}
	deadline := time.Now().Add(2 * time.Second)
	for ns.NumClients() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := ns.NumClients(); n != 0 {
		t.Errorf("%d connections left open after the failed tries, want 0", n)
	}
}

// TestStartStopsOnCancelDuringWait pins that a SIGTERM during the wait ends
// Start at once with the stop sentence instead of after the wait, also while
// a try waits for the answer to a stream request.
func TestStartStopsOnCancelDuringWait(t *testing.T) {
	cases := []struct {
		name  string
		serve func(t *testing.T) string
	}{
		{"between tries, nothing listens", func(t *testing.T) string {
			return "nats://127.0.0.1:" + strconv.Itoa(freePort(t))
		}},
		{"while the streams are ensured", func(t *testing.T) string {
			_, url := jetStreamDeniedNATS(t)
			return url
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortenBusWait(t, 30*time.Second, 10*time.Second)
			shortenBusTry(t, 30*time.Second)
			url := tc.serve(t)
			log, _ := warnLog(t)
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(200*time.Millisecond, cancel)
			defer cancel()
			began := time.Now()
			b, err := Start(ctx, externalCfg(url), log)
			if err == nil {
				b.Close()
				t.Fatal("Start succeeded")
			}
			if want := fmt.Sprintf(cancelLine, redactServers(url)); err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
			if took := time.Since(began); took > 2*time.Second {
				t.Errorf("Start returned %v after the cancel, want promptly", took)
			}
		})
	}
}

// TestStartStopsAtOnceOnAnUnusableURL pins that an events.url no wait can
// mend stops the start at once without a Warn line: a server whose user or
// password keeps the URL from parsing, which nats.Connect would echo whole
// with the password, and a port out of range. No password reaches the error.
func TestStartStopsAtOnceOnAnUnusableURL(t *testing.T) {
	shortenBusWait(t, 10*time.Second, 100*time.Millisecond)
	port := strconv.Itoa(freePort(t))
	cases := []struct{ name, url, want string }{
		{"a percent sign in the password", "nats://straza:s3cret%pw@127.0.0.1:" + port, badURLLine},
		{"a number sign in the password", "nats://straza:s3cret#pw@127.0.0.1:" + port, badURLLine},
		{"a slash in the password", "nats://straza:s3cret/pw@127.0.0.1:" + port, badURLLine},
		{"a question mark in the password", "nats://straza:s3cret?pw@127.0.0.1:" + port, badURLLine},
		{"a space in the password", "nats://straza:s3cret pw@127.0.0.1:" + port, badURLLine},
		{"a comma in the password", "nats://straza:s3cret,pw@127.0.0.1:" + port, badURLLine},
		{"a bracket in the password", "nats://straza:s3cret[pw@127.0.0.1:" + port, badURLLine},
		{"the second server's password", "nats://127.0.0.1:" + port + ",nats://straza:s3cret%pw@127.0.0.1:" + port, badURLLine},
		{"a server written without a scheme", "straza:s3cret%pw@127.0.0.1:" + port, badURLLine},
		{"a port out of range", "nats://straza:s3cret@127.0.0.1:99999", "events: connect nats://127.0.0.1:99999: dial tcp: address 99999: invalid port"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log, warns := warnLog(t)
			began := time.Now()
			b, err := Start(context.Background(), externalCfg(tc.url), log)
			took := time.Since(began)
			if err == nil {
				b.Close()
				t.Fatal("Start succeeded")
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q\nwant    %q", err, tc.want)
			}
			if took > 2*time.Second {
				t.Errorf("Start took %v, want it to stop at once", took)
			}
			got := warns()
			if len(got) != 0 {
				t.Errorf("Warn lines = %q, want none", got)
			}
			for _, text := range append(got, err.Error()) {
				if strings.Contains(text, "s3cret") {
					t.Errorf("the password reached %q", text)
				}
			}
		})
	}
}

// countingListener listens on a local port and hands each connection to
// serve. It answers the port and the number of connections taken so far.
// Connections serve leaves open close with the test.
func countingListener(t *testing.T, serve func(net.Conn)) (string, func() int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		n     atomic.Int32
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
			n.Add(1)
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			serve(c)
		}
	}()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port), func() int { return int(n.Load()) }
}

// TestStartWaitsOutWhatCanHeal pins the waits that end with a stop sentence,
// each try bounded by busTryTimeout: a NATS user who may not publish to the
// JetStream API, whose one stream request gets no answer, a JetStream cluster
// without a leader, and a proxy in front of a NATS that is down. Each logs
// one Warn line and tries more than once.
func TestStartWaitsOutWhatCanHeal(t *testing.T) {
	const wait = 1500 * time.Millisecond
	ensure := "events: ensure stream STRAZA_AUDIT: "
	cases := []struct {
		name             string
		serve            func(t *testing.T) (url string, tries func() int)
		warn, stop, want string
	}{
		{
			name: "a user who may not publish to the JetStream API",
			serve: func(t *testing.T) (string, func() int) {
				ns, url := jetStreamDeniedNATS(t)
				return url, func() int {
					v, err := ns.Varz(nil)
					if err != nil {
						t.Fatal(err)
					}
					return int(v.TotalConnections)
				}
			},
			warn: jsWarnLine, stop: jsStopLine, want: ensure + context.DeadlineExceeded.Error(),
		},
		{
			name: "a JetStream cluster without a leader",
			serve: func(t *testing.T) (string, func() int) {
				ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
				if err != nil {
					t.Fatal(err)
				}
				ns.Start()
				t.Cleanup(ns.Shutdown)
				if !ns.ReadyForConnections(10 * time.Second) {
					t.Fatal("nats not ready")
				}
				nc, err := nats.Connect(ns.ClientURL())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(nc.Close)
				var n atomic.Int32
				answer := `{"type":"io.nats.jetstream.api.v1.stream_update_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`
				if _, err := nc.Subscribe("$JS.API.>", func(m *nats.Msg) {
					n.Add(1)
					_ = m.Respond([]byte(answer))
				}); err != nil {
					t.Fatal(err)
				}
				if err := nc.Flush(); err != nil {
					t.Fatal(err)
				}
				return ns.ClientURL(), func() int { return int(n.Load()) }
			},
			warn: jsWarnLine, stop: jsStopLine, want: ensure + leaderlessErr.Error(),
		},
		{
			name: "a proxy in front of a NATS that is down",
			serve: func(t *testing.T) (string, func() int) {
				port, tries := countingListener(t, func(c net.Conn) { _ = c.Close() })
				return "nats://127.0.0.1:" + port, tries
			},
			warn: busWarnLine, stop: busStopLine, want: io.EOF.Error(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortenBusWait(t, wait, 100*time.Millisecond)
			shortenBusTry(t, 300*time.Millisecond)
			url, tries := tc.serve(t)
			shown := redactServers(url)
			log, warns := warnLog(t)
			began := time.Now()
			b, err := Start(context.Background(), externalCfg(url), log)
			took := time.Since(began)
			if err == nil {
				b.Close()
				t.Fatal("Start succeeded")
			}
			if want := fmt.Sprintf(tc.stop, shown, tc.want); err.Error() != want {
				t.Errorf("error = %q\nwant    %q", err, want)
			}
			if got, want := warns(), []string{fmt.Sprintf(tc.warn, shown, tc.want)}; !slices.Equal(got, want) {
				t.Errorf("Warn lines = %q, want exactly %q", got, want)
			}
			if took < wait || took > wait+3*time.Second {
				t.Errorf("Start gave up after %v, want about %v", took, wait)
			}
			if n := tries(); n < 2 {
				t.Errorf("%d tries in the wait, want more than one", n)
			}
		})
	}
}

// TestStartFailsAtOnceOnAuthorization pins that a NATS that refuses the
// credentials stops the start at once, without the wait, with the sentence
// that names events.url and the URL redacted: a wrong password, no
// credentials where the server asks for them, and a wrong token.
func TestStartFailsAtOnceOnAuthorization(t *testing.T) {
	shortenBusWait(t, 10*time.Second, 100*time.Millisecond)
	cases := []struct {
		name     string
		opts     natsserver.Options
		userinfo string
	}{
		{"a wrong password", natsserver.Options{Username: "straza", Password: "right-pw"}, "straza:s3cret-pw@"},
		{"no credentials", natsserver.Options{Username: "straza", Password: "right-pw"}, ""},
		{"a wrong token", natsserver.Options{Authorization: "right-token"}, "s3cret-pw@"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			opts.Host, opts.Port = "127.0.0.1", -1
			opts.JetStream, opts.StoreDir = true, eventstest.Dir(t)
			opts.NoLog, opts.NoSigs = true, true
			ns, err := natsserver.NewServer(&opts)
			if err != nil {
				t.Fatal(err)
			}
			ns.Start()
			t.Cleanup(ns.Shutdown)
			if !ns.ReadyForConnections(10 * time.Second) {
				t.Fatal("nats not ready")
			}
			port := strconv.Itoa(ns.Addr().(*net.TCPAddr).Port)
			log, warns := warnLog(t)
			began := time.Now()
			b, err := Start(context.Background(), externalCfg("nats://"+tc.userinfo+"127.0.0.1:"+port), log)
			if err == nil {
				b.Close()
				t.Fatal("Start succeeded with credentials the server refuses")
			}
			// nats.go words the server's refusal itself, in the server's capitals.
			if want := fmt.Sprintf(authLine, "nats://127.0.0.1:"+port, "nats: Authorization Violation"); err.Error() != want {
				t.Errorf("error = %q\nwant    %q", err, want)
			}
			if !errors.Is(err, nats.ErrAuthorization) {
				t.Errorf("error = %v, want the refusal inside it", err)
			}
			if took := time.Since(began); took > 2*time.Second {
				t.Errorf("Start took %v on an authorization error, want at once", took)
			}
			got := warns()
			if len(got) != 0 {
				t.Errorf("Warn lines = %q, want none", got)
			}
			for _, text := range append(got, err.Error()) {
				if strings.Contains(text, "s3cret-pw") || strings.Contains(text, "right-") {
					t.Errorf("a secret reached %q", text)
				}
			}
		})
	}
}

// TestRedactServers pins that every server of a NATS server list loses its
// userinfo, also a server written without a scheme, as nats.Connect reads it.
func TestRedactServers(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"one server", "nats://a:pw1@h1:4222", "nats://h1:4222"},
		{"a list", "nats://a:pw1@h1:4222,nats://b:pw2@h2:4222", "nats://h1:4222,nats://h2:4222"},
		{"a list with spaces", "nats://a:pw1@h1:4222, nats://b:pw2@h2:4222", "nats://h1:4222,nats://h2:4222"},
		{"a server without a scheme", "nats://a:pw1@h1:4222,b:pw2@h2:4222", "nats://h1:4222,nats://h2:4222"},
		{"no credentials", "nats://nats:4222", "nats://nats:4222"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := redactServers(c.in); got != c.want {
				t.Errorf("redactServers(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// TestStartWaitHidesEveryPassword pins that no password of events.url reaches
// the Warn line or the error, for a server list as nats.Connect accepts it.
func TestStartWaitHidesEveryPassword(t *testing.T) {
	shortenBusWait(t, 300*time.Millisecond, 100*time.Millisecond)
	p1, p2 := strconv.Itoa(freePort(t)), strconv.Itoa(freePort(t))
	url := "nats://a:first-pw@127.0.0.1:" + p1 + ",nats://b:second-pw@127.0.0.1:" + p2
	log, warns := warnLog(t)
	b, err := Start(context.Background(), externalCfg(url), log)
	if err == nil {
		b.Close()
		t.Fatal("Start succeeded with nothing listening")
	}
	for _, text := range append(warns(), err.Error()) {
		if strings.Contains(text, "first-pw") || strings.Contains(text, "second-pw") {
			t.Errorf("a password reached %q", text)
		}
	}
}

// TestStartStopsOnAccountWithoutJetStream pins that a NATS whose JetStream
// runs but is not enabled for strazad's account stops the start at once,
// with a sentence that names the account and the next step: no wait can
// heal it.
func TestStartStopsOnAccountWithoutJetStream(t *testing.T) {
	shortenBusWait(t, 30*time.Second, 10*time.Second)
	app := natsserver.NewAccount("APP")
	ns, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true,
		JetStream: true, StoreDir: eventstest.Dir(t),
		Accounts: []*natsserver.Account{app},
		Users:    []*natsserver.User{{Username: "app", Password: "app-pw", Account: app}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	port := strconv.Itoa(ns.Addr().(*net.TCPAddr).Port)
	log, warns := warnLog(t)
	began := time.Now()
	b, err := Start(context.Background(), externalCfg("nats://app:app-pw@127.0.0.1:"+port), log)
	if err == nil {
		b.Close()
		t.Fatal("Start succeeded on an account without JetStream")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Start took %v, want it to stop at once", took)
	}
	head := "NATS at nats://127.0.0.1:" + port + " answered, but JetStream is not enabled for the account strazad signs in with ("
	tail := "), so strazad stopped. Enable JetStream for that account, then start strazad again"
	if msg := err.Error(); !strings.HasPrefix(msg, head) || !strings.HasSuffix(msg, tail) || strings.Contains(msg, "app-pw") {
		t.Errorf("error = %q, want %q...%q without the password", msg, head, tail)
	}
	if got := warns(); len(got) != 0 {
		t.Errorf("Warn lines = %q, want none", got)
	}
}
