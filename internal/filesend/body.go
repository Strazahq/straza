package filesend

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
)

// callType is the type of the first part, which holds the call.
const callType = "application/json"

// NewBody answers the body of the request that carries call, the JSON-RPC
// message of a tools/call, and after it the files in the order of their ids,
// with the value of its Content-Type header and its exact length. open
// answers the bytes of files[i]. It is called when the body reaches the
// file, so no more than one file is read at a time, and the caller closes
// what it opened.
//
// The body is read as it is sent and holds no file. A read fails, and the
// body then never reaches its end, when open or a file's own read fails,
// with that error in the chain, when a file is shorter or longer than its
// Size, and before the first byte when files break the rules of the spec.
func NewBody(call []byte, files []File, open func(i int) (io.Reader, error)) (contentType string, length int64, body io.Reader) {
	return newBody(rand.Text(), call, files, open)
}

// newBody is NewBody with the boundary b. The bytes of a file may hold the
// boundary, because the reader takes a file by its size, and no JSON text
// holds a random one.
func newBody(b string, call []byte, files []File, open func(i int) (io.Reader, error)) (string, int64, io.Reader) {
	header := `multipart/related; boundary=` + b + `; type="` + callType + `"`
	if err := checkFiles(files); err != nil {
		return header, 0, &failed{err: err}
	}
	var length int64
	var parts []io.Reader
	text := func(s string) {
		length += int64(len(s))
		parts = append(parts, strings.NewReader(s))
	}
	text("--" + b + "\r\nContent-Type: " + callType + "\r\n\r\n")
	length += int64(len(call))
	parts = append(parts, bytes.NewReader(call))
	for i, f := range files {
		text("\r\n--" + b + "\r\nContent-ID: <" + f.ID + ">\r\nContent-Type: " + f.MimeType + "\r\n\r\n")
		length += f.Size
		parts = append(parts, &exact{id: f.ID, size: f.Size, left: f.Size, open: func() (io.Reader, error) { return open(i) }})
	}
	text("\r\n--" + b + "--\r\n")
	return header, length, io.MultiReader(parts...)
}

// checkFiles holds the files of one call against the rules of the spec: at
// most 10, each within its own rules, with the ids f1, f2 and so on.
func checkFiles(files []File) error {
	if len(files) > maxFiles {
		return fmt.Errorf("the call holds %d files, and a call holds at most %d", len(files), maxFiles)
	}
	for i, f := range files {
		if err := f.check(); err != nil {
			return err
		}
		if want := fmt.Sprintf("f%d", i+1); f.ID != want {
			return fmt.Errorf("the file %s stands where %s belongs", f.ID, want)
		}
	}
	return nil
}

// failed is a body that no byte of leaves.
type failed struct{ err error }

func (f *failed) Read([]byte) (int, error) { return 0, f.err }

// exact reads a file that must hold exactly size bytes. It opens the file at
// the first read, and an error stays for every later read.
type exact struct {
	id         string
	size, left int64
	open       func() (io.Reader, error)
	r          io.Reader
	err        error
}

func (e *exact) Read(p []byte) (int, error) {
	if e.err == nil && e.r == nil {
		if e.r, e.err = e.open(); e.err != nil {
			e.err = fmt.Errorf("the file %s cannot be opened: %w", e.id, e.err)
		}
	}
	if e.err != nil || len(p) == 0 {
		return 0, e.err
	}
	if e.left == 0 {
		// One byte more shows a file that grew, before the end of the body
		// makes the request whole.
		switch _, err := io.ReadFull(e.r, make([]byte, 1)); err {
		case nil:
			e.err = fmt.Errorf("the file %s holds more than %d bytes", e.id, e.size)
		case io.EOF:
			e.err = io.EOF
		default:
			e.err = fmt.Errorf("the file %s cannot be read: %w", e.id, err)
		}
		return 0, e.err
	}
	n, err := e.r.Read(p[:min(int64(len(p)), e.left)])
	e.left -= int64(n)
	switch {
	case err == nil || errors.Is(err, io.EOF) && e.left == 0:
		// At the end the next read looks for a byte too many.
	case errors.Is(err, io.EOF):
		e.err = fmt.Errorf("the file %s ended after %d of %d bytes: %w", e.id, e.size-e.left, e.size, io.ErrUnexpectedEOF)
	default:
		e.err = fmt.Errorf("the file %s cannot be read: %w", e.id, err)
	}
	if e.err != nil {
		return n, e.err
	}
	return n, nil
}
