package filesend

import (
	"net/http"
	"strings"
)

// octetStream is the type of bytes that http.DetectContentType cannot read
// as any format or as text.
const octetStream = "application/octet-stream"

// detected maps a type to the one http.DetectContentType answers for its
// files. The types that function answers under their own names are here too,
// because a type that is not here takes only bytes it cannot read. The text
// types and the ones that are zip files are in textTypes and zipTypes.
var detected = map[string]string{
	"application/pdf": "application/pdf", "application/postscript": "application/postscript", "application/wasm": "application/wasm",

	"image/x-icon": "image/x-icon", "image/vnd.microsoft.icon": "image/x-icon",
	"image/bmp": "image/bmp", "image/x-ms-bmp": "image/bmp",
	"image/gif": "image/gif", "image/webp": "image/webp", "image/png": "image/png", "image/jpeg": "image/jpeg",

	"audio/aiff": "audio/aiff", "audio/x-aiff": "audio/aiff", "audio/mpeg": "audio/mpeg",
	"application/ogg": "application/ogg", "audio/ogg": "application/ogg", "video/ogg": "application/ogg",
	"audio/midi": "audio/midi", "audio/x-midi": "audio/midi",
	"audio/wave": "audio/wave", "audio/wav": "audio/wave", "audio/x-wav": "audio/wave", "audio/vnd.wave": "audio/wave",
	"video/avi": "video/avi", "video/x-msvideo": "video/avi",
	"video/mp4": "video/mp4", "audio/mp4": "video/mp4", "audio/x-m4a": "video/mp4", "video/x-m4v": "video/mp4", "video/quicktime": "video/mp4",
	"video/webm": "video/webm", "audio/webm": "video/webm", "video/x-matroska": "video/webm",

	"application/vnd.ms-fontobject": "application/vnd.ms-fontobject", "font/ttf": "font/ttf", "font/otf": "font/otf",
	"font/collection": "font/collection", "font/woff": "font/woff", "font/woff2": "font/woff2",

	"application/x-gzip": "application/x-gzip", "application/gzip": "application/x-gzip",
	"application/x-rar-compressed": "application/x-rar-compressed", "application/vnd.rar": "application/x-rar-compressed",
}

// readInPart are the types that http.DetectContentType knows by some of
// their files only: an MP3 by its ID3 tag, and an MP4 or a QuickTime film by
// a brand that begins with mp4. For them bytes it cannot read fit too, as
// they do for every type it does not know, or a good file would be refused.
var readInPart = map[string]bool{"audio/mpeg": true, "video/mp4": true, "audio/mp4": true, "audio/x-m4a": true,
	"video/x-m4v": true, "video/quicktime": true}

// zipTypes are the types whose files are zip files. zipPrefixes begin the
// types of the Office formats, which are zip files as well, and so is every
// type that ends in +zip.
var (
	zipTypes = map[string]bool{"application/zip": true, "application/x-zip": true, "application/x-zip-compressed": true,
		"application/java-archive": true, "application/x-java-archive": true, "application/vnd.android.package-archive": true,
		"application/x-ios-app": true, "application/x-xpinstall": true, "application/vnd.google-earth.kmz": true,
		"application/vnd.apple.pages": true, "application/vnd.apple.numbers": true, "application/vnd.apple.keynote": true,
		"model/3mf": true}
	zipPrefixes = []string{"application/vnd.openxmlformats-officedocument.", "application/vnd.oasis.opendocument.",
		"application/vnd.ms-word.", "application/vnd.ms-excel.", "application/vnd.ms-powerpoint."}
)

// textTypes are the types outside text/ whose files are text. So is every
// type that ends in +json, +xml or +yaml.
var textTypes = map[string]bool{"application/json": true, "application/x-ndjson": true, "application/jsonl": true,
	"application/xml": true, "application/xml-dtd": true, "application/yaml": true, "application/x-yaml": true, "application/toml": true,
	"application/javascript": true, "application/x-javascript": true, "application/ecmascript": true, "application/typescript": true,
	"application/sql": true, "application/graphql": true, "application/x-sh": true, "application/rtf": true,
	"application/x-tex": true, "application/x-latex": true, "application/x-subrip": true}

// TypeOf answers the type of a file by head, its first 512 bytes or all of
// a shorter one: the first entry of types that the file fits, and for a
// wildcard such as image/* or */* the type the bytes themselves show. It
// answers false when the file fits none. Both sides work the type out, so
// strazad holds the mimeType of a file object against TypeOf over the bytes
// that came.
func TypeOf(types []string, head []byte) (string, bool) {
	shows := show(head)
	for _, t := range types {
		kind, wild := strings.CutSuffix(t, "*")
		switch {
		case t == "*/*", wild && strings.HasSuffix(kind, "/") && strings.HasPrefix(shows, kind):
			return shows, true
		case fits(t, shows):
			return t, true
		}
	}
	return "", false
}

// Fits reports whether a file that begins with head can be of the type
// mimeType. It is a check of the format and not of the meaning: every zip
// file fits an app bundle, and every text file fits JSON. A wildcard is no
// type of a file, so nothing fits it.
func Fits(mimeType string, head []byte) bool { return fits(mimeType, show(head)) }

// show answers the type that the first bytes of a file show, without its
// parameters.
func show(head []byte) string {
	t, _, _ := strings.Cut(http.DetectContentType(head), ";")
	return t
}

// fits is Fits over the type that the bytes show.
func fits(mimeType, shows string) bool {
	switch {
	case !typeRe.MatchString(mimeType):
		return false
	case IsText(mimeType):
		return strings.HasPrefix(shows, "text/")
	case isZip(mimeType):
		return shows == "application/zip"
	case detected[mimeType] == shows:
		return true
	}
	return shows == octetStream && (detected[mimeType] == "" || readInPart[mimeType])
}

// IsText reports whether the files of the type t are text, of which TypeOf
// checks no more than that. A wildcard such as text/* counts too.
func IsText(t string) bool {
	return strings.HasPrefix(t, "text/") || textTypes[t] ||
		strings.HasSuffix(t, "+json") || strings.HasSuffix(t, "+xml") || strings.HasSuffix(t, "+yaml")
}

// isZip reports whether the files of the type t are zip files.
func isZip(t string) bool {
	for _, p := range zipPrefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return zipTypes[t] || strings.HasSuffix(t, "+zip")
}
