package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// lineCut is a network whose connections can die without a reset: after cut,
// a write on a connection that was open is lost and a read on it waits until
// the client closes it, while a new connection works.
type lineCut struct {
	mu   sync.Mutex
	dead chan struct{}
}

// cutConn is one connection of a lineCut.
type cutConn struct {
	net.Conn
	dead   <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (n *lineCut) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return &cutConn{Conn: c, dead: n.dead, closed: make(chan struct{})}, nil
}

func (n *lineCut) cut() {
	n.mu.Lock()
	defer n.mu.Unlock()
	close(n.dead)
	n.dead = make(chan struct{})
}

func (c *cutConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	select {
	case <-c.dead:
		<-c.closed
		return 0, net.ErrClosed
	default:
		return n, err
	}
}

func (c *cutConn) Write(p []byte) (int, error) {
	select {
	case <-c.dead:
		return len(p), nil
	default:
		return c.Conn.Write(p)
	}
}

func (c *cutConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// overTLS puts r's fake strazad behind TLS, with HTTP/2 when h2, and lets
// the service reach it through base over a network that can be cut. It must
// run before the service sends anything.
func (r *credRig) overTLS(t *testing.T, h2 bool, base *http.Transport) *lineCut {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(r.srv.serve))
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(func() {
		// strazad does not hear that a client left a cut connection.
		r.stop()
		srv.CloseClientConnections()
		srv.Close()
	})
	r.srv.srv = srv
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	line := &lineCut{dead: make(chan struct{})}
	base.DialContext, base.TLSClientConfig = line.dial, &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	r.sent.base = base
	// The enrollment's sign-in requests go over the default transport.
	old := http.DefaultTransport
	sign := old.(*http.Transport).Clone()
	sign.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = sign
	t.Cleanup(func() { http.DefaultTransport = old })
	return line
}

// TestCredDeadConnection pins that a connection to strazad that died without
// a reset does not hide a revoke: the user is disabled right after the cut,
// and the window is revoked over a new connection. Over HTTP/2 the push
// stream, the uploads and the renewals share the dead connection, so only
// the ping ends it.
func TestCredDeadConnection(t *testing.T) {
	for _, h2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("HTTP/2 %v", h2), func(t *testing.T) {
			r := newCredRig(t)
			var protos sync.Map
			base := serverTransport(500*time.Millisecond, 500*time.Millisecond)
			line := r.overTLS(t, h2, base)
			serve := r.srv.srv.Config.Handler
			r.srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				protos.Store(req.ProtoMajor, true)
				serve.ServeHTTP(w, req)
			})
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			r.waitStream(t, alice, "w1")
			if _, spoke := protos.Load(2); spoke != h2 {
				t.Fatalf("positive control: the service spoke HTTP/2 %v, want %v", spoke, h2)
			}
			r.srv.with(func() {
				r.srv.auditFail, r.srv.pushRefuse, r.srv.refreshRefuse = http.StatusForbidden, http.StatusUnauthorized, identityRefusal
			})
			line.cut()
			if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the window's revocation", func() bool { return r.revokedOf(alice, "w1") == identityReason })
		})
	}
}

// TestCredServerTransport pins the ping of the service's connections to
// strazad.
func TestCredServerTransport(t *testing.T) {
	r := newCredRig(t)
	base, ok := r.sent.base.(*http.Transport)
	if !ok || base.HTTP2 == nil || base.HTTP2.SendPingTimeout != 30*time.Second || base.HTTP2.PingTimeout != 15*time.Second {
		t.Fatalf("the transport to strazad %+v, want a ping after 30 seconds and 15 seconds for its answer", r.sent.base)
	}
}

// TestServerTransportKeepsHeldCall pins that the ping ends no call strazad
// answers late, such as one held for an approval: strazad answers the pings
// meanwhile, so the connection stays.
func TestServerTransportKeepsHeldCall(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	base := serverTransport(200*time.Millisecond, time.Second)
	base.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	defer base.CloseIdleConnections()
	resp, err := (&http.Client{Transport: base}).Get(srv.URL)
	if err != nil {
		t.Fatalf("a call answered after 2 seconds: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("the call was answered %d over %s, want 204 over HTTP/2", resp.StatusCode, resp.Proto)
	}
}

// TestPushWait pins the wait before a push stream is opened again: random
// over 10 seconds, so the streams that ended together come back spread over
// them, and 5 seconds on average for a stream that had been connected. While
// connects keep failing, a growing part comes before the random one, and no
// wait passes 30 seconds.
func TestPushWait(t *testing.T) {
	const draws, spread = 10000, 10 * time.Second
	for _, row := range []struct {
		failed int
		least  time.Duration
	}{{0, 0}, {1, 2 * time.Second}, {2, 4 * time.Second}, {3, 8 * time.Second}, {4, 16 * time.Second}, {5, 20 * time.Second}, {1000, 20 * time.Second}} {
		t.Run(fmt.Sprintf("%d failed", row.failed), func(t *testing.T) {
			var sum time.Duration
			var slots [10]int
			for range draws {
				w := pushWait(row.failed, spread) - row.least
				if w < 0 || w >= spread {
					t.Fatalf("a wait of %v, want from %v to %v", w+row.least, row.least, row.least+spread)
				}
				sum += w
				slots[w/time.Second]++
			}
			if mean := sum / draws; mean < 4800*time.Millisecond || mean > 5200*time.Millisecond {
				t.Errorf("the random part is %v on average, want 5 seconds", mean)
			}
			for i, n := range slots {
				if n < draws/20 {
					t.Errorf("%d of %d waits fall into second %d, want about a tenth", n, draws, i+1)
				}
			}
		})
	}
}

// TestCredPushStreamsComeBackSpread pins that the service waits as pushWait
// says: twenty streams that end at once, as at a restart of strazad, are not
// opened again in the same moment.
func TestCredPushStreamsComeBackSpread(t *testing.T) {
	const windows = 20
	r := newCredRig(t)
	r.s.pushSpread = 2 * time.Second
	r.enroll(alice)
	for i := range windows {
		if _, err := r.start(alice, fmt.Sprintf("w%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range windows {
		r.waitStream(t, alice, fmt.Sprintf("w%d", i))
	}
	for range windows {
		r.srv.pushEvents <- "close"
	}
	opened := func() (at []time.Time) {
		r.srv.with(func() { at = append(at, r.srv.lanes.streamAt...) })
		return at
	}
	waitFor(t, "every stream to come back", func() bool { return len(opened()) == 2*windows })
	back := opened()[windows:]
	if over := back[windows-1].Sub(back[0]); over < time.Second {
		t.Fatalf("%d streams came back within %v, want them spread over 2 seconds", windows, over)
	}
	for i := range windows {
		if got := r.pushOf(alice, fmt.Sprintf("w%d", i)); got != localapi.PushConnected {
			waitFor(t, "status to show the stream connected", func() bool { return r.pushOf(alice, fmt.Sprintf("w%d", i)) == localapi.PushConnected })
		}
	}
}

// TestCredPushWaitsLongerWhileConnectsFail pins that a stream strazad
// refuses is not asked for again at once: after the first refused connect
// the service waits at least 2 seconds.
func TestCredPushWaitsLongerWhileConnectsFail(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	r.waitStream(t, alice, "w1")
	r.srv.with(func() { r.srv.pushRefuse = http.StatusServiceUnavailable })
	refused := func() (n int) {
		r.srv.with(func() { n = r.srv.lanes.pushRefused })
		return n
	}
	r.srv.pushEvents <- "close"
	waitFor(t, "the first refused connect", func() bool { return refused() == 1 })
	time.Sleep(1500 * time.Millisecond)
	if n := refused(); n != 1 {
		t.Fatalf("%d refused connects within 1.5 seconds, want one", n)
	}
}
