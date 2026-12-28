package drafts

import "slices"

// inGroup is f with the sentence group, which a folded line reads in place
// of the sentences of several rules, and the rule f concerns, each spelled
// with visible.
func inGroup(f Finding, group, rule string) Finding {
	f.groupSentence, f.ruleID = visible(group), visible(rule)
	return f
}

// collapse is what foldRisks gathers of one fold for its group sentences:
// each group sentence in the order the parts came, the rules of the parts
// that carry it, each once and in the order they came, and the sentence and
// group sentence of every part.
type collapse struct {
	groups []string
	rules  map[string][]string
	ruled  map[[2]string]bool
	parts  [][2]string
}

// add gathers the part p.
func (g *collapse) add(p Finding) {
	g.parts = append(g.parts, [2]string{p.Sentence, p.groupSentence})
	if p.groupSentence == "" {
		return
	}
	if g.rules == nil {
		g.rules, g.ruled = map[string][]string{}, map[[2]string]bool{}
	}
	if _, ok := g.rules[p.groupSentence]; !ok {
		g.groups = append(g.groups, p.groupSentence)
	}
	if key := [2]string{p.groupSentence, p.ruleID}; !g.ruled[key] {
		g.ruled[key] = true
		g.rules[p.groupSentence] = append(g.rules[p.groupSentence], p.ruleID)
	}
}

// line answers the sentence and the rules of the folded line when the parts
// of a group sentence name two rules or more, and false otherwise. The first
// such group sentence collapses: the sentence is that group sentence and
// then the sentences of every other part, each once, as foldedSentence
// joins them.
func (g *collapse) line() (string, []string, bool) {
	i := slices.IndexFunc(g.groups, func(s string) bool { return len(g.rules[s]) > 1 })
	if i < 0 {
		return "", nil, false
	}
	group := g.groups[i]
	var others []string
	seen := map[string]bool{}
	for _, p := range g.parts {
		if p[1] != group && !seen[p[0]] {
			seen[p[0]] = true
			others = append(others, p[0])
		}
	}
	if len(others) == 0 {
		return group, g.rules[group], true
	}
	return group + " " + foldedSentence(others), g.rules[group], true
}
