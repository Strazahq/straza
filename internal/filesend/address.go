package filesend

import (
	"net/url"
	"strings"
)

// MaxAddress is the most bytes of an upload address, the one an API hands out
// for a file.
const MaxAddress = 8192

// AddressHost reads address, an upload address as an API answered it, and
// answers its host in lower case. It reports false for one that is no plain
// https address: over MaxAddress, relative, with a user, a port other than
// 443 or a fragment, or with a character that no address holds. The path and
// the query of a plain one go out byte for byte, because a signature covers
// them, so an address that net/url would write another way is none either.
func AddressHost(address string) (string, bool) {
	scheme, rest, _ := strings.Cut(address, "://")
	if len(address) > MaxAddress || !strings.EqualFold(scheme, "https") || strings.ContainsFunc(address, notInAddress) {
		return "", false
	}
	authority, target := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		authority, target = rest[:i], rest[i:]
	}
	u, err := url.Parse(address)
	switch {
	case err != nil, u.Host != authority, u.Hostname() == "":
		return "", false
	case strings.ContainsAny(authority, "@%"), strings.HasSuffix(authority, ":"), u.Port() != "" && u.Port() != "443":
		return "", false
	}
	// HTTP has no empty path, so a request for one names the path /.
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	return strings.ToLower(u.Hostname()), u.RequestURI() == target
}

// notInAddress reports whether r cannot stand in an upload address: anything
// but printable ASCII, the characters that a URL has to escape, and the #,
// which begins a fragment.
func notInAddress(r rune) bool {
	return r <= ' ' || r > '~' || strings.ContainsRune("\"<>\\^`{|}#", r)
}

// ValidHost reports whether entry can stand in a document as a host of upload
// addresses: a host name in lower case, or *. and one, which stands for every
// host below it. A name holds two labels or more, and a letter in the last
// one, so that no address in digits is a name.
func ValidHost(entry string) bool {
	labels := strings.Split(strings.TrimPrefix(entry, "*."), ".")
	if len(entry) > 253 || len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789-") != ""
}

// TakesHost reports whether one of hosts, the entries of a document, is host
// or stands for it: a wildcard stands for the hosts below its name at any
// depth, and not for the name itself. A host that is an entry too is taken
// when another entry covers all that it stands for.
func TakesHost(hosts []string, host string) bool {
	for _, h := range hosts {
		below, wild := strings.CutPrefix(h, "*")
		if h == host || wild && len(host) > len(below) && strings.HasSuffix(host, below) {
			return true
		}
	}
	return false
}

// HostWords names hosts, the entries of a document, in a sentence, such as
// "uploads.example.com or any host below blobstore.apple.com".
func HostWords(hosts []string) string {
	words := make([]string, len(hosts))
	for i, h := range hosts {
		words[i] = h
		if name, wild := strings.CutPrefix(h, "*."); wild {
			words[i] = "any host below " + name
		}
	}
	return OrWords(words)
}

// OrWords joins words with commas and a last "or".
func OrWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	last := len(words) - 1
	return strings.Join(words[:last], ", ") + " or " + words[last]
}
