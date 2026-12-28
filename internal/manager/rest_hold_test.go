package manager

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/filesend"
)

// TestRestHoldsTheEndOfEachFile pins where the checks stand in a request: one
// for each file, in their order, when the file was read to its end, and
// before the API has the end of it, whatever follows the file. A call that is
// refused at a file gives the API at most the bytes in front of the last
// 64 KiB of that file, or in front of the whole file when it is smaller. It
// holds in every encoding, for one file and for ten, and for files of every
// size around the hold. A call that no check refuses gives the API the whole
// request, text behind the files included.
func TestRestHoldsTheEndOfEachFile(t *testing.T) {
	const mark = "{type: string, x-straza-file: {types: ['*/*'], maxBytes: 100000000}}"
	const behind = 300_000 // the text behind the last file, far over the hold
	fault := errors.New("the check refuses")
	list := func(n int) string {
		var items []string
		for i := range n {
			items = append(items, fmt.Sprintf(`{"f":%%f%d}`, i+1))
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	fields := func(n int) (schema, args string) {
		for i := range n {
			schema += fmt.Sprintf("f%02d: %s, ", i, mark)
			args += fmt.Sprintf(`"f%02d":%%f%d,`, i, i+1)
		}
		return schema, args
	}
	ten, tenArgs := fields(10)
	one, oneArgs := fields(1)
	z := `"zz":"` + strings.Repeat("z", behind) + `"`
	for _, tc := range []struct {
		name, enc, body, args string
		files                 int
	}{
		{"json, one file", "json", "{type: object, properties: {fs: {type: array, items: {type: object, properties: {f: " + mark + "}}}, zz: {type: string}}}", `{"body":{"fs":` + list(1) + `,` + z + `}}`, 1},
		{"json, ten files", "json", "{type: object, properties: {fs: {type: array, items: {type: object, properties: {f: " + mark + "}}}, zz: {type: string}}}", `{"body":{"fs":` + list(10) + `,` + z + `}}`, 10},
		{"multipart, one file", "multipart", "{type: object, properties: {" + one + "zz: {type: string}}}", `{"body":{` + oneArgs + z + `}}`, 1},
		{"multipart, ten files", "multipart", "{type: object, properties: {" + ten + "zz: {type: string}}}", `{"body":{` + tenArgs + z + `}}`, 10},
		{"related", "related", "{type: object, properties: {o: {type: object, properties: {zz: {type: string}}}, p: " + mark + "}}", `{"body":{"o":{` + z + `},"p":%f1}}`, 1},
		{"raw", "raw", mark, `{"body":%f1}`, 1},
	} {
		for _, size := range []int{0, 1, 1000, restHoldBytes, restHoldBytes + 1, 3 * restHoldBytes} {
			for _, refused := range slices.Compact([]int{0, min(1, tc.files-1), tc.files - 1, tc.files}) {
				t.Run(fmt.Sprintf("%s of %d bytes, refused at %d", tc.name, size, refused), func(t *testing.T) {
					var spec RestTool
					if err := yaml.Unmarshal([]byte(fileTool(tc.enc, tc.body)), &spec); err != nil {
						t.Fatal(err)
					}
					got := make(chan string, 1)
					api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						raw, _ := io.ReadAll(r.Body)
						got <- string(raw)
						_, _ = io.WriteString(w, "stored")
					}))
					defer api.Close()
					files, contents := make([]filesend.File, tc.files), make([]string, tc.files)
					for i := range files {
						contents[i] = text(size)
						files[i] = sentFile(i+1, "a.bin", "text/plain", contents[i])
					}
					args := fileArgs(t, tc.args, files)
					req, err := onePlan(t, fileTool(tc.enc, tc.body)).build(api.URL, nil, args, files, "")
					if err != nil {
						t.Fatal(err)
					}
					// front is what may leave before the refused check: all up to
					// the end of the file before, and all in front of the end of
					// the file itself that is held, which is 64 KiB of the file
					// also where it stands as base64.
					var front, end int64
					held := int64(restHoldBytes)
					if tc.enc == "json" {
						held = 87_384
					}
					for _, p := range req.Pieces {
						if end += int64(len(p.text)) + p.size; p.file == refused {
							front = max(front, end-held)
							break
						} else if p.file >= 0 {
							front = end
						}
					}
					var checked []int
					res, err := startedRest(t, api.URL, nil, spec).Call(t.Context(), CallInput{Tool: "up", Args: args, Files: &FileSend{
						Files: files,
						Open:  func(i int) (io.Reader, error) { return strings.NewReader(contents[i]), nil },
						Ended: func(i int) error {
							if checked = append(checked, i); i == refused {
								return fault
							}
							return nil
						},
						Sent: func() {}, Stop: func() {},
					}})
					for i, at := range checked {
						if i != at || len(checked) != min(refused+1, tc.files) {
							t.Fatalf("the checks ran at the files %v", checked)
						}
					}
					if refused == tc.files {
						if err != nil || res.IsError {
							t.Fatalf("the call answered %v %v", restTexts(res), err)
						}
						if arrived := <-got; int64(len(arrived)) != req.length() || strings.Count(arrived, "zzz") == 0 && tc.enc != "raw" {
							t.Errorf("the API got %d of %d bytes", len(arrived), req.length())
						}
						return
					}
					if !errors.Is(err, fault) {
						t.Fatalf("the call answered %v %v, want the fault", restTexts(res), err)
					}
					select {
					case arrived := <-got:
						if int64(len(arrived)) > front {
							t.Errorf("the API got %d bytes before the check, want at most %d of the %d up to the end of the file", len(arrived), front, end)
						}
					case <-time.After(200 * time.Millisecond): // no API was dialed
					}
				})
			}
		}
	}
}

// TestRestEarlyRefusalWithoutItsBody pins an API that refuses a call with a
// 4xx before it has the file and whose answer then breaks off, never comes or
// is over the tool's limit. The API said what it did, so the call answers the
// status without the body, as a refusal, and never as a call that may have
// run. The wait for the body has a bound of its own.
func TestRestEarlyRefusalWithoutItsBody(t *testing.T) {
	const size = 4 << 20
	for name, tc := range map[string]struct {
		length int
		body   string
		wait   time.Duration // how long the API keeps the connection after it
	}{
		"a body that breaks off":     {length: 100, body: "too big", wait: 100 * time.Millisecond},
		"a body that never comes":    {length: 100, body: "", wait: time.Minute},
		"a body that stalls":         {length: 100, body: "too big", wait: time.Minute},
		"a body over the tool's cap": {length: 40_000, body: strings.Repeat("x", 40_000), wait: 100 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			old := restRefusalWait
			restRefusalWait = 300 * time.Millisecond
			defer func() { restRefusalWait = old }()
			over := make(chan struct{})
			defer close(over)
			api := newFileAPI(t, func(w http.ResponseWriter, r *http.Request, _ func()) {
				_, _ = io.ReadFull(r.Body, make([]byte, 1000))
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = conn.Close() }()
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 413 Request Entity Too Large\r\nContent-Length: %d\r\n\r\n%s", tc.length, tc.body)
				select {
				case <-over:
				case <-time.After(tc.wait):
				}
			})
			c := &fileCall{content: text(size), limit: 32 << 10}
			c.open = func() (io.Reader, error) {
				return io.MultiReader(strings.NewReader(c.content[:size/2]), &slowReader{r: strings.NewReader(c.content[size/2:]), wait: time.Second}), nil
			}
			start := time.Now()
			res, err := c.run(t.Context(), t, api)
			if err != nil || !res.IsError || fmt.Sprint(restTexts(res)) != "[The API answered HTTP 413 Request Entity Too Large.]" || AnswerStatus(res, err) != 413 {
				t.Errorf("the call answered %q %v", restTexts(res), err)
			}
			if c.lasts.Load() != 0 || time.Since(start) > 5*time.Second {
				t.Errorf("the last check ran %d times, and the call took %s", c.lasts.Load(), time.Since(start))
			}
		})
	}
	if restRefusalWait != 10*time.Second {
		t.Errorf("the wait for the body of a refusal is %s, want 10 s", restRefusalWait)
	}
}
