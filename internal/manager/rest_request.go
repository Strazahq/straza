package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/strazahq/straza/internal/filesend"
)

// restRequest is one HTTP request as it goes on the wire, without the
// credential.
type restRequest struct {
	Method string
	URL    string // absolute
	Header http.Header
	Body   []byte // nil when the request has none, or carries files
	// Pieces are the body of a request that carries files, in their order.
	Pieces []restPiece
}

// The content types of a body, by its encoding.
const (
	restJSONType = "application/json"
	restFormType = "application/x-www-form-urlencoded"
)

// restMaxRequestBytes is the most the URL and the body of one request hold
// together, once the arguments are written the way the API takes them. A
// form body writes a field's name once for each entry of a list, and under
// additionalProperties the agent chooses that name, so a small call can ask
// for a request many times its size.
const restMaxRequestBytes = 8 << 20

// restTooLarge is the refusal of a request over restMaxRequestBytes.
const restTooLarge = "the request would be larger than 8 MiB once the arguments are written the way the API takes them"

// request checks args against the tool and builds the request for it. A
// call that does not fit the tool answers a *restRefusal. The arguments
// are decoded once, and the request is built from the checked values and
// from nothing else, so what was checked is what is sent. base is the
// server's base URL, and fixed its headers, which every request carries.
// Every header is written with Set, so each name has its canonical form.
func (p *restPlan) request(base string, fixed []RestHeader, args json.RawMessage) (*restRequest, error) {
	return p.build(base, fixed, args, nil, "")
}

// build is request for a call that sends files, whose objects the arguments
// hold in the order of files, by the user whose ID is user. The files are named
// by their size alone, and no byte of one is read.
func (p *restPlan) build(base string, fixed []RestHeader, args json.RawMessage, files []filesend.File, user string) (*restRequest, error) {
	args, sent, err := p.place(args, files)
	if err != nil {
		return nil, err
	}
	in, r := restArgs(args)
	if r != nil {
		return nil, r
	}
	texts, r := p.check(in)
	if r != nil {
		return nil, r
	}
	room := restMaxRequestBytes
	req := &restRequest{Method: p.tool.Request.Method, Header: http.Header{}}
	if p.upload != nil {
		// The fixed headers are the API's, and can hold what is meant for it.
		v, given := in[restAddressArg]
		if req.URL, r = p.upload.address(p.tool.Name, user, v, given); r != nil {
			return nil, r
		}
		fixed = nil
	} else if req.URL, err = p.url(base, texts, &room); err != nil {
		return nil, err
	}
	h := req.Header
	h.Set("Accept", restJSONType)
	h.Set("User-Agent", "straza")
	for _, f := range fixed {
		h.Set(f.Name, f.Value)
	}
	for i, a := range p.args {
		if a.p.In == "header" && len(texts[i]) > 0 {
			h.Set(a.wire, texts[i][0])
		}
	}
	if v, given := in["body"]; given {
		body := &restOut{b: []byte{}, room: &room}
		if sent != nil {
			v = sent.body
		}
		ctype, err := p.encode(body, v, sent)
		if err != nil {
			return nil, err
		}
		h.Set("Content-Type", ctype)
		if sent == nil {
			req.Body = body.b
		} else if req.Pieces, err = sent.cut(body.b, p.enc == "json"); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// url writes the address of a request to the API at base, counted against
// room.
func (p *restPlan) url(base string, texts [][]string, room *int) (string, error) {
	u := &restOut{room: room}
	if !u.raw(base) {
		return "", restRefuse(restTooLarge)
	}
	if r := p.fill(u, texts); r != nil {
		return "", r
	}
	if !p.query(u, texts) {
		return "", restRefuse(restTooLarge)
	}
	if !restSameHost(base, string(u.b)) {
		return "", fmt.Errorf("manager: the request Straza built for the tool %s does not go to the API's base address, so Straza did not send it", restShown(p.tool.Name))
	}
	return string(u.b), nil
}

// restOut is the URL or the body of a request as it is written, counted
// against the room the two share, so a request over restMaxRequestBytes
// stops where it reaches the limit and is never built whole.
type restOut struct {
	b    []byte
	room *int // the bytes the URL and the body may still take together
}

// take reports whether n more bytes fit the room, and when they do counts
// them and makes b large enough to hold them. b grows by doubling and
// never past what the room still allows.
func (o *restOut) take(n int) bool {
	if n > *o.room {
		return false
	}
	*o.room -= n
	if need := len(o.b) + n; need > cap(o.b) {
		grown := make([]byte, len(o.b), min(max(2*cap(o.b), need, 512), need+*o.room))
		copy(grown, o.b)
		o.b = grown
	}
	return true
}

// raw writes s as it is.
func (o *restOut) raw(s string) bool {
	if !o.take(len(s)) {
		return false
	}
	o.b = append(o.b, s...)
	return true
}

// esc writes s through restEscape.
func (o *restOut) esc(s string) bool {
	if !o.take(restEscapedLen(s)) {
		return false
	}
	o.b = restEscape(o.b, s)
	return true
}

// pair writes sep, then name=value with both through restEscape.
func (o *restOut) pair(sep, name, value string) bool {
	return o.raw(sep) && o.esc(name) && o.raw("=") && o.esc(value)
}

// restEscape appends s to b as the path, the query and a form body carry
// it: letters, digits and -._~ as they are, and every other byte of the
// UTF-8 text as %XX in upper case, so a space is %20.
func restEscape(b []byte, s string) []byte {
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(s); i++ {
		if c := s[i]; restUnreserved(c) {
			b = append(b, c)
		} else {
			b = append(b, '%', hex[c>>4], hex[c&15])
		}
	}
	return b
}

// restEscapedLen answers the bytes restEscape writes for s.
func restEscapedLen(s string) int {
	n := len(s)
	for i := 0; i < len(s); i++ {
		if !restUnreserved(s[i]) {
			n += 2
		}
	}
	return n
}

// restUnreserved reports whether restEscape writes c as it is.
func restUnreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
}

// fill writes the path with each place filled by its argument's text: a
// slashes argument part by part, joined with slashes. A segment that held
// a place is refused when it is empty, . or .. after percent-decoding.
func (p *restPlan) fill(u *restOut, texts [][]string) *restRefusal {
	for _, seg := range p.path {
		if !u.raw("/") {
			return restRefuse(restTooLarge)
		}
		start := len(u.b)
		for _, part := range seg.parts {
			ok := true
			switch {
			case part.arg < 0:
				ok = u.raw(part.text)
			case !p.args[part.arg].p.Slashes:
				ok = u.esc(texts[part.arg][0])
			default:
				for i, piece := range strings.Split(texts[part.arg][0], "/") {
					ok = ok && (i == 0 || u.raw("/")) && u.esc(piece)
				}
			}
			if !ok {
				return restRefuse(restTooLarge)
			}
		}
		if !seg.placed {
			continue
		}
		for piece := range strings.SplitSeq(string(u.b[start:]), "/") {
			if piece == "" || dotSegment(piece) {
				return restRefuse("the arguments would make a path segment that is empty, or one that is . or .. and would point at another path")
			}
		}
	}
	return nil
}

// query writes the query after a ?, and nothing when no parameter has a
// value: the parameters in the order of their keys, a fixed one always and
// an absent optional one never. repeat writes name=value for each entry,
// and comma writes the name once and the entries joined by a literal comma.
// It reports false when the query does not fit the room.
func (p *restPlan) query(u *restOut, texts [][]string) bool {
	sep := "?"
	for i, a := range p.args {
		if a.p.In != "query" || len(texts[i]) == 0 {
			continue
		}
		if a.p.List != "comma" {
			for _, t := range texts[i] {
				if !u.pair(sep, a.wire, t) {
					return false
				}
				sep = "&"
			}
			continue
		}
		if !u.pair(sep, a.wire, "") {
			return false
		}
		sep = "&"
		for j, t := range texts[i] {
			if j > 0 && !u.raw(",") || !u.esc(t) {
				return false
			}
		}
	}
	return true
}

// restSameHost reports whether u goes to the scheme and the host of base.
func restSameHost(base, u string) bool {
	b, err := url.Parse(base)
	if err != nil || b.Scheme == "" || b.Host == "" {
		return false
	}
	got, err := url.Parse(u)
	return err == nil && got.Scheme == b.Scheme && got.Host == b.Host
}

// encode writes the checked body v to o as the tool's encoding sends it,
// and answers its content type. form writes each top-level property as
// name=value and a list as one pair for each entry, and form_brackets
// writes a member as a[b]=v and an entry as a[0]=v to any depth, both in
// the order of the names, and both leave out a null. JSON is the value
// marshalled once by encoding/json, without HTML escapes and with each
// number's digits. A JSON body is about as long as its arguments, so it is
// marshalled whole and then counted. The encodings that send a file itself
// are in rest_files.go, and sent, nil for a call without files, says which
// text of v stands for a file.
func (p *restPlan) encode(o *restOut, v any, sent *restFiles) (string, error) {
	switch p.enc {
	case "multipart":
		return restMultipart(o, v, sent)
	case "related":
		return p.related(o, v, sent)
	case "raw":
		return p.raw(o, v, sent)
	case "form":
		if r := restForm(o, v); r != nil {
			return "", r
		}
		return restFormType, nil
	case "form_brackets":
		obj, _ := v.(map[string]any)
		var name []byte
		for _, k := range sortedKeys(obj) {
			name = restEscape(name[:0], k)
			if !restBrackets(o, &name, obj[k]) {
				return "", restRefuse(restTooLarge)
			}
		}
		return restFormType, nil
	}
	return restJSONType, p.json(o, v)
}

// json writes v as JSON.
func (p *restPlan) json(o *restOut, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("manager: Straza cannot write the body of the tool %s as JSON: %w", restShown(p.tool.Name), err)
	}
	if !o.raw(strings.TrimSuffix(buf.String(), "\n")) {
		return restRefuse(restTooLarge)
	}
	return nil
}

// restForm writes the body v in the encoding form. A value form cannot
// carry, an object or a list in a list, is refused.
func restForm(o *restOut, v any) *restRefusal {
	obj, _ := v.(map[string]any)
	for _, k := range sortedKeys(obj) {
		entries, isList := obj[k].([]any)
		if !isList {
			entries = []any{obj[k]}
		}
		for _, e := range entries {
			if e == nil {
				continue
			}
			s, ok := restText(e)
			if !ok {
				w := &restWalk{steps: []restStep{{name: k, index: -1}}}
				return w.refuse("it must be a string, a number, true or false, or a list of these")
			}
			sep := "&"
			if len(o.b) == 0 {
				sep = ""
			}
			if !o.pair(sep, k, s) {
				return restRefuse(restTooLarge)
			}
		}
	}
	return nil
}

// restBrackets writes v under the escaped name *name in the encoding
// form_brackets, and reports false when it does not fit the room. One name
// buffer serves the whole walk: each child's part is appended to it and
// cut off again after the child, so a child that writes nothing, such as
// null, [] or {}, costs only its own part and never a copy of the name.
func restBrackets(o *restOut, name *[]byte, v any) bool {
	at := len(*name)
	switch x := v.(type) {
	case nil:
	case []any:
		for i, e := range x {
			*name = append(strconv.AppendInt(append((*name)[:at], "%5B"...), int64(i), 10), "%5D"...)
			if !restBrackets(o, name, e) {
				return false
			}
		}
	case map[string]any:
		for _, k := range sortedKeys(x) {
			*name = append(restEscape(append((*name)[:at], "%5B"...), k), "%5D"...)
			if !restBrackets(o, name, x[k]) {
				return false
			}
		}
	default:
		s, _ := restText(x)
		if len(o.b) > 0 && !o.raw("&") || !o.take(len(*name)) {
			return false
		}
		o.b = append(o.b, *name...)
		return o.raw("=") && o.esc(s)
	}
	*name = (*name)[:at]
	return true
}

// restText answers the text a scalar of a body sends, and false for a
// value that is not one.
func restText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return string(x), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}
