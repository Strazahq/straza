package drafts

import (
	"fmt"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// sizeRefused is the draft.size refusal of a draft of n bytes.
func sizeRefused(n int) []Finding {
	return []Finding{{Code: "draft.size", Class: ClassRefused,
		Sentence: fmt.Sprintf("The draft holds %s of documents and note, and a draft holds at most 1 MiB.", bytesWords(n)), Fix: "Split it into smaller drafts."}}
}

// TestDraftSize pins the size a door measures before it reads any text:
// every document, the kind, name, op and document of every item, and the
// note, answered in bytes and refused once together they hold more than
// 1 MiB, whatever the text holds.
func TestDraftSize(t *testing.T) {
	t.Parallel()
	role := func(doc int) []Item {
		return []Item{{Kind: KindRole, Name: "r", Op: OpPut, Doc: strings.Repeat("a", doc)}}
	}
	cases := []struct {
		name      string
		documents []string
		items     []Item
		note      string
		size      int
		want      []Finding
	}{
		{"nothing", nil, nil, "", 0, nil},
		{"documents and note of 1 MiB", []string{strings.Repeat("a", maxDraftBytes-3)}, nil, "abc", maxDraftBytes, nil},
		{"one byte over in the note", []string{strings.Repeat("a", maxDraftBytes-3)}, nil, "abcd", maxDraftBytes + 1, sizeRefused(maxDraftBytes + 1)},
		{"two documents over together", []string{strings.Repeat("a", maxDraftBytes/2), strings.Repeat("b", maxDraftBytes/2+1)}, nil, "", maxDraftBytes + 1, sizeRefused(maxDraftBytes + 1)},
		{"an item of 1 MiB with its kind, name and op", nil, role(maxDraftBytes - 8), "", maxDraftBytes, nil},
		{"an item one byte over", nil, role(maxDraftBytes - 7), "", maxDraftBytes + 1, sizeRefused(maxDraftBytes + 1)},
		{"a text over the limit that is no YAML", []string{strings.Repeat("{[", maxDraftBytes/2+1)}, nil, "", maxDraftBytes + 2, sizeRefused(maxDraftBytes + 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			size, got := DraftSize(tc.documents, tc.items, tc.note)
			if size != tc.size || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("DraftSize = %d,\n %+v\nwant %d,\n %+v", size, got, tc.size, tc.want)
			}
		})
	}
}

// yamlRefused is the draft.yaml refusal of sentence with fix.
func yamlRefused(sentence, fix string) []Finding {
	return []Finding{{Code: "draft.yaml", Class: ClassRefused, Sentence: sentence, Fix: fix}}
}

// The refusals of ReadYAML for each limit.
var (
	tooManyValues = yamlRefused("The draft holds more than 100,000 values, counting the ones its aliases repeat.", "Split it into smaller drafts.")
	tooDeep       = func(line int) []Finding {
		return yamlRefused(fmt.Sprintf("The draft nests deeper than 128 levels at line %d.", line), "Flatten that part of the document.")
	}
	tooManyKeys = func(line int) []Finding {
		return yamlRefused(fmt.Sprintf("The mapping at line %d holds more than 1,000 keys.", line), "Split it into smaller mappings.")
	}
	repeatedKey = func(line int, key string, first int) []Finding {
		return yamlRefused(fmt.Sprintf("Line %d repeats the key %q that line %d already set.", line, key, first), "Keep one of the two.")
	}
	repeatedOnALine = func(line int, key string) []Finding {
		return yamlRefused(fmt.Sprintf("Line %d repeats the key %q, which the same line already set.", line, key), "Keep one of the two.")
	}
	tooMuchText = yamlRefused("The draft holds more than 2 MiB of text, counting what its aliases repeat.", "Split it into smaller drafts.")
)

// aliasedText is a mapping whose key a holds n bytes of text under the
// anchor k and whose key b is its alias, 2n+2 bytes of text in all.
func aliasedText(n int) string {
	return "a: &k " + strings.Repeat("x", n) + "\nb: *k\n"
}

// taggedAliases is a list whose first value carries a written local tag of
// tagLen bytes under the anchor a, and whose items after it are aliases of
// it, so a parser that names the tag in a type error names it once for
// each alias.
func taggedAliases(tagLen, aliases int) string {
	var b strings.Builder
	b.WriteString("rules: [&a !<" + strings.Repeat("t", tagLen) + "> x")
	for range aliases {
		b.WriteString(", *a")
	}
	b.WriteString("]\n")
	return b.String()
}

// aliasedRule is a PolicySet whose first rule, under the anchor a, holds
// one key of keyLen bytes no rule field names, and whose rules after it
// are aliases of it, so the policy parser would name the key once for
// each alias.
func aliasedRule(keyLen, aliases int) string {
	var b strings.Builder
	b.WriteString("apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata:\n  name: p\nspec:\n  rules:\n    - &a\n      ? ")
	b.WriteString(strings.Repeat("k", keyLen) + "\n      : 1\n")
	b.WriteString(strings.Repeat("    - *a\n", aliases))
	return b.String()
}

// emptyMappings is a flow list of n empty mappings, n+1 values.
func emptyMappings(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat("{},", n), ",") + "]\n"
}

// distinctKeys is a flow mapping of n distinct short keys, each with the
// value 0.
func distinctKeys(n int) string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = "k" + strconv.FormatInt(int64(i), 36) + ": 0"
	}
	return "{" + strings.Join(keys, ",") + "}\n"
}

// nested is depth lists, each inside the one before, around inner.
func nested(depth int, inner string) string {
	return strings.Repeat("[", depth) + inner + strings.Repeat("]", depth)
}

// aliased is a mapping whose key a holds a list of n zeros under the anchor
// z, and whose key b holds a list of the alias *z repeated times times.
func aliased(n, times int) string {
	return "a: &z [" + strings.TrimSuffix(strings.Repeat("0,", n), ",") + "]\nb: [" + strings.TrimSuffix(strings.Repeat("*z,", times), ",") + "]\n"
}

// laughs is the alias bomb of levels lists, each holding the alias of the
// list before it ten times, in a few hundred bytes.
func laughs(levels int) string {
	var sb strings.Builder
	sb.WriteString("l0: &l0 [x,x,x,x,x,x,x,x,x,x]\n")
	for i := 1; i <= levels; i++ {
		prev := "*l" + strconv.Itoa(i-1)
		fmt.Fprintf(&sb, "l%d: &l%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(prev+",", 10), ","))
	}
	return sb.String()
}

// repeatedRole is a Role document whose root repeats the key a times
// times, after its kind and name, about 5 bytes for each repeat.
func repeatedRole(times int) string {
	return "apiVersion: straza.dev/v1beta1\nkind: Role\nmetadata:\n  name: x\n" + strings.Repeat("a: 0\n", times)
}

// TestReadYAMLRefuses pins the limits of a draft's YAML, three rows for
// each: at the limit, over it, and small on the wire but large in memory.
// The values count every scalar, list and mapping of every text of the
// draft, and what an alias names each time it appears. The text counts the
// bytes of every scalar, keys included, an alias adding what it names each
// time, so it passes 1 MiB only through an alias: a door's DraftSize
// refuses more than 1 MiB of text before ReadYAML reads it.
func TestReadYAMLRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		texts []string
		want  []Finding
	}{
		{"100,000 values", []string{emptyMappings(99_999)}, nil},
		{"100,001 values", []string{emptyMappings(100_000)}, tooManyValues},
		{"values counted across the texts of a draft", []string{emptyMappings(50_000), emptyMappings(50_000)}, tooManyValues},
		{"an alias that repeats a list of 1,000 values 100 times", []string{aliased(1000, 100)}, tooManyValues},
		{"an alias that repeats a list within the count", []string{aliased(1000, 90)}, nil},
		{"aliases nested ten deep, a billion values in 300 bytes", []string{laughs(9)}, tooManyValues},
		{"an alias inside the node it names", []string{"a: &s [0, *s]\n"}, tooManyValues},

		{"lists nested 128 deep", []string{nested(128, "0")}, nil},
		{"lists nested 129 deep", []string{"a: 1\nb: " + nested(129, "0") + "\n"}, tooDeep(2)},
		{"an alias of a list 100 deep, written 28 deep", []string{"a: &d " + nested(100, "0") + "\nb: " + nested(27, "*d") + "\n"}, nil},
		{"an alias of a list 100 deep, written 29 deep", []string{"a: &d " + nested(100, "0") + "\nb: " + nested(28, "*d") + "\n"}, tooDeep(2)},

		{"a mapping of 1,000 keys", []string{distinctKeys(1000)}, nil},
		{"a mapping of 1,001 keys", []string{"metadata:\n  labels: " + distinctKeys(1001)}, tooManyKeys(2)},
		{"1,001 short keys in 7 KB", []string{distinctKeys(1001)}, tooManyKeys(1)},

		{"a key written once in each of two mappings", []string{"a: {x: 1}\nb: {x: 2}\n"}, nil},
		{"a key written twice", []string{"a: 1\nb: 2\na: 3\n"}, repeatedKey(3, "a", 1)},
		{"a key written plain and quoted", []string{"x: 0\n'a': 1\n\"a\": 2\n"}, repeatedKey(3, "a", 2)},
		{"a key written twice on one line", []string{"a: 0\nrule: {id: x, effect: allow, id: y}\n"}, repeatedOnALine(2, "id")},
		{"a key written twice on one line of a large mapping", []string{strings.TrimSuffix(distinctKeys(500), "}\n") + ", k1: 2}\n"}, repeatedOnALine(1, "k1")},
		{"a key written twice on two lines of a flow mapping", []string{"{a: 1,\n b: 2,\n a: 3}\n"}, repeatedKey(3, "a", 1)},
		{"10 KB that repeats one key 2,000 times", []string{repeatedRole(2000)}, repeatedKey(6, "a", 5)},

		{"1 MiB of text with no alias", []string{strings.Repeat("x", maxDraftBytes)}, nil},
		{"700 KB of escapes that grow to 1 MiB of text, with no alias", []string{"description: \"" + strings.Repeat("\\L", 350_000) + "\"\n"}, nil},
		{"an alias that repeats 1 MiB of text, 2 MiB in all", []string{aliasedText(maxExpandedBytes/2 - 1)}, nil},
		{"an alias that repeats a byte more", []string{aliasedText(maxExpandedBytes / 2)}, tooMuchText},
		{"text counted across the texts of a draft", []string{aliasedText(maxExpandedBytes/4 - 1), aliasedText(maxExpandedBytes / 4)}, tooMuchText},
		{"6,000 aliases of a value whose written tag holds 32 KiB, 57 KB on the wire", []string{taggedAliases(32<<10, 6000)}, tooMuchText},
		{"1,500 aliases of a rule whose key holds 64 KiB, 79 KB on the wire", []string{aliasedRule(64<<10, 1500)}, tooMuchText},
		{"an alias of a long text written as a key", []string{"a: &k " + strings.Repeat("x", 800_000) + "\nb: {*k : 1}\nc: {*k : 1}\n"}, tooMuchText},

		{"a %TAG directive", []string{"%TAG !e! tag:example.com,2026:\n---\na: !e!x 1\n"}, []Finding{*tagDirectiveRefusal()}},
		{"a %TAG directive after another text", []string{"a: 1\n", "b: 2\n%TAG !e! tag:x:\n---\nc: 3\n"}, []Finding{*tagDirectiveRefusal()}},
		{"%TAG inside a value is no directive", []string{"description: \"%TAG is a word\"\n"}, nil},
		{"a text that is no YAML is left to the bundle reader", []string{"kind: [App\n"}, nil},
		{"an empty text", []string{""}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rd, got := ReadYAML(tc.texts...)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ReadYAML =\n %+v\nwant\n %+v", got, tc.want)
			}
			if (rd == nil) != (tc.want != nil) {
				t.Errorf("ReadYAML answered a Read %v with %d refusals", rd != nil, len(got))
			}
		})
	}
}

// TestReadYAMLWalkAllocatesNothingForARepeat pins that the walk past the
// read of the tree holds nothing in proportion to what a draft repeats: a
// key written 20,000 times and an alias bomb cost the walk under 64 KiB.
// It runs serially, so no other test's allocations count.
func TestReadYAMLWalkAllocatesNothingForARepeat(t *testing.T) {
	for _, text := range []string{repeatedRole(20_000), laughs(9), aliased(1000, 1000)} {
		docs, err := readDocuments(text)
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		w := yamlWalk{}
		refused := w.documents(docs)
		runtime.ReadMemStats(&after)
		if refused == nil {
			t.Fatalf("the walk of %d bytes refused nothing", len(text))
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 64<<10 {
			t.Errorf("the walk of %d bytes allocated %d bytes, want under 64 KiB", len(text), allocated)
		}
	}
}

// TestReadYAMLBoundsWhatAnAliasRepeats pins that what the policy parser
// writes for the aliases of a rule stays within a bound of the 1 MiB of
// text a draft may repeat: the parser names the unknown key of the rule
// once for each alias, ParseBundle allocates under 16 MiB for a rule
// ReadYAML lets through, and ReadYAML refuses 1,500 aliases of a key of 64
// KiB before the parser reads them. It runs serially, so no other test's
// allocations count.
func TestReadYAMLBoundsWhatAnAliasRepeats(t *testing.T) {
	for _, tc := range []struct {
		keyLen, aliases int
		refused         bool
	}{{1 << 10, 1000, false}, {16 << 10, 60, false}, {64 << 10, 14, false}, {64 << 10, 1500, true}} {
		text := aliasedRule(tc.keyLen, tc.aliases)
		rd, fs := ReadYAML(text)
		if (len(fs) > 0) != tc.refused {
			t.Errorf("ReadYAML of a key of %d bytes and %d aliases refused %v, want a refusal %v", tc.keyLen, tc.aliases, codes(fs), tc.refused)
		}
		if len(fs) > 0 {
			continue
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, refused := rd.ParseBundle([]string{text})
		runtime.ReadMemStats(&after)
		if len(refused) != 1 || refused[0].Code != "policy.parse" {
			t.Errorf("ParseBundle of a key of %d bytes and %d aliases refused %v, want policy.parse", tc.keyLen, tc.aliases, codes(refused))
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16<<20 {
			t.Errorf("ParseBundle of a key of %d bytes and %d aliases allocated %d MiB, want under 16", tc.keyLen, tc.aliases, allocated>>20)
		}
	}
}

// TestReadParsesEachTextOnce pins that a door's Read holds one tree for
// each text and one policy document for each PolicySet, after ParseBundle
// and Intake both read a PolicySet, a Role and an App through it, an item
// sent in the items form included, so no step read a text again.
func TestReadParsesEachTextOnce(t *testing.T) {
	t.Parallel()
	set := intakeSet("ops", "    - id: r1\n      tools: [mcp.call]\n      effect: allow\n")
	app := intakeServer("    kind: remote\n    remote:\n      url: https://api.example.com/mcp\n")
	rd, fs := ReadYAML(set.Doc, app.Doc, bundleRoleCanonical)
	if len(fs) > 0 {
		t.Fatalf("ReadYAML refused %+v", fs)
	}
	items, fs := rd.ParseBundle([]string{set.Doc, bundleRoleCanonical})
	if len(fs) > 0 || len(items) != 2 {
		t.Fatalf("ParseBundle = %d items, %+v", len(items), fs)
	}
	items = append(items, app)
	if fs := rd.Intake(Draft{Door: DoorAgent, Items: items}, agent); len(fs) > 0 {
		t.Fatalf("Intake refused %+v", findingLines(fs))
	}
	if len(rd.trees) != 3 || len(rd.sets) != 1 {
		t.Errorf("the Read holds %d trees and %d policy documents, want 3 and 1", len(rd.trees), len(rd.sets))
	}
}
