package redact

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"unicode"
	"unicode/utf8"
)

// hiddenFile is the list of characters that nobody can see. The console's
// tests read it too, web/ui/src/lib/hidden-characters.test.tsx, so strazad
// and the console escape the same ones.
const hiddenFile = "../../web/ui/src/test/testdata/hidden-characters.json"

type hiddenList struct {
	Hidden    [][2]string `json:"hidden"`
	Selectors [][2]string `json:"selectors"`
	Cases     []struct {
		What string `json:"what"`
		Text string `json:"text"`
		Want string `json:"want"`
	} `json:"cases"`
}

// readHidden answers the shared list, and its ranges as two sets.
func readHidden(t *testing.T) (list hiddenList, hidden, selectors map[rune]bool) {
	t.Helper()
	raw, err := os.ReadFile(hiddenFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("%s: %v", hiddenFile, err)
	}
	set := func(ranges [][2]string) map[rune]bool {
		out := map[rune]bool{}
		for _, r := range ranges {
			first, err := strconv.ParseInt(r[0], 16, 32)
			if err != nil {
				t.Fatalf("%s: %v", hiddenFile, err)
			}
			last, err := strconv.ParseInt(r[1], 16, 32)
			if err != nil || last < first {
				t.Fatalf("%s: the range %v: %v", hiddenFile, r, err)
			}
			for c := rune(first); c <= rune(last); c++ {
				out[c] = true
			}
		}
		return out
	}
	return list, set(list.Hidden), set(list.Selectors)
}

// TestNeutralizeEscapesTheSharedList holds Neutralize to the shared list
// over every code point. One that Go's tables do not assign is escaped too,
// whatever the list says, and a selector is escaped after an ASCII letter.
func TestNeutralizeEscapesTheSharedList(t *testing.T) {
	_, hidden, selectors := readHidden(t)
	if len(hidden) < 1000 || len(selectors) != 260 {
		t.Fatalf("the list names %d hidden characters and %d selectors", len(hidden), len(selectors))
	}
	wrong := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if got := variationSelector(r); got != selectors[r] {
			t.Errorf("U+%04X: a selector = %v, want %v", r, got, selectors[r])
			wrong++
		}
		want := hidden[r] || unicode.Is(unicode.Cn, r)
		if got := offending(r); got != want {
			t.Errorf("U+%04X: escaped = %v, want %v", r, got, want)
			wrong++
		}
		// No Go string holds half of a surrogate pair as a rune.
		if utf8.ValidRune(r) {
			in := "a" + string(r) + "b"
			if got := Neutralize(in) != in; got != (want || selectors[r]) {
				t.Errorf("U+%04X: Neutralize escapes it = %v, want %v", r, got, want || selectors[r])
				wrong++
			}
		}
		if wrong > 20 {
			t.Fatal("more differ")
		}
	}
}

// TestNeutralizeSharedCases runs the texts of the shared list: writing that
// people read stays as it is in every script, and what nobody sees becomes
// its escape. What is escaped once stays as it is.
func TestNeutralizeSharedCases(t *testing.T) {
	list, _, _ := readHidden(t)
	if len(list.Cases) < 20 {
		t.Fatalf("only %d cases", len(list.Cases))
	}
	for _, c := range list.Cases {
		t.Run(c.What, func(t *testing.T) {
			got := Neutralize(c.Text)
			if got != c.Want {
				t.Errorf("Neutralize(%+q) = %+q, want %+q", c.Text, got, c.Want)
			}
			if again := Neutralize(got); again != got {
				t.Errorf("a second Neutralize = %+q, want %+q", again, got)
			}
		})
	}
}
