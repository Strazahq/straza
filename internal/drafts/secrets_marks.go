package drafts

import (
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"
)

// secretMark is one hit before it is written: its place, its rule, its
// class and the tail of its fix.
type secretMark struct {
	place int
	rule  secretRule
	class Class
	tail  string
}

// markKey is a hit as the dedupe reads it: its code, place and words.
type markKey struct {
	code  string
	place int
	what  string
}

// add records the finding of rule r at the place of kind, at line for a
// comment or a line of the raw text and at the scan's path otherwise, once
// per place and rule, and the string node n it read, when it read one. It
// keeps the place by its key and writes no words: hit writes them for the
// hits an answer names.
func (s *secretScan) add(kind placeKind, line int, n *yaml.Node, r secretRule) {
	if n != nil {
		s.flagged = append(s.flagged, n)
		if r.code != codeSecretUserinfo && r.code != codeSecretPath && r.code != codeSecretQuery {
			if s.whole == nil {
				s.whole = map[*yaml.Node]bool{}
			}
			s.whole[n] = true
		}
	}
	place := s.placeOf(kind, line)
	if key := (markKey{r.code, place, r.what}); !s.seen[key] {
		if s.seen == nil {
			s.seen = map[markKey]bool{}
		}
		s.seen[key] = true
		tail, runtime := s.envTails[place]
		if !runtime {
			tail = s.tail
		}
		class := ClassRefused
		if r.code == codeSecretEntropy {
			class = ClassWarning
		}
		s.anyRefused = s.anyRefused || class == ClassRefused
		s.marks = append(s.marks, secretMark{place: place, rule: r, class: class, tail: tail})
	}
}

// hit writes the finding of the mark m: its place's words, its sentence
// and its fix.
func (s *secretScan) hit(m secretMark) secretHit {
	where, fix := s.placeText(m.place), m.rule.step+m.tail
	if m.class == ClassWarning {
		fix += " If it is not a secret, nothing needs to change."
	}
	return secretHit{where: where, what: m.rule.what, f: Finding{Code: m.rule.code, Class: m.class, Object: s.object,
		Sentence: fmt.Sprintf("In %s, %s %s. %s", s.noun, where, m.rule.what, s.why), Fix: fix}}
}

// keptMarks returns the marks in document order that the answer keeps. A
// place that holds a shape needs no second line saying its value sits
// under a secret's name, and a place with a refusal needs no warning.
func (s *secretScan) keptMarks() []secretMark {
	refusedAt, shapedAt := make([]bool, len(s.spots)), make([]bool, len(s.spots))
	for _, m := range s.marks {
		refusedAt[m.place] = refusedAt[m.place] || m.class == ClassRefused
		shapedAt[m.place] = shapedAt[m.place] || m.rule.code == codeSecretShape || m.rule.code == codeSecretTemplate
	}
	var out []secretMark
	for _, m := range s.marks {
		redundant := (m.class == ClassWarning && refusedAt[m.place]) || (m.rule.code == codeSecretValue && shapedAt[m.place])
		if !redundant {
			out = append(out, m)
		}
	}
	return out
}

// findings returns the findings of the hits kept. Past secretMaxFindings
// places, one last finding counts the rest, and it is a refusal when any
// of them is. Only the places it names are written.
func (s *secretScan) findings() []Finding {
	marks := s.keptMarks()
	var out []Finding
	for _, m := range marks[:min(len(marks), secretMaxFindings)] {
		out = append(out, s.hit(m).f)
	}
	if len(marks) <= secretMaxFindings {
		return out
	}
	cut := marks[secretMaxFindings:]
	class, what := ClassWarning, "a long random-looking string, which may be a secret"
	if slices.ContainsFunc(cut, func(m secretMark) bool { return m.class == ClassRefused }) {
		class, what = ClassRefused, "what looks like a secret"
	}
	places := fmt.Sprintf("%d more places hold", len(cut))
	if len(cut) == 1 {
		places = "1 more place holds"
	}
	return append(out, Finding{Code: codeSecretMore, Class: class, Object: s.object,
		Sentence: fmt.Sprintf("In %s, %s %s. %s", s.noun, places, what, s.why),
		Fix:      "Fix the places above, then save the draft again, and the check names the rest."})
}
