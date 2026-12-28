package manager

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

// wide answers s in UTF-16 in order, behind its byte order mark.
func wide(order binary.AppendByteOrder, s string) string {
	out := order.AppendUint16(nil, 0xFEFF)
	for _, u := range utf16.Encode([]rune(s)) {
		out = order.AppendUint16(out, u)
	}
	return string(out)
}

// units answers the code units us in little endian behind their mark.
func units(us ...uint16) string {
	out := []byte{0xFF, 0xFE}
	for _, u := range us {
		out = binary.LittleEndian.AppendUint16(out, u)
	}
	return string(out)
}

// textTool answers the plan of a tool of access whose answers may hold limit
// bytes, 0 for the default, and the runtime it runs on.
func textTool(t *testing.T, access string, limit int) (*RestRuntime, *restPlan) {
	t.Helper()
	tool := restTool("items", access, "GET", "/items")
	if access != "read" {
		tool.Request.Method = "POST"
	}
	tool.MaxResponseBytes, tool.ResponseHeaders = limit, []string{"X-Next"}
	rt := startedRest(t, "http://127.0.0.1:9", nil, tool)
	return rt, rt.state.Load().plans.byName["items"]
}

// response is an answer with code and body, and the header pairs kv.
func response(code int, body string, kv ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// TestRestAnswerInUTF16 pins which bodies are text. One that starts with a
// UTF-16 byte order mark reaches the agent as UTF-8 without the mark, in a
// 2xx answer and behind the status of a 4xx or 5xx one. One that is no whole
// text is refused with the number of bytes that arrived, and an error status
// then stands alone. Without a mark a body is judged as UTF-8, whatever its
// Content-Type says.
func TestRestAnswerInUTF16(t *testing.T) {
	t.Parallel()
	const (
		ascii   = "Date,Package Name,Daily Device Installs\n2026-12-01,app.example,12\n"
		accents = "Zúčtovanie pôžičky, Größe, œuvre, Ωmega, дата"
		planes  = "a 😀 and 𝒳, then 日本語 and € and a real \uFFFD, up to \U0010FFFF"
		csv     = "Date,Name,Note\r\n2026-12-01,\"Smith, \"\"Joe\"\"\",\"two\r\nlines\"\r\n\r\n2026-12-02,,\t\r\n"
	)
	le, be := binary.LittleEndian, binary.BigEndian
	for _, tc := range []struct {
		name, body, want string // "" for a body that is no text
	}{
		{"little endian, ASCII", wide(le, ascii), ascii},
		{"big endian, ASCII", wide(be, ascii), ascii},
		{"little endian, accents", wide(le, accents), accents},
		{"big endian, accents", wide(be, accents), accents},
		{"little endian, outside the basic plane", wide(le, planes), planes},
		{"big endian, outside the basic plane", wide(be, planes), planes},
		{"a CSV keeps its line ends and quotes", wide(le, csv), csv},
		{"a second mark is a character", wide(le, "\uFEFFa"), "\uFEFFa"},
		{"the edges of one, two and three bytes", wide(be, "\x01\x7f\u0080\u07ff\u0800\ud7ff\ue000\uffff"), "\x01\x7f\u0080\u07ff\u0800\ud7ff\ue000\uffff"},
		{"UTF-8", accents, accents},
		{"UTF-8 behind its own mark", "\xef\xbb\xbf" + accents, "\xef\xbb\xbf" + accents},
		{"UTF-8 with a NUL", "a\x00b", "a\x00b"},
		{"UTF-16 without a mark, ASCII, is UTF-8 with NULs", "a\x00b\x00", "a\x00b\x00"},
		{"UTF-16 without a mark, accents", wide(le, accents)[2:], ""},
		{"big endian without a mark, accents", wide(be, accents)[2:], ""},
		{"the mark alone, little endian", "\xff\xfe", ""},
		{"the mark alone, big endian", "\xfe\xff", ""},
		{"half of the mark", "\xff", ""},
		{"three bytes", "\xff\xfe\xfd", ""},
		{"an odd number of bytes", wide(le, ascii) + "a", ""},
		{"a half character at the end, big endian", wide(be, ascii) + "\x00", ""},
		{"a high surrogate at the end", units('a', 0xD83D), ""},
		{"a high surrogate before a letter", units(0xD83D, 'a'), ""},
		{"two high surrogates", units(0xD83D, 0xD83D, 0xDE00), ""},
		{"a low surrogate alone", units('a', 0xDE00, 'b'), ""},
		{"a pair in the wrong order", units(0xDE00, 0xD83D), ""},
		{"a NUL", units('a', 0, 'b'), ""},
		{"a NUL at the end", units('a', 0), ""},
		{"UTF-32, little endian", "\xff\xfe\x00\x00a\x00\x00\x00", ""},
		{"UTF-32, little endian, its mark alone", "\xff\xfe\x00\x00", ""},
		{"UTF-32, big endian", "\x00\x00\xfe\xff\x00\x00\x00a", ""},
		{"a picture", "\x89PNG\r\n\x1a\n\x00\x00", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, access := range []string{"read", "write"} {
				rt, p := textTool(t, access, 0)
				for code, status := range map[int]string{
					200: "",
					404: "The API answered HTTP 404 Not Found.",
					503: "The API answered HTTP 503 Service Unavailable.",
				} {
					want := []string{tc.want}
					switch {
					case code == 200 && tc.want == "":
						want[0] = "The API answered HTTP 200 OK with " + SizeWords(int64(len(tc.body))) + " that are not text, and a tool of a REST API server returns text only, so Straza dropped the answer."
						if access == "write" {
							want[0] += restWentOK
						}
					case code != 200:
						if code == 503 && access == "write" {
							status += restMayRun
						}
						want = []string{status, tc.want}
						if tc.want == "" {
							want = want[:1]
						}
					}
					res, err := rt.answer(context.Background(), p, response(code, tc.body, "Content-Type", "text/csv; charset=utf-16le"), restWay{})
					if err != nil || !reflect.DeepEqual(restTexts(res), want) {
						t.Errorf("%d to a %s tool = %q, %v\nwant %q", code, access, restTexts(res), err, want)
						continue
					}
					if failed := code != 200 || tc.want == ""; res.IsError != failed || AnswerStatus(res, nil) != code {
						t.Errorf("%d to a %s tool: IsError %v and status %d, want %v", code, access, res.IsError, AnswerStatus(res, nil), failed)
					}
				}
			}
		})
	}
}

// TestRestAnswerInUTF16Limit pins that the tool's limit holds for the bytes
// that arrived and for the text made of them, less the headers that are
// passed back, on every status, and that a body over it is not copied.
func TestRestAnswerInUTF16Limit(t *testing.T) {
	t.Parallel()
	const limit = 1024
	rt, p := textTool(t, "read", limit)
	header := []string{"X-Next", "2"}
	taken := len("Response headers:\nX-Next: 2")
	for _, tc := range []struct {
		name, text string
		kv         []string
		served     bool
	}{
		{"three-byte characters that grow up to the limit", strings.Repeat("語", 341) + "a", nil, true},
		{"three-byte characters that grow one byte past it", strings.Repeat("語", 341) + "ab", nil, false},
		{"two-byte characters stay as long as they came", strings.Repeat("č", 511), nil, true},
		{"four-byte characters stay as long as they came", strings.Repeat("😀", 255), nil, true},
		{"ASCII up to the limit as it came", strings.Repeat("a", 511), nil, true},
		{"ASCII over the limit as it came, and under it as text", strings.Repeat("a", 512), nil, false},
		{"the headers take their part, at the limit", strings.Repeat("語", 332) + strings.Repeat("a", limit-taken-996), header, true},
		{"the headers take their part, one byte past it", strings.Repeat("語", 332) + strings.Repeat("a", limit-taken-995), header, false},
	} {
		for _, code := range []int{200, 404, 500} {
			res, err := rt.answer(context.Background(), p, response(code, wide(binary.LittleEndian, tc.text), tc.kv...), restWay{})
			if tooLarge := (*AnswerTooLargeError)(nil); !tc.served {
				if !errors.As(err, &tooLarge) || tooLarge.Limit != limit || res != nil {
					t.Errorf("%s, %d = %d blocks, %v, want an AnswerTooLargeError with the limit", tc.name, code, len(restTexts(res)), err)
				}
				continue
			}
			if err != nil || !strings.Contains(strings.Join(restTexts(res), "\n"), tc.text) {
				t.Errorf("%s, %d = %d blocks, %v, want the text", tc.name, code, len(restTexts(res)), err)
			}
		}
	}
}

// TestRestTextCopiesOnce pins that a body becomes text in one allocation of
// the size it needs, and that one which is no text or over the limit is
// judged with no copy: the one allocation then is the error.
func TestRestTextCopiesOnce(t *testing.T) {
	const n = 200 << 10
	_, p := textTool(t, "read", 0)
	wideText := []byte(wide(binary.BigEndian, strings.Repeat("語", n)))
	for _, tc := range []struct {
		name string
		body []byte
		room int64
		want float64
	}{
		{"UTF-8", bytes.Repeat([]byte("a"), n), n, 0},
		{"UTF-16", wideText, 3 * n, 1},
		{"UTF-16 over the limit once it is text", wideText, 3*n - 1, 1},
		{"UTF-16 with half a character at its end", wideText[:len(wideText)-1], 3 * n, 0},
		{"UTF-16 with a NUL at its end", append(bytes.Clone(wideText), 0, 0), 3*n + 1, 0},
	} {
		if got := testing.AllocsPerRun(5, func() { _, _, _ = p.text(tc.body, tc.room, &answerBook{ctx: context.Background()}) }); got != tc.want {
			t.Errorf("%s took %v allocations, want %v", tc.name, got, tc.want)
		}
	}
	text, ok, err := p.text(wideText, 3*n, &answerBook{ctx: context.Background()})
	if err != nil || !ok || len(text) != 3*n || cap(text) != 3*n {
		t.Errorf("text = %d bytes of %d, %v, %v, want the %d it needs", len(text), cap(text), ok, err, 3*n)
	}
}

// TestRestAnswerInUTF16Charge pins that the copy is booked before it is made,
// with the bytes that arrived and the text as the answer's size and the text
// as its printed length, and that a refusal drops the answer, on an error
// status too. An answer whose bytes and text fit the free bytes, one that is
// UTF-8 already, one that is no text and one over the limit book no copy.
func TestRestAnswerInUTF16Charge(t *testing.T) {
	t.Parallel()
	const n = 100 << 10
	three := strings.Repeat("語", n)
	refuseCopy := func(b booking) bool { return b.answer != b.printed }
	for _, tc := range []struct {
		name   string
		code   int
		body   string
		limit  int
		refuse func(booking) bool
		copied *booking // the booking of the copy, nil for none
		want   string   // served, nomemory, toolarge or nottext
	}{
		{"an answer that grows", 200, wide(binary.LittleEndian, three), 0, nil, &booking{answer: 2*n + 2 + 3*n, printed: 3 * n}, "served"},
		{"an answer that shrinks", 200, wide(binary.LittleEndian, strings.Repeat("a", n)), 0, nil, &booking{answer: 2*n + 2 + n, printed: n}, "served"},
		{"the text of an error", 500, wide(binary.BigEndian, three), 0, nil, &booking{answer: 2*n + 2 + 3*n, printed: 3 * n}, "served"},
		{"a refused copy", 200, wide(binary.LittleEndian, three), 0, refuseCopy, &booking{answer: 2*n + 2 + 3*n, printed: 3 * n}, "nomemory"},
		{"a refused copy of an error's text", 404, wide(binary.LittleEndian, three), 0, refuseCopy, &booking{answer: 2*n + 2 + 3*n, printed: 3 * n}, "nomemory"},
		{"a small answer", 200, wide(binary.LittleEndian, strings.Repeat("a", 1364)), 0, refuseAll, nil, "served"},
		{"UTF-8", 200, three, 0, refuseCopy, nil, "served"},
		{"no text", 200, wide(binary.LittleEndian, three) + "a", 0, refuseCopy, nil, "nottext"},
		{"over the limit as text", 200, wide(binary.LittleEndian, three), 3*n - 1, refuseCopy, nil, "toolarge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, p := textTool(t, "read", tc.limit)
			log := &chargeLog{refuse: tc.refuse}
			res, err := rt.answer(log.ctx(), p, response(tc.code, tc.body), restWay{})
			got := "served"
			switch tooLarge := (*AnswerTooLargeError)(nil); {
			case errors.Is(err, ErrAnswerNoMemory):
				got = "nomemory"
			case errors.As(err, &tooLarge):
				got = "toolarge"
			case err != nil:
				t.Fatal(err)
			case strings.Contains(restTexts(res)[0], "that are not text"):
				got = "nottext"
			}
			if got != tc.want || (err != nil) != (res == nil) {
				t.Errorf("answer = %s, want %s", got, tc.want)
			}
			calls := log.all()
			var copies []booking
			if len(calls) > 0 && calls[len(calls)-1].answer != calls[len(calls)-1].printed {
				copies, calls = calls[len(calls)-1:], calls[:len(calls)-1]
			}
			checkReadBookings(t, tc.name, calls, p.limit+1, false)
			switch {
			case tc.copied == nil && len(copies) != 0:
				t.Errorf("booked a copy, %+v", copies)
			case tc.copied != nil && (len(copies) != 1 || copies[0] != *tc.copied):
				t.Errorf("the copy was booked as %+v, want %+v", copies, *tc.copied)
			}
		})
	}
}

// TestRestAnswerInUTF16IsSearched pins that what searches an answer sees the
// text and not the bytes: a credential echoed in UTF-16 withholds the reply,
// in a 2xx answer and in the text of an error, and an upload address in a
// UTF-16 answer gets its mark and is taken back.
func TestRestAnswerInUTF16IsSearched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/body":
			_, _ = io.WriteString(w, wide(binary.LittleEndian, "you sent "+r.Header.Get("Authorization")))
		case "/error":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, wide(binary.BigEndian, "refused "+r.Header.Get("Authorization")))
		default:
			_, _ = io.WriteString(w, wide(binary.LittleEndian, "fine, žiadny kľúč"))
		}
	})
	mgr := serviceManager(t, &fakeSecrets{byApp: map[string]*Secret{}}, api.URL, restBearer,
		"{name: body_echo, access: read, description: Echoes., request: {method: GET, path: /body}}",
		"{name: error_echo, access: read, description: Echoes., request: {method: GET, path: /error}}",
		"{name: clean, access: read, description: Answers., request: {method: GET, path: /clean}}")
	for _, tool := range []string{"body_echo", "error_echo"} {
		if res, err := mgr.Call(ctx, "ses-1", "", "api", tool, nil, restSecret, nil); res != nil || !errors.Is(err, ErrCredentialEcho) {
			t.Errorf("%s = %v, %v, want no result and ErrCredentialEcho", tool, restTexts(res), err)
		}
	}
	if res, err := mgr.Call(ctx, "ses-1", "", "api", "clean", nil, restSecret, nil); err != nil || strings.Join(restTexts(res), "") != "fine, žiadny kľúč" {
		t.Errorf("a clean answer = %v, %v", restTexts(res), err)
	}

	const address = "https://uploads.example.com/a?x=1"
	r := newUploadRig(t, nil, "", uploadKey)
	handOut := newRestAPI(t, answerWith(200, wide(binary.BigEndian, `{"data":{"url":"`+address+`"}}`)))
	rt := restRuntimeOf(t, r.mgr, "api")
	p := rt.state.Load().plans.byName["reserve"]
	resp, err := http.Get(handOut.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	res, err := rt.answer(ctx, p, resp, restWay{user: uploader})
	marked := address + "#" + rt.marks.by(uploader).of(address)
	if want := `{"data":{"url":"` + marked + `"}}`; err != nil || strings.Join(restTexts(res), "") != want {
		t.Errorf("an answer with an address = %v, %v\nwant %s", restTexts(res), err, want)
	}
	if refusal, _ := r.mgr.AddressRefusal("api", "send", uploader, json.RawMessage(`{"address":"`+marked+`"}`)); refusal != "" {
		t.Errorf("the marked address is refused: %s", refusal)
	}
}

// TestUploadAnswerInUTF16 pins the answer of the two ways to send a file: to
// a path of the API, and to an upload address, whose line about the file
// still follows it.
func TestUploadAnswerInUTF16(t *testing.T) {
	t.Parallel()
	const said = "uložené, 保存しました"
	api := newFileAPI(t, func(w http.ResponseWriter, _ *http.Request, read func()) {
		read()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, wide(binary.LittleEndian, said))
	})
	res, err := (&fileCall{content: "abc"}).run(context.Background(), t, api)
	if err != nil || res.IsError || strings.Join(restTexts(res), "|") != said {
		t.Errorf("a path = %v, %v, want %s", restTexts(res), err, said)
	}

	host := newUploadHost(t, answerWith(201, wide(binary.BigEndian, said)))
	r := newUploadRig(t, nil, "", uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	res, err = (&uploadCall{tool: "send", address: r.reserve(t, "https://uploads.example.com/a", nil), contents: []string{"abc"}}).run(t, r.mgr, nil)
	if want := said + "|" + sentLine("abc", "3 bytes"); err != nil || strings.Join(restTexts(res), "|") != want {
		t.Errorf("an address = %v, %v\nwant %s", restTexts(res), err, want)
	}
}
