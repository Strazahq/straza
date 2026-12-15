package server

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// TestNormalizeClientCEID pins the id the upload route queues a client's
// record under: an id that is missing, not a string or empty gets a new
// uuid, so the read model of transcripts, which holds one turn without an
// id, and the chain, which never dedupes the empty id, see none, and any
// other id stays as the client wrote it.
func TestNormalizeClientCEID(t *testing.T) {
	tests := []struct {
		name string
		in   string
		// keep is the id that stays, and "" means a new uuid.
		keep string
	}{
		{"a missing id", `{"type":"straza.audit.prompt","data":{"content":"hello"}}`, ""},
		{"an id that is not a string", `{"id":42,"type":"straza.audit.prompt","data":{"content":"hello"}}`, ""},
		{"an empty id", `{"id":"","type":"straza.audit.prompt","data":{"content":"hello"}}`, ""},
		{"a client's id", `{"id":"0b8e4f2a-5c1d-4e7b-9a3f-6d2c8b1e0f47","type":"straza.audit.prompt","data":{"content":"hello"}}`,
			"0b8e4f2a-5c1d-4e7b-9a3f-6d2c8b1e0f47"},
	}
	idOf := func(t *testing.T, in string) string {
		t.Helper()
		_, ce := normalizeClientCE(decodeClientCE(json.RawMessage(in)), "ses-1", "u-kim")
		var env struct {
			ID *string `json:"id"`
		}
		if err := json.Unmarshal([]byte(ce), &env); err != nil {
			t.Fatal(err)
		}
		if env.ID == nil {
			t.Fatalf("the record holds no id: %s", ce)
		}
		return *env.ID
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, second := idOf(t, tt.in), idOf(t, tt.in)
			if tt.keep != "" {
				if first != tt.keep || second != tt.keep {
					t.Fatalf("ids %q and %q, want %q", first, second, tt.keep)
				}
				return
			}
			for _, id := range []string{first, second} {
				if uuid.Validate(id) != nil {
					t.Fatalf("id %q, want a new uuid", id)
				}
			}
			if first == second {
				t.Fatalf("two such records got the same id %q, want two", first)
			}
		})
	}
}
