package filesend

import (
	"encoding/json"
	"errors"
	"strings"
)

// TypeWords names the types a mark allows in a sentence, such as "every
// image type, application/pdf or text/csv", and */* as "every type".
func TypeWords(types []string) string {
	words := make([]string, len(types))
	for i, t := range types {
		if t == "*/*" {
			return "every type"
		}
		words[i] = t
		if kind, wild := strings.CutSuffix(t, "/*"); wild {
			words[i] = "every " + kind + " type"
		}
	}
	return OrWords(words)
}

// Marked reports whether schema marks a file at a place where Walk looks
// for one.
func Marked(schema map[string]any) bool { return placeOf(schema) != nil }

// FileOf reads v, a value that Walk handed to its caller, as a file object
// under the rules of File.UnmarshalJSON. The text of an error holds nothing
// of v but the id of a file.
func FileOf(v any) (File, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return File{}, errors.New("the file object cannot be read")
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil {
		return File{}, err
	}
	return f, nil
}
