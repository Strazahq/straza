// Package redact holds the shared, conservative credential-shape battery used
// wherever Straza must scrub secrets before showing text to a human or storing
// a preview: the conversation-capture redactor (internal/agentguard), the
// captured-content leak detector (internal/sentinel), and the approval args
// preview. The patterns are deliberately narrow (recognizable credential
// shapes only) because a false positive destroys the utility of the text it
// scrubs.
//
// The five shapes below are the single source of truth for every caller, and
// Shown narrows two of them for text a person reads before deciding. The
// PEM matcher is intentionally NOT the whole story: redaction masks a COMPLETE
// block (PEMBlock, below) while the leak DETECTOR matches a bare private-key
// header even with no END delimiter. The jobs differ, so the detector keeps its
// own header matcher rather than sharing this one (both behaviours are pinned
// by their packages' tests).
package redact

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Mark replaces a matched secret in redacted output.
const Mark = "[REDACTED]"

// PreviewMaxBytes caps a stored approval args preview. It is a fixed const:
// a preview is a human glance, not the forensic copy audit already keeps.
const PreviewMaxBytes = 2048

// The shared credential matchers. Conservative shapes only.
var (
	// AWSKey is an AWS access key id.
	AWSKey = regexp.MustCompile(`AKIA[0-9A-Z]{16}`)
	// GitHubToken covers the ghp_/gho_/ghu_/ghs_/ghr_ token family.
	GitHubToken = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`)
	// BearerToken masks an Authorization: Bearer value.
	BearerToken = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{16,}`)
	// PEMBlock matches a COMPLETE PEM block (BEGIN…END), so redaction masks the
	// key body, not just its header. The leak detector uses a header-only
	// matcher instead (see the package doc).
	PEMBlock = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?-----END [^-]+-----`)
	// StrazaToken matches a Straza scim/api token (wst_/wat_).
	StrazaToken = regexp.MustCompile(`w(?:st|at)_[A-Za-z0-9_-]{20,}`)
)

// Pattern is one labeled matcher in the redaction battery.
type Pattern struct {
	Label string
	Re    *regexp.Regexp
}

// Patterns is the ordered redaction battery. The order is fixed, so the
// output of Redact stays byte-stable.
var Patterns = []Pattern{
	{"AWS access key id", AWSKey},
	{"GitHub token", GitHubToken},
	{"bearer token", BearerToken},
	{"PEM block", PEMBlock},
	{"Straza token", StrazaToken},
}

// Redact masks every recognizable credential shape in s with Mark.
func Redact(s string) string {
	for _, p := range Patterns {
		s = p.Re.ReplaceAllString(s, Mark)
	}
	return s
}

// Shown is Redact for text a person reads before deciding, such as the
// preview and the summary of an approval. Two matchers are narrower there,
// because a mask must not hide part of a command from that person: a bearer
// value is masked only when spaces or tabs alone stand between it and the
// word bearer and it does not start with a hyphen, and an AWS key id that is
// a label of a dotted name, such as a host name, stays. Audit records and
// logs keep Redact, because nobody approves from them.
func Shown(s string) string {
	for _, p := range Patterns {
		s = maskShown(s, p.Re)
	}
	return s
}

// bearerShown is BearerToken as Shown reads it.
var bearerShown = regexp.MustCompile(`(?i)bearer[ \t]+[A-Za-z0-9._~+/=][A-Za-z0-9._~+/=-]{15,}`)

// maskShown answers s with the matches of re written as Mark, with the
// narrower bearer and AWS key matchers of Shown in place of the shared
// ones.
func maskShown(s string, re *regexp.Regexp) string {
	switch re {
	case BearerToken:
		return bearerShown.ReplaceAllString(s, Mark)
	case AWSKey:
		return maskAWSKeys(s)
	}
	return re.ReplaceAllString(s, Mark)
}

// maskAWSKeys answers s with every AWS key id written as Mark, except one
// that is a label of a dotted name: a dot stands directly before it with a
// letter or digit before that dot, or a dot stands directly after it with a
// letter or digit after that dot.
func maskAWSKeys(s string) string {
	var out strings.Builder
	copied := 0
	for _, m := range AWSKey.FindAllStringIndex(s, -1) {
		if dottedLabel(s, m[0], m[1]) {
			continue
		}
		out.WriteString(s[copied:m[0]])
		out.WriteString(Mark)
		copied = m[1]
	}
	if copied == 0 {
		return s
	}
	out.WriteString(s[copied:])
	return out.String()
}

// dottedLabel reports whether s[start:end] is a label of a dotted name, as
// maskAWSKeys reads one.
func dottedLabel(s string, start, end int) bool {
	if start >= 2 && s[start-1] == '.' {
		if r, _ := utf8.DecodeLastRuneInString(s[:start-1]); unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	if end+1 < len(s) && s[end] == '.' {
		if r, _ := utf8.DecodeRuneInString(s[end+1:]); unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// URL returns s safe to log: userinfo is dropped entirely (user:password@
// forms; NATS client URLs are the live case), a query string is replaced
// by the marker "?…" (Splunk-HEC-style receivers carry their token in the
// query, which is why the sink URL check deliberately allows one), a
// fragment by "#…", and each path segment Capability reads as a generated
// secret by Mark, written %5BREDACTED%5D. Scheme, host, and the rest of the
// path survive; that is what an operator greps a boot log for.
// An unparseable value returns a fixed placeholder, never the raw input:
// the parse failure is exactly when we cannot say which part is secret.
func URL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "<unparseable url>"
	}
	u.User = nil
	if p := u.EscapedPath(); Capability(p) {
		segments := strings.Split(p, "/")
		for i, seg := range segments {
			if Capability(seg) {
				segments[i] = url.PathEscape(Mark)
			}
		}
		raw := strings.Join(segments, "/")
		if path, err := url.PathUnescape(raw); err == nil {
			u.Path, u.RawPath = path, raw
		}
	}
	tail := ""
	if u.RawQuery != "" || u.ForceQuery {
		u.RawQuery, u.ForceQuery, tail = "", false, "?…"
	}
	if u.Fragment != "" {
		u.Fragment, u.RawFragment, tail = "", "", tail+"#…"
	}
	return u.String() + tail
}

// URLPattern finds the addresses inside a text: a scheme, "://" and every
// character up to a space, a double quote, an angle bracket or a backtick.
// A single quote may stand inside an address, in a password or a query
// value, so it ends one only as its last character or before a comma or a
// closing bracket, as between the quoted items of a list, and the
// punctuation marks that end a sentence or close a parenthesis end one as
// its last character too.
var URLPattern = regexp.MustCompile("(?i)\\b[a-z][a-z0-9+.-]*://(?:[^\\s\"'<>`]|'[^\\s\"'<>`,)\\]])*[^\\s\"'<>`.,;:)]")

// URLs returns s with every address URLPattern finds in it written as URL
// writes it, so a line of text carries no user information, no query, no
// fragment and no capability in the path of an address.
func URLs(s string) string {
	return URLPattern.ReplaceAllStringFunc(s, URL)
}

// URLPasswords returns s with the password of an address in it written as
// Mark, for an approval preview. The user part of an address runs from a
// "://" to the last @ before the first slash, question mark, number sign,
// space, tab or line break after it, whatever stands before the "://". The
// password is what follows the first colon of the user part. It is masked
// only when every byte of it is an ASCII letter or digit or one of
// - . _ ~ % ! * + = : @ ^ [ ], because those cannot change what a shell
// runs. Any other byte, such as a semicolon, a dollar sign or a quote,
// leaves the address as it is, so the mask never hides part of a command
// from the person who approves it. A comma is out too, because it
// separates the entries of a list, such as a port and a mail address. The
// scheme, the user name, the host, the path, the query and the fragment
// stay, because that person must see where the call goes, which is why URL
// does not fit here.
func URLPasswords(s string) string {
	var out strings.Builder
	copied := 0
	for from := 0; ; {
		i := strings.Index(s[from:], "://")
		if i < 0 {
			break
		}
		// The span of one address ends at the slash of the next "://" at
		// the latest, so the spans never overlap and the scan stays linear.
		start := from + i + len("://")
		end := len(s)
		if j := strings.IndexAny(s[start:], "/?# \t\n\r"); j >= 0 {
			end = start + j
		}
		if at := strings.LastIndexByte(s[start:end], '@'); at > 0 {
			colon := strings.IndexByte(s[start:start+at], ':')
			if colon >= 0 && colon < at-1 && shellInert(s[start+colon+1:start+at]) {
				out.WriteString(s[copied : start+colon+1])
				out.WriteString(Mark)
				copied = start + at
			}
		}
		from = start
	}
	if copied == 0 {
		return s
	}
	out.WriteString(s[copied:])
	return out.String()
}

// shellInert reports whether every byte of password is one URLPasswords
// may hide: an ASCII letter or digit, or one of - . _ ~ % ! * + = : @ ^ [ ].
func shellInert(password string) bool {
	for i := 0; i < len(password); i++ {
		c := password[i]
		alnum := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		if !alnum && strings.IndexByte("-._~%!*+=:@^[]", c) < 0 {
			return false
		}
	}
	return true
}

// Host returns only scheme://host of s, the push-endpoint idiom, where the
// PATH is the secret (an RFC 8030 push resource path is a per-subscription
// capability). Unparseable values return a fixed placeholder.
func Host(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "<unparseable url>"
	}
	return u.Scheme + "://" + u.Host
}

// SanitizeURLError rewrites err when it IS a *url.Error so its embedded URL
// is redacted via redactURL (URL for general targets, Host for
// capability-path endpoints). net/http wraps every transport failure in
// *url.Error, whose Error() prints the FULL request URL, so a failing
// webhook sink or push endpoint would otherwise echo its token into the log
// on every retry. Call it directly on http.Client.Do's error, BEFORE adding
// outer context: it deliberately touches only a top-level *url.Error (a
// wrapped one would mean dropping someone else's context to reach it) and
// returns anything else unchanged. The rebuilt error keeps the same
// *url.Error type and the same inner error, so errors.As(*url.Error),
// errors.Is(context.DeadlineExceeded) and friends keep working; only the
// printed URL changes.
func SanitizeURLError(err error, redactURL func(string) string) error {
	ue, ok := err.(*url.Error) //nolint:errorlint // top-level only, by design (see doc)
	if !ok {
		return err
	}
	return &url.Error{Op: ue.Op, URL: redactURL(ue.URL), Err: ue.Err}
}

// offending reports whether r is a display-hostile code point that must be
// escaped before the text is rendered verbatim in a mono block: a C0/C1 control
// (except \n and \t, which are legitimate in JSON indent and multiline
// commands), a bidi control, a zero-width/invisible mark, a line or paragraph
// separator, or a character that draws only a blank. These let an agent
// make the DISPLAYED call differ from the real one (ANSI rewrites, RLO
// reordering, hidden joiners), defeating informed consent. Homoglyphs are
// deliberately out of scope (the honesty line + audit carry that residual risk).
func offending(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20: // C0 controls (incl. ESC, CR)
		return true
	case r >= 0x80 && r <= 0x9F: // C1 controls
		return true
	case r >= 0x202A && r <= 0x202E: // bidi embeddings/overrides
		return true
	case r >= 0x2066 && r <= 0x2069: // bidi isolates
		return true
	case r >= 0x2061 && r <= 0x2064: // invisible operators
		return true
	case r >= 0xE0000 && r <= 0xE007F: // tag characters
		return true
	}
	switch r {
	case 0x061C, 0x200E, 0x200F, // bidi marks (ALM, LRM, RLM)
		0x00AD, 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF, // soft hyphen, zero-width / invisible
		0x2028, 0x2029, // line and paragraph separators
		0x034F, 0x180E, // combining grapheme joiner, Mongolian vowel separator
		0x115F, 0x1160, 0x3164, 0xFFA0, 0x2800: // Hangul fillers, Braille blank
		return true
	}
	return false
}

// variationSelector reports whether r is one of U+FE00 to U+FE0F, which
// choose the form of the character before them. Neutralize escapes one after
// an ASCII character, after an escape and at the start of the text, where it
// draws nothing, and keeps one after any other character, so an emoji keeps
// its form.
func variationSelector(r rune) bool { return r >= 0xFE00 && r <= 0xFE0F }

// Neutralize makes s safe to render verbatim in a mono block: every offending
// code point (see offending) and every variation selector that draws nothing
// (see variationSelector) becomes its uniform visible escape `\uXXXX`
// (uppercase 4-hex), above U+FFFF the two escapes of its UTF-16 surrogate
// pair, as JSON reads them, and each byte of invalid UTF-8 becomes `\xNN`.
// Benign text (including \n and \t) is untouched. The result is inert ASCII
// wherever the input was dangerous, so a truncation cut through an escape only
// ever leaves harmless ASCII, never re-exposes the original character.
func Neutralize(s string) string {
	if !needsNeutralize(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	// afterASCII says that the character written last is ASCII, as the
	// start of the text and every escape count.
	afterASCII := true
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02X`, s[i])
			afterASCII = true
		case offending(r) || afterASCII && variationSelector(r):
			if hi, lo := utf16.EncodeRune(r); hi != unicode.ReplacementChar {
				fmt.Fprintf(&b, `\u%04X\u%04X`, hi, lo)
			} else {
				fmt.Fprintf(&b, `\u%04X`, r)
			}
			afterASCII = true
		default:
			b.WriteString(s[i : i+size])
			afterASCII = r < utf8.RuneSelf
		}
		i += size
	}
	return b.String()
}

func needsNeutralize(s string) bool {
	afterASCII := true
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || offending(r) || afterASCII && variationSelector(r) {
			return true
		}
		afterASCII = r < utf8.RuneSelf
		i += size
	}
	return false
}

// NeutralizeLine is Neutralize for a text shown as one line, such as the
// summary of an approval: a line break and a tab are escaped as well, as
// `\u000A` and `\u0009`, so the text cannot draw a line or a column of its own.
func NeutralizeLine(s string) string {
	return lineBreaksAndTabs.Replace(Neutralize(s))
}

var lineBreaksAndTabs = strings.NewReplacer("\n", `\u000A`, "\t", `\u0009`)

// Preview returns a bounded, redaction-first, display-safe preview of raw for a
// human glance on an approval surface. The pipeline is redact → neutralize →
// measure → cap: secrets are masked as Shown masks them and display-hostile
// code points escaped BEFORE the length is taken, so a secret or a bidi trick
// straddling the truncation cut is neutralized first (never half-stored) and
// bytes reflects the FINAL displayable size: the redacted+neutralized length
// before truncation, NOT the raw size and NOT the audit copy's size. When that
// exceeds max the middle is elided around a "\n...[N bytes elided]...\n"
// marker with a ~3:1 head:tail split, and truncated is true. The result never
// exceeds max bytes and never splits a UTF-8 rune. max <= 0 disables the cap.
func Preview(raw string, max int) (preview string, truncated bool, bytes int) {
	return capMiddle(Neutralize(Shown(raw)), max)
}

// capMiddle is the cut of Preview on text that is already redacted and
// neutralized.
func capMiddle(red string, max int) (preview string, truncated bool, bytes int) {
	bytes = len(red)
	if max <= 0 || bytes <= max {
		return red, false, bytes
	}
	// Reserve the marker at its widest (N up to the full redacted length) so the
	// assembled head+marker+tail can never exceed max even after rune-safe cuts
	// shrink the kept slices (which only grows N, never the reserved width).
	reserve := len(fmt.Sprintf("\n...[%d bytes elided]...\n", bytes))
	room := max - reserve
	if room < 0 {
		room = 0
	}
	head := room * 3 / 4 // ~3:1 so the head (tool name, first args) dominates
	tail := room - head
	headStr := safeHead(red, head)
	tailStr := safeTail(red, tail)
	elided := bytes - len(headStr) - len(tailStr)
	marker := fmt.Sprintf("\n...[%d bytes elided]...\n", elided)
	return headStr + marker + tailStr, true, bytes
}

// safeHead returns the longest prefix of s at most n bytes long that ends on a
// UTF-8 rune boundary.
func safeHead(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// safeTail returns the longest suffix of s at most n bytes long that starts on
// a UTF-8 rune boundary.
func safeTail(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
