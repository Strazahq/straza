package filesend

import (
	"strings"
	"testing"
)

// TestAddressHost pins the form of an upload address: what is taken goes out
// byte for byte, so whatever net/url would write another way, or whatever a
// reader could take for another host, is no plain address.
func TestAddressHost(t *testing.T) {
	t.Parallel()
	const good = "https://up.example.com"
	for address, want := range map[string]string{
		good + "/a/b?X-Amz-Signature=abc": "up.example.com",
		"HTTPS://UP.Example.com/a":        "up.example.com",
		"HttpS://up.example.com:443/a":    "up.example.com",
		good:                              "up.example.com",
		good + "?sig=1":                   "up.example.com",
		good + "/?":                       "up.example.com",
		good + "//a//b/":                  "up.example.com",
		good + "/a%2Fb%20c+d=e;f,g:h@i!$&'()*[]~._-": "up.example.com",
		good + "/a/../b/./c":                         "up.example.com",
		good + "/a?b=%zz&c=/?%2F+%20=":               "up.example.com",
		"https://xn--bcher-kva.example/a":            "xn--bcher-kva.example",
		"https://up.example.com./a":                  "up.example.com.",
		"https://127.0.0.1/a":                        "127.0.0.1",
		"https://2130706433/a":                       "2130706433",
		"https://[::1]/a":                            "::1",
		"https://[::1]:443/a":                        "::1",
		"https://a..b/c":                             "a..b",
		"":                                           "",
		"up.example.com/a":                           "",
		"//up.example.com/a":                         "",
		"/a":                                         "",
		"http://up.example.com/a":                    "",
		"ftp://up.example.com/a":                     "",
		"https:up.example.com/a":                     "",
		"https:/up.example.com/a":                    "",
		"https:///a":                                 "",
		"https://:443/a":                             "",
		"https://kim@up.example.com/a":               "",
		"https://up.example.com:443@evil.example/a":  "",
		"https://@up.example.com/a":                  "",
		"https://up.example.com:/a":                  "",
		"https://up.example.com:80/a":                "",
		"https://up.example.com:0443/a":              "",
		"https://up.example.com:8443/a":              "",
		good + "/a#":                                 "",
		good + "/a#b":                                "",
		good + "/a b":                                "",
		" " + good + "/a":                            "",
		good + "/a ":                                 "",
		good + "/a\n":                                "",
		good + "/a\tb":                               "",
		good + "/a\x00":                              "",
		good + "/a\x7f":                              "",
		good + "/\u00e9":                             "",
		"https://b\u00fccher.example/a":              "",
		`https://evil.example\@up.example.com/a`:     "",
		good + `/a"b`:                                "",
		good + "/a<b":                                "",
		good + "/a>b":                                "",
		good + "/a^b":                                "",
		good + "/a`b":                                "",
		good + "/a{b":                                "",
		good + "/a|b":                                "",
		good + "/a}b":                                "",
		good + "/a%zz":                               "",
		good + "/a%2":                                "",
		"https://up%2eexample.com/a":                 "",
		"https://%75p.example.com/a":                 "",
		"https://up.example.com%C3%A9/a":             "",
		"https://[fe80::1%25en0]/a":                  "",
		"https://[::1/a":                             "",
		good + "/" + strings.Repeat("a", 8192-len(good)-1):   "up.example.com",
		good + "/" + strings.Repeat("a", 8192-len(good)):     "",
		good + "/?" + strings.Repeat("%2F", 2000) + "&x=a+b": "up.example.com",
	} {
		if got, ok := AddressHost(address); got != want || ok != (want != "") {
			t.Errorf("AddressHost(%.80q) = %q, %v, want %q", address, got, ok, want)
		}
	}
}

// TestValidHost pins what a document may list as the host of upload
// addresses: a name, or every name below one, never an address in digits.
func TestValidHost(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("a", 63)
	long := strings.Repeat(label+".", 3) + strings.Repeat("a", 61)
	for entry, want := range map[string]bool{
		"uploads.example.com": true, "*.blobstore.apple.com": true, "a.b": true, "*.a.b": true, "a-1.b2": true,
		"xn--bcher-kva.example": true, label + ".example": true, long: true, "1.2.3.a": true,
		"": false, "localhost": false, "*": false, "*.com": false, "*.": false, "**.a.b": false, "a.*.b": false, "*a.b": false,
		"a.*": false, "*.*.a.b": false, "Uploads.example.com": false, "a..b": false, ".a.b": false, "a.b.": false, "-a.b": false,
		"a-.b": false, "a_b.c": false, "a.b:443": false, "https://a.b": false, "a.b/c": false, "a b.c": false, "b\u00fccher.example": false,
		label + "a.example": false, long + "a": false, "127.0.0.1": false, "1.2": false, "a.1": false, "[::1]": false, "::1": false, "kim@a.b": false,
	} {
		if got := ValidHost(entry); got != want {
			t.Errorf("ValidHost(%q) = %v, want %v", entry, got, want)
		}
	}
}

// TestTakesHost pins the match of a host against the entries of a document:
// a name takes itself alone, and a wildcard every host below its name at any
// depth and never the name itself or one that only ends like it.
func TestTakesHost(t *testing.T) {
	t.Parallel()
	hosts := []string{"uploads.example.com", "*.blobstore.apple.com"}
	for host, want := range map[string]bool{
		"uploads.example.com": true, "a.blobstore.apple.com": true, "a.b.c.blobstore.apple.com": true,
		"*.blobstore.apple.com": true, "*.a.blobstore.apple.com": true, // an entry that another one covers
		"blobstore.apple.com": false, ".blobstore.apple.com": false, "evilblobstore.apple.com": false, "blobstore.apple.com.evil.example": false,
		"a.blobstore.apple.com.evil.example": false, "a.uploads.example.com": false, "example.com": false, "a.blobstore.apple.com.": false,
		"uploads.example.com.": false, "127.0.0.1": false, "::1": false, "": false, "*.apple.com": false, "*.uploads.example.com": false,
	} {
		if got := TakesHost(hosts, host); got != want {
			t.Errorf("TakesHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// TestHostWords pins how a sentence names the hosts of a document.
func TestHostWords(t *testing.T) {
	t.Parallel()
	for want, hosts := range map[string][]string{
		"":                                   nil,
		"uploads.example.com":                {"uploads.example.com"},
		"any host below blobstore.apple.com": {"*.blobstore.apple.com"},
		"uploads.example.com or any host below blobstore.apple.com":                                {"uploads.example.com", "*.blobstore.apple.com"},
		"any host below blobstore.apple.com, uploads.example.com or any host below s3.example.com": {"*.blobstore.apple.com", "uploads.example.com", "*.s3.example.com"},
	} {
		if got := HostWords(hosts); got != want {
			t.Errorf("HostWords(%q) = %q, want %q", hosts, got, want)
		}
	}
}
