package service

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
)

// captureContent prepares one turn for the record: the hash of the full
// original, then the mode, then the size cap. answerAt is the offset in
// content at which the turn's answer begins, and a value that is no
// character boundary inside content counts as none. The notes before it and
// the answer are masked on their own, so storedAt, the answer's offset in
// stored, stays right. A text with a secret that spans the two is masked as
// a whole and not split. Over the cap the notes are cut at their end and the
// answer stays, and an answer that fills the cap is kept alone. storedAt is
// 0 when stored is not split.
func captureContent(content string, answerAt int, mode string) (stored string, storedAt int, truncated bool, hash string) {
	sum := sha256.Sum256([]byte(content))
	hash = "sha256:" + hex.EncodeToString(sum[:])
	if answerAt < 0 || answerAt >= len(content) || !utf8.RuneStart(content[answerAt]) {
		answerAt = 0
	}
	notes, answer := content[:answerAt], content[answerAt:]
	if mode == policy.CaptureModeRedact {
		notes, answer = redact.Redact(notes), redact.Redact(answer)
		// The two differ from the whole when a secret spans them, such as a
		// bearer value that starts the answer, and only the whole hides it.
		if answerAt > 0 {
			if whole := redact.Redact(content); whole != notes+answer {
				notes, answer = "", whole
			}
		}
	}
	// strazad spells a NUL this way when it stores a record, which would move
	// the answer after storedAt was counted. The mask comes first, because the
	// zeros of the text right before a secret can hide it from the mask.
	notes, answer = strings.ReplaceAll(notes, "\x00", `\u0000`), strings.ReplaceAll(answer, "\x00", `\u0000`)
	if len(notes)+len(answer) > captureMaxBytes {
		notes, answer = cutNotes(notes, captureMaxBytes-len(answer)), cutUTF8(answer, captureMaxBytes)
		truncated = true
	}
	return notes + answer, len(notes), truncated, hash
}

// cutNotes keeps at most n bytes of notes, which are longer than n. The
// newline that joins them to the answer stays behind what is kept, so the
// two do not run together for a reader that does not split them. With no
// room for a character of the notes it keeps nothing.
func cutNotes(notes string, n int) string {
	text, joined := strings.CutSuffix(notes, "\n")
	if joined {
		n--
	}
	kept := cutUTF8(text, max(n, 0))
	if kept != "" && joined {
		kept += "\n"
	}
	return kept
}
