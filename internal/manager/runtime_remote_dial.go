package manager

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"unicode"

	"github.com/strazahq/straza/internal/hostclass"
	"github.com/strazahq/straza/internal/mcphold"
)

// ErrDialRefused is what every dial refusal matches with errors.Is, so a
// route can answer the refusal's own sentence with no frame around it.
var ErrDialRefused = errors.New("the address is one Straza does not dial")

// dialRefusal is the refusal of a dial for a server: an address of a class
// strazad does not reach, a name for its own host, a host that is neither
// a name nor an address, or an address with no host. Its sentence names
// the server, the host as the manifest names it, the address it resolved
// to when that differs, its class and what an administrator does about it.
type dialRefusal struct {
	server string
	host   string
	addr   netip.Addr // unset for a loopback name
	class  string     // "" for a host Straza does not read
	url    string     // set for an address with no host
	handed bool       // the API handed the address out, so no document names it
}

func (e *dialRefusal) Error() string {
	host := visible(e.host)
	switch {
	case e.url != "":
		return fmt.Sprintf("Straza does not dial the server %s because its address %s has no host. "+
			"An administrator publishes the address with a DNS name or an IP address.", e.server, visible(e.url))
	case e.class == "":
		return fmt.Sprintf("Straza does not dial %s for the server %s because it is neither a DNS name nor an IP address as Straza reads them. "+
			"An administrator publishes the address with a DNS name or an IP address.", host, e.server)
	}
	is, words := "it is", classWords(e.class)
	if !e.addr.IsValid() {
		words = "a name for strazad's own host, as localhost and every name under .localhost are"
	} else if a, err := netip.ParseAddr(strings.TrimSuffix(e.host, ".")); err != nil || a != e.addr {
		is = "it resolves to " + e.addr.String() + ","
	}
	next := "An administrator publishes an address other machines can reach."
	if e.class == hostclass.Loopback {
		next = "An administrator publishes an address other machines can reach, or sets apps.allowLoopbackUpstreams when strazad runs beside the server on purpose."
	}
	if e.handed {
		next = "The API handed this address out."
	}
	return fmt.Sprintf("Straza does not dial %s for the server %s because %s %s. %s", host, e.server, is, words, next)
}

// Is matches ErrDialRefused.
func (e *dialRefusal) Is(target error) bool { return target == ErrDialRefused }

// classWords says what an address of class is and where it reaches, for
// the refusal sentence.
func classWords(class string) string {
	switch class {
	case hostclass.Loopback:
		return "a loopback address on strazad's own host"
	case hostclass.Unspecified:
		return "an unspecified address, which strazad's own host answers"
	case hostclass.LinkLocal:
		return "a link-local address on strazad's own network link"
	}
	return "a cloud metadata address, which reaches the metadata service of strazad's cloud"
}

// visible spells s with each character that prints nothing, such as a
// direction override, as its code point, so the sentence reads as the
// host is stored.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsGraphic(r) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "U+%04X", r)
		}
	}
	return b.String()
}

// isASCII reports whether s holds ASCII characters only.
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// inetAton reads host the way a C resolver reads an IPv4 address: one to
// four dot-separated parts, each decimal, 0x hex or 0-led octal, the last
// part filling the remaining bytes. It answers false for any other host.
func inetAton(host string) (netip.Addr, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		base, digits := 10, p
		switch {
		case strings.HasPrefix(p, "0x") || strings.HasPrefix(p, "0X"):
			base, digits = 16, p[2:]
		case len(p) > 1 && p[0] == '0':
			base, digits = 8, p[1:]
		}
		v, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		vals[i] = v
	}
	last := len(parts) - 1
	for _, v := range vals[:last] {
		if v > 255 {
			return netip.Addr{}, false
		}
	}
	if vals[last] >= 1<<(8*(4-last)) {
		return netip.Addr{}, false
	}
	var a uint64
	for i, v := range vals[:last] {
		a |= v << (24 - 8*i)
	}
	a |= vals[last]
	if a > math.MaxUint32 {
		return netip.Addr{}, false
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(a))
	return netip.AddrFrom4(b), true
}

// dnsName reports whether host is a DNS name as a resolver reads one:
// labels of one to 63 ASCII letters, digits, hyphens and underscores that
// neither start nor end with a hyphen, at most 253 characters in all.
func dnsName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

// refusalOf answers the refusal inside a connect error whose own sentence
// says what an administrator does, the dial refusal or that of a server that
// speaks a newer MCP revision, or nil.
func refusalOf(err error) error {
	if refusal := (*dialRefusal)(nil); errors.As(err, &refusal) {
		return refusal
	}
	if refusal := (*mcphold.RevisionError)(nil); errors.As(err, &refusal) {
		return refusal
	}
	return nil
}
