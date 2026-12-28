package filesend

import "strings"

// showable are the types that the first bytes of a file can show: the ones
// of detected, a text, a zip file, and bytes that show as nothing.
var showable = func() map[string]bool {
	all := map[string]bool{"text/plain": true, "text/html": true, "text/xml": true, "application/zip": true, octetStream: true}
	for _, shows := range detected {
		all[shows] = true
	}
	return all
}()

// Covers reports whether the wildcard wild, such as image/*, takes every
// file that the type mimeType takes. A wildcard goes by what the bytes show,
// so image/* covers image/png and neither image/svg+xml, which every text
// fits, nor image/heic, which all bytes fit that show as nothing. It answers
// false for */*, which takes every file and needs no such question.
func Covers(wild, mimeType string) bool {
	kind, ok := strings.CutSuffix(wild, "/*")
	if !ok || !typeRe.MatchString(mimeType) {
		return false
	}
	for shows := range showable {
		if fits(mimeType, shows) && !strings.HasPrefix(shows, kind+"/") {
			return false
		}
	}
	return true
}
