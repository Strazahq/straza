package audit

import "testing"

// TestIDOf pins the id that the chain consumer files a record under and that
// the comparison of the outbox with the audit log looks up.
func TestIDOf(t *testing.T) {
	tests := []struct {
		name, ce, want string
	}{
		{"a record", `{"id":"ce-1","type":"straza.audit.tool"}`, "ce-1"},
		{"the id is not the first member", `{"type":"straza.audit.tool","data":{"id":"inner"},"id":"ce-1"}`, "ce-1"},
		{"no id", `{"type":"straza.audit.tool"}`, ""},
		{"an id only inside data", `{"data":{"id":"inner"}}`, ""},
		{"an empty id", `{"id":""}`, ""},
		{"an id that is a number", `{"id":7}`, ""},
		{"no JSON", `not a record`, ""},
		{"a text cut off", `{"id":"ce-1"`, ""},
		{"an empty text", ``, ""},
		{"an escaped NUL", `{"id":"a\u0000b"}`, "a\x00b"},
		{"the id twice", `{"id":"first","id":"second"}`, "second"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IDOf([]byte(tt.ce)); got != tt.want {
				t.Errorf("IDOf(%s) = %q, want %q", tt.ce, got, tt.want)
			}
		})
	}
}
