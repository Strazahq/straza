package agentguard

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestKeepRefusalBound pins the sentence keepRefusal keeps from a refused
// answer's body, which may come from a proxy between the service and
// strazad: at most 1,024 bytes in all, so a longer one is cut at a character
// boundary and ends with " ...", and without control characters, format
// characters and line or paragraph separators. An ordinary space stays.
// go-sdk still reads the body as it came. The rows name each dropped
// character by its code point, so this file holds none of them.
func TestKeepRefusalBound(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	ch := func(r rune) string { return string(r) }
	var (
		c1        = ch(0x85)   // NEXT LINE, a C1 control character
		softHy    = ch(0xAD)   // SOFT HYPHEN, a format character
		zeroWidth = ch(0x200B) // ZERO WIDTH SPACE, a format character
		lineSep   = ch(0x2028) // LINE SEPARATOR
		paraSep   = ch(0x2029) // PARAGRAPH SEPARATOR
		override  = ch(0x202E) // RIGHT-TO-LEFT OVERRIDE, a format character
		bom       = ch(0xFEFF) // ZERO WIDTH NO-BREAK SPACE, a format character
		euro      = ch(0x20AC) // three bytes
		eAcute    = ch(0xE9)   // two bytes
		face      = ch(0x1F600)
	)
	for _, tc := range []struct {
		name, sentence string
		want           string // empty: nothing is kept
	}{
		{"a sentence of 1,024 bytes passes whole", a(1024), a(1024)},
		{"a sentence of 5,000 bytes is cut", a(5000), a(1020) + " ..."},
		{"one byte over the bound is cut", a(1025), a(1020) + " ..."},
		{"a newline and an escape character are dropped", "Access was\n denied\x1b[0m.", "Access was denied[0m."},
		{"a tab and a C1 control character are dropped", "Ask\t your" + c1 + " admin.", "Ask your admin."},
		{"a bidi override, a zero-width space and the line and paragraph separators are dropped",
			"Ask" + override + " your" + zeroWidth + " admin" + lineSep + " now" + paraSep + ".", "Ask your admin now."},
		{"a byte order mark and a soft hyphen are dropped", bom + "Ad" + softHy + "min.", "Admin."},
		{"dropped characters do not count toward the bound", a(1024) + "\n\x1b" + zeroWidth + lineSep, a(1024)},
		{"a cut before a character of three bytes keeps it out whole", a(1019) + euro + a(10), a(1019) + " ..."},
		{"a character of two bytes that ends at the bound stays", a(1022) + eAcute, a(1022) + eAcute},
		{"a cut inside a run of characters of four bytes", strings.Repeat(face, 300), strings.Repeat(face, 255) + " ..."},
		{"a sentence of dropped characters only keeps nothing", "\n\r\x1b\x00" + override + paraSep, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, localapi.BaseURL+localapi.RouteMCP, nil)
			ctx, kept := keepingRefusals(req.Context())
			body, err := json.Marshal(localapi.Refusal{Error: tc.sentence})
			if err != nil {
				t.Fatal(err)
			}
			resp := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}
			resp = keepRefusal(req.WithContext(ctx), resp)
			got := ""
			if r := kept.Load(); r != nil {
				got = r.Msg
			}
			if got != tc.want {
				t.Errorf("kept %d bytes:\n%q\nwant %d bytes:\n%q", len(got), got, len(tc.want), tc.want)
			}
			if len(got) > 1024 {
				t.Errorf("kept %d bytes, want at most 1,024 with the cut mark", len(got))
			}
			if !utf8.ValidString(got) {
				t.Errorf("the kept sentence splits a character: %q", got)
			}
			if rest, _ := io.ReadAll(resp.Body); !bytes.Equal(rest, body) {
				t.Errorf("go-sdk reads %d bytes of the body, want the %d it came with", len(rest), len(body))
			}
		})
	}
}
