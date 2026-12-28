package openapi

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/strazahq/straza/internal/filesend"
)

// fileKey is the keyword with which a tool's body marks a string as a file
// (spec/app-manifest/SPEC.md section 9.7).
const fileKey = "x-straza-file"

// maxFileBytes is the largest limit a mark takes, and defaultFileBytes the
// one it gets when the file names none. maxFileTypes is the most types it
// lists.
const (
	maxFileBytes     = 5368709120
	defaultFileBytes = 100_000_000
	maxFileTypes     = 32
)

// fileMode says where a schema stands, which decides what in it is a file.
type fileMode uint8

const (
	noFiles    fileMode = iota // no body, or one of a method that sends no file
	looseFiles                 // a place in a JSON body where no mark may stand
	jsonFiles                  // a JSON body, which holds a file as text
	formFiles                  // a form, whose fields are the files
)

// fileSign is how sure a schema makes the reader that a file goes there.
type fileSign uint8

const (
	fileNo     fileSign = iota
	fileUnsure          // it stays a text, and a note says that it may be a file
	fileGuess           // it is marked, and a note says that it was guessed
	fileSure
)

var (
	base64Word = regexp.MustCompile(`(?i)\bbase-?64`)
	dataURI    = regexp.MustCompile(`(?i)\bdata[- ]ur[il]s?\b|\bdata:[a-z*]+/`)
	// multipartWord is a field's description that calls it a part of a form.
	multipartWord = regexp.MustCompile(`(?i)\bmultipart\b`)
	// fileWord names a kind of file in a sentence, and notFileWord says that
	// a base64 text is no file, or none that a call may set.
	fileWord    = regexp.MustCompile(`(?i)\b(files?|images?|pictures?|photos?|icons?|logos?|documents?|attachments?|archives?|tarballs?|spreadsheets?|scripts?|zip|pdf|audio|video)\b`)
	notFileWord = regexp.MustCompile(`(?i)\b(read-only|hash|digest|checksum|signature|stdin)\b`)
	// textWay names another way to give a file than base64, orBase64 and
	// orAnother offer both, and noBase64 says that base64 is not taken. A
	// data address counts as base64 in all of them.
	textWay   = `\b(?:urls?|uris?|links?|(?:\w+_|file|image|media|asset)?ids?|identifiers?|paths?|address(?:es)?|file[ _]?names?|(?:plain|raw)[ -]text|utf-?8)\b`
	orBase64  = regexp.MustCompile(`(?i)` + textWay + `(?:.*?\bor\b(?:\W+\w+){0,2}?\W+|\s*/\s*)base-?64`)
	orAnother = regexp.MustCompile(`(?i)\bbase-?64(?:\b.*?\bor\b(?:\W+\w+){0,3}?\W+|\s*/\s*)` + textWay)
	noBase64  = regexp.MustCompile(`(?i)(?:\b(?:not|no|never|without|non|instead\s+of|rather\s+than)|n['’]t)(?:[\s-]+\w+){0,2}?[\s-]+base-?64|` +
		`\bbase-?64(?:[\s-]+\w+){0,3}?\s+(?:not\s+(?:be\s+)?|never\s+|un)(?:supported|accepted|allowed|permitted|valid)`)
	leadWord = regexp.MustCompile(`(?i)^\W*(required|optional)\W+`)
	// fileNames and noNames are last words of a field's name: a file's,
	// and those of a base64 text that is none.
	fileNames = wordSet("file files attachment attachments upload uploads image images picture pictures photo photos document documents avatar logo icon thumbnail banner media video audio")
	noNames   = wordSet("key keys hash hashes digest checksum sum md5 sha sha1 sha256 sha512 crc crc32 crc32c etag mac hmac iv vector salt nonce signature sig token secret password " +
		"passphrase cursor id ids identifier index thumbprint fingerprint url urls uri uris link href")
	// vagueNames say how a value is written and not what it is.
	vagueNames = wordSet("base64 b64 byte bytes data value string encoded raw binary")
)

func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

// file answers q, the converted schema of the property name at the body
// depth depth, as a marked file when the schema takes one there: a base64
// text of a JSON body, or a field of a form. It keeps a text that may be a
// file, and notes what it guessed and what it left open. A form sends one
// file for each field, so a list of files becomes one file there.
func (r *reader) file(name string, q converted, depth int) converted {
	s := mapOf(q.v)
	if s == nil || r.mode == noFiles || r.mode == formFiles && depth > 1 {
		return q
	}
	at, list := s, scalarType(s["type"]) == "array"
	if list {
		if at = mapOf(s["items"]); at == nil {
			return q
		}
	}
	desc := cmp.Or(text(at["description"]), text(s["description"]))
	r.searchWork(desc)
	media := r.mediaList(q.media)
	sign, as := formSign(at, desc, q, media), ""
	if r.mode != formFiles {
		sign, as = jsonSign(name, at, desc, q)
	}
	if r.mode == looseFiles && sign > fileUnsure {
		sign = fileUnsure
	}
	switch sign {
	case fileNo:
		return q
	case fileUnsure:
		q.notes |= noteFileUnsure
		return q
	case fileGuess:
		q.notes |= noteFileGuess
	}
	types, sendAs := []string{"*/*"}, ""
	if q.media != "" {
		if t, send, n := fileTypes(media); t != nil {
			types, sendAs = t, send
			q.notes |= n
		}
	}
	if as != "" {
		sendAs = "" // the type stands in no header of a JSON body
	}
	size, n := r.fileSize(at, as, desc)
	q.notes |= n
	m := markFile(at, fileMark(types, size, as, sendAs))
	if list && r.mode == formFiles {
		q.notes |= noteForm
		if m["description"] == nil && desc != "" {
			m["description"] = desc
		}
	} else if list {
		of := make(map[string]any, len(s))
		for k, v := range s {
			of[k] = v
		}
		r.spend(len(s))
		q.own += int64(len(of))
		of["items"], m = m, of
	}
	if q.notes&noteFileGuess != 0 {
		q.guessed = joinNames(nil, name)
	}
	q.marks = true
	q.v, q.size, q.own = m, sat(q.size, r.rawSize(m[fileKey])+markBytes), q.own+markEntries
	return q
}

// searchWork counts the work of looking for words in the text s, which costs
// far more than a scan.
func (r *reader) searchWork(s string) { r.spend(3*len(s) + 1) }

// markBytes and markEntries are at least the bytes in JSON and the entries
// that a mark adds to a schema.
const (
	markBytes   = 192
	markEntries = 10
)

// jsonSign answers whether the string s of a JSON body, under the name name
// with the description desc, holds a file, and how the file is written. A
// schema that declares base64 is a file unless its name or its description
// says otherwise. One that only describes base64 is a file when the same
// sentence, or the name, says so. It stays a text when that sentence offers
// another way to write it too, or says no to base64.
func jsonSign(name string, s map[string]any, desc string, q converted) (fileSign, string) {
	if t := s["type"]; t != nil && scalarType(t) != "string" || s["enum"] != nil || s["const"] != nil {
		return fileNo, ""
	}
	as := base64As(cmp.Or(q.encoding, strings.ToLower(text(s["format"]))))
	declared := as != ""
	if !declared && text(s["format"]) != "binary" && !strings.Contains(desc, "64") && !strings.Contains(desc, "ata") {
		return fileNo, "" // most texts: neither base64 nor a data address
	}
	uri := dataURI.MatchString(desc)
	first := firstSentence(desc)
	last := lastWord(name)
	switch {
	case uri:
		as = "dataUrl"
	case as == "":
		as = "base64"
	}
	switch {
	case noNames[last]:
		return fileNo, ""
	case declared && notFileWord.MatchString(desc):
		return fileUnsure, ""
	case textToo(first):
		return fileUnsure, ""
	case declared && q.media != "":
		return fileSure, as
	case declared, (base64Word.MatchString(first) || dataURI.MatchString(first)) && (fileNames[last] || fileWord.MatchString(first)):
		return fileGuess, as
	case uri, base64Word.MatchString(desc), text(s["format"]) == "binary":
		return fileUnsure, ""
	}
	return fileNo, ""
}

// formSign answers whether the field s of a form is a file: one that the
// schema declares as bytes or by media, the types of its content, an empty
// schema, which is how OpenAPI 3.1 writes bytes, or one that the description
// calls a part of the form.
func formSign(s map[string]any, desc string, q converted, media []string) fileSign {
	format := strings.ToLower(text(s["format"]))
	switch t := s["type"]; {
	case len(s) == 0 && q.media == "" && q.encoding == "":
		return fileSure
	case t != nil && scalarType(t) != "string" || s["enum"] != nil || s["const"] != nil || s["properties"] != nil || s["items"] != nil:
		return fileNo
	case format == "binary" || q.encoding == "binary":
		return fileSure
	case base64As(cmp.Or(q.encoding, format)) != "" && textToo(firstSentence(desc)):
		return fileUnsure
	case base64As(cmp.Or(q.encoding, format)) != "", multipartWord.MatchString(desc):
		return fileGuess
	}
	return listSign(media)
}

// listSign answers whether a text of a form is a file by the media types
// list that its content may have: a file when none is one of a plain field,
// and perhaps one when some are.
func listSign(list []string) fileSign {
	plain := 0
	for _, mt := range list {
		if fieldMedia(mt) {
			plain++
		}
	}
	switch {
	case plain == len(list):
		return fileNo
	case plain > 0:
		return fileUnsure
	}
	return fileSure
}

// textToo reports whether the sentence s, which says how a value is written,
// offers another way beside base64, such as a URL, or says no to base64.
func textToo(s string) bool {
	if noBase64.MatchString(s) {
		return true
	}
	s = dataURI.ReplaceAllString(s, "base64 ")
	return orBase64.MatchString(s) || orAnother.MatchString(s)
}

// base64As answers the spelling of a mark for a format or a contentEncoding,
// or "" for one that is no base64.
func base64As(s string) string {
	switch s {
	case "byte", "base64":
		return "base64"
	case "base64url":
		return s
	}
	return ""
}

// fileMark answers the value of a mark.
func fileMark(types []string, size int64, as, sendAs string) map[string]any {
	list := make([]any, len(types))
	for i, t := range types {
		list[i] = t
	}
	m := map[string]any{"types": list, "maxBytes": size}
	if as != "" {
		m["as"] = as
	}
	if sendAs != "" {
		m["sendAs"] = sendAs
	}
	return m
}

// markFile answers the string s as a file: its title and its description,
// the only keywords that may stand beside a mark, and the mark.
func markFile(s, mark map[string]any) map[string]any {
	out := map[string]any{"type": "string", fileKey: mark}
	for _, k := range []string{"title", "description"} {
		if v, ok := s[k]; ok {
			out[k] = v
		}
	}
	return out
}

// fileSize answers the largest file that s takes: its maxLength, for a text
// as base64 three quarters of it and at least one byte, or else the first
// size that one of the texts names, or else defaultFileBytes, and notes
// where it does not come from maxLength.
func (r *reader) fileSize(s map[string]any, as string, texts ...string) (int64, notes) {
	n := wholeNumber(s["maxLength"])
	if as != "" && n > 0 {
		n = max(n/4*3, 1)
	}
	if n > 0 {
		return min(n, maxFileBytes), 0
	}
	for _, t := range texts {
		r.searchWork(t)
	}
	if n = sizeIn(texts...); n > 0 {
		return min(n, maxFileBytes), noteSizeText
	}
	return defaultFileBytes, noteSizeSet
}

// wholeNumber answers a number of the file as an int64, or 0 for anything
// else and for one below 0.
func wholeNumber(v any) int64 {
	f, err := strconv.ParseFloat(text(v), 64)
	if err != nil || isString(v) || !(f > 0) {
		return 0
	}
	return int64(min(f, maxSize))
}

const (
	sizeNumber = `(\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)\s*([kmg]i?b|(?:kilo|mega|giga)bytes?)\b`
	// sizeBefore and sizeAfter are the words that make a size a limit. A text
	// such as "over 50 MB" or "not smaller than 300 KB" names none.
	sizeBefore = `\b(?:max(?:imum)?(?:\s+\w+){0,3}?|limit(?:ed)?|up\s+to|at\s+most|capped|under|not?\s+(?:be\s+)?(?:larger|bigger|greater|more)\s+than|not\s+exceed)[\s:]+(?:(?:is|are|of|to|at)\s+)?`
	sizeAfter  = `\s+(?:(?:\w+\s+){0,2}limit|or\s+(?:less|smaller)|max(?:imum)?)\b`
)

var sizeLimit = regexp.MustCompile(`(?i)` + sizeBefore + sizeNumber + `|` + sizeNumber + sizeAfter)

// sizeIn answers the largest file in bytes that the first of the texts to
// name one allows, or 0. A megabyte is a million bytes and a mebibyte
// 1,048,576.
func sizeIn(texts ...string) int64 {
	for _, t := range texts {
		m := sizeLimit.FindStringSubmatch(t)
		if m == nil {
			continue
		}
		n, unit := cmp.Or(m[1], m[3]), strings.ToLower(cmp.Or(m[2], m[4]))
		f, err := strconv.ParseFloat(strings.ReplaceAll(n, ",", ""), 64)
		if err != nil {
			continue
		}
		step := 1000.0
		if len(unit) == 3 {
			step = 1024
		}
		f *= math.Pow(step, float64(strings.IndexByte("kmg", unit[0])+1))
		return int64(min(f, maxSize))
	}
	return 0
}

// firstSentence answers the first sentence of a description, after a word
// such as "Required." in front of it.
func firstSentence(s string) string {
	s = leadWord.ReplaceAllString(s, "")
	for i := range len(s) {
		if s[i] == '\n' || s[i] == '.' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\n') {
			return s[:i]
		}
	}
	return s
}

// lastWord answers the last word of a field's name in lower case that says
// what the value is: image for imageBytes, file for files[0], and md5 for
// content_md5.
func lastWord(name string) string {
	var words []string
	word := func(w string) {
		w = strings.ToLower(w)
		if bare := strings.TrimRight(w, "0123456789"); bare != "" && !noNames[w] {
			w = bare
		}
		if strings.Trim(w, "0123456789") != "" && !vagueNames[w] {
			words = append(words, w)
		}
	}
	start := 0
	runes := []rune(cutBytes(name, 256))
	for i, c := range runes {
		switch {
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			word(string(runes[start:i]))
			start = i + 1
		case i > start && unicode.IsUpper(c) && !unicode.IsUpper(runes[i-1]):
			word(string(runes[start:i]))
			start = i
		}
	}
	word(string(runes[start:]))
	if len(words) == 0 {
		return ""
	}
	return words[len(words)-1]
}

// mediaType is a type as a mark holds it, or a wildcard of one kind.
var mediaType = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/(\*|[a-z0-9][a-z0-9!#$&^_.+-]{0,126})$`)

// anyBytes are the types that say nothing of a file but that it is bytes.
var anyBytes = []string{"application/octet-stream", "binary/octet-stream"}

// plainMedia answers a media type in lower case without its parameters.
func plainMedia(mt string) string {
	mt, _, _ = strings.Cut(mt, ";")
	return strings.ToLower(strings.TrimSpace(mt))
}

// mediaList splits a text that names media types, with commas between them.
// Each type is read and kept on its own, so a long list costs more than its
// text.
func (r *reader) mediaList(s string) []string {
	r.spend(4*len(s) + 1)
	var list []string
	for _, mt := range strings.Split(s, ",") {
		if strings.TrimSpace(mt) != "" {
			list = append(list, mt)
		}
	}
	return list
}

// fileTypes answers the types of a mark for the media types list, each once,
// and the type to send, or nil when none is a media type. A list with a type
// that only says bytes takes every file and tells the API that type.
// image/jpg is no type that a file shows, so it reads as image/jpeg. A list
// of more than maxFileTypes becomes the shorter one of shortTypes, or else
// every type with a note.
func fileTypes(list []string) (types []string, sendAs string, n notes) {
	seen := map[string]bool{}
	for _, mt := range list {
		mt = plainMedia(mt)
		switch {
		case mt == "*/*":
			return []string{mt}, "", 0
		case slices.Contains(anyBytes, mt):
			sendAs = cmp.Or(sendAs, mt)
			continue
		case !mediaType.MatchString(mt):
			continue
		case mt == "image/jpg":
			mt = "image/jpeg"
		}
		if !seen[mt] {
			seen[mt], types = true, append(types, mt)
		}
	}
	if sendAs != "" {
		return []string{"*/*"}, sendAs, 0
	}
	if len(types) > maxFileTypes {
		if types = shortTypes(types); len(types) > maxFileTypes {
			return []string{"*/*"}, "", noteFileGuess
		}
	}
	return types, "", 0
}

// shortTypes answers types with the wildcard of its kind in the place of
// each type that the wildcard takes whole. It keeps the others, such as
// application/json, because strazad would refuse their files under
// application/* alone.
func shortTypes(types []string) []string {
	var short []string
	seen := map[string]bool{}
	for _, t := range types {
		kind, _, _ := strings.Cut(t, "/")
		if wild := kind + "/*"; filesend.Covers(wild, t) {
			t = wild
		}
		if !seen[t] {
			seen[t], short = true, append(short, t)
		}
	}
	return short
}

// textMedia reports whether a body of the type mt may be written as text or
// as anything, so that the type alone does not say that it is a file.
func textMedia(mt string) bool {
	return mt == "*/*" || strings.HasPrefix(mt, "text/") || mediaOf(mt) == mediaXML || mediaOf(mt) == mediaJSON || strings.Contains(mt, "yaml")
}

// fieldMedia reports whether the type mt is one of a form's plain field: a
// text or JSON.
func fieldMedia(mt string) bool {
	mt = plainMedia(mt)
	return mt == "text/plain" || mediaOf(mt) == mediaJSON
}
