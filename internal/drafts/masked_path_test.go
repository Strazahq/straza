package drafts

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestMaskedAtNamesThePath pins the path maskedAt answers for a mask, a
// mapping's key and value at the key's path and a list's items at their
// index, in document order, an empty key adding no dot.
func TestMaskedAtNamesThePath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, doc, want string
	}{
		{"a top-level value", "a: '[REDACTED]'\n", "a"},
		{"a value under keys and lists", "a:\n  b:\n    - x\n    - c: [y, '[REDACTED]']\n", "a.b[1].c[1]"},
		{"a top-level list", "- x\n- {a: '[REDACTED]'}\n", "[1].a"},
		{"a key masked whole", "a:\n  '[REDACTED]': x\n", "a.[REDACTED]"},
		{"a value under an empty key", "'': {a: '[REDACTED]'}\n", "a"},
		{"a value under an empty key below a key", "a: {'': {b: '[REDACTED]'}}\n", "a..b"},
		{"the first of two masks", "a: ['[REDACTED]']\nb: '[REDACTED]'\n", "a[0]"},
		{"an alias is not followed", "a: &m '[REDACTED]'\nb: *m\n", "a"},
		{"no mask", "a: [x, y]\n", ""},
		{"no YAML", "a: [x\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := maskedAt(nil, tc.doc); got != tc.want {
				t.Errorf("maskedAt = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestMaskedAtAllocatesNoPathForANodeItPasses pins that the walk builds the
// path only for the mask it answers: past the read, a list of 10,000 items
// under 100 keys of 1,000 bytes costs it under 1 MiB, ten times that under
// the race detector, which keeps no pooled regexp machine, where a path for
// each item would cost 2 GB. It runs serially, so no other test's
// allocations count.
func TestMaskedAtAllocatesNoPathForANodeItPasses(t *testing.T) {
	limit := uint64(1 << 20)
	if raceOn {
		limit *= 10
	}
	var sb strings.Builder
	for i := range 100 {
		k := strconv.Itoa(i)
		sb.WriteString("{" + k + strings.Repeat("k", 1000-len(k)) + ": ")
	}
	sb.WriteString("[" + strings.Repeat("0,", 10_000) + "'[REDACTED]']" + strings.Repeat("}", 100) + "\n")
	doc := "pad: " + sb.String()
	rd := new(Read)
	if _, err := rd.documents(doc); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	at := maskedAt(rd, doc)
	runtime.ReadMemStats(&after)
	if !strings.HasSuffix(at, "[10000]") || len(at) < 100_000 {
		t.Errorf("maskedAt = %d bytes ending %q, want the path of item 10000", len(at), at[max(0, len(at)-20):])
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > limit {
		t.Errorf("maskedAt allocated %d bytes past the read, want under %d", allocated, limit)
	}
}
