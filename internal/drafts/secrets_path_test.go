package drafts

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// TestScanSecretsNamesThePlace pins the place a secret finding names for
// each form of a path: a top-level key, a key under a list item, a list in
// a list, a key that does not print, an env entry by its name, by its index
// when its name does not print, and an env mapping's entry.
func TestScanSecretsNamesThePlace(t *testing.T) {
	t.Parallel()
	role := func(spec string) Item {
		return Item{Kind: KindRole, Name: "dev", Op: OpPut,
			Doc: "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n    name: dev\nspec:\n    kind: application\n" + spec}
	}
	cases := []struct {
		name  string
		it    Item
		where []string
	}{
		{"nothing to find", role(""), nil},
		{"a key at the top", Item{Kind: KindRole, Name: "dev", Op: OpPut, Doc: role("").Doc + "'" + fakeGitHub + "': x\n"}, []string{"a top-level key"}},
		{"a key under a list item", role("    x:\n        - '" + fakeGitHub + "': y\n"), []string{"a key under spec.x[0]"}},
		{"a list in a list", role("    x: [[a, '" + fakeGitHub + "']]\n"), []string{"spec.x[0][1]"}},
		{"a key that does not print", role("    " + strings.Repeat("k", 70) + ": '" + fakeGitHub + "'\n"), []string{"spec.(key hidden)"}},
		{"an env entry by its name", testCommandEnv("        - name: GITHUB_TOKEN\n          value: " + fakeGitHub + "\n"),
			[]string{"straza.runtime.command.env[GITHUB_TOKEN].value"}},
		{"an env entry whose name does not print", testCommandEnv("        - name: " + strings.Repeat("N", 70) + "\n          value: " + fakeGitHub + "\n"),
			[]string{"straza.runtime.command.env[0].value"}},
		{"an env mapping's entry", testApp(testHead + testServer + "straza:\n  runtime:\n    kind: command\n    command:\n      exec: npx\n      env:\n        GITHUB_TOKEN: " + fakeGitHub + "\n"),
			[]string{"straza.runtime.command.env.GITHUB_TOKEN"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScanSecrets(tc.it)
			if len(got) != len(tc.where) {
				t.Fatalf("got %d findings, want %d:\n%s", len(got), len(tc.where), testDescribe(got))
			}
			for i, where := range tc.where {
				if !strings.Contains(got[i].Sentence, ", "+where+" ") {
					t.Errorf("finding %d reads %q, want the place %q", i, got[i].Sentence, where)
				}
			}
		})
	}
}

// deepList is a Role document whose spec nests depth keys of 64 digits,
// each printable, over one flow list of items values.
func deepList(depth, items int) string {
	return deepItems(depth, strings.TrimSuffix(strings.Repeat("1,", items), ","))
}

// deepItems is deepList over the flow list of the items written.
func deepItems(depth int, items string) string {
	var b strings.Builder
	b.WriteString("apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n  name: r\nspec:\n")
	for i := range depth {
		b.WriteString(strings.Repeat(" ", 2*(i+1)) + fmt.Sprintf("%064d", i) + ":\n")
	}
	b.WriteString(strings.Repeat(" ", 2*(depth+1)) + "- [" + items + "]\n")
	return b.String()
}

// deepTokens is deepItems over n distinct GitHub-shaped tokens, each a
// place the scan refuses, and the path of the first of them, item 0 of the
// flow list that is item 0 of the block list.
func deepTokens(depth, n int) (string, string) {
	tokens := make([]string, n)
	for i := range tokens {
		tokens[i] = "gh" + "p_" + testHex(fmt.Sprint("token", i), 36)
	}
	path := "spec"
	for i := range depth {
		path += "." + fmt.Sprintf("%064d", i)
	}
	return deepItems(depth, strings.Join(tokens, ",")), path + "[0][0]"
}

// TestScanSecretsNamesTwentyPlacesAndCountsTheRest pins the cap on a list
// 120 keys deep: 20 places named, each with its whole path, and past them
// one secret.more that counts the rest.
func TestScanSecretsNamesTwentyPlacesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		hits, findings int
		more           string
	}{{20, 20, ""}, {21, 21, "1 more place holds"}, {2000, 21, "1980 more places hold"}} {
		text, first := deepTokens(120, tc.hits)
		got := ScanSecrets(Item{Kind: KindRole, Name: "r", Op: OpPut, Doc: text})
		if len(got) != tc.findings {
			t.Fatalf("%d hits: %d findings, want %d", tc.hits, len(got), tc.findings)
		}
		for i := range 20 {
			where := strings.TrimSuffix(first, "[0]") + fmt.Sprintf("[%d]", i)
			if got[i].Code != codeSecretShape || !strings.Contains(got[i].Sentence, ", "+where+" ") {
				t.Fatalf("%d hits: finding %d is %s %q, want the shape at %q", tc.hits, i, got[i].Code, got[i].Sentence, where)
			}
		}
		if last := got[len(got)-1]; tc.more != "" && (last.Code != codeSecretMore || last.Class != ClassRefused || !strings.Contains(last.Sentence, " "+tc.more+" ")) {
			t.Errorf("%d hits: the last finding is %s %s %q, want secret.more saying %q", tc.hits, last.Code, last.Class, last.Sentence, tc.more)
		}
	}
}

// TestScanSecretsAllocatesInStepWithItsHits pins that the scan writes the
// path and the words of no more places than it names: a Role of 842 KB, a
// list 120 keys of 64 bytes deep holding 20,000 tokens, costs it under 64
// bytes for each byte of the document. Under the race detector, which
// keeps no pooled regexp machine, the rules' own reading of 20,000 tokens
// costs about 3,600 bytes for each byte, so only the findings are pinned
// there. It runs serially, so no other test's allocations count.
func TestScanSecretsAllocatesInStepWithItsHits(t *testing.T) {
	text, _ := deepTokens(120, 20_000)
	rd, fs := ReadYAML(text)
	if len(fs) > 0 {
		t.Fatalf("ReadYAML refused %+v", fs)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	found := scanSecrets(rd, Item{Kind: KindRole, Name: "r", Op: OpPut, Doc: text})
	runtime.ReadMemStats(&after)
	if len(found) != 21 || found[20].Code != codeSecretMore {
		t.Fatalf("the scan found %d findings, want 20 and secret.more", len(found))
	}
	if perByte := (after.TotalAlloc - before.TotalAlloc) / uint64(len(text)); !raceOn && perByte > 64 {
		t.Errorf("the scan of %d bytes allocated %d bytes for each, want under 64", len(text), perByte)
	}
}

// TestScanSecretsKeepsPlacesApartOnAHashCollision pins that two places
// whose keys hash alike stay two places, compared by the path they write,
// and that one place reached twice, or two paths that write the same text,
// as a key holding a dot and two keys do, stay one, as the text named them.
func TestScanSecretsKeepsPlacesApartOnAHashCollision(t *testing.T) {
	t.Parallel()
	s := &secretScan{}
	at := func(keys ...string) int {
		for _, k := range keys {
			s.push(pathStep{key: k, index: stepKey})
		}
		id := s.intern(atPath, 0, 7)
		for range keys {
			s.pop()
		}
		return id
	}
	ab, ac := at("a", "b"), at("a", "c")
	if ab == ac {
		t.Errorf("a.b and a.c with one hash are one place %d, want two", ab)
	}
	if again := at("a", "b"); again != ab {
		t.Errorf("a.b again is place %d, want %d", again, ab)
	}
	if dotted := at("a.b"); dotted != ab {
		t.Errorf("the key a.b is place %d, want the place %d of a and b, whose text it writes", dotted, ab)
	}
	if key := s.intern(atKey, 0, 7); key == ab || key == ac {
		t.Errorf("a key at the top is place %d, which a path holds", key)
	}
}

// TestScanSecretsAllocatesInStepWithTheDraft pins that the secret scan
// writes no path for a place where it finds nothing: past the read of the
// tree, a Role 120 keys of 64 bytes deep over a list of 90,000 items costs
// it under 64 bytes for each byte of the document, ten times that under
// the race detector, which keeps no pooled regexp machine. It runs
// serially, so no other test's allocations count.
func TestScanSecretsAllocatesInStepWithTheDraft(t *testing.T) {
	limit := uint64(64)
	if raceOn {
		limit *= 10
	}
	text := deepList(120, 90_000)
	rd, fs := ReadYAML(text)
	if len(fs) > 0 {
		t.Fatalf("ReadYAML refused %+v", fs)
	}
	it := Item{Kind: KindRole, Name: "r", Op: OpPut, Doc: text}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	found := scanSecrets(rd, it)
	runtime.ReadMemStats(&after)
	if len(found) > 0 {
		t.Fatalf("the scan found %s", testDescribe(found))
	}
	if perByte := (after.TotalAlloc - before.TotalAlloc) / uint64(len(text)); perByte > limit {
		t.Errorf("the scan of %d bytes allocated %d bytes for each, want under %d", len(text), perByte, limit)
	}
}
