package manager

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/strazahq/straza/internal/hostclass"
	"github.com/strazahq/straza/internal/redact"
	"golang.org/x/net/idna"
)

// dialGuard is the address check a remote and a rest runtime share. A
// runtime embeds it, sets name and url when it is built, and dials through
// the transports newTransport answers. refuseHost classes the host of url
// before each request, and the dial hook classes every address a name
// resolves to.
type dialGuard struct {
	// AllowLoopback lets the runtime dial a loopback address, which reaches
	// strazad's own host: apps.allowLoopbackUpstreams, true under the
	// standalone profile and false under enterprise. The unspecified,
	// link-local and cloud metadata classes stay refused whatever it says.
	AllowLoopback bool

	name      string          // the server a refusal names
	url       string          // the address in the manifest: a remote's url, a rest server's base URL
	transport *http.Transport // the pooled transport, whose proxy proxyAddr reads
}

// answerHeaderBytes bounds the headers of the answer of a remote MCP server
// or of a REST API.
const answerHeaderBytes = 64 << 10

// newTransport is the runtime's pooled transport. http.DefaultTransport
// keeps only 2 idle connections per host, which forces a fresh TCP dial for
// nearly every in-flight call at gateway rates, so the pool is wider, and
// every dial goes through dialContext. The headers of an answer are bounded
// by answerHeaderBytes, where net/http's default is 10 MiB. The proxy of the
// environment applies, as it does for every client strazad builds.
func (r *dialGuard) newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 512
	t.MaxIdleConnsPerHost = 256
	t.MaxResponseHeaderBytes = answerHeaderBytes
	t.DialContext = r.dialContext
	return t
}

// dialContext dials address with the default transport's timeouts and the
// class check in the dialer's Control hook, which runs on every address a
// name resolves to, after resolution, so a name that rebinds to a refused
// address is refused like a literal. A dial to the proxy that applies to
// the manifest's address is not classed: the proxy is operator config, and
// refuseHost classed the manifest's host before the dial.
func (r *dialGuard) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if address == r.proxyAddr() {
		return d.DialContext(ctx, network, address)
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	d.Control = func(_, addr string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return err
		}
		return r.refuse(host, ap.Addr())
	}
	return d.DialContext(ctx, network, address)
}

// proxyAddr answers the host and port the transport dials for the proxy
// that applies to the manifest's address, with the scheme's port when the
// proxy names none, as net/http does, or "" when no proxy applies.
func (r *dialGuard) proxyAddr() string {
	if r.transport.Proxy == nil {
		return ""
	}
	req, err := http.NewRequest(http.MethodGet, r.url, nil)
	if err != nil {
		return ""
	}
	p, err := r.transport.Proxy(req)
	if err != nil || p == nil {
		return ""
	}
	port := p.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}[p.Scheme]
	}
	return net.JoinHostPort(p.Hostname(), port)
}

// refuse answers the refusal of dialing addr, reached for host, or nil when
// its class is one strazad reaches. The loopback allowance lifts that class
// alone.
func (r *dialGuard) refuse(host string, addr netip.Addr) error {
	class := hostclass.Refused(addr)
	if class == "" || (class == hostclass.Loopback && r.AllowLoopback) {
		return nil
	}
	return &dialRefusal{server: r.name, host: host, addr: addr, class: class}
}

// refuseHost classes the host of the manifest's address before the dial,
// because when a proxy applies the dial hook sees the proxy's address and
// the proxy resolves the host. A name outside ASCII is converted as
// net/http converts it before the dial, and refused when that fails. An
// address literal is classed as written, a trailing dot dropped, and a
// host a C resolver reads as an IPv4 address, such as 2130706433 or 127.1,
// is classed as that address. localhost and every name under .localhost
// name strazad's own host by definition, so the loopback allowance governs
// them. Any other name passes, host.docker.internal included, which names
// a private address the dial hook classes once resolved. A host that is
// neither a DNS name nor an address is refused, since Straza cannot say
// what a proxy makes of it, and an address with no host is refused as such.
func (r *dialGuard) refuseHost() error {
	u, err := url.Parse(r.url)
	if err != nil {
		return nil
	}
	written := u.Hostname()
	if written == "" {
		return &dialRefusal{server: r.name, url: r.shownURL()}
	}
	host := strings.TrimSuffix(written, ".")
	if !isASCII(host) {
		if host, err = idna.Lookup.ToASCII(host); err != nil {
			return &dialRefusal{server: r.name, host: written}
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return r.refuse(written, addr)
	}
	if addr, ok := inetAton(host); ok {
		return r.refuse(written, addr)
	}
	if lower := strings.ToLower(host); lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		if r.AllowLoopback {
			return nil
		}
		return &dialRefusal{server: r.name, host: written, class: hostclass.Loopback}
	}
	if !dnsName(host) {
		return &dialRefusal{server: r.name, host: written}
	}
	return nil
}

// shownURL is the manifest's address as a sentence may carry it, written
// as redact.URL writes it, with no user information, query, fragment or
// capability in its path, so a health detail, the ring and a probe's error
// never print one, whatever the manager's text mask reads.
func (r *dialGuard) shownURL() string {
	return redact.URL(r.url)
}
