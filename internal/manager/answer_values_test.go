package manager

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// valueSum prices commas, lists, objects and keys as valueCount does.
func valueSum(commas, lists, objects, keys int64) int64 {
	return commas*commaHeld + lists*listHeld + objects*objectHeld + keys*keyHeld
}

// TestValueCount pins what valueCount counts of a message, whatever the
// pieces it is read in: every comma, bracket, brace and colon outside a text,
// and none inside one, also behind an escaped quote or an escaped backslash.
// A line break ends a text, since JSON allows none inside, so a lone quote in
// a comment line of an event hides nothing of the line after it.
func TestValueCount(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, in string
		want     int64
	}{
		{"nothing", "", 0},
		{"one number", "12", 0},
		{"short numbers", "[1,2,3]", valueSum(2, 1, 0, 0)},
		{"lists of two numbers", "[[1,2],[3,4]]", valueSum(3, 3, 0, 0)},
		{"empty lists", "[[],[],[]]", valueSum(2, 4, 0, 0)},
		{"an object", `{"a":1,"b":{"c":[]}}`, valueSum(1, 1, 2, 3)},
		{"a text of brackets, commas and colons", `"[[1,2],{\n:}]"`, 0},
		{"a text behind an escaped quote", `["a\",[1,2]",3]`, valueSum(1, 1, 0, 0)},
		{"a text that ends in an escaped backslash", `["a\\",[1,2]]`, valueSum(2, 2, 0, 0)},
		{"keys with brackets in them", `{"[,":1,"{:":2}`, valueSum(1, 0, 1, 2)},
		{"an event with a lone quote in a comment line", ": it is \"open\\\ndata: [1,2]\n", valueSum(1, 1, 0, 2)},
	}
	for _, row := range rows {
		for _, size := range []int{1, 3, len(row.in) + 1} {
			var c valueCount
			for b := []byte(row.in); len(b) > 0; b = b[min(size, len(b)):] {
				c.read(b[:min(size, len(b))])
			}
			if c.held != row.want {
				t.Errorf("%s, in pieces of %d: held = %d, want %d", row.name, size, c.held, row.want)
			}
		}
	}
}

// TestAnswerSizeValues pins that answerSize prices the values of structured
// content and of _meta as the read of their JSON does, and each content item
// as an object, so that the answer of a command server, whose read books
// nothing, pays for them at its full price.
func TestAnswerSizeValues(t *testing.T) {
	t.Parallel()
	for _, sent := range []string{`{}`, `[]`, `[1,2,3]`, `[[1,2],[3,4]]`, `{"a":1,"b":{"c":[]},"d":["x",null,true]}`, `"a,b[c]"`, `null`} {
		var read valueCount
		read.read([]byte(sent))
		if _, _, got := answerSize(decodedResult(t, `{"content":[],"structuredContent":`+sent+`}`)); got != read.held+valueSum(0, 1, 0, 0) {
			t.Errorf("%s: answerSize holds %d for its values, want %d beside the empty content", sent, got, read.held)
		}
	}
	_, _, got := answerSize(&mcp.CallToolResult{Meta: mcp.Meta{"a": 1.0, "b": 2.0}, Content: []mcp.Content{&mcp.TextContent{Text: "[1,2]"}, &mcp.TextContent{}}})
	if want := valueSum(1, 0, 1, 2) + valueSum(1, 1, 2, 0); got != want {
		t.Errorf("two texts beside a _meta: answerSize holds %d for its values, want %d", got, want)
	}
}

// TestAnswerReaderBooksValues pins how the read of a remote server's answer
// books the values it counted: ahead of its bytes with the values so far, and
// once more with the whole message before the bytes that end an event, or the
// end of a JSON body, are handed on, since the SDK decodes the message right
// after. The values of one
// message do not count for the next. A refusal of that last booking fails the
// read with ErrAnswerNoMemory, which stays, and runs starved once. A message
// of 4 KiB books nothing.
func TestAnswerReaderBooksValues(t *testing.T) {
	t.Parallel()
	numbers := func(n int) string { return "[" + strings.TrimSuffix(strings.Repeat("1,", n), ",") + "]" }
	const n = 200_000
	body := numbers(n)
	whole := valueSum(n-1, 1, 0, 0)
	event := "data: " + body + "\n\n"
	inEvent := whole + valueSum(0, 0, 0, 1) // the colon behind data
	// lastOver refuses a booking that holds all the values of a message, which
	// only its last one does.
	lastOver := func(most int64) func(booking) bool { return func(b booking) bool { return b.values >= most } }
	rows := []struct {
		name   string
		split  answerSplit
		in     string
		refuse func(booking) bool
		ends   []int64 // the values of each message's last booking
	}{
		{"a JSON body", splitNone, body, nil, []int64{whole}},
		{"an event", splitEvent, event, nil, []int64{inEvent}},
		{"an event the stream ends in", splitEvent, "data: " + body, nil, []int64{inEvent}},
		{"two events", splitEvent, event + event, nil, []int64{inEvent, inEvent}},
		{"a refusal at the end of a JSON body", splitNone, body, lastOver(whole), nil},
		{"a refusal at the end of an event", splitEvent, event, lastOver(inEvent), nil},
		{"a refusal at the end of the first of two events", splitEvent, event + event, lastOver(inEvent), nil},
		{"a message of 4 KiB", splitNone, strings.Repeat(" ", 4<<10-7) + "[1,[2]]", refuseAll, []int64{}},
	}
	for _, row := range rows {
		for _, size := range []int{4093, 64 << 10, len(row.in)} {
			log := &chargeLog{refuse: row.refuse}
			starved := 0
			ctx := WithAnswerCharge(context.Background(), log.charge)
			a := &answerReader{r: chunked{strings.NewReader(row.in), size}, split: row.split, book: &answerBook{ctx: ctx, most: maxAnswerBytes + 1}, starved: func() { starved++ }}
			var got bytes.Buffer
			_, err := io.Copy(&got, a)
			if row.ends == nil {
				if !errors.Is(err, ErrAnswerNoMemory) || starved != 1 {
					t.Errorf("%s, in chunks of %d: read %v and starved %d times, want ErrAnswerNoMemory once", row.name, size, err, starved)
				}
				// A JSON body ends at its EOF, which the refusal took the place of.
				if row.split == splitEvent && strings.Contains(got.String(), "]") {
					t.Errorf("%s, in chunks of %d: the end of the message was handed on before its booking", row.name, size)
				}
				if again, err := a.Read(make([]byte, 16)); again != 0 || !errors.Is(err, ErrAnswerNoMemory) || starved != 1 {
					t.Errorf("%s, in chunks of %d: a read after the refusal = %d, %v, starved %d times", row.name, size, again, err, starved)
				}
				continue
			}
			if err != nil || got.String() != row.in || starved != 0 {
				t.Errorf("%s, in chunks of %d: read %d of %d bytes, %v, starved %d times", row.name, size, got.Len(), len(row.in), err, starved)
			}
			// Within a message no booking holds less than the one before it.
			ends := []int64{}
			calls := log.all()
			for i, b := range calls {
				if i+1 == len(calls) || calls[i+1].values < b.values {
					ends = append(ends, b.values)
				}
			}
			if len(ends) != len(row.ends) {
				t.Errorf("%s, in chunks of %d: the bookings of the messages end at %d, want %d", row.name, size, ends, row.ends)
				continue
			}
			for i, want := range row.ends {
				if ends[i] != want {
					t.Errorf("%s, in chunks of %d: message %d ends with a booking of %d for its values, want %d", row.name, size, i, ends[i], want)
				}
			}
		}
	}
}
