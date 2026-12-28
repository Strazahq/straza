package manager

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/rand"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// uploadKey is the key of the marks in the tests of an upload address.
var uploadKey = []byte("not-a-real-key-of-upload-marks")

// uploadHosts are where the API of these tests hands out addresses.
var uploadHosts = []string{"up.example.net", "*.blob.example.net"}

// placed answers the places of an answer whose addresses are taken at hosts.
func placed(t *testing.T, hosts []string, places ...string) *restPlace {
	t.Helper()
	top := &restPlace{}
	for _, p := range places {
		steps := parsePlace(p)
		if steps == nil {
			t.Fatalf("%s is no place", p)
		}
		top.add(steps, hosts)
	}
	return top
}

// markIn finds the marks of an answer, each with the closing quote.
var markIn = regexp.MustCompile(`#straza-[A-Za-z0-9_-]{22}"`)

// TestMarkOfAnAddress pins the mark: the key, the server's app ID, the user and
// the address decide it, a mark counts whole, and without a key or a user none
// is made or taken.
func TestMarkOfAnAddress(t *testing.T) {
	t.Parallel()
	const address = "https://up.example.net/a?sig=1"
	marks := addressMarks{key: uploadKey, app: "app-1", user: "u-kim"}
	mac := hmac.New(sha256.New, uploadKey)
	mac.Write([]byte("app-1\x00u-kim\x00" + address))
	right := "straza-" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	if got := marks.of(address); got != right || len(got) != len("straza-")+22 {
		t.Fatalf("the mark is %q, want %q", got, right)
	}
	if !marks.right(address, right) {
		t.Error("the right mark is refused")
	}
	last := map[bool]string{true: "B", false: "A"}[right[7] == 'A']
	for name, m := range map[string]string{
		"another server":  addressMarks{key: uploadKey, app: "app-2", user: "u-kim"}.of(address),
		"another user":    marks.by("u-lee").of(address),
		"another key":     addressMarks{key: []byte("another"), app: "app-1", user: "u-kim"}.of(address),
		"another address": marks.of(address + "1"),
		"no mark":         "",
		"the bare word":   "straza-",
		"a letter less":   right[:28],
		"a letter more":   right + "A",
		"without a word":  right[7:],
		"one letter":      "straza-" + last + right[8:],
		"another case":    strings.ToUpper(right),
	} {
		if marks.right(address, m) {
			t.Errorf("a mark is taken that is wrong by %s", name)
		}
	}
	bare := addressMarks{app: "app-1", user: "u-kim"}
	if bare.right(address, right) || bare.right(address, "") || bare.right(address, bare.of(address)) {
		t.Error("a manager without the key takes a mark")
	}
	nobody := marks.by("")
	if nobody.right(address, right) || nobody.right(address, nobody.of(address)) {
		t.Error("a call without a user takes a mark")
	}
}

// TestMarksInAnAnswer pins where an answer gets a mark, and that every other
// byte of it stays. In a wanted answer {address} stands for the mark of
// address, and an answer without a wanted one stays as it is.
func TestMarksInAnAnswer(t *testing.T) {
	t.Parallel()
	marks := addressMarks{key: uploadKey, app: "app-1", user: "u-kim"}
	const a, b = "https://up.example.net/a?x=1", "https://eu.blob.example.net//b%2F?s=+%20"
	for _, tc := range []struct {
		name, place, body, want string
	}{
		{"a name", "data.url", `{"data":{"url":"` + a + `","size":3}}`, `{"data":{"url":"` + a + `{` + a + `}","size":3}}`},
		{"the spaces and the order of an answer", "data.url", " {\n \"z\" : [1, 2.50 , -1e5],\r\n\t\"data\" : { \"url\" : \"" + a + "\" , \"n\":null, \"t\" :true } }\n ",
			" {\n \"z\" : [1, 2.50 , -1e5],\r\n\t\"data\" : { \"url\" : \"" + a + "{" + a + "}\" , \"n\":null, \"t\" :true } }\n "},
		{"a list", "data.ops[].url", `{"data":{"ops":[{"url":"` + a + `","m":"PUT"},{"m":"PUT"},{"url":"` + b + `"}]}}`,
			`{"data":{"ops":[{"url":"` + a + `{` + a + `}","m":"PUT"},{"m":"PUT"},{"url":"` + b + `{` + b + `}"}]}}`},
		{"lists in lists", "a[][].b[]", `{"a":[[{"b":["` + a + `"]}],[],[{"b":[]},{"b":["x","` + b + `"]}],{"b":["` + a + `"]}]}`,
			`{"a":[[{"b":["` + a + `{` + a + `}"]}],[],[{"b":[]},{"b":["x","` + b + `{` + b + `}"]}],{"b":["` + a + `"]}]}`},
		{"an answer that is a list", "[].u", `[{"u":"` + a + `"},{"v":"` + a + `"}]`, `[{"u":"` + a + `{` + a + `}"},{"v":"` + a + `"}]`},
		{"an answer that is a list of addresses", "[]", `["` + a + `",["` + a + `"],{"u":"` + a + `"}]`, `["` + a + `{` + a + `}",["` + a + `"],{"u":"` + a + `"}]`},
		{"a name that stands twice", "data.url", `{"data":{"url":"` + a + `","url":"` + b + `"},"data":{"url":"` + b + `"}}`,
			`{"data":{"url":"` + a + `{` + a + `}","url":"` + b + `{` + b + `}"},"data":{"url":"` + b + `{` + b + `}"}}`},
		{"escaped slashes and ampersands", "url", `{"url":"https:\/\/up.example.net\/a?x=1\u0026y=2"}`, `{"url":"https:\/\/up.example.net\/a?x=1\u0026y=2{https://up.example.net/a?x=1&y=2}"}`},
		{"an escaped name", "data.url", `{"d\u0061ta":{"\u0075rl":"` + a + `"}}`, `{"d\u0061ta":{"\u0075rl":"` + a + `{` + a + `}"}}`},
		{"a name outside of ASCII", "pièce.lien", `{"pi\u00e8ce":{"lien":"` + a + `"},"pièce":{"lien":"` + b + `"}}`, `{"pi\u00e8ce":{"lien":"` + a + `{` + a + `}"},"pièce":{"lien":"` + b + `{` + b + `}"}}`},
		{"a host in upper case", "u", `{"u":"HTTPS://UP.example.net/A"}`, `{"u":"HTTPS://UP.example.net/A{HTTPS://UP.example.net/A}"}`},

		{"the same address at other places", "data.url", `{"name":"` + a + `","data":{"fileName":"` + a + `","meta":{"url":"` + a + `"},"list":[{"url":"` + a + `"}]},"url":"` + a + `"}`, ""},
		{"a name with a dot in it", "data.url", `{"data.url":"` + a + `","data":{"x.url":"` + a + `"}}`, ""},
		{"a name in another case", "data.url", `{"Data":{"url":"` + a + `"},"data":{"URL":"` + a + `"}}`, ""},
		{"an object at the place", "data.url", `{"data":{"url":{"url":"` + a + `"}}}`, ""},
		{"a list at the place", "data.url", `{"data":{"url":["` + a + `"]}}`, ""},
		{"a number at the place", "data.url", `{"data":{"url":12.5e3}}`, ""},
		{"null, true and false at the place", "a[]", `{"a":[null,true,false]}`, ""},
		{"a text where an object belongs", "data.url", `{"data":"` + a + `"}`, ""},
		{"a list where an object belongs", "data.url", `{"data":[{"url":"` + a + `"}]}`, ""},
		{"an object where a list belongs", "data[]", `{"data":{"0":"` + a + `"}}`, ""},
		{"a host that no tool takes", "u[]", `{"u":["https://evil.example/a","https://blob.example.net/a","https://xblob.example.net/a","https://up.example.net.evil.example/a","https://a..blob.example.net/x","https://-a.blob.example.net/x"]}`, ""},
		{"no plain address", "u[]", `{"u":["","a","http://up.example.net/a","https://up.example.net:8443/a","https://kim@up.example.net/a","https://up.example.net/a#x","` + a + `#straza-` + strings.Repeat("A", 22) + `","https://up.example.net/\ud83d\ude00","https://up.example.net/a b"]}`, ""},
		{"an address over 8,192 bytes", "u", `{"u":"https://up.example.net/` + strings.Repeat("a", 8192) + `"}`, ""},
		{"no JSON", "u", `{"u":"` + a + `"`, ""},
		{"JSON with text behind it", "u", `{"u":"` + a + `"} ok`, ""},
		{"two JSON values", "u", `{"u":"` + a + `"}{"u":"` + a + `"}`, ""},
		{"a text", "u", "stored " + a, ""},
		{"one JSON text", "u", `"` + a + `"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.body
			if tc.want != "" {
				want = regexp.MustCompile(`(?i)\{https://[^{}"]*\}`).ReplaceAllStringFunc(tc.want, func(m string) string { return "#" + marks.of(m[1:len(m)-1]) })
			}
			top := placed(t, uploadHosts, tc.place)
			if got := marks.put(top, []byte(tc.body)); got != want {
				t.Errorf("the answer is\n%.600s\nwant\n%.600s", got, want)
			}
			if got := marks.by("").put(top, []byte(tc.body)); got != tc.body {
				t.Errorf("a call without a user gets the answer %s", got)
			}
			if got := (addressMarks{app: "app-1", user: "u-kim"}).put(top, []byte(tc.body)); got != tc.body {
				t.Errorf("without a key the answer is\n%.600s", got)
			}
			if got := marks.put(nil, []byte(tc.body)); got != tc.body {
				t.Errorf("the answer of a tool that hands out no address is\n%.600s", got)
			}
		})
	}
	t.Run("two places and two tools that take them", func(t *testing.T) {
		t.Parallel()
		top := placed(t, []string{"up.example.net"}, "a", "a.b", "c[]")
		top.add(parsePlace("a"), []string{"other.example.net"})
		const o = "https://other.example.net/1"
		body := `{"a":"` + o + `","c":["` + a + `","` + o + `"],"a":{"b":"` + a + `"}}`
		want := `{"a":"` + o + `#` + marks.of(o) + `","c":["` + a + `#` + marks.of(a) + `","` + o + `"],"a":{"b":"` + a + `#` + marks.of(a) + `"}}`
		if got := marks.put(top, []byte(body)); got != want {
			t.Errorf("the answer is\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("101 addresses", func(t *testing.T) {
		t.Parallel()
		body := `{"l":[` + strings.Repeat(`{"u":"`+a+`"},`, 100) + `{"u":"` + a + `"}]}`
		got := marks.put(placed(t, uploadHosts, "l[].u"), []byte(body))
		if n := len(markIn.FindAllString(got, -1)); n != 100 || len(got) != len(body)+100*30 || !strings.HasSuffix(got, `{"u":"`+a+`"}]}`) {
			t.Errorf("%d addresses have a mark, and the last one ends %q", n, got[len(got)-60:])
		}
	})
}

// TestMarksLeaveTheAnswer holds random answers against encoding/json: without
// its marks an answer is byte for byte the one that came, and it has as many
// marks as a decoder finds addresses at the place.
func TestMarksLeaveTheAnswer(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(7)) // #nosec G404 -- the answers of a test
	marks := addressMarks{key: uploadKey, app: "app-1", user: "u-kim"}
	const a = "https://up.example.net/a"
	names := []string{"a", "b", `\u0061`, `x\"y`, "", `\\`, "c.d"}
	space := func() string { return []string{"", "", " ", "\n\t", "\r\n "}[r.Intn(5)] }
	var value func(depth int) string
	value = func(depth int) string {
		parts := make([]string, r.Intn(4))
		switch n := r.Intn(10); {
		case n < 3:
			return space() + `"` + a + `"` + space()
		case depth > 5 || n == 3:
			return space() + []string{"null", "true", "-0.5E+3", `"\"[{"`, `"\\"`, `"]}"`, "17"}[r.Intn(7)] + space()
		case n < 7:
			for i := range parts {
				parts[i] = value(depth + 1)
			}
			return space() + "[" + strings.Join(parts, ",") + space() + "]" + space()
		}
		for i := range parts {
			parts[i] = space() + `"` + names[r.Intn(len(names))] + `"` + space() + ":" + value(depth+1)
		}
		return space() + "{" + strings.Join(parts, ",") + space() + "}" + space()
	}
	places, marked := []string{"a", "[]", "a.b", "a[]", "[].a", "a[].a", "a.a[][].b", "[].b[]"}, 0
	for range 20000 {
		body, place := value(0), places[r.Intn(len(places))]
		got := marks.put(placed(t, uploadHosts, place), []byte(body))
		if plain := markIn.ReplaceAllString(got, `"`); plain != body {
			t.Fatalf("without its marks the answer of %s is\n%s\nwant\n%s", place, plain, body)
		}
		n, want := len(markIn.FindAllString(got, -1)), addressesAt(t, body, parsePlace(place), a)
		if n != want {
			t.Fatalf("%s has %d marks, want %d in\n%s", place, n, want, body)
		}
		marked += n
	}
	if marked < 500 {
		t.Errorf("only %d addresses of all the answers stood at their place", marked)
	}
}

// addressesAt counts how often the text a stands at the steps of the JSON
// value raw. A name that stands twice in an object counts twice.
func addressesAt(t *testing.T, raw string, steps []string, a string) int {
	t.Helper()
	dec, n := json.NewDecoder(strings.NewReader(raw)), 0
	var walk func(steps []string, on bool)
	walk = func(steps []string, on bool) {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		if tok == a && on && len(steps) == 0 {
			n++
		}
		if tok != json.Delim('[') && tok != json.Delim('{') {
			return
		}
		for dec.More() {
			below := on && len(steps) > 0 && steps[0] == ""
			if tok == json.Delim('{') {
				key, _ := dec.Token()
				below = on && len(steps) > 0 && steps[0] != "" && key == steps[0]
			}
			if below {
				walk(steps[1:], true)
			} else {
				walk(nil, false)
			}
		}
		_, _ = dec.Token()
	}
	walk(steps, true)
	return n
}

// TestMarksMemory pins that the walk keeps nothing that grows with the depth
// or the number of the values of an answer. Beside the copy of the answer
// that every call makes it takes a constant.
func TestMarksMemory(t *testing.T) {
	const mib = 1 << 20
	marks := addressMarks{key: uploadKey, app: "app-1", user: "u-kim"}
	top := placed(t, uploadHosts, "[]", "[].a", "a.a.a", "a[]", "[].b[][]")
	for name, body := range map[string]string{
		"open lists":           strings.Repeat("[", mib),
		"lists in lists":       strings.Repeat("[", 9999) + strings.Repeat("]", 9999),
		"objects in objects":   strings.Repeat(`{"a":`, 9000) + "1" + strings.Repeat("}", 9000),
		"empty lists":          "[" + strings.Repeat("[],", mib/3-1) + "[]]",
		"numbers":              "[" + strings.Repeat("1,", mib/2-1) + "1]",
		"texts at the place":   "[" + strings.Repeat(`"",`, mib/3-1) + `""]`,
		"a long name":          `{"` + strings.Repeat("a", mib-8) + `":1}`,
		"a long escaped name":  `{"` + strings.Repeat(`\u0061`, mib/6-2) + `":1}`,
		"a long text":          `["` + strings.Repeat("a", mib-8) + `"]`,
		"a long escaped text":  `["` + strings.Repeat(`\u0061`, mib/6-2) + `"]`,
		"objects at the place": "[" + strings.Repeat(`{"a":[]},`, mib/9-1) + "1]",
	} {
		raw := []byte(body)
		_ = marks.put(top, raw) // fills the pools
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		same := marks.put(top, raw) == body
		runtime.ReadMemStats(&after)
		if !same {
			t.Errorf("%s: the answer changed", name)
		}
		if got := int64(after.TotalAlloc-before.TotalAlloc) - int64(len(body)); got > 512<<10 {
			t.Errorf("%s: %d bytes were allocated beside the %d of the answer", name, got, len(body))
		}
	}
}
