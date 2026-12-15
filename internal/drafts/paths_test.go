package drafts

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// keys is a path of mapping keys.
func keys(ks ...string) []pathStep {
	out := make([]pathStep, len(ks))
	for i, k := range ks {
		out[i] = pathStep{key: k, index: stepKey}
	}
	return out
}

// chainOf is path kept as steps, as a scan keeps a place's path.
func chainOf(path []pathStep) *stepNode {
	s := &secretScan{}
	for _, step := range path {
		s.push(step)
	}
	return s.keep()
}

// TestPathsCompareByTheirText pins that two paths are one place when they
// write the same text, whatever steps write it, compared step by step from
// their ends, a kept path against the scan's own and two kept paths alike.
func TestPathsCompareByTheirText(t *testing.T) {
	t.Parallel()
	deep := make([]string, 120)
	for i := range deep {
		deep[i] = fmt.Sprintf("%064d", i)
	}
	other := append(append([]string{}, deep[:119]...), fmt.Sprintf("%063d", 0)+"9")
	cases := []struct {
		name string
		a, b []pathStep
		same bool
	}{
		{"the same keys", keys("a", "b"), keys("a", "b"), true},
		{"a key holding a dot and two keys", keys("a.b"), keys("a", "b"), true},
		{"two keys and a key holding a dot", keys("x", "y", "z"), keys("x", "y.z"), true},
		{"another last key", keys("a", "b"), keys("a", "c"), false},
		{"a path and a longer one", keys("a"), keys("a", "b"), false},
		{"two empty paths", nil, nil, true},
		{"an empty path and a key", nil, keys("a"), false},
		{"the same index", append(keys("a"), pathStep{index: 0}), append(keys("a"), pathStep{index: 0}), true},
		{"an index and a name", append(keys("a"), pathStep{index: 0}), append(keys("a"), pathStep{key: "0", index: stepName}), true},
		{"index 10 and indexes 1 and 0", append(keys("k"), pathStep{index: 10}), append(keys("k"), pathStep{index: 1}, pathStep{index: 0}), false},
		{"120 keys of 64 bytes", keys(deep...), keys(deep...), true},
		{"120 keys of 64 bytes and another last key", keys(deep...), keys(other...), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &secretScan{}
			for _, step := range tc.b {
				s.push(step)
			}
			if got := s.samePath(chainOf(tc.a)); got != tc.same {
				t.Errorf("samePath = %v, want %v", got, tc.same)
			}
			if got := sameChain(chainOf(tc.a), chainOf(tc.b)); got != tc.same {
				t.Errorf("sameChain = %v, want %v", got, tc.same)
			}
			if same := pathText(tc.a) == pathText(tc.b); same != tc.same {
				t.Errorf("the texts %q and %q compare %v, so the row is wrong", pathText(tc.a), pathText(tc.b), same)
			}
		})
	}
}

// twinPaths is an App document whose depth keys of 64 bytes, each inside
// the one before, hold two branches of pairs of --password and x: the one
// key "x.y", and the key x over the key y, which write the same path for
// each argument, so every hit of the second branch meets the first's place.
func twinPaths(depth, pairs int) string {
	var b strings.Builder
	b.WriteString("kind: App\nmetadata:\n  name: srv\n")
	for i := range depth {
		b.WriteString(strings.Repeat(" ", 2*i) + fmt.Sprintf("%064d", i) + ":\n")
	}
	in := strings.Repeat(" ", 2*depth)
	list := "[" + strings.Repeat("--password, x, ", pairs-1) + "--password, x]\n"
	b.WriteString(in + "\"x.y\":\n" + in + "  args: " + list)
	b.WriteString(in + "x:\n" + in + "  y:\n" + in + "    args: " + list)
	return b.String()
}

// TestScanSecretsAllocatesInStepWithTwinPaths pins that the scan compares
// two paths that write the same text step by step: a draft of 743 KB whose
// 24,000 arguments of the second branch each meet the place of the first
// costs it under 400 bytes for each byte. It runs serially, so no other
// test's allocations count, and pins the findings alone under the race
// detector, which keeps no pooled regexp machine.
func TestScanSecretsAllocatesInStepWithTwinPaths(t *testing.T) {
	text := twinPaths(120, 24_000)
	rd, fs := ReadYAML(text)
	if len(fs) > 0 {
		t.Fatalf("ReadYAML refused %+v", fs)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	found := scanSecrets(rd, Item{Kind: KindApp, Name: "srv", Op: OpPut, Doc: text})
	runtime.ReadMemStats(&after)
	if len(found) != 21 || found[20].Code != codeSecretMore || !strings.Contains(found[20].Sentence, " 23980 more places hold ") {
		t.Fatalf("the scan found %d findings ending %q, want 20 and secret.more counting the 23,980 places past them", len(found), found[len(found)-1].Sentence)
	}
	if perByte := (after.TotalAlloc - before.TotalAlloc) / uint64(len(text)); !raceOn && perByte > 400 {
		t.Errorf("the scan of %d bytes allocated %d bytes for each, want under 400", len(text), perByte)
	}
}
