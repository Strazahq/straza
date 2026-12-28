package openapi

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/manager"
)

// The notes and the reasons of a file, written out so that a change of
// their words fails here.
const (
	sizeSet    = "file-size-set"
	sizeText   = "file-size-from-text"
	guessed    = "file-guessed"
	unsure     = "file-unsure"
	leftOut    = "file-left-out"
	simplified = "form-simplified"

	isBase64  = "It takes a file as base64 text outside a JSON body, which Straza does not send."
	isForm    = "It sends a list or an object in a form, and the encoding multipart sends neither."
	isRelated = "It takes a multipart/related body that is not one object and one file."
	isOther   = "It takes a body that is neither JSON, form fields nor one file."
	isXML     = "It takes an XML body."
	isUnion   = "Its body combines schemas in a way one tool cannot describe."
)

// TestFileBodies pins, for each operation of the file-*.yaml files, the
// body with its marks, the encoding and the notes of the tool it becomes,
// or why it stays out.
func TestFileBodies(t *testing.T) {
	t.Parallel()
	const anyBytes = `"x-straza-file":{"maxBytes":100000000,"types":["*/*"]}`
	raw := func(mark string) string { return `{"type":"string","x-straza-file":{` + mark + `}}` }
	media := func(mark string) string {
		return `{"description":"New media content.","type":"string","x-straza-file":{` + mark + `}}`
	}
	rows := []struct {
		op    string // the file, the method and the path
		enc   string
		body  string
		notes []string
		why   string // the reason it stays out, instead of the three above
	}{
		// The whole body is the file.
		{op: "raw PUT /media", enc: "raw", body: media(`"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeSet}},
		{op: "raw PUT /picture", enc: "raw", body: media(`"maxBytes":100000000,"types":["image/bmp","image/gif","image/jpeg","image/png","image/tiff","image/vnd.microsoft.icon"]`), notes: []string{sizeSet}},
		{op: "raw PUT /bytes-or-picture", enc: "raw", body: raw(`"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeSet}},
		{op: "raw PUT /any-image", enc: "raw", body: raw(`"maxBytes":100000000,"types":["image/*"]`), notes: []string{sizeSet}},
		{op: "raw POST /avatar", enc: "raw", body: raw(`"maxBytes":100000000,"types":["*/*"]`), notes: []string{sizeSet, guessed}},
		{op: "raw POST /any-object", why: isOther},
		{op: "raw POST /records", enc: "raw", body: `{"description":"The raw CSV content (max 10 MB).","type":"string","x-straza-file":{"maxBytes":10000000,"types":["text/csv"]}}`, notes: []string{sizeText, guessed}},
		{op: "raw POST /markdown", enc: "raw", body: raw(`"maxBytes":100000000,"types":["text/plain","text/x-markdown"]`), notes: []string{sizeSet, guessed}},
		{op: "raw POST /policy", why: isOther},
		{op: "raw PUT /cover", why: isBase64},
		{op: "raw PUT /cover-encoded", why: isBase64},
		{op: "raw PUT /bytes-as-byte", enc: "raw", body: raw(`"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeSet, guessed}},
		{op: "raw PUT /no-schema", enc: "raw", body: raw(`"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeSet}},
		{op: "raw PUT /object-schema", enc: "raw", body: raw(`"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeSet, guessed}},
		{op: "raw PUT /limited", enc: "raw", body: raw(`"maxBytes":500,"sendAs":"application/octet-stream","types":["*/*"]`)},
		{op: "raw PUT /capped", enc: "raw", body: raw(`"maxBytes":524288000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeText}},
		{op: "raw PUT /huge", enc: "raw", body: raw(`"maxBytes":5368709120,"types":["application/zip"]`), notes: []string{sizeText}},
		{op: "raw PUT /zero", enc: "raw", body: raw(`"maxBytes":100000000,"types":["application/zip"]`), notes: []string{sizeSet}},
		{op: "raw PUT /upper", enc: "raw", body: raw(`"maxBytes":100000000,"types":["image/png"]`), notes: []string{sizeSet}},
		{op: "raw PUT /no-type", why: isOther},
		{op: "raw POST /mixed", why: isOther},
		{op: "raw POST /xml", why: isXML},
		{op: "raw POST /xml-file", enc: "raw", body: raw(`"maxBytes":100000000,"types":["application/xml"]`), notes: []string{sizeSet}},
		{op: "raw PUT /length", enc: "raw", body: raw(`"maxBytes":100000000,"types":["application/pdf"]`), notes: []string{sizeSet}},
		{op: "raw DELETE /gone", why: "Straza refuses it as a tool: the tool deleteGone marks a file and only reads. Use POST, PUT or PATCH with access write"},

		// A form holds the file.
		{op: "form POST /attachments", enc: "multipart", body: `{"properties":{"file":{"description":"Required for a file.","type":"string","x-straza-file":{"maxBytes":100000000,"types":["*/*"]}},` +
			`"internal":{"type":"boolean"},"name":{"type":"string"},"parent":{"type":"string"}},"required":["parent"],"type":"object"}`, notes: []string{sizeText}},
		{op: "form POST /avatar", enc: "multipart", body: `{"properties":{"pic":{"description":"The maximum file size is 1MB.","type":"string","x-straza-file":{"maxBytes":1000000,"types":["*/*"]}}},"required":["pic"],"type":"object"}`, notes: []string{sizeText}},
		{op: "form POST /stickers", enc: "multipart", body: `{"properties":{"description":{"type":["string","null"]},"file":{"type":"string",` + anyBytes + `},"name":{"maxLength":30,"type":"string"}},"required":["name","file"],"type":"object"}`, notes: []string{sizeSet}},
		{op: "form POST /content", enc: "multipart", body: `{"properties":{"attributes":{"description":"The name and the parent folder. Write it as JSON text with name and parent.","type":"string"},"file":{"type":"string",` + anyBytes + `}},"required":["attributes","file"],"type":"object"}`, notes: []string{sizeSet, simplified}},
		{op: "form POST /files", enc: "multipart", body: `{"additionalProperties":false,"properties":{"embeds":{"description":"Write it as JSON text.","type":"string"},"expand":{"description":"Fields to expand.","maxLength":5000,"type":"string"},` +
			`"file":{"type":"string",` + anyBytes + `},"link":{"description":"The link. Write it as JSON text.","type":"string"},"purpose":{"enum":["logo","icon"],"type":"string"}},"required":["file","purpose"],"type":"object"}`, notes: []string{sizeSet, simplified}},
		{op: "form POST /release-files", enc: "multipart", body: `{"properties":{"file":{"description":"The multipart-encoded file contents to upload.","type":"string",` + anyBytes + `},"name":{"type":"string"}},"required":["file"],"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "form POST /chunks", enc: "multipart", body: `{"properties":{"file":{"description":"The chunks to upload.","type":"string",` + anyBytes + `}},"required":["file"],"type":"object"}`, notes: []string{sizeSet, guessed, simplified}},
		{op: "form POST /list", enc: "multipart", body: `{"properties":{"files":{"type":"string",` + anyBytes + `}},"required":["files"],"type":"object"}`, notes: []string{sizeSet, simplified}},
		{op: "form POST /unnamed", enc: "multipart", body: `{"properties":{"file":{"type":"string",` + anyBytes + `}},"required":["file"],"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "form POST /no-schema", enc: "multipart", body: `{"properties":{"file":{"type":"string",` + anyBytes + `}},"required":["file"],"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "form POST /media-type", enc: "multipart", body: `{"properties":{"data":{"type":"string","x-straza-file":{"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]}},` +
			`"picture":{"type":"string","x-straza-file":{"maxBytes":100000000,"types":["image/png"]}},"raw":{"type":"string",` + anyBytes + `}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "form POST /encoding", enc: "multipart", body: `{"properties":{"archive":{"type":"string","x-straza-file":{"maxBytes":100000000,"types":["application/zip"]}},` +
			`"bytes":{"type":"string","x-straza-file":{"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]}},"note":{"type":"string"},` +
			`"picture":{"type":"string","x-straza-file":{"maxBytes":100000000,"types":["image/png","image/jpeg"]}}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "form POST /encoding-lists", enc: "multipart", body: `{"properties":{"cover":{"description":"URL or base64 of the cover.","format":"byte","type":"string"},"either":{"type":"string"},` +
			`"meta":{"type":"string","x-straza-file":{"maxBytes":100000000,"types":["application/json"]}},"mixed":{"type":"string","x-straza-file":{"maxBytes":100000000,"types":["text/plain","application/json","image/png"]}},` +
			`"note":{"type":"string"},"typed":{"type":"string"}},"type":"object"}`, notes: []string{sizeSet, unsure}},
		{op: "form POST /named-fields", enc: "multipart", body: `{"properties":{"image":{"description":"URL or base64 of the image.","type":"string"},"logo":{"description":"The logo.","type":"string",` + anyBytes + `}},"type":"object"}`, notes: []string{sizeSet, guessed, unsure}},
		{op: "form POST /scalars", enc: "multipart", body: `{"properties":{"count":{"type":"integer"},"title":{"type":"string"}},"type":"object"}`},
		{op: "form PUT /columns", why: isForm},
		{op: "form POST /merged", enc: "multipart", body: `{"properties":{"content":{"type":"string"},"files[0]":{"type":"string",` + anyBytes + `},"files[1]":{"type":"string",` + anyBytes + `},` +
			`"mentions":{"description":"Write it as JSON text with parse.","type":"string"}},"type":"object"}`, notes: []string{sizeSet, simplified}},
		{op: "form POST /loop", enc: "multipart", body: `{"properties":{"node":{"description":"A node. Write it as JSON text.","type":"string"},"upload":{"description":"The upload.","type":"string","x-straza-file":{"maxBytes":2000,"types":["*/*"]}}},"type":"object"}`, notes: []string{simplified}},
		{op: "form POST /extra", enc: "multipart", body: `{"additionalProperties":false,"properties":{"file":{"type":"string",` + anyBytes + `}},"type":"object"}`, notes: []string{sizeSet, simplified}},
		{op: "form POST /method", why: "Straza refuses it as a tool: the tool addMethod has the body field _method, which some web frameworks read as the request's real method, so the tool would run under another method than the one a person reviewed. Remove it"},

		// The operation offers more than one form of its body.
		{op: "choice POST /same", enc: "multipart", body: `{"properties":{"file":{"type":"string",` + anyBytes + `},"text":{"type":"string"}},"required":["text"],"type":"object"}`, notes: []string{sizeSet}},
		{op: "choice POST /less", enc: "json", body: `{"properties":{"columns":{"items":{"type":"string"},"type":"array"},"name":{"type":"string"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice POST /lossy", enc: "json", body: `{"properties":{"embeds":{"items":{"type":"object"},"type":"array"},"text":{"type":"string"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice POST /no-file", enc: "json", body: `{"properties":{"text":{"type":"string"}},"type":"object"}`},
		{op: "choice POST /metadata", enc: "json", body: `{"properties":{"name":{"type":"string"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice PUT /text-too", enc: "json", body: `{"properties":{"value":{"type":"string"}},"type":"object"}`},
		{op: "choice POST /json-file", enc: "json", body: `{"properties":{"image":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "choice POST /union", enc: "multipart", body: `{"properties":{"file":{"type":"string",` + anyBytes + `}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "choice POST /union-both", why: isUnion},
		{op: "choice POST /form-too", enc: "multipart", body: `{"properties":{"file":{"type":"string",` + anyBytes + `},"text":{"type":"string"}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "choice POST /form-or-csv", enc: "multipart", body: `{"properties":{"file":{"description":"The CSV file (max 10 MB).","type":"string","x-straza-file":{"maxBytes":10000000,"types":["*/*"]}}},"required":["file"],"type":"object"}`, notes: []string{sizeText}},
		{op: "choice POST /needs-file", enc: "json", body: `{"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}`, notes: []string{leftOut}},
		{op: "choice POST /photo", enc: "json", body: `{"properties":{"chat":{"type":"string"},"photo":{"description":"The id or the address of a photo.","type":"string"}},"required":["chat"],"type":"object"}`, notes: []string{leftOut}},
		{op: "choice DELETE /things", enc: "json", body: `{"properties":{"ids":{"type":"string"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice POST /no-schema", body: "null", notes: []string{leftOut}},
		{op: "choice POST /no-schema-optional", enc: "multipart", body: `{"properties":{"file":{"type":"string",` + anyBytes + `}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "choice POST /no-schema-raw", body: "null", notes: []string{leftOut}},
		{op: "choice PUT /form-needs-file", enc: "form", body: `{"properties":{"text":{"type":"string"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice POST /refused-form", enc: "json", body: `{"properties":{"text":{"type":"string"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice PATCH /refused-extra", body: "null", notes: []string{leftOut}},
		{op: "choice POST /kinds", enc: "multipart", body: `{"properties":{"anything":{"description":"Any value.","type":"string"},"count":{"minimum":1,"type":"integer"},"draft":{"type":"boolean"},"file":{"type":"string",` + anyBytes + `},` +
			`"mode":{"enum":["a","b"],"type":"string"},"rate":{"type":["number","null"]},"text":{"description":"The text.","type":"string"}},"required":["text"],"type":"object"}`, notes: []string{sizeSet}},
		{op: "choice POST /lists", enc: "json", body: `{"properties":{"tags":{"items":{"type":"string"},"type":"array"}},"type":"object"}`, notes: []string{leftOut}},
		{op: "choice POST /related", enc: "related", body: `{"properties":{"media":{"type":"string",` + anyBytes + `},"metadata":{"properties":{"name":{"type":"string"}},"required":["name"],"type":"object"}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "choice POST /related-two", why: isRelated},
		{op: "choice POST /related-none", why: isRelated},

		// A text in a JSON body holds the file.
		{op: "json PUT /contents", enc: "json", body: `{"properties":{"content":{"description":"The new file content, using Base64 encoding.","type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}},` +
			`"message":{"type":"string"},"sha":{"description":"The blob SHA of the file.","type":"string"}},"required":["message","content"],"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "json POST /blobs", enc: "json", body: `{"properties":{"content":{"description":"The new content.","type":"string"},"encoding":{"description":"The encoding of content. \"utf-8\" and \"base64\" are supported.","type":"string"}},"type":"object"}`, notes: []string{unsure}},
		{op: "json POST /analyses", enc: "json", body: `{"properties":{"report":{"description":"Required. A Base64 string representing the report file to upload. Compress it first.","type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "json PATCH /icons", enc: "json", body: `{"properties":{"banner":{"type":"string","x-straza-file":{"as":"base64","maxBytes":3000,"types":["image/png"]}},` +
			`"icon":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}},` +
			`"splash":{"title":"Splash","type":"string","x-straza-file":{"as":"base64url","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "json POST /mutate", enc: "json", body: `{"properties":{"operations":{"items":{"properties":{"create":{"properties":{"imageAsset":{"properties":{"data":{"description":"The raw bytes of the image.","type":"string",` +
			`"x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}},"type":"object"}},"type":"object"},"type":"array"}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "json POST /album", enc: "json", body: `{"properties":{"pictures":{"description":"The pictures.","items":{"description":"Each at most 2 MB.","type":"string","x-straza-file":{"as":"base64","maxBytes":2000000,"types":["*/*"]}},"maxItems":5,"type":"array"}},"type":"object"}`, notes: []string{sizeText, guessed}},
		{op: "json POST /commit", enc: "json", body: `{"properties":{"content_md5":{"format":"byte","type":"string"},"encryptionKey":{"format":"byte","type":"string"},"fileDigest":{"format":"byte","type":"string"},` +
			`"initializationVector":{"format":"byte","type":"string"},"keyId":{"format":"byte","type":"string"},"mac":{"format":"base64url","type":"string"}},"type":"object"}`},
		{op: "json POST /stdin", enc: "json", body: `{"properties":{"data":{"description":"Base64-encoded stdin bytes.","format":"byte","type":"string"}},"type":"object"}`, notes: []string{unsure}},
		{op: "json POST /agreement", enc: "json", body: `{"properties":{"data":{"description":"The document. Read-only.","format":"base64url","type":"string"}},"type":"object"}`, notes: []string{unsure}},
		{op: "json POST /speech", enc: "json", body: `{"properties":{"image_url":{"description":"Either the URL of an image or the base64 encoded image data.","format":"uri","type":"string"},` +
			`"response_format":{"description":"The audio format. The answer may hold base64-encoded audio.","enum":["mp3","wav"],"type":"string"}},"type":"object"}`},
		{op: "json POST /data-uri", enc: "json", body: `{"properties":{"image":{"description":"The image as a data URI, such as data:image/png;base64,AAAA.","type":"string","x-straza-file":{"as":"dataUrl","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "json POST /extra", enc: "json", body: `{"additionalProperties":{"properties":{"data":{"format":"byte","type":"string"}},"type":"object"},"type":"object"}`, notes: []string{unsure}},
		{op: "json POST /binary", enc: "json", body: `{"properties":{"file":{"format":"binary","type":"string"}},"type":"object"}`, notes: []string{unsure}},
		{op: "json POST /offers", enc: "json", body: `{"properties":{"attachment":{"description":"The file id (not base64).","type":"string"},"avatar":{"description":"Base64 of the image or a file_id.","format":"byte","type":"string"},` +
			`"banner":{"description":"A data URI or an https URL of the image.","type":"string"},"icon":{"description":"Base64 encoded images are not supported.","type":"string"},"image":{"description":"URL or base64 of the image","type":"string"},` +
			`"logo":{"description":"Base64-encoded PNG or JPEG. A URL is refused.","type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}`, notes: []string{sizeSet, guessed, unsure}},
		{op: "json POST /long-lists", enc: "json", body: `{"properties":{"full":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["image/x0","image/x1","image/x2","image/x3","image/x4","image/x5","image/x6","image/x7","image/x8","image/x9","image/x10","image/x11","image/x12","image/x13","image/x14","image/x15","image/x16","image/x17","image/x18","image/x19","image/x20","image/x21","image/x22","image/x23","image/x24","image/x25","image/x26","image/x27","image/x28","image/x29","image/x30","image/x31"]}},` +
			`"kinds":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["application/*","application/json","image/*","image/heic","text/*"]}}},"type":"object"}`, notes: []string{sizeSet}},
		{op: "json POST /longest-list", enc: "json", body: `{"properties":{"file":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["*/*"]}}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "json POST /media-lists", enc: "json", body: `{"properties":{"broken":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["image/png"]}},"image":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["image/png","image/jpeg"]}},` +
			`"offered":{"description":"A URL or base64.","type":"string"},"table":{"type":"string","x-straza-file":{"as":"base64","maxBytes":100000000,"types":["text/csv","application/json"]}},` +
			`"tiny":{"type":"string","x-straza-file":{"as":"base64","maxBytes":1,"types":["image/png"]}}},"type":"object"}`, notes: []string{sizeSet, unsure}},
		{op: "json POST /shared", enc: "json", body: `{"properties":{"first":{"type":"string","x-straza-file":{"as":"base64","maxBytes":6,"types":["*/*"]}},` +
			`"second":{"description":"The second one.","type":"string","x-straza-file":{"as":"base64","maxBytes":6,"types":["*/*"]}},` +
			`"third":{"type":"string","x-straza-file":{"as":"base64","maxBytes":6,"types":["*/*"]}}},"type":"object"}`, notes: []string{guessed}},
		{op: "json DELETE /by-name/{name}", enc: "json", body: `{"properties":{"content":{"format":"byte","type":"string"}},"type":"object"}`},

		// Swagger 2.
		{op: "swagger2 POST /files.upload", enc: "multipart", body: "{\"properties\":{\"content\":{\"description\":\"File contents via a POST variable.\",\"type\":\"string\"},\"file\":{\"description\":\"File contents via `multipart/form-data`. " +
			"If omitting this parameter, you must submit `content`.\",\"type\":\"string\"," + anyBytes + `},"thread_ts":{"type":"number"}},"type":"object"}`, notes: []string{sizeSet, guessed}},
		{op: "swagger2 POST /files.update", enc: "form", body: `{"properties":{"file":{"description":"Specify a file by its ID.","type":"string"},"ids":{"items":{"type":"string"},"type":"array"}},"type":"object"}`},
		{op: "swagger2 POST /upload", enc: "multipart", body: `{"properties":{"file":{"description":"The file.","type":"string",` + anyBytes + `},"tags":{"type":"string"},"title":{"type":"string"}},"required":["file"],"type":"object"}`, notes: []string{sizeSet, simplified}},
		{op: "swagger2 PUT /raw", enc: "raw", body: raw(`"maxBytes":100000000,"sendAs":"application/octet-stream","types":["*/*"]`), notes: []string{sizeSet}},
		{op: "swagger2 PUT /pictures", enc: "raw", body: raw(`"maxBytes":100000000,"types":["image/png","image/jpeg"]`), notes: []string{sizeSet}},
	}
	docs := map[string]*Document{}
	operations := 0
	for _, name := range []string{"raw", "form", "choice", "json", "swagger2"} {
		docs[name] = readFile(t, "file-"+name+".yaml")
		operations += len(docs[name].Tools) + len(docs[name].LeftOut)
	}
	if operations != len(rows) {
		t.Errorf("the files hold %d operations, and the table has %d rows", operations, len(rows))
	}
	for _, row := range rows {
		t.Run(row.op, func(t *testing.T) {
			t.Parallel()
			name, id, _ := strings.Cut(row.op, " ")
			method, path, _ := strings.Cut(id, " ")
			for _, l := range docs[name].LeftOut {
				if l.Method == method && l.Path == path {
					if l.Reason != row.why {
						t.Errorf("left out: %s, want %q", l.Reason, row.why)
					}
					return
				}
			}
			tl := tool(t, docs[name], method, path)
			if row.why != "" {
				t.Fatalf("it is a tool, want it left out: %s", row.why)
			}
			if got := jsonOf(t, tl.Rest.Body); tl.Rest.Request.Encoding != row.enc || got != row.body {
				t.Errorf("encoding %q, body\n%s\nwant %q\n%s", tl.Rest.Request.Encoding, got, row.enc, row.body)
			}
			if !reflect.DeepEqual(tl.Notes, row.notes) {
				t.Errorf("notes = %v, want %v", tl.Notes, row.notes)
			}
			if why := manager.CheckRestTool("named", tl.Rest); why != "" {
				t.Errorf("the document refuses the tool: %s", why)
			}
			if marked := strings.Contains(row.body, "x-straza-file"); marked != filesend.Marked(tl.Rest.Body) {
				t.Errorf("Marked = %v", !marked)
			}
		})
	}
	// Straza sets the length of a request itself, so the parameter leaves.
	if got := tool(t, docs["raw"], "PUT", "/length").Rest.Params; !reflect.DeepEqual(got, map[string]manager.RestParam{"X-Trace": {In: "header", Type: "string"}}) {
		t.Errorf("params = %+v", got)
	}
}

// TestSizeIn pins which words of a description name the largest file, as
// published descriptions write them, and which only look like it.
func TestSizeIn(t *testing.T) {
	t.Parallel()
	const mb = 1_000_000
	for text, want := range map[string]int64{
		"The 100MB size limit on attachments is enforced on this endpoint.":   100 * mb,
		"The maximum file size is 1MB.":                                       mb,
		"Capped at 500 MiB":                                                   500 << 20,
		"A body of up to 64 MiB is accepted":                                  64 << 20,
		"Markdown content must be 400 KB or less.":                            400_000,
		"The size of the photo you can update to is limited to 4 MB.":         4 * mb,
		"The allowed format is .css format only and not larger than 25 KB.":   25_000,
		"240 x 240 pixels and not more than 10 KB in size.":                   10_000,
		"CSV uploads are limited to 10 MB":                                    10 * mb,
		"The CSV file to upload (max 10 MB).":                                 10 * mb,
		"image data, maximum payload size is 256 KB.":                         256_000,
		"has a maximum size limit of 100KB.":                                  100_000,
		"Base64-encoded document (max 1 MiB).":                                1 << 20,
		"Maximum of 10 files of 5 MB each.":                                   5 * mb,
		"Files must not exceed 1.5 GB.":                                       1_500_000_000,
		"Up to 1,024 kilobytes.":                                              1_024_000,
		"Maximum size: 20 megabytes":                                          20 * mb,
		"At most 0 MB.":                                                       0,
		"For file sizes over 50MB we recommend the chunked upload.":           0,
		"PNG or JPEG not smaller than 300 KB and not larger than 1920 × 1080": 0,
		"Holds at most 5 entries.":                                            0,
		"Uses 5 MB of memory.":                                                0,
		"":                                                                    0,
	} {
		if got := sizeIn(text); got != want {
			t.Errorf("sizeIn(%q) = %d, want %d", text, got, want)
		}
	}
	if got := sizeIn("nothing here", "at most 3 MB", "at most 5 MB"); got != 3*mb {
		t.Errorf("the first text that names a size gives %d", got)
	}
}

// TestMarksCharged pins that what the marks add counts against the budget
// and the work of the file, so a small file whose fields all name one text
// neither answers more than eight times its size nor holds much memory.
func TestMarksCharged(t *testing.T) {
	file := func(kind, text string, fields, paths int) string {
		var p, s strings.Builder
		for i := range fields {
			fmt.Fprintf(&s, `"f%d":{"$ref":"#/x-text"},`, i)
		}
		for i := range paths {
			fmt.Fprintf(&p, `"/p%d":{"$ref":"#/x-item"},`, i)
		}
		return `{"openapi":"3.0.3","info":{"title":"M","version":"1"},"servers":[{"url":"https://a.example"}],"x-text":` + text +
			`,"x-item":{"post":{"summary":"x","requestBody":{"content":{"` + kind + `":{"schema":{"type":"object","properties":{` + strings.TrimSuffix(s.String(), ",") + `}}}}}}},` +
			`"paths":{` + strings.TrimSuffix(p.String(), ",") + `}}`
	}
	long := `{"type":"string","format":"byte","description":"` + strings.Repeat("data 64 max ", 85) + `"}`
	var many strings.Builder
	for i := range 5_000 {
		fmt.Fprintf(&many, "a/b%d,", i)
	}
	types := `{"type":"string","format":"byte","contentMediaType":"` + many.String() + `"}`
	offers := `{"type":"string","description":"` + strings.Repeat("URL or base64x ", 4_000) + `"}`
	// The race detector makes the text functions allocate up to eight times as
	// much, so a race build gets a wider limit.
	limit := 200
	if raceEnabled {
		limit = 600
	}
	for name, raw := range map[string]string{
		"a list of types, JSON":         file("application/json", types, 5_000, 1),
		"a list of types, in a form":    file("multipart/form-data", types, 5_000, 1),
		"a sentence of offers, JSON":    file("application/json", offers, 20_000, 1),
		"a text of a JSON body":         file("application/json", `{"type":"string","format":"byte"}`, 5_000, 1),
		"a text of many JSON bodies":    file("application/json", `{"type":"string","format":"byte"}`, 500, 1_000),
		"a file of many forms":          file("multipart/form-data", `{"type":"string","format":"binary"}`, 500, 1_000),
		"a long description, JSON":      file("application/json", long, 20_000, 1),
		"a long description, in a form": file("multipart/form-data", long, 20_000, 1),
	} {
		var d *Document
		alloc := allocated(func() { d = readOK(t, raw) })
		if n := len(jsonOf(t, d)); n > 8*len(raw) || !d.Incomplete {
			t.Errorf("%s: a file of %d bytes answers %d bytes in JSON, incomplete %v", name, len(raw), n, d.Incomplete)
		}
		if alloc > uint64(limit*len(raw)) {
			t.Errorf("%s: a file of %d bytes allocated %d MB (%dx its size), over the limit of %dx", name, len(raw), alloc>>20, alloc/uint64(len(raw)), limit)
		}
	}
}

// TestTextToo pins which first sentences of a field that speaks of base64
// offer another way to write it or say no to base64, so that the import does
// not guess a file there, and which only describe the file.
func TestTextToo(t *testing.T) {
	t.Parallel()
	for sentence, want := range map[string]bool{
		"URL or base64 of the image":                                  true,
		"The file id (not base64)":                                    true,
		"Either the URL of an image or the base64 encoded image data": true,
		"Base64 encoded image or a publicly accessible URL":           true,
		"Base64/URL of the image":                                     true,
		"The image as a URL / base64":                                 true,
		"A file_id, a URL, or a base64 string":                        true,
		"The image as an https URL or a data URI":                     true,
		"The path of the file or its base64 content":                  true,
		"The file as plain text or base64":                            true,
		"The file as base64 or UTF-8":                                 true,
		"The content, which must not be base64 encoded":               true,
		"The file, don't base64-encode it":                            true,
		"The raw bytes instead of base64":                             true,
		"Base64 encoding is not supported for this file":              true,
		"The new file content, using Base64 encoding":                 false,
		"Base64-encoded PNG or JPEG image":                            false,
		"A base64 data URL of the image":                              false,
		"The image as base64 or a data URI":                           false,
		"The image, no larger than 5 MB, base64 encoded":              false,
		"A Base64 string representing the SARIF file to upload":       false,
		"The base64 encoded file, not larger than 1 MB":               false,
		"The base64 content of the video":                             false,
		"The image as a data URI, such as data:image/png;base64,AAAA": false,
		"": false,
	} {
		if got := textToo(sentence); got != want {
			t.Errorf("textToo(%q) = %v", sentence, got)
		}
	}
}
