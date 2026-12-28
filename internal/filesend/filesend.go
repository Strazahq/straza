// Package filesend holds what straza mcp and strazad share to send a file
// with a tool call (spec/file-send): the file object that stands in the
// arguments in place of the file, the mark x-straza-file with which a tool's
// schema names a file argument, the check of a file's type by its first
// bytes, and the writer and the reader of the request that carries the call
// and the files. It reads no file by itself and never holds one in memory.
package filesend

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// HeaderFiles is the header that tells strazad with the value 1 that the
	// client can send files.
	HeaderFiles = "Straza-Files"
	// HeaderSession is the header that names the session of the answer
	// CodeSend on the request that carries the files. It is for straza
	// service, which removes it.
	HeaderSession = "Straza-File-Session"
	// ListMarksKey is the key that is true in the _meta of a page of
	// tools/list whose marks x-straza-file are strazad's own. A page without
	// it can carry marks that an MCP server wrote.
	ListMarksKey = "ai.straza/files"
	// CodeSend is the code of the JSON-RPC error with which strazad asks for
	// the files of a call that may run.
	CodeSend = -31413
)

// maxFiles is the most files one call holds, and maxFileBytes the largest
// file a document may allow.
const (
	maxFiles     = 10
	maxFileBytes = 5 << 30
)

// Digest is the SHA-256 of a file: Algorithm is sha-256 and Value the 32
// bytes as base64url without padding.
type Digest struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

// File is the object that stands in the arguments of a call in place of a
// file. The client's word fills it, so strazad checks MimeType, Size and
// Digest against the bytes.
type File struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size"`
	Digest   Digest `json:"digest"`
}

var (
	idRe   = regexp.MustCompile(`^f([1-9]|10)$`)
	typeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/[a-z0-9][a-z0-9!#$&^_.+-]{0,126}$`)
)

// String answers the file as a person who approves the call reads it, such
// as "app.aab, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de".
func (f File) String() string {
	sum, _ := base64.RawURLEncoding.DecodeString(f.Digest.Value)
	return fmt.Sprintf("%s, %s, %s, SHA-256 %s", f.Name, SizeWords(f.Size), f.MimeType, hex.EncodeToString(sum[:min(len(sum), 6)]))
}

// SizeWords writes the size of a file for a person, in steps of 1,000 with
// one decimal, such as 26.1 MB, a whole number without one, such as 200 MB,
// and less than 1,000 as whole bytes.
func SizeWords(n int64) string {
	switch {
	case n == 1:
		return "1 byte"
	case n < 1000:
		return strconv.FormatInt(n, 10) + " bytes"
	}
	v, unit := float64(n)/1e3, "KB"
	for _, next := range []string{"MB", "GB"} {
		// 999.95 would read as 1000.0.
		if v < 999.95 {
			break
		}
		v, unit = v/1e3, next
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + unit
}

// LimitWords is SizeWords for the largest file a tool takes. It rounds down,
// such as 2 MB for 2,097,152 bytes, so that it promises no more than the tool
// takes.
func LimitWords(n int64) string {
	for _, step := range []int64{1e9, 1e6, 1e3} {
		if n >= step {
			return SizeWords(n / (step / 10) * (step / 10))
		}
	}
	return SizeWords(n)
}

// SizesApart words a file that a tool refuses beside the largest one it
// takes. Both are in bytes when the short words read the same, or when a file
// within the limit, refused for its type, would read as larger than it.
func SizesApart(size, limit int64) (string, string) {
	a, b := SizeWords(size), LimitWords(limit)
	if a == b || size <= limit && a == SizeWords(limit) {
		return allBytes(size), allBytes(limit)
	}
	return a, b
}

// allBytes writes n with a comma for each thousand, such as "2,001 bytes".
func allBytes(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s + " bytes"
}

// UnmarshalJSON reads a file object. It takes exactly the members of the
// spec, spelled as the spec spells them, each within its rule, and refuses
// every other value, because encoding/json alone would take a missing size
// as 0 and a member in another case for the real one.
func (f *File) UnmarshalJSON(raw []byte) error {
	m, err := members(raw, "id", "name", "mimeType", "size", "digest")
	if err != nil {
		return err
	}
	if _, err := members(m["digest"], "algorithm", "value"); err != nil {
		return err
	}
	type plain File // without this method
	var p plain
	if err := json.Unmarshal(raw, &p); err != nil {
		return errors.New("a member of the file object is of the wrong kind")
	}
	if err := File(p).check(); err != nil {
		return err
	}
	*f = File(p)
	return nil
}

// members answers the members of the JSON object raw, which must be the
// names, all of them and no other, and none of them null.
func members(raw []byte, names ...string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m) // another kind of value leaves m empty
	ok := len(m) == len(names)
	for _, name := range names {
		v, has := m[name]
		ok = ok && has && string(v) != "null"
	}
	if !ok {
		return nil, fmt.Errorf("the file object does not hold exactly the members %s", strings.Join(names, ", "))
	}
	return m, nil
}

// ValidName reports whether name can stand in a file object: 1 to 255 bytes
// of UTF-8, no dot name, and no control character, double quote, slash or
// backslash.
func ValidName(name string) bool {
	return name != "" && len(name) <= 255 && name != "." && name != ".." && utf8.ValidString(name) &&
		!strings.ContainsAny(name, `"/\`) && !strings.ContainsFunc(name, unicode.IsControl)
}

// check holds the file against the rules of the spec. The name and the type
// go into headers and a person reads them, so neither may hold a character
// that ends a header line or a quoted text.
func (f File) check() error {
	// The decoder steps over a line break, so the length of the text and of
	// the bytes both count.
	sum, err := base64.RawURLEncoding.Strict().DecodeString(f.Digest.Value)
	switch {
	case !idRe.MatchString(f.ID):
		return errors.New("the id of the file object is not one of f1 to f10")
	case !ValidName(f.Name):
		return fmt.Errorf("the name of the file %s is empty, a dot name or over 255 bytes, or holds a quote, a slash or a control character", f.ID)
	case !typeRe.MatchString(f.MimeType):
		return fmt.Errorf("the mimeType of the file %s is not a type in lower case without parameters", f.ID)
	case f.Size < 0 || f.Size > maxFileBytes:
		return fmt.Errorf("the size of the file %s is not a number from 0 to %d", f.ID, int64(maxFileBytes))
	case f.Digest.Algorithm != "sha-256" || err != nil || len(sum) != 32 || len(f.Digest.Value) != 43:
		return fmt.Errorf("the digest of the file %s is not a sha-256 as base64url without padding", f.ID)
	}
	return nil
}
