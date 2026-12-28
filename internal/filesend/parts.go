package filesend

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
)

// maxHeaderBytes is the most the header block of one part holds, with its
// empty line.
const maxHeaderBytes = 4 << 10

// boundaryRe is a boundary of RFC 2046 without a space.
var boundaryRe = regexp.MustCompile(`^[0-9A-Za-z'()+_,./:=?-]{1,70}$`)

// Parts reads the body that NewBody writes, once and in order: Call, then
// File for each file of the call, each read to its end, then End. It keeps
// no file in memory, and of the body it holds the call and a buffer of 4
// KiB.
//
// The first fault ends the reading, and every later read answers it again. A
// fault of the body's own read, such as a connection that broke, is in the
// error's chain. Every other error says that the bytes that came are not in
// the form of the spec, or that a read was made out of its turn. The text of
// an error holds nothing that the client sent but the id and the type of a
// file.
type Parts struct {
	r    *bufio.Reader
	line string // the two dashes and the boundary
	next where
	err  error
}

// where is what the next bytes of a body are.
type where int

const (
	atStart where = iota // the first boundary
	atPart               // the header block of a part
	inFile               // the bytes of a file
	atEnd                // the closing boundary was read
)

// NewParts answers the reader of a body whose Content-Type header is
// contentType. It reads nothing from body, so a header that is not the one
// of the spec is refused before the client is asked for its bytes.
func NewParts(contentType string, body io.Reader) (*Parts, error) {
	kind, params, err := mime.ParseMediaType(contentType)
	switch b := params["boundary"]; {
	case err != nil || kind != "multipart/related" || len(params) != 2 || params["type"] != callType:
		return nil, errors.New(`the Content-Type is not multipart/related with a boundary and the type "application/json" alone`)
	case !boundaryRe.MatchString(b):
		return nil, errors.New("the boundary in the Content-Type is not 1 to 70 letters, digits or marks of RFC 2046")
	default:
		return &Parts{r: bufio.NewReaderSize(body, maxHeaderBytes), line: "--" + b}, nil
	}
}

// Call answers the first part, the JSON-RPC message, of at most limit bytes.
// A longer one fails with an http.MaxBytesError, after no more than the
// limit and the buffer were read. It does not look at the JSON.
func (p *Parts) Call(limit int64) ([]byte, error) {
	if p.err == nil && p.next != atStart {
		return nil, p.fail(errors.New("the call was read already"))
	}
	if p.err != nil {
		return nil, p.err
	}
	if line, err := p.readLine(); err != nil {
		return nil, p.broken("before the call", err)
	} else if string(line) != p.line+"\r\n" {
		return nil, p.fail(errors.New("the body does not begin with the boundary"))
	}
	if err := p.header("the call", map[string]string{"Content-Type": callType}); err != nil {
		return nil, err
	}
	var call []byte
	for {
		// A line longer than the buffer comes in pieces. Only a piece after a
		// line end can be the boundary, whose line fits the buffer.
		piece, err := p.readLine()
		if bytes.HasSuffix(call, []byte("\r\n")) && bytes.HasPrefix(piece, []byte(p.line)) && err == nil {
			if err := p.boundary(string(piece)); err != nil {
				return nil, err
			}
			return call[:len(call)-2], nil
		}
		call = append(call, piece...)
		// The last line end belongs to the boundary and not to the call.
		if int64(len(call)) > limit+2 {
			return nil, p.fail(&http.MaxBytesError{Limit: limit})
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, p.broken("in the call", err)
		}
	}
}

// File answers the bytes of f, whose part must be the next one and carry its
// id and its type and no other header. The reader answers exactly f.Size
// bytes. It ends with io.EOF only when the boundary follows them, so a part
// that is shorter or longer never reads as a whole file. The bytes
// themselves are not checked.
func (p *Parts) File(f File) (io.Reader, error) {
	if p.err != nil {
		return nil, p.err
	}
	if err := f.check(); err != nil {
		return nil, p.fail(err)
	}
	switch p.next {
	case atPart:
	case atEnd:
		return nil, p.fail(fmt.Errorf("the body holds no part for the file %s", f.ID))
	default:
		return nil, p.fail(fmt.Errorf("the file %s was asked for before the part in front of it was read to its end", f.ID))
	}
	if err := p.header("the file "+f.ID, map[string]string{"Content-ID": "<" + f.ID + ">", "Content-Type": f.MimeType}); err != nil {
		return nil, err
	}
	p.next = inFile
	return &part{p: p, id: f.ID, size: f.Size, left: f.Size}, nil
}

// End checks that the closing boundary followed the last file and that the
// body ends with it.
func (p *Parts) End() error {
	switch {
	case p.err != nil:
		return p.err
	case p.next == atPart:
		return p.fail(errors.New("the body holds a part after the last file of the call"))
	case p.next != atEnd:
		return p.fail(errors.New("the end was asked for before the last part was read to its end"))
	}
	if _, err := p.r.ReadByte(); err == nil {
		return p.fail(errors.New("the body goes on after its closing boundary"))
	} else if err != io.EOF {
		return p.broken("after its closing boundary", err)
	}
	return nil
}

// readLine answers the next bytes up to and with a line feed, valid until
// the next read. A line longer than the buffer comes with
// bufio.ErrBufferFull, a buffer at a time.
func (p *Parts) readLine() ([]byte, error) { return p.r.ReadSlice('\n') }

// header reads a header block, which must hold the names of want with their
// values, each once and in any order, and nothing else. A name counts
// without regard to case, and spaces and tabs around a value do not count.
func (p *Parts) header(of string, want map[string]string) error {
	size, fault := 0, fmt.Errorf("the header block of %s does not hold exactly the headers of the spec with their values", of)
	for {
		line, err := p.readLine()
		if size += len(line); size > maxHeaderBytes || errors.Is(err, bufio.ErrBufferFull) {
			return p.fail(fmt.Errorf("the header block of %s holds more than %d bytes", of, maxHeaderBytes))
		}
		if err != nil {
			return p.broken("in the header block of "+of, err)
		}
		text, ok := strings.CutSuffix(string(line), "\r\n")
		if ok && text == "" && len(want) == 0 {
			return nil
		}
		name, value, colon := strings.Cut(text, ":")
		found := false
		for k, v := range want {
			if strings.EqualFold(k, name) && strings.Trim(value, " \t") == v {
				delete(want, k)
				found = true
				break
			}
		}
		if !ok || !colon || !found {
			return p.fail(fault)
		}
	}
}

// boundary takes the line of a boundary, which says what comes next.
func (p *Parts) boundary(line string) error {
	switch line {
	case p.line + "\r\n":
		p.next = atPart
	case p.line + "--\r\n":
		p.next = atEnd
	default:
		return p.fail(errors.New("a line begins with the boundary and goes on"))
	}
	return nil
}

// fail keeps the first fault for every later read.
func (p *Parts) fail(err error) error {
	if p.err == nil {
		p.err = err
	}
	return p.err
}

// broken is fail for a read of the body that failed at a place. A body that
// ended is not in the form of the spec, and io.EOF stays out of the chain,
// because a copy would take it for the end of a whole file.
func (p *Parts) broken(place string, err error) error {
	if err == io.EOF {
		return p.fail(errors.New("the body ended " + place))
	}
	return p.fail(fmt.Errorf("the body broke off %s: %w", place, err))
}

// part reads the bytes of one file.
type part struct {
	p    *Parts
	id   string
	size int64
	left int64
	done bool // the boundary after the file was read
}

// Read answers the next bytes of the file, and io.EOF only once the
// boundary after them was read.
func (f *part) Read(b []byte) (int, error) {
	switch p := f.p; {
	case f.done:
		return 0, io.EOF
	case p.err != nil:
		return 0, p.err
	case len(b) == 0:
		return 0, nil
	case f.left > 0:
		n, err := p.r.Read(b[:min(int64(len(b)), f.left)])
		f.left -= int64(n)
		if err != nil && (err != io.EOF || f.left > 0) {
			return n, p.broken("in the file "+f.id, err)
		}
		return n, nil
	}
	if err := f.end(); err != nil {
		return 0, err
	}
	f.done = true
	return 0, io.EOF
}

// end reads the line end and the boundary that follow the file.
func (f *part) end() error {
	line, err := f.p.readLine()
	if string(line) == "\r\n" {
		if line, err = f.p.readLine(); err == nil && strings.HasPrefix(string(line), f.p.line) {
			return f.p.boundary(string(line))
		}
	}
	if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
		return f.p.broken("after the file "+f.id, err)
	}
	return f.p.fail(fmt.Errorf("the part of the file %s does not end after its %d bytes", f.id, f.size))
}
