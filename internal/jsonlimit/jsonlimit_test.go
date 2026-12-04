package jsonlimit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
)

// list answers a JSON list of n copies of item.
func list(n int, item string) string {
	return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
}

// nested answers n lists, each inside the one before.
func nested(n int) string {
	return strings.Repeat("[", n) + strings.Repeat("]", n)
}

// keys answers an object of n unique short keys, each with the value 0.
func keys(n int) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(strconv.FormatInt(int64(i), 36))
		b.WriteString(`":0`)
	}
	b.WriteByte('}')
	return b.String()
}

// TestScan pins the two limits at the door: a body at each limit
// passes, one value or one level more is refused for that limit, and the
// shapes that are small on the wire and large in memory are refused. Text
// inside strings never counts.
func TestScan(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		body string
		want Limit
	}{
		// A list of k numbers counts the list, its opening bracket and k-1
		// commas: k+1.
		{"values at the limit", list(MaxValues-1, "0"), None},
		{"one value over the limit", list(MaxValues, "0"), Values},
		{"depth at the limit", nested(MaxDepth), None},
		{"one level over the limit", nested(MaxDepth + 1), Depth},
		{"depth at the limit inside an object", `{"a":` + nested(MaxDepth-1) + `}`, None},
		{"one level over inside an object", `{"a":` + nested(MaxDepth) + `}`, Depth},
		{"1 MiB of empty lists", list((1<<20)/3, "[]"), Values},
		{"1 MiB of empty objects", list((1<<20)/3, "{}"), Values},
		{"many short keys", keys(110_000), Values},
		{"4 MB of empty lists nested 62 deep", strings.Repeat("[", 61) + list(4_000_000/3, "[]") + strings.Repeat("]", 61), Values},
		{"nested 9,990 deep", nested(9990), Depth},
		{"a long string holds one value", `"` + strings.Repeat("a", 4<<20) + `"`, None},
		{"brackets and commas inside strings never count", list(MaxValues-1, `"[{,"`), None},
		{"an escaped quote does not end a string", `["\"` + strings.Repeat("[", MaxDepth+1) + `"]`, None},
		{"an escaped backslash ends before the quote", `["\\",` + nested(MaxDepth) + `]`, Depth},
		{"a scalar", `true`, None},
		{"an empty body", ``, None},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := Scan([]byte(row.body), MaxValues, MaxDepth); got != row.want {
				t.Fatalf("Scan = %v, want %v", got, row.want)
			}
		})
	}
}

// TestScanStrings pins the count and the depth of bodies whose strings hold
// brackets, braces, commas, escaped quotes and backslashes: each body is
// refused one below its count and its depth, and passes at them.
func TestScanStrings(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name          string
		body          string
		values, depth int
	}{
		{"brackets and commas in a string", `["a,b[c{d","}]"]`, 3, 1},
		{"an escaped quote", `["\"[,{","x"]`, 3, 1},
		{"an escaped backslash before the closing quote", `["\\",[]]`, 4, 2},
		{"a backslash and a quote", `{"k\\\"":[{"a":"\\"}]}`, 4, 3},
		{"a unicode escape of a quote", `["` + "\\" + `u0022,[",1]`, 3, 1},
		{"a key that holds brackets", `{"[[[":{"{{{":1}}`, 3, 2},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(row.body)
			if !json.Valid(body) {
				t.Fatalf("%s is not JSON", row.body)
			}
			if got := Scan(body, row.values, row.depth); got != None {
				t.Errorf("at %d values and %d levels: %v, want none", row.values, row.depth, got)
			}
			if got := Scan(body, row.values-1, row.depth); got != Values {
				t.Errorf("at %d values: %v, want values", row.values-1, got)
			}
			if got := Scan(body, row.values, row.depth-1); got != Depth {
				t.Errorf("at %d levels: %v, want depth", row.depth-1, got)
			}
		})
	}
}

// TestScanCount pins the count of values ScanCount hands back beside the
// limit: within both limits it is the count Scan checks, one plus one for
// each comma, opening bracket and opening brace outside a string, and at the
// limit of values it is that limit. Over a limit the limit is Scan's.
func TestScanCount(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name   string
		body   string
		limit  Limit
		values int
	}{
		{"an empty body", ``, None, 1},
		{"a scalar", `true`, None, 1},
		{"an empty list", `[]`, None, 2},
		{"a list of three numbers", `[1,2,3]`, None, 4},
		{"an object of two keys", `{"a":1,"b":[2]}`, None, 4},
		{"commas and brackets in a string", `["a,[{"]`, None, 2},
		{"a long string holds one value", `"` + strings.Repeat("a", 1<<20) + `"`, None, 1},
		{"values at the limit", list(MaxValues-1, "0"), None, MaxValues},
		{"empty lists up to the limit", list(MaxValues/2-1, "[]"), None, MaxValues - 1},
		{"one value over the limit", list(MaxValues, "0"), Values, MaxValues + 1},
		{"one level over the limit", nested(MaxDepth + 1), Depth, MaxDepth + 2},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			limit, values := ScanCount([]byte(row.body), MaxValues, MaxDepth)
			if limit != row.limit || values != row.values {
				t.Fatalf("ScanCount = %v, %d, want %v, %d", limit, values, row.limit, row.values)
			}
			if got := Scan([]byte(row.body), MaxValues, MaxDepth); got != limit {
				t.Errorf("Scan = %v, and ScanCount %v", got, limit)
			}
		})
	}
}

// TestLimitString pins the names the doors log.
func TestLimitString(t *testing.T) {
	t.Parallel()
	for l, want := range map[Limit]string{None: "", Values: "values", Depth: "depth"} {
		if got := l.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", l, got, want)
		}
	}
}

// TestScanAllocatesNothing pins that the scan builds nothing from the body,
// on a body within both limits and on one it refuses.
func TestScanAllocatesNothing(t *testing.T) {
	for _, body := range [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x","arguments":{"a":["\"[",1,2,{}]}}}`),
		[]byte(list(MaxValues, "[]")),
		[]byte(nested(MaxDepth + 1)),
	} {
		if n := testing.AllocsPerRun(20, func() { Scan(body, MaxValues, MaxDepth) }); n != 0 {
			t.Errorf("Scan allocated %v times on a body of %d bytes, want 0", n, len(body))
		}
	}
}

// decoded answers the number of values encoding/json decodes from body,
// every object, list, string, number, true, false and null and no object
// key, and the deepest nesting of its objects and lists.
func decoded(body []byte) (values, depth int, err error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	// key reports for each open object whether its next token is a key.
	type frame struct{ object, key bool }
	var stack []frame
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return values, depth, nil
		}
		if err != nil {
			return 0, 0, err
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			stack = stack[:len(stack)-1]
			continue
		}
		if n := len(stack); n > 0 && stack[n-1].object {
			if stack[n-1].key {
				stack[n-1].key = false
				continue
			}
			stack[n-1].key = true
		}
		values++
		if d, ok := tok.(json.Delim); ok {
			stack = append(stack, frame{object: d == '{', key: d == '{'})
			depth = max(depth, len(stack))
		}
	}
}

// FuzzScan holds for every body json.Valid accepts: the scan never counts
// fewer values than encoding/json decodes, and its depth is exact. The
// seeds run as a property table in every go test.
func FuzzScan(f *testing.F) {
	for _, seed := range []string{
		`0`, `""`, `[]`, `{}`, `null`, `true`, ` [ 1 , 2 ] `,
		`{"a":1,"a":2}`, `{"A":[1,{"b":null}],"c":"d"}`,
		`["a,b[c{d","}]"]`, `["\"[,{","x"]`, `["\\",[]]`, `{"k\\\"":[{"a":"\\"}]}`,
		`["` + "\\" + `u0022,[",1]`, `{"[[[":{"{{{":1}}`, `[[[[[]]]],[[]],{}]`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"x","arguments":{"t":"é\n\t"}}}`,
		list(50, "{}"), nested(MaxDepth + 1), keys(40),
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if !json.Valid(body) {
			return
		}
		values, depth, err := decoded(body)
		if err != nil {
			t.Fatalf("json.Valid accepted %q and the decoder refused it: %v", body, err)
		}
		if got := Scan(body, values-1, math.MaxInt); got != Values {
			t.Errorf("Scan of %q counted at most %d values, and encoding/json decodes %d", body, values-1, values)
		}
		if got := Scan(body, math.MaxInt, depth); got != None {
			t.Errorf("Scan of %q at its depth %d = %v, want none", body, depth, got)
		}
		if got := Scan(body, math.MaxInt, depth-1); depth > 0 && got != Depth {
			t.Errorf("Scan of %q at depth %d = %v, want depth, because it nests %d deep", body, depth-1, got, depth)
		}
	})
}
