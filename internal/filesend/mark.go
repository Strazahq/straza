package filesend

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/strazahq/straza/internal/jsonlimit"
)

// keyword is the JSON Schema keyword with which a tool's body marks a
// string as a file.
const keyword = "x-straza-file"

// maxTypes is the most types a mark lists. A person reviews the list.
const maxTypes = 32

// Mark is the value of x-straza-file on a string of a tool's body.
type Mark struct {
	// Types are the types a file may have, each one type, all types of one
	// kind such as image/*, or */*.
	Types []string
	// MaxBytes is the largest file.
	MaxBytes int64
	// As is the spelling of the file as text under the encoding json:
	// base64, base64url or dataUrl. It is empty when the document names
	// none, which reads as base64.
	As string
	// SendAs is the type the API is told in place of the file's own, or
	// empty.
	SendAs string
}

var (
	// allowRe is an entry of types: a type, or a wildcard.
	allowRe = regexp.MustCompile(`^(\*/\*|[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/(\*|[a-z0-9][a-z0-9!#$&^_.+-]{0,126}))$`)
	// sendRe is the value of sendAs, in either case.
	sendRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}$`)
	// plainRe is a text that an error shows without quotes.
	plainRe = regexp.MustCompile(`^[A-Za-z0-9*/!#$&^_.+-]{1,64}$`)
)

// ParseMark reads the value of x-straza-file as YAML or JSON decoded it. The
// text of an error ends a sentence that begins with the tool or the
// argument, such as "the tool bundle_upload".
func ParseMark(v any) (Mark, error) {
	m, _ := v.(map[string]any)
	for k := range m {
		if k != "types" && k != "maxBytes" && k != "as" && k != "sendAs" {
			return Mark{}, markFault("marks a file with a member other than types, maxBytes, as and sendAs. Remove it.")
		}
	}
	var mark Mark
	types, _ := m["types"].([]any)
	if len(types) == 0 {
		return Mark{}, markFault("marks a file without types. Write a list such as [image/*].")
	}
	if len(types) > maxTypes {
		return Mark{}, markFault("marks a file with more than %d types. Write at most %d, or a wildcard such as image/*.", maxTypes, maxTypes)
	}
	for _, t := range types {
		s, ok := t.(string)
		if !ok {
			s = fmt.Sprint(t)
		}
		// Every file would pass as application/octet-stream, which says
		// nothing about a file.
		if !ok || !allowRe.MatchString(s) || s == octetStream {
			return Mark{}, markFault("allows the file type %s. Write one like image/* or */*, and application/octet-stream only in sendAs.", shown(s))
		}
		mark.Types = append(mark.Types, s)
	}
	limit := m["maxBytes"]
	if limit == nil {
		return Mark{}, markFault("marks a file without maxBytes. Write one up to %d.", int64(maxFileBytes))
	}
	var ok bool
	if mark.MaxBytes, ok = whole(limit); !ok || mark.MaxBytes < 1 || mark.MaxBytes > maxFileBytes {
		return Mark{}, markFault("marks a file with a maxBytes that is no whole number from 1 to %d. Write one in that range.", int64(maxFileBytes))
	}
	if as, has := m["as"]; has {
		if mark.As, _ = as.(string); mark.As != "base64" && mark.As != "base64url" && mark.As != "dataUrl" {
			return Mark{}, markFault("marks a file as another text than base64, base64url or dataUrl. Write one of these.")
		}
	}
	if send, has := m["sendAs"]; has {
		if mark.SendAs, _ = send.(string); !sendRe.MatchString(mark.SendAs) {
			return Mark{}, markFault("marks a file with a sendAs that is no media type. Write one such as application/octet-stream.")
		}
	}
	return mark, nil
}

// markFault answers an error whose text is the end of a person's sentence
// and the next step.
func markFault(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

// whole answers v as an int64 when YAML or JSON decoded it as a whole number
// that a float64 carries exactly.
func whole(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), n == math.Trunc(n) && math.Abs(n) < 1<<53
	}
	return 0, false
}

// shown answers a text of the document for an error: as it is when it holds
// plain characters only, and quoted and cut after 64 bytes otherwise.
func shown(s string) string {
	if plainRe.MatchString(s) {
		return s
	}
	if len(s) > 64 {
		return strconv.Quote(s[:64]) + "..."
	}
	return strconv.Quote(s)
}

// Strip answers the schema without the mark at each place where Walk looks
// for one, for a reader that does not know the keyword. It never changes the
// schema it is given, and answers that one when it holds no mark.
func Strip(schema map[string]any) map[string]any {
	out, _ := strip(schema)
	return out
}

// strip is Strip, and reports whether it took a mark out.
func strip(schema map[string]any) (map[string]any, bool) {
	out := maps.Clone(schema)
	_, changed := schema[keyword]
	delete(out, keyword)
	if props, ok := schema["properties"].(map[string]any); ok {
		stripped := maps.Clone(props)
		for name, p := range props {
			if sub, ok := p.(map[string]any); ok {
				s, c := strip(sub)
				stripped[name], changed = s, changed || c
			}
		}
		out["properties"] = stripped
	}
	if items, ok := schema["items"].(map[string]any); ok {
		s, c := strip(items)
		out["items"], changed = s, changed || c
	}
	if !changed {
		return schema, false
	}
	return out, true
}

// place is a schema that marks a file, itself or below its properties or
// items. A document marks a file nowhere else, so the keyword under another
// one, such as inside a default, is data.
type place struct {
	mark   any // the value of x-straza-file
	marked bool
	props  map[string]*place
	items  *place
	union  bool // the schema takes values of more than one type
}

// placeOf answers the place of a schema, or nil when it marks no file. A
// walk follows the places alone, so what the schema says elsewhere costs a
// call nothing.
func placeOf(schema map[string]any) *place {
	if mark, ok := schema[keyword]; ok {
		return &place{mark: mark, marked: true}
	}
	p := &place{}
	props, _ := schema["properties"].(map[string]any)
	for name, v := range props {
		if sub, ok := v.(map[string]any); ok {
			if below := placeOf(sub); below != nil {
				if p.props == nil {
					p.props = map[string]*place{}
				}
				p.props[name] = below
			}
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		p.items = placeOf(items)
	}
	if p.props == nil && p.items == nil {
		return nil
	}
	_, p.union = schema["type"].([]any)
	return p
}

// Walk calls at for each value of the arguments args that schema, the input
// schema of a tool, marks as a file, and answers the arguments with what at
// answered in its place. The order gives the ids f1, f2 and so on: the
// properties of an object by the bytes of their names, and the entries of a
// list by their index. field names the value, such as body.pictures[0].
//
// Arguments with no marked value come back as they are, byte for byte, and
// those of a schema without a mark are not even parsed. In the others only
// the marked values change, and a number keeps its digits. Walk fails when
// the arguments are not one JSON object, pass the limits of a request, hold
// more than 10 files, or have another kind of value where a file is marked
// below, and names the field in the last two. An error of at comes back as
// it is.
func Walk(schema map[string]any, args json.RawMessage, at func(field string, m Mark, v any) (any, error)) (json.RawMessage, error) {
	top := placeOf(schema)
	if top == nil || len(bytes.TrimSpace(args)) == 0 {
		return args, nil
	}
	if jsonlimit.Scan(args, jsonlimit.MaxValues, jsonlimit.MaxDepth) != jsonlimit.None {
		return nil, fmt.Errorf("the arguments hold more than %d values or are nested more than %d levels deep", jsonlimit.MaxValues, jsonlimit.MaxDepth)
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var in map[string]any
	if err := dec.Decode(&in); err != nil || in == nil || !ended(dec) {
		return nil, errors.New("the arguments are not one JSON object")
	}
	w := walker{at: at}
	if _, err := w.walk(top, in, ""); err != nil {
		return nil, err
	}
	if w.files == 0 {
		return args, nil
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(in); err != nil {
		return nil, fmt.Errorf("the arguments cannot be written: %w", err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// ended reports whether nothing but white space follows what dec decoded.
func ended(dec *json.Decoder) bool {
	_, err := dec.Token()
	return err == io.EOF
}

// walker is one walk of the arguments of a call.
type walker struct {
	at    func(field string, m Mark, v any) (any, error)
	files int
}

// walk visits the marked values in v, the value of field, and answers what
// takes the place of v: what at answered when p marks v itself, and
// otherwise v, whose own values are replaced in place. The depth of the
// arguments, which Walk checked, bounds the recursion.
func (w *walker) walk(p *place, v any, field string) (any, error) {
	if p.marked {
		mark, err := ParseMark(p.mark)
		if err != nil {
			return nil, fmt.Errorf("the argument %s %w", field, err)
		}
		if w.files++; w.files > maxFiles {
			return nil, fmt.Errorf("the argument %s is file number %d of the call, and a call holds at most %d", field, w.files, maxFiles)
		}
		return w.at(field, mark, v)
	}
	switch x := v.(type) {
	case map[string]any:
		if p.props != nil {
			return x, w.object(p.props, x, field)
		}
	case []any:
		if p.items != nil {
			return x, w.list(p.items, x, field)
		}
	}
	// A schema of several types may take a value that holds no file, such as
	// null. strazad checks the call against the whole schema anyway.
	if p.union {
		return v, nil
	}
	return nil, fmt.Errorf("the argument %s is of another kind than the tool's schema says, and the schema marks a file in it", field)
}

// object walks the values of x that hold a file by props, in the order of
// their names.
func (w *walker) object(props map[string]*place, x map[string]any, field string) error {
	if field != "" {
		field += "."
	}
	for _, name := range slices.Sorted(maps.Keys(x)) {
		p := props[name]
		if p == nil {
			continue
		}
		v, err := w.walk(p, x[name], field+name)
		if err != nil {
			return err
		}
		x[name] = v
	}
	return nil
}

// list walks the entries of x.
func (w *walker) list(items *place, x []any, field string) error {
	for i := range x {
		v, err := w.walk(items, x[i], field+"["+strconv.Itoa(i)+"]")
		if err != nil {
			return err
		}
		x[i] = v
	}
	return nil
}
