package store

import (
	"encoding/json"
	"strings"
	"testing"
	"unsafe"
)

// holdsNUL reports whether a decoded JSON value holds a NUL character in a
// key or a string, which is what a real \u0000 escape decodes to.
func holdsNUL(v any) bool {
	switch t := v.(type) {
	case string:
		return strings.ContainsRune(t, 0)
	case map[string]any:
		for k, e := range t {
			if strings.ContainsRune(k, 0) || holdsNUL(e) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if holdsNUL(e) {
				return true
			}
		}
	}
	return false
}

// TestVisibleNULs pins the spelling of NUL escapes as text: each real
// \u0000 escape, one that follows an even number of backslashes, gains a
// backslash, so it decodes to the six characters \u0000 and not to a NUL.
// The text \u0000 a record already holds is left alone, the output is valid
// JSON and stays as it is when spelled again, and a record with no real
// escape comes back without a copy.
func TestVisibleNULs(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"a NUL in a value", `{"data":{"command":"ls\u0000-la"}}`, `{"data":{"command":"ls\\u0000-la"}}`},
		{"a NUL in a key", `{"data":{"k\u0000":"v"}}`, `{"data":{"k\\u0000":"v"}}`},
		{"a NUL nested in arrays and objects", `{"data":{"args":{"a":[{"b":"\u0000"}]}}}`, `{"data":{"args":{"a":[{"b":"\\u0000"}]}}}`},
		{"two NULs in one string", `{"c":"\u0000\u0000"}`, `{"c":"\\u0000\\u0000"}`},
		{"a NUL as a whole key and a whole value", `{"\u0000":"\u0000"}`, `{"\\u0000":"\\u0000"}`},
		{"the text \\u0000 stays", `{"c":"\\u0000"}`, `{"c":"\\u0000"}`},
		{"three backslashes are a backslash and a NUL", `{"c":"\\\u0000"}`, `{"c":"\\\\u0000"}`},
		{"four backslashes are two backslashes and text", `{"c":"\\\\u0000"}`, `{"c":"\\\\u0000"}`},
		{"five backslashes are two backslashes and a NUL", `{"c":"\\\\\u0000"}`, `{"c":"\\\\\\u0000"}`},
		{"a NUL after an escaped quote", `{"c":"\"\u0000"}`, `{"c":"\"\\u0000"}`},
		{"a NUL followed by a digit", `{"c":"\u00000"}`, `{"c":"\\u00000"}`},
		{"another control escape stays", `{"c":"\u0001\u001f"}`, `{"c":"\u0001\u001f"}`},
		{"no escape at all", `{"c":"ls -la"}`, `{"c":"ls -la"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := visibleNULs(tt.in)
			if out != tt.want {
				t.Fatalf("visibleNULs(%s) = %s, want %s", tt.in, out, tt.want)
			}
			var v any
			if err := json.Unmarshal([]byte(out), &v); err != nil {
				t.Fatalf("the output %s is not JSON: %v", out, err)
			}
			if holdsNUL(v) {
				t.Fatalf("the output %s still decodes to a NUL", out)
			}
			if again := visibleNULs(out); again != out {
				t.Fatalf("spelled again %s, want it unchanged", again)
			}
			if out == tt.in && unsafe.StringData(out) != unsafe.StringData(tt.in) {
				t.Fatal("a record with no real NUL escape came back as a copy")
			}
		})
	}
}

// TestBoundCESpellsNULsBeforeItBounds pins that every outbox write spells
// NUL escapes as text before it measures the record, so a record under the
// bound loses its NULs, and one the extra backslashes take over the bound
// is cut to it like any other long record.
func TestBoundCESpellsNULsBeforeItBounds(t *testing.T) {
	tests := []struct {
		name string
		ce   func(t *testing.T) string
	}{
		{"a short record", func(t *testing.T) string {
			return recordOf(t, map[string]any{"command": "ls\x00-la", "k\x00": "v"})
		}},
		{"a record of exactly the bound", func(t *testing.T) string {
			nuls := strings.Repeat("\x00", 100)
			small := recordOf(t, map[string]any{"command": nuls})
			return recordOf(t, map[string]any{"command": nuls + strings.Repeat("x", MaxRecordBytes-len(small))})
		}},
		{"a record over the bound", func(t *testing.T) string {
			return recordOf(t, map[string]any{"command": strings.Repeat("\x00", 100<<10)})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := tt.ce(t)
			if !strings.Contains(in, `\u0000`) {
				t.Fatal("the record holds no NUL escape")
			}
			out := boundCE(in)
			if len(out) > MaxRecordBytes {
				t.Fatalf("the bounded record is %d bytes, over %d", len(out), MaxRecordBytes)
			}
			if m := decodeBound(t, out); holdsNUL(m) {
				t.Fatalf("the bounded record still decodes to a NUL: %.300s", out)
			}
			if BoundCE(out) != out {
				t.Fatal("the write's own bound changes a record BoundCE answered")
			}
		})
	}
}
