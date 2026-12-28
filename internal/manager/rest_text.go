package manager

import (
	"encoding/binary"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// text answers body as the UTF-8 text that the agent gets, and false when it
// is no text. A body that starts with a UTF-16 byte order mark is converted,
// without the mark, and every other one is judged as UTF-8 and stays as it
// is. No header is asked, because one that names UTF-16 leaves the byte order
// open. A text over room is an AnswerTooLargeError, like the body that is
// read over it, because UTF-16 grows by up to a half in UTF-8. Its size is
// known before the copy is made, and a copy that book has no room for is
// ErrAnswerNoMemory.
func (p *restPlan) text(body []byte, room int64, book *answerBook) ([]byte, bool, error) {
	order := markOf(body)
	if order == nil {
		return body, utf8.Valid(body), nil
	}
	units := body[2:]
	size, ok := sizeInUTF8(units, order)
	switch {
	case !ok:
		return nil, false, nil
	case size > room:
		return nil, false, &AnswerTooLargeError{Limit: p.limit}
	case !book.copied(int64(len(body)), size):
		return nil, false, ErrAnswerNoMemory
	}
	out := make([]byte, 0, size)
	for i := 0; i < len(units); {
		r, n := runeAt(units[i:], order)
		out = utf8.AppendRune(out, r)
		i += n
	}
	return out, true, nil
}

// markOf answers the byte order that the UTF-16 byte order mark at the start
// of body names, and nil when there is none.
func markOf(body []byte) binary.ByteOrder {
	switch {
	case len(body) < 2:
	case body[0] == 0xFF && body[1] == 0xFE:
		return binary.LittleEndian
	case body[0] == 0xFE && body[1] == 0xFF:
		return binary.BigEndian
	}
	return nil
}

// sizeInUTF8 answers how many bytes units, the UTF-16 behind its mark, holds
// as UTF-8, and false when it is no text: nothing at all, half a character, a
// surrogate without its pair, or a NUL, which a text does not hold and every
// UTF-32 text behind the same mark does.
func sizeInUTF8(units []byte, order binary.ByteOrder) (int64, bool) {
	size := int64(0)
	for i := 0; i < len(units); {
		r, n := runeAt(units[i:], order)
		if n == 0 || r == 0 {
			return 0, false
		}
		size += int64(utf8.RuneLen(r))
		i += n
	}
	return size, size > 0
}

// runeAt answers the character at the start of units and the bytes it takes,
// 0 bytes for half a character and for a surrogate without its pair.
func runeAt(units []byte, order binary.ByteOrder) (rune, int) {
	if len(units) < 2 {
		return 0, 0
	}
	r := rune(order.Uint16(units))
	if !utf16.IsSurrogate(r) {
		return r, 2
	}
	if len(units) < 4 {
		return 0, 0
	}
	if r = utf16.DecodeRune(r, rune(order.Uint16(units[2:]))); r == unicode.ReplacementChar {
		return 0, 0
	}
	return r, 4
}
