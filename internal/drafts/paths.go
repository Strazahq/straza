package drafts

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// pathStep is one step of the path to a node: a mapping's key when index is
// stepKey, a list item's index when it is not negative, or, when index is
// stepName, the name in key of an entry the secret scan names by it. A walk
// keeps its path as steps and writes it only for a place it names, so a
// node it passes costs no path.
type pathStep struct {
	key   string
	index int
}

// The index of a step that is no list index.
const (
	stepKey  = -1
	stepName = -2
)

// pathText writes path as a finding names a place: each key after a dot,
// none before the first text, and each index or name in brackets.
func pathText(path []pathStep) string {
	return string(appendPath(nil, path))
}

// appendPath is dst with the text of path written after it, as pathText
// writes it.
func appendPath(dst []byte, path []pathStep) []byte {
	for _, step := range path {
		dst = appendStep(dst, step, len(dst) > 0)
	}
	return dst
}

// appendStep is dst with the text of step written after it, a key after a
// dot when dot is set.
func appendStep(dst []byte, step pathStep, dot bool) []byte {
	switch {
	case step.index >= 0:
		dst = append(dst, '[')
		dst = strconv.AppendInt(dst, int64(step.index), 10)
		return append(dst, ']')
	case step.index == stepName:
		dst = append(append(dst, '['), step.key...)
		return append(dst, ']')
	case dot:
		dst = append(dst, '.')
	}
	return append(dst, step.key...)
}

// stepNode is one step of a path the secret scan keeps after its walk moved
// on, for a place a hit names, under the steps before it.
type stepNode struct {
	parent *stepNode
	step   pathStep
}

// appendChain is dst with the text of the kept path c written after it.
func appendChain(dst []byte, c *stepNode) []byte {
	if c == nil {
		return dst
	}
	dst = appendChain(dst, c.parent)
	return appendStep(dst, c.step, len(dst) > 0)
}

// placeKind is the kind of place a secret hit names.
type placeKind uint8

// The kinds of place: the scan's path, a key of the mapping at the scan's
// path, a comment on a line, and a line of the raw text.
const (
	atPath placeKind = iota
	atKey
	atComment
	atLine
)

// secretSpot is one place secret hits name: its kind, its line for a
// comment or a line, for the others the path it writes, kept as steps,
// and the hash it is keyed by.
type secretSpot struct {
	kind placeKind
	line int
	path *stepNode
	hash uint64
}

// The FNV-1a hash the scan keys its places by.
const (
	fnvOffset uint64 = 14695981039346656037
	fnvPrime  uint64 = 1099511628211
)

// fnv is h with the bytes b hashed in.
func fnv(h uint64, b []byte) uint64 {
	for _, c := range b {
		h = (h ^ uint64(c)) * fnvPrime
	}
	return h
}

// push adds step to the scan's path, with the hash of the text it writes,
// and pop takes its last step off. A segment never reads empty, so a dot
// stands before every key but the first.
func (s *secretScan) push(step pathStep) {
	h := fnvOffset
	if n := len(s.hashes); n > 0 {
		h = s.hashes[n-1]
	}
	var buf [96]byte
	s.hashes = append(s.hashes, fnv(h, appendStep(buf[:0], step, len(s.steps) > 0)))
	s.steps = append(s.steps, step)
	s.chain = append(s.chain, nil)
}

func (s *secretScan) pop() {
	n := len(s.steps) - 1
	s.steps, s.hashes, s.chain = s.steps[:n], s.hashes[:n], s.chain[:n]
}

// at reports whether the scan's path writes path, a path of keys alone,
// compared step by step so that no text is written.
func (s *secretScan) at(path string) bool {
	rest, ok := path, true
	for i, step := range s.steps {
		if i > 0 {
			rest, ok = strings.CutPrefix(rest, ".")
		}
		if !ok || step.index != stepKey {
			return false
		}
		if rest, ok = strings.CutPrefix(rest, step.key); !ok {
			return false
		}
	}
	return rest == ""
}

// under reports whether the text of the scan's path starts with prefix,
// writing no more of it than prefix needs.
func (s *secretScan) under(prefix string) bool {
	var buf [96]byte
	text := buf[:0]
	for _, step := range s.steps {
		if len(text) >= len(prefix) {
			break
		}
		text = appendStep(text, step, len(text) > 0)
	}
	return len(text) >= len(prefix) && string(text[:len(prefix)]) == prefix
}

// placeOf answers the key of the place of kind, at line for a comment or a
// line of the raw text and at the scan's path otherwise.
func (s *secretScan) placeOf(kind placeKind, line int) int {
	h := fnvOffset
	switch {
	case !pathKind(kind):
		var buf [20]byte
		h = fnv(h, strconv.AppendInt(buf[:0], int64(line), 10))
	case len(s.hashes) > 0:
		h = s.hashes[len(s.hashes)-1]
	}
	return s.intern(kind, line, (h^uint64(kind))*fnvPrime)
}

// pathKind reports whether a place of kind is named by the scan's path.
func pathKind(kind placeKind) bool { return kind == atPath || kind == atKey }

// intern answers the key of the place of kind at line, or at the scan's
// path, whose text hashes to h: the key of a place the scan holds already
// when it is that place, the text of its path compared in full, so two
// places one hash names stay two, and a new key otherwise, which keeps the
// steps of the path.
func (s *secretScan) intern(kind placeKind, line int, h uint64) int {
	for _, id := range s.spotsByHash[h] {
		if p := s.spots[id]; p.kind == kind && p.line == line && (!pathKind(kind) || s.samePath(p.path)) {
			return id
		}
	}
	spot := secretSpot{kind: kind, line: line, hash: h}
	if pathKind(kind) {
		spot.path = s.keep()
	}
	s.spots = append(s.spots, spot)
	if s.spotsByHash == nil {
		s.spotsByHash = map[uint64][]int{}
	}
	s.spotsByHash[h] = append(s.spotsByHash[h], len(s.spots)-1)
	return len(s.spots) - 1
}

// samePath reports whether the kept path c writes the text of the scan's
// path. Equal steps settle it, and the texts decide the rest, so a key
// holding a dot and two keys that write the same text are one place, as
// the words of a finding name them.
func (s *secretScan) samePath(c *stepNode) bool {
	n, i := c, len(s.steps)
	for n != nil && i > 0 && n.step == s.steps[i-1] {
		n, i = n.parent, i-1
	}
	if n == nil && i == 0 {
		return true
	}
	return sameText(&pathBack{chain: c}, &pathBack{steps: s.steps})
}

// pathBack reads the text of a path backward, a step at a time, so two
// paths compare with neither written whole: a kept path in chain, or one
// in steps. A segment never reads empty, so a dot stands before every key
// but the first.
type pathBack struct {
	chain *stepNode
	steps []pathStep
	buf   [96]byte
	text  []byte
}

// fill writes the step before those read so far once the text it holds is
// spent, and reports false at the path's start.
func (p *pathBack) fill() bool {
	for len(p.text) == 0 {
		var step pathStep
		var more bool
		switch {
		case p.chain != nil:
			step, more, p.chain = p.chain.step, p.chain.parent != nil, p.chain.parent
		case len(p.steps) > 0:
			step, more, p.steps = p.steps[len(p.steps)-1], len(p.steps) > 1, p.steps[:len(p.steps)-1]
		default:
			return false
		}
		p.text = appendStep(p.buf[:0], step, more)
	}
	return true
}

// sameText reports whether the paths a and b write the same text, compared
// from their ends as far as the steps each holds reach.
func sameText(a, b *pathBack) bool {
	for {
		more, also := a.fill(), b.fill()
		if more != also {
			return false
		}
		if !more {
			return true
		}
		n := min(len(a.text), len(b.text))
		if string(a.text[len(a.text)-n:]) != string(b.text[len(b.text)-n:]) {
			return false
		}
		a.text, b.text = a.text[:len(a.text)-n], b.text[:len(b.text)-n]
	}
}

// valuesAt answers the values s keeps at the place id of the scan other:
// at the place of s with the same key whose path writes the same text, or
// none. Two scans of two documents key a place alike, so the waiver finds
// the stored manifest's place of a draft's value with no text written.
func (s *secretScan) valuesAt(other *secretScan, id int) []string {
	p := other.spots[id]
	for _, mine := range s.spotsByHash[p.hash] {
		if q := s.spots[mine]; q.kind == p.kind && q.line == p.line && sameChain(q.path, p.path) {
			return s.places[mine]
		}
	}
	return nil
}

// sameChain reports whether the kept paths a and b write the same text.
// Equal steps settle it, and the texts decide the rest.
func sameChain(a, b *stepNode) bool {
	m, n := a, b
	for m != nil && n != nil && m.step == n.step {
		m, n = m.parent, n.parent
	}
	if m == nil && n == nil {
		return true
	}
	return sameText(&pathBack{chain: a}, &pathBack{chain: b})
}

// keep answers the scan's path as kept steps, each step kept once for all
// the places under it.
func (s *secretScan) keep() *stepNode {
	var parent *stepNode
	for i, step := range s.steps {
		if s.chain[i] == nil {
			s.chain[i] = &stepNode{parent: parent, step: step}
		}
		parent = s.chain[i]
	}
	return parent
}

// placeText writes the place id as a finding names it.
func (s *secretScan) placeText(id int) string {
	p := s.spots[id]
	switch {
	case p.kind == atComment && p.line > 0:
		return fmt.Sprintf("a comment on line %d", p.line)
	case p.kind == atComment:
		return "a comment"
	case p.kind == atLine:
		return fmt.Sprintf("line %d", p.line)
	case p.kind == atKey && p.path == nil:
		return "a top-level key"
	case p.kind == atKey:
		return "a key under " + string(appendChain(nil, p.path))
	}
	return string(appendChain(nil, p.path))
}

// secretItemStep is the step to item i of the list under key: the item's
// name for an env or header entry whose name prints, its index otherwise.
func secretItemStep(key string, i int, item *yaml.Node) pathStep {
	if kind := secretLists[key]; kind == "env" || kind == "header" {
		if _, name := secretField(item, "name"); secretPrintable(name) {
			return pathStep{key: name, index: stepName}
		}
	}
	return pathStep{index: i}
}
