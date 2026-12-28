// Package redact holds the shared, conservative credential-shape battery used
// wherever Straza must scrub secrets before showing text to a human or storing
// a preview: the conversation-capture redactor (internal/agentguard), the
// captured-content leak detector (internal/sentinel), and the approval args
// preview. The patterns are deliberately narrow (recognizable credential
// shapes only) because a false positive destroys the utility of the text it
// scrubs.
//
// The shapes below are the single source of truth for every caller, and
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
	// GitHubFineGrained is a fine-grained personal access token of GitHub.
	GitHubFineGrained = regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`)
	// BearerToken masks an Authorization: Bearer value.
	BearerToken = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{16,}`)
	// PEMBlock matches a COMPLETE PEM block (BEGIN…END), so redaction masks the
	// key body, not just its header. The leak detector uses a header-only
	// matcher instead (see the package doc).
	PEMBlock = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?-----END [^-]+-----`)
	// StrazaToken matches a Straza scim/api token (wst_/wat_).
	StrazaToken = regexp.MustCompile(`w(?:st|at)_[A-Za-z0-9_-]{20,}`)
	// SignedAddress matches the parameter that signs an address, such as one
	// an API hands out for an upload, which works as a password for whoever
	// has the address. Its group is what a mask leaves in view: the ? or the &
	// and the parameter's name.
	SignedAddress = regexp.MustCompile(`(?i)([?&](?:X-Amz-Signature|X-Amz-Security-Token|X-Goog-Signature|Signature|sig)=)[A-Z0-9%+/=_.~-]{16,}`)
)

// Pattern is one labeled matcher in the redaction battery.
type Pattern struct {
	Label string
	Re    *regexp.Regexp
}

// Mask answers s with every match of the pattern written as Mark, behind the
// group of the pattern when it has one.
func (p Pattern) Mask(s string) string { return p.Re.ReplaceAllString(s, "${1}"+Mark) }

// Patterns is the ordered redaction battery. The order is fixed, so the
// output of Redact stays byte-stable.
var Patterns = []Pattern{
	{"AWS access key id", AWSKey},
	{"GitHub token", GitHubToken},
	{"GitHub fine-grained token", GitHubFineGrained},
	{"bearer token", BearerToken},
	{"PEM block", PEMBlock},
	{"Straza token", StrazaToken},
	{"signed address", SignedAddress},
}

// Redact masks every recognizable credential shape in s with Mark.
func Redact(s string) string {
	for _, p := range Patterns {
		s = p.Mask(s)
	}
	return s
}

// Shown is Redact for text a person reads before deciding, such as the
// preview and the summary of an approval. Two matchers are narrower there,
// because a mask must not hide part of a command from that person: a bearer
// value is masked only when spaces or tabs alone stand between it and the
// word bearer and it does not start with a hyphen, and an AWS key id that is
// a label of a dotted name, such as a host name, stays. A signed address stays
// whole, because a shell ends a command at an & and reads what follows as an
// assignment, whose value the person must see. Audit records and logs keep
// Redact, because nobody approves from them.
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
// ones, and the matches of SignedAddress as they are.
func maskShown(s string, re *regexp.Regexp) string {
	switch re {
	case BearerToken:
		return bearerShown.ReplaceAllString(s, Mark)
	case AWSKey:
		return maskAWSKeys(s)
	case SignedAddress:
		return s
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

// offending reports whether r is a character that a reader of the text cannot
// see, so Neutralize writes it as its escape: every one that
// unicode.IsGraphic refuses, such as a control, a direction mark, a tag, a
// private use or an unassigned character, and the ones that count as graphic
// and draw nothing or only a blank. They let an agent make the shown call
// differ from the real one. A line break and a tab stay, since commands and
// indented JSON hold them, and so does a sign that people read (readSign). A
// look-alike letter is not judged here: the audit record keeps the call. The
// console escapes the same characters (hidden_test.go names the shared list).
func offending(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r == 0x2800 || r == 0xFFFC: // the Braille blank, the object replacement character
		return true
	case unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r):
		return true
	}
	return !unicode.IsGraphic(r) && !readSign(r)
}

// readSign reports whether r is one of the few format characters that draw a
// sign, such as the Arabic end of a verse. The Syriac abbreviation mark is
// out, because it draws nothing after a letter of another script.
func readSign(r rune) bool {
	return unicode.Is(unicode.Prepended_Concatenation_Mark, r) && r != 0x070F
}

// variationSelector reports whether r is a character that only chooses the
// form of the one before it.
func variationSelector(r rune) bool {
	return unicode.Is(unicode.Variation_Selector, r)
}

// selects reports whether the variation selector r chooses the form of last,
// the character kept before it, which is 0 at the start of the text and
// after an escape. A Mongolian one does so after a character of that script,
// U+FE00 to U+FE0F after any character beyond ASCII, such as an emoji, and
// one of the rest only after an ideograph. A selector after another one
// chooses nothing, and a run of them behind an emoji can carry a whole text
// that nobody sees, so Neutralize escapes every selector that does not
// select.
func selects(r, last rune) bool {
	switch {
	case last < utf8.RuneSelf || variationSelector(last):
		return false
	case r < 0xFE00:
		return unicode.Is(unicode.Mongolian, last)
	case r <= 0xFE0F:
		return true
	}
	return unicode.Is(unicode.Han, last)
}

// Neutralize makes s safe to render verbatim in a mono block: every offending
// code point (see offending) and every variation selector that draws nothing
// (see selects) becomes its uniform visible escape `\uXXXX`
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
	last := rune(0) // the character kept last, see selects
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02X`, s[i])
			last = 0
		case offending(r) || variationSelector(r) && !selects(r, last):
			if hi, lo := utf16.EncodeRune(r); hi != unicode.ReplacementChar {
				fmt.Fprintf(&b, `\u%04X\u%04X`, hi, lo)
			} else {
				fmt.Fprintf(&b, `\u%04X`, r)
			}
			last = 0
		default:
			b.WriteString(s[i : i+size])
			last = r
		}
		i += size
	}
	return b.String()
}

func needsNeutralize(s string) bool {
	last := rune(0)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || offending(r) || variationSelector(r) && !selects(r, last) {
			return true
		}
		last = r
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
