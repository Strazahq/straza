package manager

// What a value of an answer holds once the SDK decoded it, in bytes beside
// its text: an entry of a list with its slot and the number or text in it, a
// list with its buffer for ten entries, an object with its first eight slots,
// and a key with its share of the slots of a larger object. They cover the
// measured live peak of a gateway call whose structured content is 4 MiB of
// numbers, short texts, lists of 0 to 161 numbers and objects of 0 to 57
// keys. A list just after its buffer doubled and an object of hundreds of
// thousands of keys hold up to a fifth more, and the half of the memory limit
// outside the budget carries that. No factor covers a _meta object in a
// content item, which holds about 5 KB, because the decoder makes room for 64
// keys in it.
const (
	commaHeld  = 48
	listHeld   = 190
	objectHeld = 280
	keyHeld    = 60
)

// valueCount adds up what the values of one JSON text hold once they are
// decoded, while the text is read piece by piece. It counts the commas,
// brackets, braces and colons outside the texts and decodes nothing. A line
// break ends a text, because JSON allows none inside one, so a lone quote in
// a comment line of an event stream hides none of the lines after it.
type valueCount struct {
	held    int64
	text    bool // the last byte read stands inside a text
	escaped bool // and it is a backslash that escapes the next one
}

// read counts the next piece b of the text.
func (c *valueCount) read(b []byte) {
	held, text, escaped := c.held, c.text, c.escaped
	for _, ch := range b {
		switch {
		case ch == '\n':
			text, escaped = false, false
		case escaped:
			escaped = false
		case text:
			text, escaped = ch != '"', ch == '\\'
		case ch == '"':
			text = true
		case ch == ',':
			held += commaHeld
		case ch == '[':
			held += listHeld
		case ch == '{':
			held += objectHeld
		case ch == ':':
			held += keyHeld
		}
	}
	c.held, c.text, c.escaped = held, text, escaped
}
