package openapi

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// maxNames is the most arguments, or headers, that one note names.
const maxNames = 5

// joinNames answers names with each of more that it does not hold, up to
// maxNames. It never writes into names, which the memo may share.
func joinNames(names []string, more ...string) []string {
	for _, n := range more {
		if len(names) < maxNames && !slices.Contains(names, n) {
			names = append(slices.Clip(names), cutBytes(n, 128))
		}
	}
	return names
}

// names answers the names that the draft's notes are about, by the note, or
// nil when no note names any.
func (dr *draft) names() map[string][]string {
	var out map[string][]string
	add := func(n notes, names []string) {
		if dr.notes&n != 0 && len(names) > 0 {
			if out == nil {
				out = map[string][]string{}
			}
			out[n.list()[0]] = names
		}
	}
	add(noteFileGuess, dr.guessed)
	add(noteHeader, dr.headers)
	return out
}

var (
	// headerNamed finds a name such as X-Example-Token, and the colon of one
	// that stands with its value. text/x-markdown is none.
	headerNamed = regexp.MustCompile(`(?:^|[^\w/.+-])([Xx](?:-[A-Za-z0-9]+)+)(\s*:)?`)
	headerWord  = regexp.MustCompile(`(?i)\bheaders?\b`)
	answerWord  = regexp.MustCompile(`(?i)\b(responses?|returns?|returned|answers?)\b`)
)

// unsentHeaders notes the headers of the request that the description desc
// names and that the tool sends neither as a parameter nor with the
// credential, such as X-Atlassian-Token of Jira. A line names a header when
// it says so or gives its value. One about the answer names none.
func (r *reader) unsentHeaders(dr *draft, desc string) {
	if !strings.Contains(desc, "X-") && !strings.Contains(desc, "x-") {
		return
	}
	r.searchWork(desc)
	// Straza sends none of these three for any server, because they make an API
	// run another method than the tool says, so no note asks for one.
	sent := map[string]bool{"x-http-method-override": true, "x-http-method": true, "x-method-override": true}
	r.spend(len(dr.Rest.Params))
	for key, p := range dr.Rest.Params {
		if p.In == "header" {
			sent[strings.ToLower(key)], sent[strings.ToLower(p.Name)] = true, true
		}
	}
	for line := range strings.Lines(desc) {
		says, answer := headerWord.MatchString(line), answerWord.MatchString(line)
		for _, m := range headerNamed.FindAllStringSubmatch(line, maxNames+len(sent)) {
			low := strings.ToLower(m[1])
			if m[2] == "" && (!says || answer) || sent[low] || r.apiKeys["header "+low] {
				continue
			}
			sent[low] = true
			dr.headers = joinNames(dr.headers, m[1])
			dr.notes |= noteHeader
		}
	}
}

// noteSentence words the note n of the tool t for the person who reviews the
// document.
func noteSentence(t Tool, n string) string {
	names := t.Names[n]
	words := make([]string, len(names))
	for i, name := range names {
		words[i] = name
		if len(name) > 64 || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r > '~' || r == '"' }) {
			words[i] = strconv.Quote(name)
		}
	}
	list, one := strings.Join(words, " and "), len(words) == 1
	switch n {
	case "file-guessed":
		verb := "takes"
		if !one {
			verb = "take"
		}
		s := fmt.Sprintf("The API file does not say that %s %s a file. Straza guessed it.", list, verb)
		// A body that is one file, or holds one beside an object, is no body
		// without its mark.
		if e := t.Rest.Request.Encoding; e != "raw" && e != "related" {
			s += " Remove x-straza-file if your agents write this text themselves."
		}
		return s
	case "header-not-sent":
		if one {
			return fmt.Sprintf("The description names the header %s, and the API file does not list it. If the API needs it, add it to headers beside baseUrl.", list)
		}
		return fmt.Sprintf("The description names the headers %s, and the API file does not list them. If the API needs them, add them to headers beside baseUrl.", list)
	}
	return noteSentences[n]
}
