package manager

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// TestAddressDialGuard pins the address check on an upload address: a name of
// an allowed host that resolves to an address of strazad's own host or of the
// cloud's metadata service is refused after it is resolved, and the loopback
// allowance of the API lifts the loopback class alone. It sets the resolver of
// the process, so it does not run beside another test.
func TestAddressDialGuard(t *testing.T) {
	names := map[string][4]byte{"loop.blob.example.com.": {127, 0, 0, 1}, "meta.blob.example.com.": {169, 254, 169, 254}, "link.blob.example.com.": {169, 254, 7, 7}}
	resolveNames(t, names)
	r := newUploadRig(t, nil, "", uploadKey)
	rt := restRuntimeOf(t, r.mgr, "api")
	rt.once.Proxy = nil
	const tell = "The API handed this address out."
	for _, tc := range []struct {
		host  string
		allow bool
		want  string
	}{
		{"loop.blob.example.com", false, "Straza does not dial loop.blob.example.com for the server api because it resolves to 127.0.0.1, a loopback address on strazad's own host. " + tell},
		{"meta.blob.example.com", false, "Straza does not dial meta.blob.example.com for the server api because it resolves to 169.254.169.254, a cloud metadata address, which reaches the metadata service of strazad's cloud. " + tell},
		{"meta.blob.example.com", true, "Straza does not dial meta.blob.example.com for the server api because it resolves to 169.254.169.254, a cloud metadata address, which reaches the metadata service of strazad's cloud. " + tell},
		{"link.blob.example.com", true, "Straza does not dial link.blob.example.com for the server api because it resolves to 169.254.7.7, a link-local address on strazad's own network link. " + tell},
	} {
		rt.AllowLoopback = true
		address := r.reserve(t, "https://"+tc.host+"/a?sig=the-signature-of-it", nil)
		rt.AllowLoopback = tc.allow
		_, err := (&uploadCall{tool: "send", address: address, contents: []string{"abc"}}).run(t, r.mgr, nil)
		if !errors.Is(err, ErrDialRefused) || err.Error() != tc.want {
			t.Errorf("%s with the allowance %v = %v\nwant %s", tc.host, tc.allow, err, tc.want)
		}
	}
	// The host of an address is classed before the dial too, because a proxy
	// would resolve it. No document can name such a host, so the check is
	// asked as sendToAddress asks it.
	guard := &dialGuard{name: "api", url: "https://169.254.169.254/a", transport: http.DefaultTransport.(*http.Transport).Clone()}
	if err := guard.refuseHost(); !errors.Is(err, ErrDialRefused) {
		t.Errorf("the metadata address = %v", err)
	}
}

// resolveNames answers the resolver of the process for names, each with one
// IPv4 address, until the test ends.
func resolveNames(t *testing.T, names map[string][4]byte) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if msg.Unpack(buf[:n]) != nil || len(msg.Questions) != 1 {
				continue
			}
			q := msg.Questions[0]
			out := dnsmessage.Message{Header: dnsmessage.Header{ID: msg.ID, Response: true, Authoritative: true}, Questions: msg.Questions}
			if ip, ok := names[q.Name.String()]; !ok {
				out.RCode = dnsmessage.RCodeNameError
			} else if q.Type == dnsmessage.TypeA {
				out.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1}, Body: &dnsmessage.AResource{A: ip}}}
			}
			if raw, err := out.Pack(); err == nil {
				_, _ = conn.WriteTo(raw, from)
			}
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
	t.Cleanup(func() {
		net.DefaultResolver = old
		_ = conn.Close()
	})
}
