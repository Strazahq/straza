package manager

import (
	"slices"

	"github.com/strazahq/straza/internal/filesend"
)

// restFileKey is the keyword with which a body marks a string as a file
// (SPEC.md section 9.7).
const restFileKey = "x-straza-file"

// restEncodings are the encodings of a body. The last three can send a file
// itself, and json sends one as text.
var restEncodings = []string{"json", "form", "form_brackets", "multipart", "raw", "related"}

// restKeywordFault refuses a keyword a body may not hold at its place. It
// takes the tool, the keyword and the place.
const restKeywordFault = "the tool %s has the keyword %s in its body at %s, which Straza does not take. Remove it, and write allOf, anyOf, oneOf or a $ref out as one plain schema"

// files checks each marked file in the body of t and the shape that the
// encodings multipart, raw and related ask of it, and answers how many files
// the body marks. The compiler runs the same check over a stored tool.
func (c *restCheck) files(t *RestTool, tool string) int {
	enc := t.Request.Encoding
	if enc == "" {
		enc = "json"
	}
	c.at = c.at[:0]
	marks := c.marks(tool, enc, t.Body, 1)
	if marks > 0 {
		if enc == "form" || enc == "form_brackets" {
			c.fail(restFileEncoding, tool, enc)
		}
		if m := t.Request.Method; t.Access == "read" || m != "POST" && m != "PUT" && m != "PATCH" {
			c.fail("the tool %s marks a file and only reads. Use POST, PUT or PATCH with access write", tool)
		}
	}
	if !restFileShape(enc, t.Body, marks) {
		c.fail("the tool %s has a body %s cannot send. raw takes one marked string, related one object and one marked string, multipart marked strings and scalars", tool, enc)
	}
	return marks
}

// restFileEncoding refuses a file under an encoding that cannot carry it or
// its spelling. It takes the tool and the encoding.
const restFileEncoding = "the tool %s marks a file with the encoding %s. Use json, multipart, raw or related, and as only with json"

// marks checks the marked strings of the schema s at depth, below properties
// and items, and answers how many there are.
func (c *restCheck) marks(tool, enc string, s map[string]any, depth int) int {
	if depth > maxRestBodyDepth {
		return 0
	}
	if v, marked := s[restFileKey]; marked {
		if s["type"] != "string" {
			c.fail("the tool %s marks %s as a file, and %[2]s is no string. Write type: string", tool, bodyPlace{c})
		}
		for _, k := range sortedKeys(s) {
			if k != "type" && k != "title" && k != "description" && k != restFileKey {
				c.fail("the tool %s has %s beside a file mark. Remove it", tool, plainShown(k))
			}
		}
		mark, err := filesend.ParseMark(v)
		if err != nil {
			c.fail("the tool %s %s", tool, sentenceEnd(err))
		} else if mark.As != "" && enc != "json" {
			c.fail(restFileEncoding, tool, enc)
		}
		return 1
	}
	n := 0
	below := func(v any, steps ...string) {
		if sub, ok := v.(map[string]any); ok {
			c.at = append(c.at, steps...)
			n += c.marks(tool, enc, sub, depth+1)
			c.at = c.at[:len(c.at)-len(steps)]
		}
	}
	props, _ := s["properties"].(map[string]any)
	for _, name := range sortedKeys(props) {
		below(props[name], "properties", name)
	}
	below(s["items"], "items")
	return n
}

// sentenceEnd answers the text of err without its final period, because the
// problems of a document are joined into one text.
func sentenceEnd(err error) string {
	s := err.Error()
	if n := len(s); n > 0 && s[n-1] == '.' {
		return s[:n-1]
	}
	return s
}

// restFileShape reports whether the encoding enc can send the body, which
// marks marks files: raw one marked string, related one object without a
// mark and one marked string, and multipart named fields that are each a
// scalar or a marked string. A body that is itself a marked string goes with
// raw alone.
func restFileShape(enc string, body map[string]any, marks int) bool {
	props, _ := body["properties"].(map[string]any)
	switch enc {
	case "raw":
		return body["type"] == "string" && markedFile(body)
	case "related":
		file, object := restRelated(body)
		extra, open := body["additionalProperties"]
		return body["type"] == "object" && len(props) == 2 && marks == 1 && file != "" && object != "" && (!open || extra == false)
	case "multipart":
		for _, p := range props {
			if s, _ := p.(map[string]any); !markedFile(s) && !formScalar(s) {
				return false
			}
		}
		switch extra := body["additionalProperties"].(type) {
		case nil, bool:
		case map[string]any:
			if !formScalar(extra) {
				return false
			}
		default:
			return false
		}
		return body["type"] == "object"
	}
	return !markedFile(body)
}

// restRelated answers the names of the marked string and of the object of a
// body that the encoding related sends, and "" for one it does not hold.
func restRelated(body map[string]any) (file, object string) {
	props, _ := body["properties"].(map[string]any)
	for name, p := range props {
		switch s, _ := p.(map[string]any); {
		case markedFile(s):
			file = name
		case s["type"] == "object":
			object = name
		}
	}
	return file, object
}

// markedFile reports whether the schema s itself marks a file.
func markedFile(s map[string]any) bool {
	_, marked := s[restFileKey]
	return marked
}

// looseMark reports whether v, the value of additionalProperties, holds a
// marked file. No file goes there, because the document would not name its
// argument. A mark below another additionalProperties is that one's.
func looseMark(v any) bool {
	s, _ := v.(map[string]any)
	if markedFile(s) || s["items"] != nil && looseMark(s["items"]) {
		return true
	}
	props, _ := s["properties"].(map[string]any)
	for _, p := range props {
		if looseMark(p) {
			return true
		}
	}
	return false
}

// announceFiles answers a copy of the body schema s as an agent reads it:
// the description of each marked string also says to give a path, and what
// the document allows. The keyword stays, so that straza mcp finds the file.
func announceFiles(s map[string]any) map[string]any {
	out := make(map[string]any, len(s)+1)
	for k, v := range s {
		out[k] = v
	}
	if v, marked := s[restFileKey]; marked {
		mark, err := filesend.ParseMark(v)
		if err != nil {
			return out // compileTool refused it
		}
		text, _ := s["description"].(string)
		if text != "" {
			text += " "
		}
		out["description"] = text + "Give the path of a file in the folder you work in. Straza sends the file itself. Allowed: " +
			filesend.TypeWords(mark.Types) + ", at most " + filesend.LimitWords(mark.MaxBytes) + "."
		return out
	}
	if props, ok := s["properties"].(map[string]any); ok {
		copied := make(map[string]any, len(props))
		for name, p := range props {
			copied[name] = p
			if sub, ok := p.(map[string]any); ok {
				copied[name] = announceFiles(sub)
			}
		}
		out["properties"] = copied
	}
	if items, ok := s["items"].(map[string]any); ok {
		out["items"] = announceFiles(items)
	}
	return out
}

// requireFile answers a copy of the body schema s whose required list names
// the file of the encoding related, which every call needs.
func requireFile(s map[string]any) map[string]any {
	file, _ := restRelated(s)
	list, _ := s["required"].([]any)
	if slices.Contains(list, any(file)) {
		return s
	}
	out := make(map[string]any, len(s)+1)
	for k, v := range s {
		out[k] = v
	}
	out["required"] = append(slices.Clone(list), file)
	return out
}
