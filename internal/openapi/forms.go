package openapi

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// media is one form of a body that the file offers: its schema, or nil, and
// what the file says of the fields of a form under encoding.
type media struct {
	schema   any
	encoding map[string]any
}

// bodies are the forms of a body that an operation offers, one of each kind.
// raw and xml hold the types of a body that no encoding writes, whose schema
// is rawSchema or xmlSchema.
type bodies struct {
	desc                 string
	json, form           *media
	multipart, related   *media
	raw, xml             []string
	rawSchema, xmlSchema any
	offersAnother        bool // a form that Straza sends in no way
}

// add takes the form mt of the body, whose schema and encoding m holds, when
// it is the first of its kind.
func (b *bodies) add(mt string, m *media) {
	first := func(at **media) {
		if *at == nil {
			*at = m
		}
	}
	switch mediaOf(mt) {
	case mediaJSON:
		first(&b.json)
	case mediaForm:
		first(&b.form)
	case mediaMultipart:
		first(&b.multipart)
	case mediaRelated:
		first(&b.related)
	case mediaXML:
		if b.xml == nil {
			b.xmlSchema = m.schema
		}
		b.xml = append(b.xml, mt)
	case mediaRaw:
		if b.raw == nil {
			b.rawSchema = m.schema
		}
		b.raw = append(b.raw, mt)
	default:
		b.offersAnother = true
	}
}

// made is a body as the manifest holds it.
type made struct {
	v        map[string]any
	encoding string
	size     int64
	notes    notes
	files    int // how many of its places mark a file, as far as it was counted
	guessed  []string
}

// bodies answers the forms of the body that op offers: those of the OpenAPI
// 3 requestBody, or those that the consumes of a Swagger 2 operation names
// for its body parameter or its form fields. A form field of the type file
// makes a multipart form, and so does one whose description says that it
// takes the file as multipart/form-data.
func (r *reader) bodies(dr *draft, op map[string]any) (*bodies, string) {
	b := &bodies{}
	switch {
	case dr.bodyParam != nil:
		b.desc = text(dr.bodyParam["description"])
		for _, mt := range r.consumes(op, "application/json") {
			r.textWork(mt)
			b.add(mt, &media{schema: dr.bodyParam["schema"]})
		}
	case dr.form != nil:
		r.spend(len(dr.form))
		m, file := &media{schema: formSchema(dr.form)}, false
		for _, p := range dr.form {
			r.spend(len(p))
			r.textWork(text(p["description"]))
			file = file || text(p["type"]) == "file" || text(p["type"]) == "string" && strings.Contains(text(p["description"]), "multipart/form-data")
		}
		if file {
			b.multipart = m
			break
		}
		for _, mt := range r.consumes(op, "application/x-www-form-urlencoded") {
			r.textWork(mt)
			b.add(mt, m)
		}
	case op["requestBody"] != nil:
		rb, why := r.deref(op["requestBody"])
		if why != "" {
			return nil, why
		}
		b.desc = text(rb["description"])
		content := mapOf(rb["content"])
		r.spend(len(content))
		for _, k := range sortedKeys(content) {
			r.textWork(k)
			m := mapOf(content[k])
			b.add(k, &media{schema: m["schema"], encoding: mapOf(m["encoding"])})
		}
	}
	return b, ""
}

// body converts the operation's request body. JSON or form fields come
// first, because they describe the call best. A form with a file takes their
// place when it holds all they do (covers) and the manifest takes the tool
// (admit), and otherwise a note says that the tool sends no file. An
// operation without either takes the first form that Straza can send: a
// multipart form, one file as the whole body, or an object and a file as
// multipart/related.
func (r *reader) body(dr *draft, op map[string]any) string {
	b, why := r.bodies(dr, op)
	if why != "" {
		return why
	}
	// The texts around the body, which may name the largest file.
	about := []string{b.desc, text(op["description"]), text(op["summary"])}
	plain, why := r.plainBody(dr, b)
	if why == reasonBudget {
		return why
	}
	best := plain
	if plain == nil || plain.files == 0 {
		alone := b.json == nil && b.form == nil
		file, fileWhy := r.fileBody(b, about, alone)
		switch {
		case fileWhy == reasonBudget:
			return fileWhy
		case plain == nil && file != nil && (alone || file.files > 0):
			best = file
		case plain == nil:
			return cmp.Or(why, fileWhy)
		case file == nil || file.files == 0:
		default:
			plain.notes |= noteFileLeft
			if sendsFile(dr) && file.covers(plain) {
				old := *dr
				old.take(plain)
				dr.plain, best = &old, r.withKinds(file, plain)
			}
		}
	}
	dr.take(best)
	return ""
}

// take gives the tool the body m.
func (dr *draft) take(m *made) {
	dr.size = sat(dr.size, m.size)
	dr.notes |= m.notes
	dr.guessed = m.guessed
	if m.v != nil {
		dr.Rest.Body, dr.Rest.Request.Encoding = m.v, m.encoding
	}
}

// withKinds answers the form m with each field that plain has as plain
// describes it, because a form often calls every field a text where JSON
// says that it is an integer or one of a list. A field that plain gives no
// type keeps the form's.
func (r *reader) withKinds(m, plain *made) *made {
	old, fields := mapOf(plain.v["properties"]), mapOf(m.v["properties"])
	r.spend(len(old))
	for name, f := range old {
		if scalarSchema(mapOf(f)) {
			fields[name] = f
		}
	}
	m.size = sat(m.size, plain.size)
	m.notes |= plain.notes &^ noteFileLeft
	return m
}

// sendsFile reports whether a tool of the operation's method may send a file.
func sendsFile(dr *draft) bool {
	return slices.Contains([]string{"POST", "PUT", "PATCH"}, dr.Rest.Request.Method)
}

// covers reports whether the form m can stand in the place of plain: it has
// all fields of plain, each of them a scalar, plain describes no others, and
// no file of m is required or stands where plain has a field.
func (m *made) covers(plain *made) bool {
	if m.encoding != "multipart" {
		return false // the file is the body, so each call needs it
	}
	fields, old := mapOf(m.v["properties"]), mapOf(plain.v["properties"])
	for name, f := range old {
		if fields[name] == nil || mapOf(fields[name])[fileKey] != nil || !scalarSchema(mapOf(f)) && !untyped(mapOf(f)) {
			return false
		}
	}
	for _, name := range texts(m.v["required"]) {
		if mapOf(fields[name])[fileKey] != nil {
			return false
		}
	}
	_, extra := plain.v["additionalProperties"].(map[string]any)
	return plain.v == nil || m.notes&noteForm == 0 && scalarType(plain.v["type"]) == "object" && !extra
}

// plainBody converts the JSON body or the form fields of b, and answers nil
// when b offers neither, or why it cannot be converted. A JSON body becomes
// the body schema with the encoding json, and form fields take the encoding
// form when each is a scalar or a list of scalars, and form_brackets
// otherwise. A body without a schema, and one on GET whose schema has no
// properties, is dropped.
func (r *reader) plainBody(dr *draft, b *bodies) (*made, string) {
	m, encoding := b.json, "json"
	if m == nil {
		m, encoding = b.form, "form"
	}
	switch {
	case m == nil:
		if b.multipart == nil && b.related == nil && b.raw == nil && b.xml == nil && !b.offersAnother {
			return &made{}, "" // the operation has no body
		}
		return nil, ""
	case m.schema == nil:
		return &made{}, ""
	}
	if encoding == "json" && sendsFile(dr) {
		r.mode = jsonFiles
	}
	c := r.schema(m.schema, 1)
	r.mode = noFiles
	if c.fail != "" {
		return nil, c.fail
	}
	s, ok := c.v.(map[string]any)
	switch {
	case !ok:
		return nil, reasonCombine
	case dr.Rest.Request.Method == "GET" && len(mapOf(s["properties"])) == 0:
		return &made{size: c.size, notes: c.notes}, ""
	}
	if encoding == "form" {
		r.spend(len(mapOf(s["properties"])))
		if !flatForm(s) {
			encoding = "form_brackets"
		}
	}
	out := &made{v: s, encoding: encoding, size: c.size, notes: c.notes, guessed: c.guessed}
	if c.marks {
		out.files = 1
	}
	return out, ""
}

// fileBody converts the first form of b that can carry a file, or answers
// why none can. alone says that b offers no JSON and no form fields, so that
// a form in which nothing says file is still taken for one that sends it.
func (r *reader) fileBody(b *bodies, about []string, alone bool) (*made, string) {
	why := ""
	try := func(m *made, no string) *made {
		why = cmp.Or(why, no)
		if no != "" || r.over() {
			return nil
		}
		return m
	}
	if b.multipart != nil {
		if m := try(r.multipart(b.multipart, about, alone)); m != nil {
			return m, ""
		}
	}
	// A text beside a JSON body is another way to write that body.
	if b.raw != nil && (alone || !slices.ContainsFunc(b.raw, textMedia)) {
		if m := try(r.wholeBody(b.raw, b.rawSchema, about, reasonBody)); m != nil {
			return m, ""
		}
	}
	if b.related != nil {
		if m := try(r.relatedBody(b.related)); m != nil {
			return m, ""
		}
	}
	if b.xml != nil && alone {
		if m := try(r.wholeBody(b.xml, b.xmlSchema, about, reasonXML)); m != nil {
			return m, ""
		}
	}
	if r.over() {
		return nil, reasonBudget
	}
	return nil, cmp.Or(why, reasonBody)
}

// wholeBody converts a body of the types list that is one file, or answers
// why it is none: other when the schema describes something else, such as an
// object of its own form.
func (r *reader) wholeBody(list []string, schema any, about []string, other string) (*made, string) {
	types, sendAs, listed := fileTypes(list)
	if types == nil {
		return nil, reasonBody
	}
	c := converted{v: map[string]any{}}
	if schema != nil {
		if c = r.schema(schema, 1); c.fail != "" {
			return nil, c.fail
		}
	}
	s := mapOf(c.v)
	typ, format := scalarType(s["type"]), strings.ToLower(text(s["format"]))
	bytes := format == "binary" || c.encoding == "binary"
	// typed says that the media types alone make the body a file.
	typed := !slices.ContainsFunc(types, textMedia) || sendAs != ""
	out := &made{encoding: "raw", files: 1, notes: c.notes | listed}
	desc := cmp.Or(text(s["description"]), about[0])
	switch {
	case s == nil || s["properties"] != nil || s["items"] != nil || typ != "string" && s["type"] != nil && (typ != "object" || !typed):
		return nil, other
	case schema == nil && other == reasonXML:
		return nil, other
	case base64As(cmp.Or(c.encoding, format)) != "":
		if sendAs == "" || base64Word.MatchString(desc) {
			return nil, reasonBase64
		}
		out.notes |= noteFileGuess
	case typ == "object", !typed && !bytes:
		out.notes |= noteFileGuess
	}
	if out.notes&noteFileGuess != 0 {
		out.guessed = []string{"body"}
	}
	size, n := r.fileSize(s, "", append([]string{desc}, about...)...)
	out.notes |= n
	out.v = markFile(s, fileMark(types, size, "", sendAs))
	if out.v["description"] == nil && desc != "" {
		var cut bool
		if out.v["description"], cut = cutText(lineFeeds(desc), 1024); cut {
			out.notes |= noteCut
		}
	}
	out.size = r.rawSize(out.v)
	return out, ""
}

// multipart converts a form as the encoding multipart sends it: each field
// one scalar or one file. A list becomes one of its values, and any other
// field a text that holds it as JSON, each with a note. A form that names no
// field gets one named file, which is what most APIs call it. When the form
// is all that the operation offers and nothing in it says file, the fields
// whose names do are taken for files.
func (r *reader) multipart(m *media, about []string, alone bool) (*made, string) {
	out := &made{encoding: "multipart"}
	s := map[string]any{}
	top, why := r.deref(m.schema)
	if why != "" {
		return nil, why
	}
	if typ := scalarType(top["type"]); typ != "array" && typ != "string" && top != nil {
		r.mode = formFiles
		c := r.schema(m.schema, 1)
		r.mode = noFiles
		if c.fail != "" {
			return nil, c.fail
		}
		if s = mapOf(c.v); s == nil {
			return nil, reasonCombine
		}
		out.notes, out.guessed = c.notes, c.guessed
	}
	props, form := mapOf(s["properties"]), make(map[string]any, len(s)+1)
	r.spend(2*len(props) + len(s))
	for k, v := range s {
		form[k] = v
	}
	fields := make(map[string]any, len(props)+1)
	form["type"], form["properties"] = "object", fields
	files := []string{}
	for _, name := range sortedKeys(props) {
		f, n := r.field(mapOf(props[name]), text(mapOf(m.encoding[name])["contentType"]))
		out.notes |= n
		if n&noteFileGuess != 0 {
			out.guessed = joinNames(out.guessed, name)
		}
		if fields[name] = f; f[fileKey] != nil {
			files = append(files, name)
		}
	}
	switch extra, named := s["additionalProperties"].(map[string]any); {
	case len(props) == 0 && !named && s["additionalProperties"] != false && alone:
		// about says nothing of the field, so the name is a guess.
		size, n := r.fileSize(nil, "")
		fields["file"], out.notes = markFile(nil, fileMark([]string{"*/*"}, size, "", "")), out.notes|n|noteFileGuess
		form["required"], files, out.guessed = []any{"file"}, []string{"file"}, []string{"file"}
	case named && !scalarSchema(extra):
		form["additionalProperties"], out.notes = false, out.notes|noteForm
	}
	if len(files) == 0 && alone {
		for _, name := range sortedKeys(fields) {
			f := mapOf(fields[name])
			r.searchWork(text(f["description"]))
			if fileNames[lastWord(name)] && scalarType(f["type"]) == "string" && f["enum"] == nil {
				if textToo(firstSentence(text(f["description"]))) {
					out.notes |= noteFileUnsure
					continue
				}
				size, n := r.fileSize(f, "", text(f["description"]))
				fields[name] = markFile(f, fileMark([]string{"*/*"}, size, "", ""))
				files, out.notes = append(files, name), out.notes|n|noteFileGuess
				out.guessed = joinNames(out.guessed, name)
			}
		}
	}
	if len(files) == 0 && out.notes&noteForm != 0 {
		return nil, reasonForm
	}
	if len(files) == 1 && out.notes&noteSizeSet != 0 {
		// The one file has the default, so a size that the operation names is
		// this file's.
		if size, n := r.fileSize(nil, "", about...); n == noteSizeText {
			f := mapOf(fields[files[0]])
			mark := mapOf(f[fileKey])
			types, sendAs := texts(mark["types"]), text(mark["sendAs"])
			fields[files[0]] = markFile(f, fileMark(types, size, "", sendAs))
			out.notes = out.notes&^noteSizeSet | noteSizeText
		}
	}
	out.v, out.files = form, len(files)
	out.size = r.rawSize(form)
	return out, ""
}

// untyped reports whether a schema does not say what it holds.
func untyped(s map[string]any) bool {
	return s["type"] == nil && s["properties"] == nil && s["items"] == nil
}

// field answers the field f of a form, whose converted schema and content
// type under encoding it is given, as the encoding multipart sends it, and
// what it changed.
func (r *reader) field(f map[string]any, contentType string) (map[string]any, notes) {
	list := r.mediaList(contentType)
	types, sendAs, listed := fileTypes(list)
	if mark := mapOf(f[fileKey]); mark != nil {
		if types == nil {
			return f, 0
		}
		return markFile(f, fileMark(types, mark["maxBytes"].(int64), "", sendAs)), listed
	}
	n, one, sign := notes(0), f, listSign(list)
	items := mapOf(f["items"])
	if scalarType(f["type"]) == "array" && scalarSchema(items) {
		n, one = noteForm, items
		if f["description"] != nil && items["description"] == nil {
			r.spend(len(items))
			one = make(map[string]any, len(items)+1)
			for k, v := range items {
				one[k] = v
			}
			one["description"] = f["description"]
		}
	}
	switch {
	case sign == fileUnsure && scalarType(one["type"]) == "string" && one["enum"] == nil:
		return one, n | noteFileUnsure
	case sign == fileSure && types != nil && scalarType(one["type"]) == "string" && one["enum"] == nil:
		size, more := r.fileSize(one, "", text(one["description"]))
		return markFile(one, fileMark(types, size, "", sendAs)), n | more | listed
	case scalarSchema(one):
		return one, n
	}
	out, changed := map[string]any{"type": "string"}, noteForm
	if untyped(f) {
		changed = 0 // the file does not say what it holds, and a form holds text
	}
	if f["title"] != nil {
		out["title"] = f["title"]
	}
	desc := text(f["description"])
	if changed != 0 {
		say := jsonText(sortedKeys(mapOf(f["properties"])))
		r.spend(len(mapOf(f["properties"])))
		var cut bool
		if desc, cut = cutText(desc, 1024-1-len([]rune(say))); cut {
			changed |= noteCut
		}
		desc = strings.TrimSpace(desc + " " + say)
	}
	if desc != "" {
		out["description"] = desc
	}
	return out, changed
}

// jsonText tells an agent to write a field as JSON text, with the names of
// the first ten members it holds.
func jsonText(names []string) string {
	const most = 10
	say := "Write it as JSON text"
	more := len(names) - most
	names = names[:min(len(names), most)]
	for i, name := range names {
		names[i] = cutBytes(name, 64)
	}
	switch n := len(names); {
	case n == 0:
		return say + "."
	case more > 0:
		return say + " with " + strings.Join(names, ", ") + " and " + strconv.Itoa(more) + " more."
	case n == 1:
		return say + " with " + names[0] + "."
	default:
		return say + " with " + strings.Join(names[:n-1], ", ") + " and " + names[n-1] + "."
	}
}

// relatedBody converts a multipart/related body that is one object and one
// file, the only form of it that Straza sends.
func (r *reader) relatedBody(m *media) (*made, string) {
	if m.schema == nil {
		return nil, reasonRelated
	}
	r.mode = formFiles
	c := r.schema(m.schema, 1)
	r.mode = noFiles
	if c.fail != "" {
		return nil, c.fail
	}
	s := mapOf(c.v)
	props := mapOf(s["properties"])
	if len(props) != 2 {
		return nil, reasonRelated
	}
	fields := make(map[string]any, 2)
	files, objects := 0, 0
	for name, v := range props {
		p := mapOf(v)
		fields[name] = v
		if p[fileKey] != nil {
			files++
		} else if scalarType(p["type"]) == "object" || p["type"] == nil && p["properties"] != nil {
			objects++
			of := make(map[string]any, len(p)+1)
			for k, e := range p {
				of[k] = e
			}
			r.spend(len(p))
			of["type"], fields[name] = "object", of
		}
	}
	if files != 1 || objects != 1 {
		return nil, reasonRelated
	}
	out := map[string]any{"type": "object", "properties": fields}
	for _, k := range []string{"title", "description", "required"} {
		if s[k] != nil {
			out[k] = s[k]
		}
	}
	return &made{v: out, encoding: "related", files: 1, notes: c.notes, guessed: c.guessed, size: sat(c.size, 32)}, ""
}
