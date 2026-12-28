package policy

import (
	"fmt"
	gopath "path"
	"regexp"
	"strings"
)

// matcher is one compiled pattern. literalPrefix enables cheap rejection
// before the regex runs; the p99<100µs latency budget depends on it.
type matcher struct {
	src           string
	literalPrefix string
	re            *regexp.Regexp
}

func (m *matcher) match(s string) bool {
	if m.literalPrefix != "" && !strings.HasPrefix(s, m.literalPrefix) {
		return false
	}
	return m.re.MatchString(s)
}

func matchAny(ms []matcher, s string) bool {
	for i := range ms {
		if ms[i].match(s) {
			return true
		}
	}
	return false
}

func matchAnyOf(ms []matcher, subjects []string) bool {
	for i := range ms {
		for _, s := range subjects {
			if ms[i].match(s) {
				return true
			}
		}
	}
	return false
}

// compileTextPattern compiles a command/toolName pattern: glob where `*`
// crosses everything and `?` is one rune, or `re:`-prefixed anchored regex
// (SPEC.md §4).
func compileTextPattern(p string) (matcher, error) {
	if rest, ok := strings.CutPrefix(p, "re:"); ok {
		re, err := regexp.Compile("(?s)^(?:" + rest + ")$")
		if err != nil {
			return matcher{}, fmt.Errorf("pattern %q: %w", p, err)
		}
		return matcher{src: p, re: re}, nil
	}
	var sb strings.Builder
	sb.WriteString("(?s)^")
	prefix, inPrefix := "", true
	for _, r := range p {
		switch r {
		case '*':
			sb.WriteString(".*")
			inPrefix = false
		case '?':
			sb.WriteString(".")
			inPrefix = false
		default:
			sb.WriteString(regexp.QuoteMeta(string(r)))
			if inPrefix {
				prefix += string(r)
			}
		}
	}
	sb.WriteString("$")
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return matcher{}, fmt.Errorf("pattern %q: %w", p, err)
	}
	return matcher{src: p, literalPrefix: prefix, re: re}, nil
}

// compilePathPattern compiles a path glob: `**/` spans zero or more
// directories, `**` crosses `/`, `*`/`?` stay within a segment. A pattern is
// matched against both cleaned forms of a path (pathForms). A glob writes a
// Windows path either way, so its backslashes become slashes and its drive
// letter lowercase, as a call's path is cleaned. An `re:` pattern is used as
// written (SPEC.md §4).
func compilePathPattern(p string) (matcher, error) {
	if rest, ok := strings.CutPrefix(p, "re:"); ok {
		re, err := regexp.Compile("(?s)^(?:" + rest + ")$")
		if err != nil {
			return matcher{}, fmt.Errorf("pattern %q: %w", p, err)
		}
		return matcher{src: p, re: re}, nil
	}
	src := p
	p = slashed(p)
	var sb strings.Builder
	sb.WriteString("(?s)^")
	prefix, inPrefix := "", true
	i := 0
	if hasDrive(p) {
		// Either case, because cleaning can uncover a drive that slashed
		// did not see at the start of a call's path.
		sb.WriteString("[" + p[:1] + strings.ToUpper(p[:1]) + "]")
		i, inPrefix = 1, false
	}
	for i < len(p) {
		switch {
		case strings.HasPrefix(p[i:], "**/"):
			sb.WriteString("(?:.*/)?")
			i += 3
			inPrefix = false
		case strings.HasPrefix(p[i:], "**"):
			sb.WriteString(".*")
			i += 2
			inPrefix = false
		case p[i] == '*':
			sb.WriteString("[^/]*")
			i++
			inPrefix = false
		case p[i] == '?':
			sb.WriteString("[^/]")
			i++
			inPrefix = false
		default:
			// The byte as it is: string(p[i]) would turn each byte of a
			// letter such as ž into a character of its own.
			sb.WriteString(regexp.QuoteMeta(p[i : i+1]))
			if inPrefix {
				prefix += p[i : i+1]
			}
			i++
		}
	}
	sb.WriteString("$")
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return matcher{}, fmt.Errorf("pattern %q: %w", src, err)
	}
	return matcher{src: src, literalPrefix: prefix, re: re}, nil
}

// workspaceLiteral stands for the workspace in the second form of a path, so
// `${workspace}/**` patterns compile once, not per session.
const workspaceLiteral = "${workspace}"

// pathForms cleans a path for matching and returns the forms a pattern may
// match: the path itself, resolved against the workspace when relative, and
// for one inside the workspace also its name under ${workspace}. Both count,
// because a deny on a folder must hold for an agent that works in it. A path
// on a file share starts with its name with two slashes. The name with one
// stays for a pattern written that way, since cleaning always left one.
func pathForms(p, workspace string) []string {
	cp := normalize(p)
	ws := normalize(workspace)
	share := strings.HasPrefix(slashed(p), "//")
	if !isAbs(cp) && ws != "" {
		cp = gopath.Clean(ws + "/" + cp)
		share = strings.HasPrefix(slashed(workspace), "//")
	}
	forms := make([]string, 0, 3)
	if share {
		forms = append(forms, "/"+cp)
	}
	forms = append(forms, cp)
	switch {
	case ws == "":
	case cp == ws:
		forms = append(forms, workspaceLiteral)
	case strings.HasPrefix(cp, ws+"/"):
		forms = append(forms, workspaceLiteral+cp[len(ws):])
	}
	return forms
}

func normalize(p string) string {
	if p == "" {
		return ""
	}
	return gopath.Clean(slashed(p))
}

// slashed writes a Windows path with slashes and a lowercase drive letter.
func slashed(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if hasDrive(p) {
		p = strings.ToLower(p[:1]) + p[1:]
	}
	return p
}

func hasDrive(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ('a' <= p[0] && p[0] <= 'z' || 'A' <= p[0] && p[0] <= 'Z')
}

func isAbs(p string) bool {
	return strings.HasPrefix(p, "/") || (len(p) >= 3 && p[1] == ':' && p[2] == '/')
}

// shellWords splits a command line into words honoring ”, "" and \ escapes
// (SPEC.md §4: argv-joined and token-level command matching).
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inSingle, inDouble, escaped, started := false, false, false, false
	flush := func() {
		if started {
			words = append(words, cur.String())
			cur.Reset()
			started = false
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			started = true
		case r == '\\' && !inSingle:
			escaped = true
			started = true
		case r == '\'' && !inDouble:
			inSingle = !inSingle
			started = true
		case r == '"' && !inSingle:
			inDouble = !inDouble
			started = true
		case (r == ' ' || r == '\t' || r == '\n' || r == '\r') && !inSingle && !inDouble:
			flush()
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	flush()
	return words
}

// attestation ranks for require.attestation minimums.
var attestationRank = map[string]int{"none": 0, "advisory": 1, "managed": 2}

// harnessConstraint is a parsed require.harness entry.
type harnessConstraint struct {
	name       string
	minVersion string // "" = any version
}

func (c harnessConstraint) satisfiedBy(harness string) bool {
	name, version, _ := strings.Cut(harness, "/")
	if name != c.name {
		return false
	}
	if c.minVersion == "" {
		return true
	}
	return versionGE(version, c.minVersion)
}

// versionGE compares dotted numeric versions; non-numeric suffixes within a
// segment are ignored ("2.1.0-beta" → 2.1.0), missing segments are zero.
func versionGE(v, minV string) bool {
	vp, mp := strings.Split(v, "."), strings.Split(minV, ".")
	for i := 0; i < len(vp) || i < len(mp); i++ {
		a, b := 0, 0
		if i < len(vp) {
			a = leadingInt(vp[i])
		}
		if i < len(mp) {
			b = leadingInt(mp[i])
		}
		if a != b {
			return a > b
		}
	}
	return true
}

func leadingInt(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}
