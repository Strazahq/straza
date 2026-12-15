package drafts

import (
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// TestReadYAMLRefusesEveryTagDirective pins that a %TAG directive is
// refused unread wherever yaml.v3 reads one: at the start of the text or
// after any of the five line breaks it reads, a line feed, a carriage
// return, U+0085, U+2028 and U+2029, with a UTF-8 byte order mark before
// it or not, and that a text yaml.v3 would read as UTF-16, by its byte
// order mark, is refused too.
func TestReadYAMLRefusesEveryTagDirective(t *testing.T) {
	t.Parallel()
	body := " !e! tag:x," + strings.Repeat("a", 20_000) + "\n---\n[" + strings.Repeat("!e!a 1, ", 2_000) + "]\n"
	utf16 := yamlRefused("The draft is written in UTF-16, and a draft must be UTF-8.", "Save it as UTF-8 and send it again.")
	tag := []Finding{*tagDirectiveRefusal()}
	cases := []struct {
		name string
		text string
		want []Finding
	}{
		{"at the start", "%TAG" + body, tag},
		{"after a byte order mark at the start", "\uFEFF%TAG" + body, tag},
		{"after a line feed", "a: 1\n%TAG" + body, tag},
		{"after a carriage return", "\r%TAG" + body, tag},
		{"after a document and a carriage return", "a: 1\r%TAG" + body, tag},
		{"after %YAML and a carriage return", "%YAML 1.1\r%TAG" + body, tag},
		{"after U+0085", "\u0085%TAG" + body, tag},
		{"after U+2028", "\u2028%TAG" + body, tag},
		{"after U+2029", "\u2029%TAG" + body, tag},
		{"after a line feed and a byte order mark", "a: 1\n\uFEFF%TAG" + body, tag},
		{"after a carriage return and a byte order mark", "a: 1\r\uFEFF%TAG" + body, tag},
		{"after U+2028 and a byte order mark", "\u2028\uFEFF%TAG" + body, tag},
		{"inside a line is no directive", "a: 1 %TAG\n", nil},
		{"after a space is no directive", " %TAG\n", nil},
		{"after two byte order marks is no directive", "a: 1\n\uFEFF\uFEFF%TAG\n", nil},
		{"UTF-16 big endian", "\xFE\xFF\x00a\x00:\x00 \x001\x00\n", utf16},
		{"UTF-16 little endian", "\xFF\xFEa\x00:\x00 \x001\x00\n\x00", utf16},
		{"UTF-8 with its byte order mark", "\uFEFFa: 1\n", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := ReadYAML(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ReadYAML =\n %+v\nwant\n %+v", got, tc.want)
			}
		})
	}
}

// TestReadYAMLRefusesATagDirectiveUnread pins that the refusal reads
// nothing: a directive after a carriage return, which yaml.v3 would write
// into 4,000 nodes as a prefix of 200 KB, costs ReadYAML under 64 KiB. It
// runs serially, so no other test's allocations count.
func TestReadYAMLRefusesATagDirectiveUnread(t *testing.T) {
	text := "\r%TAG !e! tag:x," + strings.Repeat("a", 200_000) + "\n---\n[" + strings.Repeat("!e!a 1, ", 4_000) + "]\n"
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, fs := ReadYAML(text)
	runtime.ReadMemStats(&after)
	if len(fs) != 1 || !strings.Contains(fs[0].Sentence, "%TAG") {
		t.Fatalf("ReadYAML = %+v, want the refusal of the directive", fs)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; !raceOn && allocated > 64<<10 {
		t.Errorf("ReadYAML allocated %d bytes for %d bytes of text, want under 64 KiB", allocated, len(text))
	}
}
