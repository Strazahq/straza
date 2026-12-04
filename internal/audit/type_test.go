package audit

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestTypeOf pins the one definition of a record's type: the exact
// top-level "type" member, the last of duplicate keys, and "" when the text
// is not a JSON object or the member is not a string. The stored ce_type
// column, the typed audit read and the audit list's enrichment all read
// it, so a record can never be filed under one type and listed under
// another.
func TestTypeOf(t *testing.T) {
	tests := []struct {
		name string
		ce   string
		want string
	}{
		{"a stored record", `{"data":{"action":"policy.create"},"id":"a","type":"straza.audit.admin"}`, "straza.audit.admin"},
		{"a type key inside data before the top-level one", `{"data":{"type":"straza.audit.tool"},"id":"a","type":"straza.audit.admin"}`, "straza.audit.admin"},
		{"a type key inside data and none at the top", `{"data":{"type":"straza.audit.tool"},"id":"a"}`, ""},
		{"the look-alike key Type alone", `{"Type":"straza.audit.admin"}`, ""},
		{"the look-alike key Type after the real one", `{"type":"straza.audit.tool","Type":"straza.audit.admin"}`, "straza.audit.tool"},
		{"the look-alike key TYPE alone", `{"TYPE":"straza.audit.admin"}`, ""},
		{"a duplicate key, the last wins", `{"type":"straza.audit.admin","type":"straza.audit.tool"}`, "straza.audit.tool"},
		{"a duplicate key whose last value is a number", `{"type":"straza.audit.admin","type":7}`, ""},
		{"a NUL escape in another field", `{"data":{"command":"a\u0000b"},"type":"straza.audit.tool"}`, "straza.audit.tool"},
		{"a NUL escape in the type itself", `{"data":{},"type":"straza.audit.tool\u0000"}`, ""},
		{"a type of 256 bytes", `{"type":"` + strings.Repeat("a", 256) + `"}`, strings.Repeat("a", 256)},
		{"a type of 257 bytes", `{"type":"` + strings.Repeat("a", 257) + `"}`, ""},
		{"an escaped type", `{"type":"straza.audit.tool"}`, "straza.audit.tool"},
		{"a number", `{"type":42}`, ""},
		{"null", `{"type":null}`, ""},
		{"an object", `{"type":{"name":"straza.audit.tool"}}`, ""},
		{"no type", `{"id":"a"}`, ""},
		{"text that is not JSON", `not json at all`, ""},
		{"a JSON array", `[{"type":"straza.audit.tool"}]`, ""},
		{"a JSON string", `"straza.audit.tool"`, ""},
		{"JSON null", `null`, ""},
		{"empty text", ``, ""},
		{"a cut record", `{"type":"straza.audit.tool","data":{`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TypeOf(tt.ce); got != tt.want {
				t.Errorf("TypeOf(%s) = %q, want %q", tt.ce, got, tt.want)
			}
			// A type that holds a NUL or is longer than maxTypeLen is where
			// TypeOf departs from the map decode, which keeps both.
			if got := mapType(tt.ce); got != tt.want && len(got) <= maxTypeLen && !strings.ContainsRune(got, 0) {
				t.Errorf("the map decode the audit list used reads %q for %s, want %q", got, tt.ce, tt.want)
			}
		})
	}
}

// mapType is a plain decode into a map by exact key, then the "type" member
// as a string. The table holds it and TypeOf to the same answer.
func mapType(ce string) string {
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(ce), &top) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(top["type"], &s)
	return s
}
