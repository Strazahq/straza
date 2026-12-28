package filesend

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

const testCall = `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{}}`

// testFiles answers a File for each content, with the ids in order.
func testFiles(contents ...string) []File {
	files := make([]File, len(contents))
	for i, c := range contents {
		files[i] = File{ID: fmt.Sprintf("f%d", i+1), Name: "a.bin", MimeType: "application/zip", Size: int64(len(c)),
			Digest: Digest{Algorithm: "sha-256", Value: emptyDigest}}
	}
	return files
}

// opener answers the open of NewBody over the contents.
func opener(contents ...string) func(int) (io.Reader, error) {
	return func(i int) (io.Reader, error) { return strings.NewReader(contents[i]), nil }
}

// written answers the body with the boundary b, whole.
func written(t testing.TB, b, call string, files []File, contents ...string) string {
	t.Helper()
	_, length, body := newBody(b, []byte(call), files, opener(contents...))
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw)) != length {
		t.Fatalf("the body holds %d bytes, and the length is %d", len(raw), length)
	}
	return string(raw)
}

// contentType answers the header of a body with the boundary b.
func contentType(b string) string {
	return `multipart/related; boundary=` + b + `; type="application/json"`
}

// readBack reads a body the way strazad does: the call, each file to its
// end, and the end of the body.
func readBack(contentType string, body io.Reader, files []File) (string, []string, error) {
	p, err := NewParts(contentType, body)
	if err != nil {
		return "", nil, err
	}
	call, err := p.Call(1 << 20)
	if err != nil {
		return "", nil, err
	}
	var contents []string
	for _, f := range files {
		r, err := p.File(f)
		if err != nil {
			return "", nil, err
		}
		b, err := io.ReadAll(r)
		if err != nil {
			return "", nil, err
		}
		contents = append(contents, string(b))
	}
	return string(call), contents, p.End()
}

// TestBodyRoundTrip pins that strazad reads back every byte the client
// writes, whatever the sizes and whatever the reads bring at once.
func TestBodyRoundTrip(t *testing.T) {
	random := func(n int) string {
		b, src := make([]byte, n), rand.NewChaCha8([32]byte{1})
		_, _ = src.Read(b)
		return string(b)
	}
	rows := []struct {
		name     string
		contents []string
	}{
		{"0 bytes", []string{""}},
		{"1 byte", []string{"\n"}},
		{"64 KiB minus one", []string{random(64<<10 - 1)}},
		{"64 KiB", []string{random(64 << 10)}},
		{"64 KiB plus one", []string{random(64<<10 + 1)}},
		{"two files", []string{"first", "second"}},
		{"an empty file between two others", []string{"first", "", "third"}},
		{"ten files", strings.Split("a,b,c,d,e,f,g,h,i,j", ",")},
		{"the line of the boundary in a file", []string{"\r\n--bound\r\n", "\r\n--bound--\r\n", "--bound--"}},
		{"line ends at both ends of a file", []string{"\r\n\r\n", "\r", "\n"}},
	}
	reads := map[string]func(io.Reader) io.Reader{
		"as they come": func(r io.Reader) io.Reader { return r }, "byte by byte": iotest.OneByteReader,
		"halved": iotest.HalfReader, "with the end beside the last bytes": iotest.DataErrReader,
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			files := testFiles(row.contents...)
			raw := written(t, "bound", testCall, files, row.contents...)
			for how, wrap := range reads {
				call, contents, err := readBack(contentType("bound"), wrap(strings.NewReader(raw)), files)
				if err != nil || call != testCall || strings.Join(contents, "|") != strings.Join(row.contents, "|") {
					t.Errorf("%s: read back %q and %d contents, %v", how, call, len(contents), err)
				}
			}
		})
	}
}

// TestBodyExactBytes pins the bytes of the form.
func TestBodyExactBytes(t *testing.T) {
	const want = "--b1\r\nContent-Type: application/json\r\n\r\n{\"id\":1}\r\n" +
		"--b1\r\nContent-ID: <f1>\r\nContent-Type: application/zip\r\n\r\nPK\r\n" +
		"--b1\r\nContent-ID: <f2>\r\nContent-Type: application/zip\r\n\r\n\r\n--b1--\r\n"
	if got := written(t, "b1", `{"id":1}`, testFiles("PK", ""), "PK", ""); got != want {
		t.Errorf("the body is\n%q\nwant\n%q", got, want)
	}
	header, _, _ := newBody("b1", nil, nil, nil)
	if header != `multipart/related; boundary=b1; type="application/json"` {
		t.Errorf("the header is %s", header)
	}
}

// TestNewBody pins the body as a request carries it: a boundary of its own
// each time, one the standard library's reader agrees with, and a length
// the server reads to the end.
func TestNewBody(t *testing.T) {
	contents := []string{"PK\x03\x04", "second"}
	files := testFiles(contents...)
	seen := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call, got, err := readBack(r.Header.Get("Content-Type"), r.Body, files)
		if err != nil || call != testCall || strings.Join(got, "|") != strings.Join(contents, "|") || r.ContentLength < 0 {
			http.Error(w, fmt.Sprint(call, got, err, r.ContentLength), http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	for range 3 {
		header, length, body := NewBody([]byte(testCall), files, opener(contents...))
		_, params, err := mime.ParseMediaType(header)
		if b := params["boundary"]; err != nil || len(b) < 20 || seen[b] || params["type"] != "application/json" {
			t.Fatalf("the header is %s, %v", header, err)
		}
		seen[params["boundary"]] = true
		var copied bytes.Buffer
		req, err := http.NewRequest(http.MethodPost, srv.URL, io.TeeReader(body, &copied))
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = length
		req.Header.Set("Content-Type", header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		said, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("the server read %s", said)
		}
		std := multipart.NewReader(&copied, params["boundary"])
		for i, want := range append([]string{testCall}, contents...) {
			part, err := std.NextRawPart()
			if err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(part); string(got) != want || err != nil {
				t.Errorf("mime/multipart reads part %d as %q, %v", i, got, err)
			}
		}
		if _, err := std.NextRawPart(); err != io.EOF {
			t.Errorf("mime/multipart reads on after the last part: %v", err)
		}
	}
}

// TestNewBodyFaults pins that a file that is not what its File says breaks
// the body off before its end, and that a file is opened when its turn
// comes and not before.
func TestNewBodyFaults(t *testing.T) {
	files := testFiles("first", "second")
	bad := func(edit func(*File)) []File {
		fs := testFiles("first", "second")
		edit(&fs[1])
		return fs
	}
	no := errors.New("no")
	rows := []struct {
		name  string
		files []File
		open  func(int) (io.Reader, error)
		wrap  error
		sent  bool // bytes may leave before the fault shows
	}{
		{"a file that shrank", files, opener("first", "secon"), io.ErrUnexpectedEOF, true},
		{"a file that grew", files, opener("first", "second!"), nil, true},
		{"a file that is empty now", files, opener("", "second"), io.ErrUnexpectedEOF, true},
		{"a file that cannot be opened", files, func(int) (io.Reader, error) { return nil, no }, no, true},
		{"a file that cannot be read", files, func(int) (io.Reader, error) { return iotest.ErrReader(no), nil }, no, true},
		{"a file that breaks at its end", files, func(i int) (io.Reader, error) {
			return io.MultiReader(strings.NewReader([]string{"first", "second"}[i]), iotest.ErrReader(no)), nil
		}, no, true},
		{"an id out of order", bad(func(f *File) { f.ID = "f1" }), opener("first", "second"), nil, false},
		{"a type with a line break", bad(func(f *File) { f.MimeType = "a/b\r\nX: y" }), opener("first", "second"), nil, false},
		{"a negative size", bad(func(f *File) { f.Size = -1 }), opener("first", "second"), nil, false},
		{"eleven files", testFiles(strings.Split("abcdefghijk", "")...), opener(strings.Split("abcdefghijk", "")...), nil, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, _, body := newBody("bound", []byte(testCall), row.files, row.open)
			raw, err := io.ReadAll(body)
			if err == nil || row.wrap != nil && !errors.Is(err, row.wrap) {
				t.Errorf("the body ends with %v", err)
			}
			if !row.sent && len(raw) > 0 || strings.Contains(string(raw), "--bound--") {
				t.Errorf("%q left before the fault showed", raw)
			}
			if n, again := body.Read(make([]byte, 10)); n != 0 || again == nil || again == io.EOF {
				t.Errorf("a read after the fault answers %d, %v", n, again)
			}
		})
	}
	t.Run("a file is opened in its turn", func(t *testing.T) {
		opened := 0
		_, _, body := newBody("bound", []byte(testCall), files, func(i int) (io.Reader, error) {
			opened++
			return strings.NewReader([]string{"first", "second"}[i]), nil
		})
		head := len("--bound\r\nContent-Type: application/json\r\n\r\n" + testCall)
		if _, err := io.ReadFull(body, make([]byte, head)); err != nil || opened != 0 {
			t.Errorf("after the call %d files are open, %v", opened, err)
		}
		rest := len("\r\n--bound\r\nContent-ID: <f1>\r\nContent-Type: application/zip\r\n\r\nfirst")
		if _, err := io.ReadFull(body, make([]byte, rest)); err != nil || opened != 1 {
			t.Errorf("after the first file %d files are open, %v", opened, err)
		}
	})
}

// zeros is a file of n bytes that no memory holds.
func zeros(n int64) io.Reader { return io.LimitReader(zeroReader{}, n) }

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestBodyHoldsNoFile pins that neither side keeps a file in memory: 256
// MiB go through both with less than 1 MiB allocated.
func TestBodyHoldsNoFile(t *testing.T) {
	const size = 256 << 20
	files := testFiles("")
	files[0].Size = size
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	header, _, body := NewBody([]byte(testCall), files, func(int) (io.Reader, error) { return zeros(size), nil })
	p, err := NewParts(header, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(1 << 20); err != nil {
		t.Fatal(err)
	}
	r, err := p.File(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, r, make([]byte, 32<<10)); n != size || err != nil {
		t.Fatalf("%d bytes came through, %v", n, err)
	}
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("%d bytes were allocated for a file of %d", got, size)
	}
}

// secondRequest is an example of the spec of the request with the files.
type secondRequest struct {
	Headers map[string]string `json:"headers"`
	Files   []File            `json:"files"`
	Body    string            `json:"body"`
	Reason  string            `json:"reason"`
}

// TestSpecSecondRequests reads every example of the spec. A valid one is
// what NewBody writes, byte for byte, and its call names the same files. An
// invalid one is refused, and it says why.
func TestSpecSecondRequests(t *testing.T) {
	for name, raw := range specFiles(t, "second-request") {
		t.Run(name, func(t *testing.T) {
			var ex secondRequest
			if err := json.Unmarshal(raw, &ex); err != nil {
				t.Fatal(err)
			}
			header := ex.Headers["Content-Type"]
			if got := fmt.Sprint(len(ex.Body)); got != ex.Headers["Content-Length"] {
				t.Errorf("the body holds %s bytes, and Content-Length says %s", got, ex.Headers["Content-Length"])
			}
			if ex.Headers[HeaderFiles] != "1" || ex.Headers[HeaderSession] == "" {
				t.Errorf("the headers are %v", ex.Headers)
			}
			call, contents, err := readBack(header, strings.NewReader(ex.Body), ex.Files)
			if !strings.HasPrefix(name, "valid-") {
				if err == nil || ex.Reason == "" {
					t.Errorf("read without an error, and the reason is %q", ex.Reason)
				}
				return
			}
			if err != nil || ex.Reason != "" {
				t.Fatalf("not read: %v, and the reason is %q", err, ex.Reason)
			}
			_, params, _ := mime.ParseMediaType(header)
			again, _, _ := newBody(params["boundary"], nil, nil, nil)
			if got := written(t, params["boundary"], call, ex.Files, contents...); got != ex.Body || again != header {
				t.Errorf("NewBody writes\n%s\n%q\nwant\n%s\n%q", again, got, header, ex.Body)
			}
			if got := filesOf(t, call); fmt.Sprint(got) != fmt.Sprint(ex.Files) {
				t.Errorf("the call names the files %v, and the example %v", got, ex.Files)
			}
			for i, f := range ex.Files {
				if !Fits(f.MimeType, []byte(contents[i])) || digestOf(contents[i]) != f.Digest {
					t.Errorf("%s is not the file its object describes", f.ID)
				}
			}
		})
	}
}

// filesOf answers the file objects of an example's call in the order of a
// walk, which is the order of the ids.
func filesOf(t *testing.T, call string) []File {
	t.Helper()
	var msg struct {
		Params struct {
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(call), &msg); err != nil {
		t.Fatal(err)
	}
	const file = `{"type":"string","x-straza-file":{"types":["*/*"],"maxBytes":1}}`
	schema := `{"properties":{"body":{"properties":{"data":` + file + `,"files":{"items":{"properties":{"data":` + file + `}}}}}}}`
	if strings.Contains(call, `"body":{"id"`) {
		schema = `{"properties":{"body":` + file + `}}`
	}
	var files []File
	if _, err := Walk(object(t, schema), msg.Params.Arguments, func(_ string, _ Mark, v any) (any, error) {
		var f File
		err := json.Unmarshal([]byte(mustJSON(t, v)), &f)
		files = append(files, f)
		return v, err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}
