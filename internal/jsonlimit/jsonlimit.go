// Package jsonlimit checks the number of values and the nesting depth of a
// JSON body before anything is decoded from it, for every request body
// strazad takes.
package jsonlimit

// MaxValues is the most values one call may hold, and MaxDepth the deepest
// one call may nest its lists and objects.
const (
	MaxValues = 100_000
	MaxDepth  = 128
)

// Limit names the limit a body passed.
type Limit int

// The limits Scan answers: None when the body is within both.
const (
	None Limit = iota
	Values
	Depth
)

// String answers "values" or "depth", the word a door logs, and "" for None.
func (l Limit) String() string {
	switch l {
	case Values:
		return "values"
	case Depth:
		return "depth"
	}
	return ""
}

// Scan reads body once, byte by byte, and answers the first limit it
// passes: Values when it holds more than maxValues values, Depth when it
// nests lists and objects more than maxDepth deep, and None otherwise. It
// counts as store.CountValues does, one plus one for each comma, opening
// bracket and opening brace outside a string, which is never below the
// values a decoder builds. Depth is the deepest nesting of brackets and
// braces outside strings, exact for valid JSON. It decodes nothing and
// allocates nothing. On text that is not JSON the answer means nothing.
func Scan(body []byte, maxValues, maxDepth int) Limit {
	limit, _ := ScanCount(body, maxValues, maxDepth)
	return limit
}

// ScanCount is Scan that also answers the values it counted. Within both
// limits that is the count of the whole body, and over a limit the count
// where the scan stopped.
func ScanCount(body []byte, maxValues, maxDepth int) (Limit, int) {
	values, depth := 1, 0
	if values > maxValues {
		return Values, values
	}
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '"':
			for i++; i < len(body) && body[i] != '"'; i++ {
				if body[i] == '\\' {
					i++
				}
			}
		case ',':
			if values++; values > maxValues {
				return Values, values
			}
		case '[', '{':
			if values++; values > maxValues {
				return Values, values
			}
			if depth++; depth > maxDepth {
				return Depth, values
			}
		case ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return None, values
}
