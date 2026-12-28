package filesend

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

// digestOf answers the digest of a content.
func digestOf(content string) Digest {
	sum := sha256.Sum256([]byte(content))
	return Digest{Algorithm: "sha-256", Value: base64.RawURLEncoding.EncodeToString(sum[:])}
}

// TestPartsForms pins the faults of the form that a crafted body can hold.
// Each row replaces old with new, once, in the body of two files.
func TestPartsForms(t *testing.T) {
	const (
		header1 = "Content-ID: <f1>\r\nContent-Type: application/zip\r\n\r\n"
		one     = "--b\r\n" + header1 + "first\r\n"
		two     = "--b\r\nContent-ID: <f2>\r\nContent-Type: application/zip\r\n\r\nsecond\r\n"
		start   = "--b\r\nContent-Type: application/json"
	)
	files := testFiles("first", "second")
	raw := written(t, "b", testCall, files, "first", "second")
	if !strings.Contains(raw, one+two) {
		t.Fatalf("the rows do not fit the body %q", raw)
	}
	// block answers the first file's header block of n bytes, with spaces in
	// front of a value.
	block := func(n int) string {
		const head, tail = "Content-ID:", "<f1>\r\nContent-Type: application/zip\r\n\r\n"
		return head + strings.Repeat(" ", n-len(head)-len(tail)) + tail
	}
	rows := []struct {
		name, old, new string
		ok             bool
	}{
		{"as written", "", "", true},
		{"header names in another case", "Content-ID: <f1>\r\nContent-Type", "content-id: <f1>\r\nCONTENT-TYPE", true},
		{"headers in the other order", header1, "Content-Type: application/zip\r\nContent-ID: <f1>\r\n\r\n", true},
		{"no space and a tab around a value", header1, "Content-ID:<f1>\r\nContent-Type:\tapplication/zip \r\n\r\n", true},
		{"a header block of 4096 bytes", header1, block(4096), true},
		{"a call over several lines", testCall, "{\r\n\"id\": 8,\n-- : 1\r\n}\r\n", true},

		{"a header block of 4097 bytes", header1, block(4097), false},
		{"a header block without an end", header1, "Content-ID: <f1>\r\n" + strings.Repeat("X: y\r\n", 100_000), false},
		{"a header line without an end", header1, strings.Repeat("X", 1<<20), false},
		{"the parts swapped", one + two, two + one, false},
		{"the first part missing", one, "", false},
		{"the last part missing", two, "", false},
		{"both parts missing", one + two, "", false},
		{"the first part twice", one, one + one, false},
		{"the last part twice", two, two + two, false},
		{"no Content-ID", "Content-ID: <f1>\r\n", "", false},
		{"no Content-Type on a file", "<f1>\r\nContent-Type: application/zip\r\n", "<f1>\r\n", false},
		{"no header on a file", header1, "\r\n", false},
		{"a header too many on a file", header1, "Content-Length: 5\r\n" + header1, false},
		{"Content-ID twice", header1, "Content-ID: <f1>\r\n" + header1, false},
		{"an id without brackets", "<f1>", "f1", false},
		{"an id in upper case", "<f1>", "<F1>", false},
		{"another type", "application/zip", "application/pdf", false},
		{"a type with a parameter", "application/zip", "application/zip; x=y", false},
		{"a header without a colon", header1, "Content-ID\r\n" + header1, false},
		{"a space in front of the colon", "Content-ID:", "Content-ID :", false},
		{"a header over two lines", "Content-ID: <f1>", "Content-ID:\r\n <f1>", false},
		{"a line feed alone in a header block", "<f1>\r\n", "<f1>\n", false},
		{"a part one byte short", "first", "firs", false},
		{"a part one byte long", "first", "first!", false},
		{"a part of nothing", "first", "", false},
		{"a line feed alone after a file", "first\r\n", "first\n", false},
		{"text after the boundary of a file", "first\r\n--b\r\n", "first\r\n--bc\r\n", false},
		{"spaces after a boundary", "first\r\n--b\r\n", "first\r\n--b \r\n", false},

		{"no type on the call", "Content-Type: application/json\r\n", "", false},
		{"another type on the call", "application/json", "text/plain", false},
		{"a header too many on the call", "Content-Type: application/json\r\n", "Content-Type: application/json\r\nContent-ID: <c>\r\n", false},
		{"text in front of the first boundary", start, "x\r\n" + start, false},
		{"an empty line in front of the first boundary", start, "\r\n" + start, false},
		{"a line in the call that begins with the boundary", testCall, "{\r\n--b: 1}", false},
		{"a line feed alone after the call", testCall + "\r\n", testCall + "\n", false},
		{"the end after the call", testCall + "\r\n--b\r\n", testCall + "\r\n--b--\r\n", false},

		{"no closing boundary", "--b--\r\n", "", false},
		{"no line end on the closing boundary", "--b--\r\n", "--b--", false},
		{"one dash on the closing boundary", "--b--\r\n", "--b-\r\n", false},
		{"a byte after the closing boundary", "--b--\r\n", "--b--\r\n!", false},
		{"an empty line after the closing boundary", "--b--\r\n", "--b--\r\n\r\n", false},
		{"nothing at all", raw, "", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if !strings.Contains(raw, row.old) {
				t.Fatalf("the body does not hold %q", row.old)
			}
			_, contents, err := readBack(contentType("b"), strings.NewReader(strings.Replace(raw, row.old, row.new, 1)), files)
			if (err == nil) != row.ok || row.ok && strings.Join(contents, "|") != "first|second" {
				t.Errorf("read %q, %v, want ok %v", contents, err, row.ok)
			}
			if err != nil && len(err.Error()) > 300 {
				t.Errorf("the error holds %d bytes", len(err.Error()))
			}
		})
	}
}

// TestPartsCut cuts a small body at every byte. No cut body reads as a
// whole one, and an error of the connection stays in the error's chain.
func TestPartsCut(t *testing.T) {
	files := testFiles("first", "")
	raw := written(t, "b", `{"id":1}`, files, "first", "")
	broke := errors.New("the connection broke")
	for i := range len(raw) {
		if _, _, err := readBack(contentType("b"), strings.NewReader(raw[:i]), files); err == nil {
			t.Errorf("the body cut after %d of %d bytes reads as whole", i, len(raw))
		} else if errors.Is(err, io.EOF) {
			t.Errorf("cut after %d bytes: the error reads as the end of a file: %v", i, err)
		}
		cut := io.MultiReader(strings.NewReader(raw[:i]), iotest.ErrReader(broke))
		if _, _, err := readBack(contentType("b"), cut, files); !errors.Is(err, broke) {
			t.Errorf("the connection broke after %d bytes, and the error is %v", i, err)
		}
	}
	if _, _, err := readBack(contentType("b"), strings.NewReader(raw), files); err != nil {
		t.Fatalf("the whole body: %v", err)
	}
	whole := io.MultiReader(strings.NewReader(raw), iotest.ErrReader(broke))
	if _, _, err := readBack(contentType("b"), whole, files); !errors.Is(err, broke) {
		t.Errorf("a break after the last byte reads as %v", err)
	}
}

// TestNewPartsContentType pins the one header a body is announced with.
func TestNewPartsContentType(t *testing.T) {
	rows := []struct {
		name, header string
		ok           bool
	}{
		{"as written", contentType("abc"), true},
		{"a quoted boundary", `multipart/related; boundary="a+b=c"; type="application/json"`, true},
		{"the parameters in the other order", `Multipart/Related; Type="application/json"; Boundary=abc`, true},
		{"a boundary of 70 characters", contentType(strings.Repeat("b", 70)), true},
		{"a boundary of 71 characters", contentType(strings.Repeat("b", 71)), false},
		{"no header", ``, false},
		{"no boundary", `multipart/related; type="application/json"`, false},
		{"an empty boundary", `multipart/related; boundary=""; type="application/json"`, false},
		{"a boundary with a space", `multipart/related; boundary="a b"; type="application/json"`, false},
		{"a boundary with a line break", "multipart/related; boundary=\"a\\\r\\\nb\"; type=\"application/json\"", false},
		{"two boundaries", contentType("abc") + "; boundary=abd", false},
		{"no type", `multipart/related; boundary=abc`, false},
		{"another type", `multipart/related; boundary=abc; type="text/plain"`, false},
		{"a parameter too many", contentType("abc") + `; start="<f1>"`, false},
		{"a form", `multipart/form-data; boundary=abc; type="application/json"`, false},
		{"JSON", `application/json`, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			read := &countReader{r: strings.NewReader("--abc\r\n")}
			p, err := NewParts(row.header, read)
			if (err == nil) != row.ok || (p != nil) != row.ok {
				t.Errorf("NewParts = %v, %v, want ok %v", p, err, row.ok)
			}
			if read.n != 0 {
				t.Errorf("NewParts read %d bytes of the body", read.n)
			}
		})
	}
}

// countReader counts the bytes read through it.
type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// TestPartsCallLimit pins the limit of the call: at it, over it, and a call
// without an end, of which no more than the limit is kept.
func TestPartsCallLimit(t *testing.T) {
	files := testFiles("first")
	for _, size := range []int{1, 2, 100, 4095, 4096, 4097, 9000} {
		call := strings.Repeat("a", size)
		raw := written(t, "b", call, files, "first")
		for _, limit := range []int{size - 1, size, size + 1} {
			p, err := NewParts(contentType("b"), strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call(int64(limit))
			var large *http.MaxBytesError
			if limit >= size && (err != nil || string(got) != call) {
				t.Errorf("a call of %d bytes under a limit of %d: %d bytes, %v", size, limit, len(got), err)
			} else if limit < size && (!errors.As(err, &large) || large.Limit != int64(limit) || got != nil) {
				t.Errorf("a call of %d bytes over a limit of %d: %d bytes, %v", size, limit, len(got), err)
			}
		}
	}
	const head = "--b\r\nContent-Type: application/json\r\n\r\n"
	endless := &countReader{r: io.MultiReader(strings.NewReader(head), zeros(1<<40))}
	p, err := NewParts(contentType("b"), endless)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(100_000); !errors.As(err, new(*http.MaxBytesError)) || endless.n > 110_000 {
		t.Errorf("a call without an end: %d bytes read, %v", endless.n, err)
	}
}

// TestPartsOrder pins the order of the reads: a read out of its turn is
// refused, and so is every read after a fault.
func TestPartsOrder(t *testing.T) {
	files := testFiles("first", "second")
	raw := written(t, "b", testCall, files, "first", "second")
	start := func(t *testing.T) *Parts {
		t.Helper()
		p, err := NewParts(contentType("b"), strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	call := func(p *Parts) error { _, err := p.Call(1000); return err }
	file := func(p *Parts, f File) error {
		r, err := p.File(f)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, r)
		return err
	}
	rows := []struct {
		name string
		last func(t *testing.T, p *Parts) error // the read out of its turn, after those in turn
	}{
		{"a file before the call", func(_ *testing.T, p *Parts) error { return file(p, files[0]) }},
		{"the end before the call", func(_ *testing.T, p *Parts) error { return p.End() }},
		{"the call twice", func(t *testing.T, p *Parts) error { must(t, call(p)); return call(p) }},
		{"the end before the files", func(t *testing.T, p *Parts) error { must(t, call(p)); return p.End() }},
		{"the second file first", func(t *testing.T, p *Parts) error { must(t, call(p)); return file(p, files[1]) }},
		{"a file while another is open", func(t *testing.T, p *Parts) error {
			must(t, call(p))
			_, err := p.File(files[0])
			must(t, err)
			return file(p, files[1])
		}},
		{"a file whose end was not read", func(t *testing.T, p *Parts) error {
			must(t, call(p))
			r, err := p.File(files[0])
			must(t, err)
			_, err = io.ReadFull(r, make([]byte, 5))
			must(t, err)
			return file(p, files[1])
		}},
		{"the end while a file is open", func(t *testing.T, p *Parts) error {
			must(t, call(p))
			must(t, file(p, files[0]))
			_, err := p.File(files[1])
			must(t, err)
			return p.End()
		}},
		{"a third file", func(t *testing.T, p *Parts) error {
			must(t, call(p))
			must(t, file(p, files[0]))
			must(t, file(p, files[1]))
			f := files[1]
			f.ID = "f3"
			return file(p, f)
		}},
		{"a File that breaks the rules", func(t *testing.T, p *Parts) error {
			must(t, call(p))
			f := files[0]
			f.Size = -1
			return file(p, f)
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p := start(t)
			err := row.last(t, p)
			if err == nil {
				t.Fatal("the read out of its turn is answered")
			}
			for what, again := range map[string]error{"the call": call(p), "a file": file(p, files[0]), "the end": p.End()} {
				if again == nil || again.Error() != err.Error() {
					t.Errorf("after the fault %q %s answers %v", err, what, again)
				}
			}
		})
	}
	t.Run("a file read after its fault", func(t *testing.T) {
		p, err := NewParts(contentType("b"), strings.NewReader(strings.Replace(raw, "first", "first!", 1)))
		must(t, err)
		must(t, call(p))
		r, err := p.File(files[0])
		must(t, err)
		_, first := io.ReadAll(r)
		if n, again := r.Read(make([]byte, 1)); n != 0 || first == nil || again == nil || again.Error() != first.Error() {
			t.Errorf("the fault %v reads as %d, %v the second time", first, n, again)
		}
	})
	t.Run("a file read past its end", func(t *testing.T) {
		p := start(t)
		must(t, call(p))
		r, err := p.File(files[0])
		must(t, err)
		if n, err := r.Read(nil); n != 0 || err != nil {
			t.Errorf("a read of no bytes answers %d, %v", n, err)
		}
		if b, err := io.ReadAll(r); string(b) != "first" || err != nil {
			t.Fatalf("read %q, %v", b, err)
		}
		must(t, file(p, files[1]))
		for range 2 {
			if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF {
				t.Errorf("a read of the first file after the second answers %d, %v", n, err)
			}
		}
		must(t, p.End())
		must(t, p.End())
	})
}

// FuzzParts reads crafted bodies. No body panics or answers another number
// of bytes than a file's size, and a body that reads as whole is one that
// NewBody can write: written again from what was read, it reads the same.
func FuzzParts(f *testing.F) {
	for _, contents := range [][]string{{"first"}, {"", "x"}, {"\r\n--b\r\n", "\r\n--b--\r\n"}} {
		files := testFiles(contents...)
		f.Add(contentType("b"), written(f, "b", testCall, files, contents...),
			int64(len(contents[0])), int64(len(contents[len(contents)-1])), len(contents) > 1)
	}
	for _, raw := range specFiles(f, "second-request") {
		var ex secondRequest
		if err := json.Unmarshal(raw, &ex); err != nil {
			f.Fatal(err)
		}
		f.Add(ex.Headers["Content-Type"], ex.Body, ex.Files[0].Size, ex.Files[len(ex.Files)-1].Size, len(ex.Files) > 1)
	}
	f.Fuzz(func(t *testing.T, header, body string, size1, size2 int64, second bool) {
		files := testFiles("", "")
		files[0].Size, files[1].Size = size1, size2
		if !second {
			files = files[:1]
		}
		call, contents, err := readBack(header, strings.NewReader(body), files)
		if err != nil || strings.Contains(call, "\n--another") {
			return
		}
		for i, c := range contents {
			if int64(len(c)) != files[i].Size {
				t.Fatalf("%s holds %d bytes, and its size is %d", files[i].ID, len(c), files[i].Size)
			}
		}
		again, texts, err := readBack(contentType("another"), strings.NewReader(written(t, "another", call, files, contents...)), files)
		if err != nil || again != call || fmt.Sprint(texts) != fmt.Sprint(contents) {
			t.Fatalf("written again it reads %q %q, %v, want %q %q", again, texts, err, call, contents)
		}
	})
}
