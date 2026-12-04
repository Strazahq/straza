package audit

import (
	"encoding/json"
	"strings"
)

// maxTypeLen is the longest record type TypeOf answers, in bytes. The types
// this server writes are under 30.
const maxTypeLen = 256

// TypeOf returns the type of an audit record: the exact top-level "type"
// member of its text, the last one when the key repeats. It returns "" when
// the text is not a JSON object or the member is not a string. It also
// returns "" for a string that holds a NUL or is longer than maxTypeLen,
// because Postgres refuses the first in a text column and the second in an
// index entry, and either would stop every append behind such a record. A
// key that differs by case, or a "type" inside data, never counts. The
// store files each record under this answer and the audit list reads it,
// so both agree for every input.
func TypeOf(ce string) string {
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(ce), &top) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(top["type"], &s)
	if len(s) > maxTypeLen || strings.ContainsRune(s, 0) {
		return ""
	}
	return s
}
