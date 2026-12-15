package openapi

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/manager"
)

// The kinds of body, best first: the manifest sends JSON and form fields,
// and Straza leaves out an operation that uploads a file, takes XML or
// takes another body.
const (
	mediaJSON = iota
	mediaForm
	mediaUpload
	mediaXML
	mediaOther
	mediaNone
)

// body converts the operation's request body: the OpenAPI 3 requestBody,
// or a Swagger 2 body parameter or form fields. A JSON body becomes the
// body schema with the encoding json, and form fields take the encoding
// form when each is a scalar or a list of scalars, and form_brackets
// otherwise. A body on GET whose schema has no properties is dropped.
func (r *reader) body(dr *draft, op map[string]any) string {
	var schema any
	kind := mediaNone
	switch {
	case dr.bodyParam != nil:
		kind, schema = r.consumes(op, mediaJSON), dr.bodyParam["schema"]
	case dr.form != nil:
		r.spend(len(dr.form))
		for _, p := range dr.form {
			if text(p["type"]) == "file" {
				return reasonUpload
			}
			r.spend(len(p))
		}
		kind, schema = r.consumes(op, mediaForm), formSchema(dr.form)
	case op["requestBody"] != nil:
		rb, why := r.deref(op["requestBody"])
		if why != "" {
			return why
		}
		content := mapOf(rb["content"])
		mt := ""
		r.spend(len(content))
		for _, k := range sortedKeys(content) {
			r.textWork(k)
			if m := mediaOf(k); m < kind {
				kind, mt = m, k
			}
		}
		schema = mapOf(content[mt])["schema"]
	}
	switch {
	case kind == mediaUpload:
		return reasonUpload
	case kind == mediaXML:
		return reasonXML
	case kind == mediaOther:
		return reasonBody
	case kind == mediaNone || schema == nil:
		return ""
	}
	c := r.schema(schema, 1)
	if c.fail != "" {
		return c.fail
	}
	dr.size = sat(dr.size, c.size)
	dr.notes |= c.notes
	s, ok := c.v.(map[string]any)
	switch {
	case !ok:
		return reasonCombine
	case dr.Rest.Request.Method == "GET" && len(mapOf(s["properties"])) == 0:
		return ""
	}
	dr.Rest.Body, dr.Rest.Request.Encoding = s, "json"
	if kind == mediaForm {
		dr.Rest.Request.Encoding = "form"
		r.spend(len(mapOf(s["properties"])))
		if !flatForm(s) {
			dr.Rest.Request.Encoding = "form_brackets"
		}
	}
	return ""
}

// mediaOf answers the kind of body a media type carries.
func mediaOf(mt string) int {
	mt, _, _ = strings.Cut(mt, ";")
	switch mt = strings.ToLower(strings.TrimSpace(mt)); {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		return mediaJSON
	case mt == "application/x-www-form-urlencoded":
		return mediaForm
	case mt == "multipart/form-data" || mt == "application/octet-stream":
		return mediaUpload
	case mt == "application/xml" || mt == "text/xml" || strings.HasSuffix(mt, "+xml"):
		return mediaXML
	}
	return mediaOther
}

// consumes answers the best kind of body a Swagger 2 operation takes, by
// its consumes or the file's, or def when neither names one.
func (r *reader) consumes(op map[string]any, def int) int {
	list := r.texts(op["consumes"])
	if list == nil {
		list = r.texts(r.root["consumes"])
	}
	if list == nil {
		return def
	}
	kind := mediaNone
	for _, mt := range list {
		r.textWork(mt)
		kind = min(kind, mediaOf(mt))
	}
	return kind
}

// formSchema answers the object schema of Swagger 2 form fields.
func formSchema(form []map[string]any) map[string]any {
	props := map[string]any{}
	var required []any
	for _, p := range form {
		name := text(p["name"])
		props[name] = swaggerSchema(p)
		if p["required"] == true {
			required = append(required, name)
		}
	}
	s := map[string]any{"type": "object", "properties": props}
	if required != nil {
		s["required"] = required
	}
	return s
}

// flatForm reports whether the encoding form can send the body: each
// top-level property is a scalar or a list of scalars, and
// additionalProperties is a boolean or a scalar.
func flatForm(s map[string]any) bool {
	for _, v := range mapOf(s["properties"]) {
		p := mapOf(v)
		names := typeNames(p["type"])
		list := slices.Contains(names, "array") && !slices.ContainsFunc(names, func(n string) bool { return n != "array" && n != "null" })
		if !scalarSchema(p) && (!list || !scalarSchema(mapOf(p["items"]))) {
			return false
		}
	}
	a, isSchema := s["additionalProperties"].(map[string]any)
	return !isSchema || scalarSchema(a)
}

// scalarSchema reports whether a schema names a type and only scalar types.
func scalarSchema(s map[string]any) bool {
	names := typeNames(s["type"])
	return len(names) > 0 && !slices.ContainsFunc(names, func(n string) bool {
		return !slices.Contains([]string{"string", "integer", "number", "boolean", "null"}, n)
	})
}

// typeNames answers the names a schema's type holds, one or a list, and
// nil for a list of more than maxTypes, which is no type.
func typeNames(v any) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	if len(listOf(v)) > maxTypes {
		return nil
	}
	var names []string
	for _, n := range listOf(v) {
		names = append(names, text(n))
	}
	return names
}

// maxServers is the most server addresses Read keeps, and maxServerURL
// the longest address it keeps, the manifest's limit on baseUrl.
const (
	maxServers   = 16
	maxServerURL = 2048
)

// swaggerSchemes are the schemes of a Swagger 2 file that give an address.
var swaggerSchemes = []string{"http", "https", "ws", "wss"}

// servers answers the addresses the file names at its top, and the base
// address when it keeps exactly one, https and without variables. A
// Swagger 2 file names one for each distinct scheme among swaggerSchemes,
// https when it lists none, and none when its host holds a path, a user,
// a query or a fragment or its basePath does not start with a slash. It
// keeps at most maxServers, none longer than maxServerURL, and counts the
// bytes of those it keeps against the budget, keeping none that passes it.
// r.named counts every address the file names, and when it kept fewer, it
// chooses no base address, because a dropped address may be the one.
func (r *reader) servers() ([]string, string) {
	var urls []string
	plain := true
	keep := func(u string) bool {
		r.named++
		r.textWork(u)
		size := jsonLen(u) + 3
		if len(urls) == maxServers || len(u) > maxServerURL || sat(r.used, size) > r.budget {
			return false
		}
		r.used += size
		urls = append(urls, u)
		return true
	}
	host, base := text(r.root["host"]), text(r.root["basePath"])
	if r.swagger && host != "" && !strings.ContainsAny(host, "/@?#") && (base == "" || strings.HasPrefix(base, "/")) {
		schemes := r.texts(r.root["schemes"])
		if schemes == nil {
			schemes = []string{"https"}
		}
		var given []string
		for _, s := range schemes {
			if slices.Contains(swaggerSchemes, s) && !slices.Contains(given, s) {
				given = append(given, s)
				keep(s + "://" + host + base)
			}
		}
	}
	r.spend(len(listOf(r.root["servers"])))
	for _, s := range listOf(r.root["servers"]) {
		m := mapOf(s)
		if u := text(m["url"]); u != "" && !r.swagger && keep(u) {
			plain = plain && len(mapOf(m["variables"])) == 0 && !strings.Contains(u, "{")
		}
	}
	r.serverURLs = urls
	if len(urls) == 1 && r.named == 1 && plain {
		if u, err := url.Parse(urls[0]); err == nil && u.Scheme == "https" && u.Host != "" {
			r.used = sat(r.used, jsonLen(urls[0]))
			return urls, urls[0]
		}
	}
	return urls, ""
}

// credential answers the credential block from the file's security
// schemes: a static header for one http bearer or basic scheme or one
// apiKey in a header, and kind none with the reason otherwise. It notes
// every apiKey scheme, whose parameters carry the credential.
func (r *reader) credential() (*manager.CredentialSpec, string) {
	schemes := mapOf(r.root["securityDefinitions"])
	if !r.swagger {
		schemes = mapOf(mapOf(r.root["components"])["securitySchemes"])
	}
	r.spend(len(schemes))
	for _, name := range sortedKeys(schemes) {
		if s, _ := r.deref(schemes[name]); text(s["type"]) == "apiKey" {
			key := text(s["name"])
			r.textWork(key)
			if text(s["in"]) == "header" {
				key = strings.ToLower(key)
			}
			// The scheme's name stays for every operation, so it is kept.
			r.used = sat(r.used, memoBytes)
			r.apiKeys[text(s["in"])+" "+key] = true
		}
	}
	none := &manager.CredentialSpec{Kind: manager.CredentialNone}
	switch len(schemes) {
	case 0:
		return none, "The file declares no security scheme, so the credential is none."
	case 1:
	default:
		return none, fmt.Sprintf("The file declares %d security schemes, and Straza writes a credential only for a file that declares one, so the credential is none.", len(schemes))
	}
	name := sortedKeys(schemes)[0]
	s, _ := r.deref(schemes[name])
	typ, scheme, in := text(s["type"]), strings.ToLower(text(s["scheme"])), text(s["in"])
	header := func(name, tmpl string) *manager.CredentialSpec {
		return &manager.CredentialSpec{Kind: manager.CredentialStatic, Inject: &manager.InjectSpec{As: manager.InjectHeader, Name: name, Template: tmpl}}
	}
	switch {
	case typ == "http" && scheme == "bearer":
		return header("Authorization", "Bearer "+manager.SecretPlaceholder), ""
	case typ == "http" && scheme == "basic", typ == "basic":
		return header("Authorization", "Basic "+manager.SecretPlaceholder), ""
	case typ == "apiKey" && in == "header":
		return header(text(s["name"]), manager.SecretPlaceholder), ""
	}
	// Swagger 2 names the client credentials flow application.
	if typ == "oauth2" && (mapOf(s["flows"])["clientCredentials"] != nil || (r.swagger && text(s["flow"]) == "application")) {
		return none, fmt.Sprintf("The file declares the scheme %s (oauth2) with a client credentials flow. Straza runs that as the server's own token, "+
			"and this reader does not write it yet, so the credential is none. Set the credential kind service_token in the server document.", name)
	}
	// Swagger 2 names the authorization code flow accessCode.
	flows, flow := mapOf(s["flows"]), ""
	if r.swagger {
		flow = text(s["flow"])
	}
	if typ == "oauth2" && (flows["authorizationCode"] != nil || flow == "accessCode") {
		return none, fmt.Sprintf("The file declares the scheme %s (oauth2) with an authorization code flow. Straza runs that as each caller's own sign-in, "+
			"the credential kind oauth, with a provider from strazad's configuration. This reader does not write that block, so the credential is none. "+
			"Set the kind oauth and credential.oauth.provider in the server document.", name)
	}
	var only []string
	for _, f := range []string{"implicit", "password"} {
		if typ == "oauth2" && (flows[f] != nil || flow == f) {
			only = append(only, f)
		}
	}
	if len(only) > 0 {
		return none, fmt.Sprintf("The file declares the scheme %s (oauth2) with the %s flow only, which Straza does not run, so the credential is none. "+
			"Straza runs the authorization code flow as each caller's own sign-in and the client credentials flow as the server's own token.", name, strings.Join(only, " and "))
	}
	words := typ
	switch typ {
	case "http":
		words = "http " + scheme
	case "apiKey":
		words = "apiKey in " + in
	}
	return none, fmt.Sprintf("The file declares the scheme %s (%s), which this version of Straza does not run on a REST API server, so the credential is none.", name, words)
}
