package filesend

import (
	"strings"
	"testing"
)

// samples holds the first bytes of a file for each type that
// http.DetectContentType answers, by that type.
var samples = map[string]string{
	"text/html":                     "<!DOCTYPE html><p>",
	"text/xml":                      `<?xml version="1.0"?><a/>`,
	"text/plain":                    "BEGIN: not-a-real-key\nabc\n",
	"application/pdf":               "%PDF-1.7\n",
	"application/postscript":        "%!PS-Adobe-3.0\n",
	"image/x-icon":                  "\x00\x00\x01\x00\x01",
	"image/bmp":                     "BM\x00\x00",
	"image/gif":                     "GIF89a\x00",
	"image/webp":                    "RIFF\x01\x02\x03\x04WEBPVP8 ",
	"image/png":                     "\x89PNG\r\n\x1a\n\x00",
	"image/jpeg":                    "\xff\xd8\xff\xe0\x00",
	"audio/aiff":                    "FORM\x01\x02\x03\x04AIFF",
	"audio/mpeg":                    "ID3\x04\x00",
	"application/ogg":               "OggS\x00\x02",
	"audio/midi":                    "MThd\x00\x00\x00\x06\x00",
	"video/avi":                     "RIFF\x01\x02\x03\x04AVI ",
	"audio/wave":                    "RIFF\x01\x02\x03\x04WAVE",
	"video/mp4":                     "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom",
	"video/webm":                    "\x1a\x45\xdf\xa3\x01",
	"application/vnd.ms-fontobject": "\x01" + strings.Repeat("\x00", 33) + "LP",
	"font/ttf":                      "\x00\x01\x00\x00\x00",
	"font/otf":                      "OTTO\x00",
	"font/collection":               "ttcf\x00",
	"font/woff":                     "wOFF\x00",
	"font/woff2":                    "wOF2\x00",
	"application/x-gzip":            "\x1f\x8b\x08\x00",
	"application/zip":               "PK\x03\x04\x14\x00",
	"application/x-rar-compressed":  "Rar!\x1a\x07\x01\x00",
	"application/wasm":              "\x00asm\x01",
	"application/octet-stream":      "\x00\x01\x02\x03",
}

// TestTypeOfEveryDetectedType pins that each type the standard library
// reads is read under its own name, alone and by a wildcard, and that no
// other sample passes as it but the text types, which are one family.
func TestTypeOfEveryDetectedType(t *testing.T) {
	text := func(s string) bool { return strings.HasPrefix(s, "text/") }
	for name, head := range samples {
		top, _, _ := strings.Cut(name, "/")
		for _, types := range [][]string{{"*/*"}, {top + "/*"}, {"image/none", name}} {
			if name == "application/octet-stream" && types[0] == "image/none" {
				continue // unreadable bytes fit image/none too
			}
			if got, ok := TypeOf(types, []byte(head)); got != name || !ok {
				t.Errorf("TypeOf(%v, %s) = %q, %v", types, name, got, ok)
			}
		}
		for other, bytes := range samples {
			partly := (name == "audio/mpeg" || name == "video/mp4") && other == "application/octet-stream"
			if want := other == name || text(other) && text(name) || partly; Fits(name, []byte(bytes)) != want {
				t.Errorf("a file of %s fits %s: %v, want %v", other, name, !want, want)
			}
		}
	}
}

// TestTypeOf pins the first type of a list that a file fits.
func TestTypeOf(t *testing.T) {
	const (
		heic    = "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"
		quick   = "\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "
		mp3     = "\xff\xfb\x90\x64\x00\x00"
		oldWord = "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1\x00"
	)
	s := samples
	rows := []struct {
		name, types, head, want string // the types with a space between, want "" for none
	}{
		{"the first that fits", "image/png application/zip */*", s["application/zip"], "application/zip"},
		{"a wildcard in front", "*/* application/zip", s["application/zip"], "application/zip"},
		{"none fits", "image/png application/pdf", s["application/zip"], ""},
		{"no types", "", s["application/zip"], ""},
		{"a key file is no picture", "image/*", s["text/plain"], ""},
		{"a key file is no picture under a name that sniffing does not know", "image/heic", s["text/plain"], ""},
		{"a key file is text", "application/json", s["text/plain"], "application/json"},
		{"a picture under a wildcard", "image/*", s["image/jpeg"], "image/jpeg"},
		{"a wildcard of another kind", "video/*", s["image/jpeg"], ""},
		{"a wildcard takes no longer kind", "imag/*", s["image/jpeg"], ""},
		{"unreadable bytes under a wildcard of every type", "*/*", heic, "application/octet-stream"},
		{"unreadable bytes under a wildcard of one kind", "image/*", heic, ""},

		{"an Android package", "application/vnd.android.package-archive", s["application/zip"], "application/vnd.android.package-archive"},
		{"a Java archive", "application/java-archive", s["application/zip"], "application/java-archive"},
		{"a Word document", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", s["application/zip"], "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"a Word document with macros", "application/vnd.ms-word.document.macroenabled.12", s["application/zip"], "application/vnd.ms-word.document.macroenabled.12"},
		{"an OpenDocument text", "application/vnd.oasis.opendocument.text", s["application/zip"], "application/vnd.oasis.opendocument.text"},
		{"a book", "application/epub+zip", s["application/zip"], "application/epub+zip"},
		{"zip under its other name", "application/x-zip-compressed", s["application/zip"], "application/x-zip-compressed"},
		{"text as a Word document", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", s["text/plain"], ""},
		{"unreadable bytes as an Android package", "application/vnd.android.package-archive", heic, ""},
		{"an old Word document", "application/msword", oldWord, "application/msword"},
		{"a zip file as an old Word document", "application/msword", s["application/zip"], ""},

		{"JSON", "application/json", `{"a":1}`, "application/json"},
		{"a JSON dialect", "application/ld+json", `{"a":1}`, "application/ld+json"},
		{"XML", "application/xml", s["text/xml"], "application/xml"},
		{"SVG without a declaration", "image/svg+xml", "<svg/>", "image/svg+xml"},
		{"SVG with a declaration", "image/svg+xml", s["text/xml"], "image/svg+xml"},
		{"SVG under a wildcard", "image/*", s["text/xml"], ""},
		{"CSV", "text/csv", "a;b\n1;2\n", "text/csv"},
		{"YAML", "application/yaml", "a: 1\n", "application/yaml"},
		{"HTML as plain text", "text/plain", s["text/html"], "text/plain"},
		{"a picture as JSON", "application/json", s["image/png"], ""},
		{"UTF-16 text", "text/plain", "\xff\xfea\x00", "text/plain"},
		{"an empty file is text", "image/png text/csv", "", "text/csv"},
		{"an empty file is no picture", "image/png image/heic image/*", "", ""},
		{"an empty file under a wildcard", "*/*", "", "text/plain"},

		{"a type sniffing does not know", "image/heic", heic, "image/heic"},
		{"a known type as one sniffing does not know", "image/heic", s["image/png"], ""},
		{"an icon under its registered name", "image/vnd.microsoft.icon", s["image/x-icon"], "image/vnd.microsoft.icon"},
		{"a sound under its other name", "audio/x-wav", s["audio/wave"], "audio/x-wav"},
		{"a film under its registered name", "video/x-msvideo", s["video/avi"], "video/x-msvideo"},
		{"gzip under its registered name", "application/gzip", s["application/x-gzip"], "application/gzip"},
		{"RAR under its registered name", "application/vnd.rar", s["application/x-rar-compressed"], "application/vnd.rar"},
		{"an Ogg sound", "audio/ogg", s["application/ogg"], "audio/ogg"},
		{"Matroska", "video/x-matroska", s["video/webm"], "video/x-matroska"},
		{"an MP3 without a tag", "audio/mpeg", mp3, "audio/mpeg"},
		{"an MP4 sound", "audio/mp4", s["video/mp4"], "audio/mp4"},
		{"a QuickTime film", "video/quicktime", quick, "video/quicktime"},
		{"an MP4 film whose brand sniffing does not know", "video/mp4", quick, "video/mp4"},
		{"a zip file as an MP4 film", "video/mp4", s["application/zip"], ""},
		{"text as an MP3", "audio/mpeg", s["text/plain"], ""},

		{"a name that is no type", "* image* png .png image/ /png", s["image/png"], ""},
		{"only the first 512 bytes count", "text/plain", strings.Repeat("a", 512) + "\x00", "text/plain"},
		{"a control character in the 512th byte", "text/plain", strings.Repeat("a", 511) + "\x00", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, ok := TypeOf(strings.Fields(row.types), []byte(row.head))
			if got != row.want || ok != (row.want != "") {
				t.Fatalf("TypeOf = %q, %v, want %q", got, ok, row.want)
			}
			if ok && !Fits(got, []byte(row.head)) {
				t.Errorf("the file does not fit %s, the type TypeOf answered", got)
			}
		})
	}
	for _, name := range []string{"*/*", "image/*", "", "png", "image/png; q=1", "Image/PNG"} {
		if Fits(name, []byte(s["image/png"])) {
			t.Errorf("a picture fits %q, which is no type of a file", name)
		}
	}
}
