package manager

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/strazahq/straza/internal/filesend"
)

// errFileMissing is the fault of a call whose arguments and files do not
// belong together. The gateway holds every marked string to a file object
// before the call, so only a fault in Straza answers it.
var errFileMissing = errors.New("a file of the call did not come with it, so Straza did not send the call")

// restFiles are the files of one call and the text that stands for each of
// them while the body is written: a random token, which no argument holds.
type restFiles struct {
	files  []filesend.File
	marks  []filesend.Mark
	tokens []string
	body   any // the body argument with the token of each file in its place
}

// place takes the files out of the arguments of a call. It answers the
// arguments to check, in which each file reads as a person reads it, and
// the files with their tokens, nil when the call has none. A marked string
// that holds something else than one of files is refused.
func (p *restPlan) place(args json.RawMessage, files []filesend.File) (json.RawMessage, *restFiles, error) {
	if p.files == nil {
		if len(files) > 0 {
			return nil, nil, errFileMissing
		}
		return args, nil, nil
	}
	sent := &restFiles{files: files}
	shown, err := filesend.Walk(p.files, args, func(_ string, m filesend.Mark, _ any) (any, error) {
		i := len(sent.marks)
		if i >= len(files) {
			return nil, errFileMissing
		}
		sent.marks, sent.tokens = append(sent.marks, m), append(sent.tokens, rand.Text())
		return files[i].String(), nil
	})
	switch {
	case errors.Is(err, errFileMissing):
		return nil, nil, err
	case err != nil:
		return nil, nil, restRefuse("%s", err.Error())
	case len(sent.marks) != len(files):
		return nil, nil, errFileMissing
	case len(files) == 0:
		return shown, nil, nil
	}
	i := 0
	placed, err := filesend.Walk(p.files, args, func(string, filesend.Mark, any) (any, error) {
		i++
		return sent.tokens[i-1], nil
	})
	if err != nil {
		return nil, nil, err
	}
	in, r := restArgs(placed)
	if r != nil {
		return nil, nil, r
	}
	sent.body = in["body"]
	return shown, sent, nil
}

// at answers the index of the file whose token v is, and -1 for any other
// value and for a call without files.
func (f *restFiles) at(v any) int {
	if s, ok := v.(string); ok && f != nil {
		for i, token := range f.tokens {
			if s == token {
				return i
			}
		}
	}
	return -1
}

// typeOf is the type the API is told for the file i: sendAs of its mark, or
// the file's own.
func (f *restFiles) typeOf(i int) string {
	if send := f.marks[i].SendAs; send != "" {
		return send
	}
	return f.files[i].MimeType
}

// restPiece is one piece of a body that carries files: text, or the file at
// the index file of the call's files, as the bytes it holds or, with enc,
// as their text.
type restPiece struct {
	text []byte
	file int
	size int64 // the bytes the file takes in the body
	enc  *base64.Encoding
}

// cut answers text, a body with a token for each file, as pieces with the
// files in their places. The files stand in the text in their order, because
// each encoding writes the names of an object in the order that numbers the
// files. asText says that the body is JSON, where a file is its text, base64
// unless the mark names another one.
func (f *restFiles) cut(text []byte, asText bool) ([]restPiece, error) {
	var out []restPiece
	add := func(b []byte) {
		if len(b) > 0 {
			out = append(out, restPiece{text: b, file: -1})
		}
	}
	for i, token := range f.tokens {
		at := bytes.Index(text, []byte(token))
		if at < 0 {
			return nil, errFileMissing
		}
		add(text[:at])
		text = text[at+len(token):]
		piece := restPiece{file: i, size: f.files[i].Size}
		if asText {
			piece.enc = base64.StdEncoding
			switch f.marks[i].As {
			case "base64url":
				piece.enc = base64.RawURLEncoding
			case "dataUrl":
				add([]byte("data:" + f.typeOf(i) + ";base64,"))
			}
			piece.size = encodedLen(piece.enc, piece.size)
		}
		out = append(out, piece)
	}
	add(text)
	return out, nil
}

// encodedLen is the length of n bytes as the text of enc. enc.EncodedLen
// counts in int, which is too short for a large file on a 32-bit system.
func encodedLen(enc *base64.Encoding, n int64) int64 {
	return n/3*4 + int64(enc.EncodedLen(int(n%3)))
}

// raw writes the body that is the file alone.
func (p *restPlan) raw(o *restOut, v any, sent *restFiles) (string, error) {
	i := sent.at(v)
	if i < 0 {
		return "", errFileMissing
	}
	o.raw(sent.tokens[i])
	return sent.typeOf(i), nil
}

// related writes the body v as multipart/related: its object as JSON, {}
// when the call leaves it out, and then its file.
func (p *restPlan) related(o *restOut, v any, sent *restFiles) (string, error) {
	obj, _ := v.(map[string]any)
	file, object := restRelated(p.tool.Body)
	i, b := sent.at(obj[file]), rand.Text()
	if i < 0 {
		return "", errFileMissing
	}
	var first any = map[string]any{}
	if given, ok := obj[object]; ok {
		first = given
	}
	ok := o.raw("--" + b + "\r\nContent-Type: " + restJSONType + "\r\n\r\n")
	if err := p.json(o, first); err != nil {
		return "", err
	}
	if !ok || !o.raw("\r\n--"+b+"\r\nContent-Type: "+sent.typeOf(i)+"\r\n\r\n"+sent.tokens[i]+"\r\n--"+b+"--\r\n") {
		return "", restRefuse(restTooLarge)
	}
	return `multipart/related; boundary=` + b + `; type="` + restJSONType + `"`, nil
}

// restMultipart writes the body v as multipart/form-data: one field for each
// property in the order of the names, a file with its name and its type, and
// no field for a null. A value that is no scalar is refused.
func restMultipart(o *restOut, v any, sent *restFiles) (string, error) {
	obj, _ := v.(map[string]any)
	b := rand.Text()
	for _, k := range sortedKeys(obj) {
		if obj[k] == nil {
			continue
		}
		s, scalar := restText(obj[k])
		if !scalar {
			w := &restWalk{steps: []restStep{{name: k, index: -1}}}
			return "", w.refuse("it must be %s", restTypeList(restString|restNumber|restBoolean))
		}
		head := "--" + b + "\r\nContent-Disposition: form-data; name=\"" + restFieldName(k) + `"`
		if i := sent.at(s); i >= 0 {
			// The name of a file holds no quote, backslash or control character
			// (filesend.ValidName).
			head += `; filename="` + sent.files[i].Name + "\"\r\nContent-Type: " + sent.typeOf(i)
		}
		if !o.raw(head) || !o.raw("\r\n\r\n") || !o.raw(s) || !o.raw("\r\n") {
			return "", restRefuse(restTooLarge)
		}
	}
	if !o.raw("--" + b + "--\r\n") {
		return "", restRefuse(restTooLarge)
	}
	return "multipart/form-data; boundary=" + b, nil
}

// restFieldName answers the name of a form field as its header carries it.
// Browsers write a quote and a line break as %22, %0D and %0A, and here a
// backslash and every other control character are written the same way, so
// that no name an agent chooses ends the quoted text or the header.
func restFieldName(name string) string {
	var b strings.Builder
	for i := range len(name) {
		if c := name[i]; c < 0x20 || c == 0x7f || c == '"' || c == '\\' {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// length is the length of the body of a request that carries files.
func (q *restRequest) length() int64 {
	var n int64
	for _, p := range q.Pieces {
		n += int64(len(p.text)) + p.size
	}
	return n
}

// reader answers the body of a request that carries files. open answers the
// bytes of a file and is called when the body reaches it. An error of open
// or of a file's read fails the body there, with that error.
func (q *restRequest) reader(open func(i int) (io.Reader, error)) io.Reader {
	return &pieceReader{pieces: q.Pieces, open: open}
}

// pieceReader reads the pieces of a body one after the other. Each file is
// read to its end, so that the check at its end always runs.
type pieceReader struct {
	pieces []restPiece
	open   func(i int) (io.Reader, error)
	now    io.Reader
	err    error
}

func (r *pieceReader) Read(p []byte) (int, error) {
	for r.err == nil && len(p) > 0 {
		if r.now == nil {
			if len(r.pieces) == 0 {
				return 0, io.EOF
			}
			next := r.pieces[0]
			r.pieces = r.pieces[1:]
			if next.file < 0 {
				r.now = bytes.NewReader(next.text)
			} else if r.now, r.err = r.open(next.file); r.err == nil && next.enc != nil {
				r.now = &encodedReader{r: r.now, enc: next.enc}
			}
			continue
		}
		n, err := r.now.Read(p)
		if err == io.EOF {
			r.now, err = nil, nil
		}
		if r.err = err; n > 0 {
			return n, err
		}
	}
	return 0, r.err
}

// encodedChunk is how many bytes of a file are encoded at a time, a
// multiple of three so that only the last chunk is padded.
const encodedChunk = 24 << 10

// encodedReader reads the bytes of r as the text of enc.
type encodedReader struct {
	r    io.Reader
	enc  *base64.Encoding
	raw  []byte
	text []byte // what is encoded and not read yet
	buf  []byte
	err  error
}

func (e *encodedReader) Read(p []byte) (int, error) {
	if e.raw == nil {
		e.raw = make([]byte, encodedChunk)
	}
	for len(e.text) == 0 {
		if e.err != nil {
			return 0, e.err
		}
		n := 0
		for n < len(e.raw) && e.err == nil {
			var m int
			m, e.err = e.r.Read(e.raw[n:])
			n += m
		}
		if e.err != nil && e.err != io.EOF {
			return 0, e.err
		}
		e.buf = e.enc.AppendEncode(e.buf[:0], e.raw[:n])
		e.text = e.buf
	}
	n := copy(p, e.text)
	e.text = e.text[n:]
	return n, nil
}
