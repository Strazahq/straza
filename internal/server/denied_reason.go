package server

import (
	"strings"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/redact"
)

// theirReason stands in front of the words that a person typed when they
// denied a call.
const theirReason = " Their reason: "

// deniedWith ends sentence, which tells an agent that a person denied its
// call, with the reason that person typed on rec, and answers it as it is
// when they typed none. The reason is free text and always comes last, so no
// words of Straza follow it, a reader that shortens the sentence shortens the
// reason alone, and a text that reads like a sentence of Straza stands behind
// theirReason.
func deniedWith(sentence string, rec approval.Record) string {
	words := deniedReason(rec)
	if words == "" {
		return sentence
	}
	if !strings.ContainsAny(words[len(words)-1:], ".!?") {
		words += "."
	}
	return strings.TrimSuffix(sentence, ".") + "." + theirReason + words
}

// withDeniedReason adds the reason of a denial to m, the state of rec as a
// tool of Straza answers it, when the person typed one.
func withDeniedReason(m map[string]any, rec approval.Record) map[string]any {
	if words := deniedReason(rec); words != "" && rec.State == approval.StateDenied {
		m["decided_reason"] = words
	}
	return m
}

// deniedReason is the reason of the person who denied rec as one line: each
// run of white space is a space, and a character that nobody sees is its
// escape, so that a person who reads the record sees what the agent read. Its
// length is the one the decision took.
func deniedReason(rec approval.Record) string {
	return redact.Neutralize(strings.Join(strings.Fields(rec.DecidedReason), " "))
}
