package manager

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strconv"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// jsonByteLen is the length encoding/json prints inside a string for each
// ASCII byte, with HTML escaping on: \" \\ \b \f \n \r \t take two bytes,
// the other bytes under 0x20 and < > & take six, a backslash, a u and four
// hex digits, and every other byte takes one.
var jsonByteLen = func() (t [utf8.RuneSelf]uint8) {
	for b := range t {
		switch {
		case b == '"' || b == '\\' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
			t[b] = 2
		case b < 0x20 || b == '<' || b == '>' || b == '&':
			t[b] = 6
		default:
			t[b] = 1
		}
	}
	return t
}()

// printedLen answers the length encoding/json prints for s as a JSON
// string with HTML escaping on, quotes included, in one pass that
// allocates nothing. A byte that is not UTF-8 prints as �, and U+2028
// and U+2029 print escaped as well.
func printedLen(s string) int64 {
	n := int64(2)
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			n += int64(jsonByteLen[b])
			i++
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 || c == ' ' || c == ' ' {
			n += 6
		} else {
			n += int64(size)
		}
		i += size
	}
	return n
}

// answerSize answers the bytes a call's result holds, the sum of the
// lengths of its strings and its binary data, the length json.Marshal
// prints for it, and what its content items and the values of its structured
// content and _meta hold, priced as valueCount prices their JSON. It walks the content items, the structured content and
// the _meta without allocating in proportion to the answer, and sizes an
// item or value of a type it does not know, and the requests of an answer
// that asks for input, by marshaling that one.
func answerSize(res *mcp.CallToolResult) (answerBytes, printedBytes, valueBytes int64) {
	var s answerSizer
	s.lit(len(`{"content":}`))
	if len(res.Meta) > 0 {
		s.lit(len(`"_meta":,`))
		s.object(res.Meta)
	}
	s.contents(res.Content, false)
	if res.StructuredContent != nil {
		s.lit(len(`,"structuredContent":`))
		s.value(res.StructuredContent)
	}
	if res.IsError {
		s.lit(len(`,"isError":true`))
	}
	s.field("resultType", resultTypeOf(res))
	if len(res.InputRequests) > 0 {
		s.lit(len(`,"inputRequests":`))
		s.marshaled(res.InputRequests)
	}
	s.field("requestState", res.RequestState)
	return s.data, s.printed, s.values
}

// resultTypeField is where the SDK keeps the result type of an answer.
var resultTypeField, _ = reflect.TypeFor[mcp.CallToolResult]().FieldByName("resultType")

// resultTypeOf answers the result type of res, which the SDK keeps as the
// server sent it, any string of any length, and shows only in the JSON it
// prints. It is empty for an SDK without the field.
func resultTypeOf(res *mcp.CallToolResult) string {
	if resultTypeField.Index == nil {
		return ""
	}
	return reflect.ValueOf(res).Elem().FieldByIndex(resultTypeField.Index).String()
}

// serverText answers the text of err that Manager.Do books, and "" for
// nil. Any error may quote what a server sent, so the text of every error
// is booked. The message of a JSON-RPC error the server answered is read
// from the SDK's error. The text of the cause of a call that may have run,
// which Manager.Do also scans and logs, and of any other error is read
// once through Error.
func serverText(err error) string {
	if err == nil {
		return ""
	}
	var rpcErr *jsonrpc.Error
	if ServerAnswered(err) && errors.As(err, &rpcErr) {
		return rpcErr.Message
	}
	if mhr := (*mayHaveRun)(nil); errors.As(err, &mhr) {
		return mhr.cause.Error()
	}
	return err.Error()
}

// answerSizer adds up what answerSize answers.
type answerSizer struct {
	data, printed, values int64
}

// lit counts n bytes of JSON that are no part of the answer's own data.
func (s *answerSizer) lit(n int) { s.printed += int64(n) }

// str counts a string.
func (s *answerSizer) str(v string) {
	s.data += int64(len(v))
	s.printed += printedLen(v)
}

// blob counts binary data, which JSON prints as padded base64 in quotes.
func (s *answerSizer) blob(b []byte) {
	s.data += int64(len(b))
	s.printed += int64(2 + base64.StdEncoding.EncodedLen(len(b)))
}

// field counts the optional string field key when v is not empty.
func (s *answerSizer) field(key, v string) {
	if v != "" {
		s.lit(len(key) + 4) // ,"key":
		s.str(v)
	}
}

// marshaled counts v by marshaling it, as both data and printed length.
func (s *answerSizer) marshaled(v any) {
	b, err := json.Marshal(v)
	if err == nil {
		s.data += int64(len(b))
		s.printed += int64(len(b))
	}
}

// contents counts a list of content items. wire says the list is the
// content of a tool result, whose items the SDK prints in their wire form,
// which leaves empty fields out, and a nil list as [].
func (s *answerSizer) contents(items []mcp.Content, wire bool) {
	if items == nil && !wire {
		s.lit(len("null"))
		return
	}
	s.lit(len("[]") + max(len(items)-1, 0))
	s.values += int64(listHeld + max(len(items)-1, 0)*commaHeld + len(items)*objectHeld)
	for _, c := range items {
		s.content(c, wire)
	}
}

// content counts one content item as its MarshalJSON prints it.
func (s *answerSizer) content(c mcp.Content, wire bool) {
	if c == nil {
		s.lit(len("null"))
		return
	}
	switch c := c.(type) {
	case *mcp.TextContent:
		s.lit(len(`{"type":"text"}`))
		if wire {
			s.field("text", c.Text)
		} else {
			s.lit(len(`,"text":`))
			s.str(c.Text)
		}
		s.meta(c.Meta)
		s.annotations(c.Annotations)
	case *mcp.ImageContent:
		s.media(c.MIMEType, c.Data, c.Meta, c.Annotations, wire)
	case *mcp.AudioContent:
		s.media(c.MIMEType, c.Data, c.Meta, c.Annotations, wire)
	case *mcp.ResourceLink:
		s.lit(len(`{"type":"resource_link"}`))
		s.field("mimeType", c.MIMEType)
		s.field("uri", c.URI)
		s.field("name", c.Name)
		s.field("title", c.Title)
		s.field("description", c.Description)
		if c.Size != nil {
			s.lit(len(`,"size":`) + intLen(*c.Size))
		}
		s.meta(c.Meta)
		s.annotations(c.Annotations)
		s.icons(c.Icons)
	case *mcp.EmbeddedResource:
		s.lit(len(`{"type":"resource"}`))
		if r := c.Resource; r != nil {
			s.lit(len(`,"resource":{"uri":}`))
			s.str(r.URI)
			s.field("mimeType", r.MIMEType)
			if r.Blob != nil {
				// JSON leaves out a text beside a blob, and the answer holds it.
				s.lit(len(`,"blob":`))
				s.blob(r.Blob)
				s.data += int64(len(r.Text))
			} else {
				s.lit(len(`,"text":`))
				s.str(r.Text)
			}
			s.meta(r.Meta)
		}
		s.meta(c.Meta)
		s.annotations(c.Annotations)
	case *mcp.ToolUseContent: //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
		if wire {
			s.marshaled(c)
			return
		}
		s.lit(len(`{"type":"tool_use","id":,"name":,"input":}`))
		s.str(c.ID)
		s.str(c.Name)
		if c.Input == nil {
			s.lit(len("{}"))
		} else {
			s.object(c.Input)
		}
		s.meta(c.Meta)
	case *mcp.ToolResultContent: //nolint:staticcheck // SA1019: a server on mcphold.Revision may send it
		if wire {
			s.marshaled(c)
			return
		}
		s.lit(len(`{"type":"tool_result","toolUseId":,"content":}`))
		s.str(c.ToolUseID)
		s.contents(c.Content, true)
		if c.StructuredContent != nil {
			s.lit(len(`,"structuredContent":`))
			s.value(c.StructuredContent)
		}
		if c.IsError {
			s.lit(len(`,"isError":true`))
		}
		s.meta(c.Meta)
	default:
		s.marshaled(c)
	}
}

// media counts an image or audio item, whose type names are as long. In
// the wire form an empty MIME type and empty data are left out.
func (s *answerSizer) media(mime string, data []byte, meta mcp.Meta, ann *mcp.Annotations, wire bool) {
	s.lit(len(`{"type":"image"}`))
	switch {
	case !wire:
		s.lit(len(`,"mimeType":,"data":`))
		s.str(mime)
		s.blob(data)
	case len(data) > 0:
		s.field("mimeType", mime)
		s.lit(len(`,"data":`))
		s.blob(data)
	default:
		s.field("mimeType", mime)
	}
	s.meta(meta)
	s.annotations(ann)
}

// meta counts the _meta of an item, which is left out when empty.
func (s *answerSizer) meta(m mcp.Meta) {
	if len(m) > 0 {
		s.lit(len(`,"_meta":`))
		s.object(m)
	}
}

// annotations counts an item's annotations, each field left out when empty.
func (s *answerSizer) annotations(a *mcp.Annotations) {
	if a == nil {
		return
	}
	fields := 0
	s.lit(len(`,"annotations":{}`))
	if len(a.Audience) > 0 {
		fields++
		s.lit(len(`"audience":[]`) + len(a.Audience) - 1)
		for _, r := range a.Audience {
			s.str(string(r))
		}
	}
	if a.LastModified != "" {
		fields++
		s.lit(len(`"lastModified":`))
		s.str(a.LastModified)
	}
	if a.HasPriority() {
		fields++
		s.lit(len(`"priority":`) + floatLen(a.Priority, 64))
	}
	s.lit(max(fields-1, 0))
}

// icons counts the icons of a resource link, left out when there are none.
func (s *answerSizer) icons(icons []mcp.Icon) {
	if len(icons) == 0 {
		return
	}
	s.lit(len(`,"icons":[]`) + len(icons) - 1)
	for _, ic := range icons {
		s.lit(len(`{"src":}`))
		s.str(ic.Source)
		s.field("mimeType", ic.MIMEType)
		if len(ic.Sizes) > 0 {
			s.lit(len(`,"sizes":[]`) + len(ic.Sizes) - 1)
			for _, z := range ic.Sizes {
				s.str(z)
			}
		}
		s.field("theme", string(ic.Theme))
	}
}

// object counts a JSON object, null when m is nil.
func (s *answerSizer) object(m map[string]any) {
	if m == nil {
		s.lit(len("null"))
		return
	}
	s.lit(len("{}") + max(len(m)-1, 0))
	s.values += int64(objectHeld + len(m)*keyHeld + max(len(m)-1, 0)*commaHeld)
	for k, v := range m {
		s.str(k)
		s.lit(len(":"))
		s.value(v)
	}
}

// value counts one value of structured content or _meta.
func (s *answerSizer) value(v any) {
	switch v := v.(type) {
	case nil:
		s.lit(len("null"))
	case string:
		s.str(v)
	case bool:
		s.lit(len(strconv.FormatBool(v)))
	case float64:
		s.lit(floatLen(v, 64))
	case float32:
		s.lit(floatLen(float64(v), 32))
	case int:
		s.lit(intLen(int64(v)))
	case int8:
		s.lit(intLen(int64(v)))
	case int16:
		s.lit(intLen(int64(v)))
	case int32:
		s.lit(intLen(int64(v)))
	case int64:
		s.lit(intLen(v))
	case uint:
		s.lit(uintLen(uint64(v)))
	case uint8:
		s.lit(uintLen(uint64(v)))
	case uint16:
		s.lit(uintLen(uint64(v)))
	case uint32:
		s.lit(uintLen(uint64(v)))
	case uint64:
		s.lit(uintLen(v))
	case json.Number:
		s.lit(max(len(v), 1)) // an empty Number prints as 0
	case map[string]any:
		s.object(v)
	case mcp.Meta:
		s.object(v)
	case []any:
		if v == nil {
			s.lit(len("null"))
			return
		}
		s.lit(len("[]") + max(len(v)-1, 0))
		s.values += int64(listHeld + max(len(v)-1, 0)*commaHeld)
		for _, e := range v {
			s.value(e)
		}
	default:
		s.marshaled(v)
	}
}

// floatLen answers the length encoding/json prints for a float of bits
// bits: the shortest form, with an exponent below 1e-6 and from 1e21, and
// none of an exponent's leading zero. NaN and infinities do not marshal.
func floatLen(f float64, bits int) int {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	abs, format := math.Abs(f), byte('f')
	if abs != 0 && (bits == 64 && (abs < 1e-6 || abs >= 1e21) || bits == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21)) {
		format = 'e'
	}
	var buf [32]byte
	b := strconv.AppendFloat(buf[:0], f, format, -1, bits)
	if n := len(b); format == 'e' && n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
		return n - 1
	}
	return len(b)
}

// intLen answers the length of v in decimal.
func intLen(v int64) int {
	var buf [24]byte
	return len(strconv.AppendInt(buf[:0], v, 10))
}

// uintLen answers the length of v in decimal.
func uintLen(v uint64) int {
	var buf [24]byte
	return len(strconv.AppendUint(buf[:0], v, 10))
}
