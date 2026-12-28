package manager

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/strazahq/straza/internal/filesend"
)

// An upload address counts only when this server's API answered it to a call
// through Straza. A storage host serves every customer of its vendor, so a
// text that an agent reads could name an address of a stranger there, and the
// hosts of the document alone would let it pass. A colleague could plant an
// address of their own account too. Straza proves the origin with a mark: as it
// hands on an answer it appends a fragment to the address in it, and it takes an
// address with the right one alone, from the user whose call got it. It keeps
// nothing, so the proof holds across replicas and restarts.

// addressMarks makes and checks the marks of one server's addresses for one
// user. Without a key or a user it makes no mark and takes none.
type addressMarks struct {
	key  []byte // shared by every replica
	app  string // the server's app ID
	user string // the user ID of the caller
}

// by answers m for the calls of user.
func (m addressMarks) by(user string) addressMarks {
	m.user = user
	return m
}

// works reports whether m can make and take a mark.
func (m addressMarks) works() bool { return len(m.key) > 0 && m.user != "" }

// markWord begins a mark, so that a reader sees whose it is, and AddressMark
// is how it stands in an address.
const (
	markWord    = "straza-"
	AddressMark = "#" + markWord
)

// maxAnswerMarks is the most addresses of one answer that get a mark.
const maxAnswerMarks = 100

// of answers the mark of address, which follows its #: markWord and the first
// 16 bytes of an HMAC-SHA256 over the app ID, a NUL, the user ID, a NUL and the
// address. No ID holds a NUL, so no two of them give the same text.
func (m addressMarks) of(address string) string {
	mac := hmac.New(sha256.New, m.key)
	mac.Write([]byte(m.app + "\x00" + m.user + "\x00" + address))
	return markWord + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// right reports, in constant time, whether mark is the one of address.
func (m addressMarks) right(address, mark string) bool {
	return m.works() && subtle.ConstantTimeCompare([]byte(m.of(address)), []byte(mark)) == 1
}

// put answers the text of the answer body with a mark behind each address
// that stands at a place of top and that a tool takes from there, at most
// maxAnswerMarks of them. Every other byte stays, and an answer that is no
// JSON stays whole. A text counts for its exact place and never for what it
// looks like, because an API can echo a text that the agent sent.
func (m addressMarks) put(top *restPlace, body []byte) string {
	if top == nil || !m.works() || !json.Valid(body) {
		return string(body)
	}
	w := &placeWalk{body: body, marks: m}
	w.value(top)
	var out strings.Builder
	out.Grow(len(body) + len(w.found)*(len(AddressMark)+22))
	from := 0
	for _, f := range w.found {
		out.Write(body[from:f.end])
		out.WriteString("#" + f.mark)
		from = f.end
	}
	out.Write(body[from:])
	return out.String()
}

// restPlace is one step of the places at which an answer holds addresses, as
// a tree from the outside in.
type restPlace struct {
	names map[string]*restPlace // below the properties of an object
	entry *restPlace            // below the entries of a list
	hosts [][]string            // of each tool that takes the address here
}

// add puts the place steps below n, whose addresses a tool takes at hosts.
func (n *restPlace) add(steps, hosts []string) {
	for _, s := range steps {
		next := n.entry
		if s != "" {
			next = n.names[s]
		}
		if next == nil {
			next = &restPlace{}
			if s == "" {
				n.entry = next
			} else {
				if n.names == nil {
					n.names = map[string]*restPlace{}
				}
				n.names[s] = next
			}
		}
		n = next
	}
	n.hosts = append(n.hosts, hosts)
}

// takes reports whether a tool takes address from the place n.
func (n *restPlace) takes(address string) bool {
	for _, hosts := range n.hosts {
		if hostFault(address, hosts) == addressSound {
			return true
		}
	}
	return false
}

// maxEscaped is how many bytes JSON takes at most for one byte of a text.
const maxEscaped = 6

// placeWalk reads an answer once from its start to its end. It goes down only
// where a place goes, which bounds its depth by the document's, and passes
// over everything else, so it keeps nothing that grows with the answer. The
// answer is valid JSON.
type placeWalk struct {
	body  []byte
	at    int
	marks addressMarks
	found []markAt
}

// markAt is a mark and the offset of the closing quote it goes in front of.
type markAt struct {
	end  int
	mark string
}

// space passes over white space.
func (w *placeWalk) space() {
	for w.at < len(w.body) && strings.IndexByte(" \t\r\n", w.body[w.at]) >= 0 {
		w.at++
	}
}

// value reads the next value, which stands at n, or at no place for nil.
func (w *placeWalk) value(n *restPlace) {
	w.space()
	c := w.body[w.at]
	switch {
	case c == '"':
		if text, ok := w.text(filesend.MaxAddress, n != nil && len(n.hosts) > 0 && len(w.found) < maxAnswerMarks); ok && n.takes(text) {
			w.found = append(w.found, markAt{end: w.at - 1, mark: w.marks.of(text)})
		}
	case c == '{' && n != nil && n.names != nil, c == '[' && n != nil && n.entry != nil:
		w.at++
		for w.space(); w.body[w.at] != c+2; w.space() { // } and ] stand two behind { and [
			next := n.entry
			if c == '{' {
				name, _ := w.text(maxRestPlace, true)
				next = n.names[name]
				w.space()
				w.at++ // the colon
			}
			w.value(next)
			if w.space(); w.body[w.at] == ',' {
				w.at++
				w.space()
			}
		}
		w.at++
	default:
		w.pass()
	}
}

// pass passes over a value that is no text and holds no place.
func (w *placeWalk) pass() {
	for depth := 0; w.at < len(w.body); w.at++ {
		switch w.body[w.at] {
		case '"':
			w.text(0, false)
			w.at--
		case '[', '{':
			depth++
		case ']', '}':
			if depth--; depth < 0 {
				return
			}
		case ',':
			if depth == 0 {
				return
			}
		}
	}
}

// text passes over the text that begins here. With read it answers the text,
// and false for one that is longer than limit bytes.
func (w *placeWalk) text(limit int, read bool) (string, bool) {
	start := w.at
	escaped := false
	for w.at++; w.body[w.at] != '"'; w.at++ {
		if w.body[w.at] == '\\' {
			escaped = true
			w.at++
		}
	}
	w.at++
	switch raw := w.body[start+1 : w.at-1]; {
	case !read || len(raw) > limit*maxEscaped || !escaped && len(raw) > limit:
		return "", false
	case !escaped:
		return string(raw), true
	}
	var s string
	err := json.Unmarshal(w.body[start:w.at], &s)
	return s, err == nil && len(s) <= limit
}
