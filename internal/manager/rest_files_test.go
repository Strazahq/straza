package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/filesend"
)

// sentFile answers the file object of the content under the id fi.
func sentFile(i int, name, mimeType, content string) filesend.File {
	sum := sha256.Sum256([]byte(content))
	return filesend.File{ID: fmt.Sprintf("f%d", i), Name: name, MimeType: mimeType, Size: int64(len(content)),
		Digest: filesend.Digest{Algorithm: "sha-256", Value: base64.RawURLEncoding.EncodeToString(sum[:])}}
}

// fileArgs answers arguments whose %f1, %f2 and so on are the file objects.
func fileArgs(t *testing.T, args string, files []filesend.File) json.RawMessage {
	t.Helper()
	for i := len(files); i > 0; i-- {
		raw, err := json.Marshal(files[i-1])
		if err != nil {
			t.Fatal(err)
		}
		args = strings.ReplaceAll(args, fmt.Sprintf("%%f%d", i), string(raw))
	}
	return json.RawMessage(args)
}

// onePlan compiles the document of one tool and answers its plan.
func onePlan(t *testing.T, tool string) *restPlan {
	t.Helper()
	m, err := Parse([]byte(restTools(tool)))
	if err != nil {
		t.Fatal(err)
	}
	plans, err := compileRest("api", m.Straza.Runtime.Rest)
	if err != nil {
		t.Fatal(err)
	}
	return plans.byName[m.Straza.Runtime.Rest.Tools[0].Name]
}

// fileTool answers the tool up that sends POST with the encoding enc and
// the body body.
func fileTool(enc, body string) string {
	return "{name: up, access: write, description: d, request: {method: POST, path: /up, encoding: " + enc + "}, body: " + body + "}"
}

// builtBody reads the body a request with files makes over the contents.
func builtBody(t *testing.T, req *restRequest, contents []string) string {
	t.Helper()
	next := 0
	raw, err := io.ReadAll(req.reader(func(i int) (io.Reader, error) {
		if i != next {
			t.Errorf("the file %d was opened when %d was due", i, next)
		}
		next++
		return strings.NewReader(contents[i]), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if next != len(contents) {
		t.Errorf("%d files were opened, want %d", next, len(contents))
	}
	if int64(len(raw)) != req.length() {
		t.Errorf("the body holds %d bytes, and its length says %d", len(raw), req.length())
	}
	return string(raw)
}

// TestRestFileBodies pins the body of a call with files in each encoding,
// and that its length is known before a byte of a file is read, for files of
// every remainder that base64 pads.
func TestRestFileBodies(t *testing.T) {
	const mark = "x-straza-file: {types: ['*/*'], maxBytes: 5368709120"
	file := "{type: string, " + mark + "}}"
	std, raw64 := base64.StdEncoding, base64.RawURLEncoding
	contents := []string{"", "a", "ab", "abc", "\xff\xfe\xfd?>", strings.Repeat("0123456789", 7001)}
	for _, tc := range []struct {
		name, tool, args, ctype string
		want                    func(a, b string) string
	}{
		{"json", fileTool("json", "{type: object, properties: {file: "+file+", b: {type: array, items: {type: object, properties: {f: "+file+", n: {type: number}}}}}}"),
			`{"body":{"file":%f2,"b":[{"n":1.50,"f":%f1}],"<x>":"&"}}`, "application/json",
			func(a, b string) string {
				return `{"<x>":"&","b":[{"f":"` + std.EncodeToString([]byte(a)) + `","n":1.50}],"file":"` + std.EncodeToString([]byte(b)) + `"}`
			}},
		{"json as base64url and as a data address", fileTool("json", "{type: object, properties: {a: {type: string, "+mark+", as: base64url}}, b: {type: string, "+mark+", as: dataUrl, sendAs: image/HEIC}}}}"),
			`{"body":{"a":%f1,"b":%f2}}`, "application/json",
			func(a, b string) string {
				return `{"a":"` + raw64.EncodeToString([]byte(a)) + `","b":"data:image/HEIC;base64,` + std.EncodeToString([]byte(b)) + `"}`
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := onePlan(t, tc.tool)
			for i, a := range contents {
				b := contents[len(contents)-1-i]
				files := []filesend.File{sentFile(1, "a.bin", "application/zip", a), sentFile(2, "b.bin", "text/plain", b)}
				req, err := plan.build("https://api.example.com", nil, fileArgs(t, tc.args, files), files, "")
				if err != nil {
					t.Fatal(err)
				}
				if got, want := builtBody(t, req, []string{a, b}), tc.want(a, b); got != want {
					t.Errorf("the body is\n%.300q\nwant\n%.300q", got, want)
				}
				if got := req.Header.Get("Content-Type"); got != tc.ctype || req.Body != nil {
					t.Errorf("the Content-Type is %q and the body in memory %q", got, req.Body)
				}
			}
		})
	}
	t.Run("raw", func(t *testing.T) {
		for _, send := range []string{"", "application/octet-stream"} {
			tool := strings.Replace(fileTool("raw", file), "maxBytes", "sendAs: '"+send+"', maxBytes", 1)
			want := send
			if send == "" {
				tool, want = fileTool("raw", file), "application/zip"
			}
			for _, a := range contents {
				files := []filesend.File{sentFile(1, "a.zip", "application/zip", a)}
				req, err := onePlan(t, tool).build("https://api.example.com", nil, fileArgs(t, `{"body":%f1}`, files), files, "")
				if err != nil {
					t.Fatal(err)
				}
				if got := builtBody(t, req, []string{a}); got != a || req.Header.Get("Content-Type") != want {
					t.Errorf("the body is %.60q with the type %q, want %.60q and %q", got, req.Header.Get("Content-Type"), a, want)
				}
			}
		}
	})
}

// readParts reads body as the multipart type ctype and answers each part's
// headers and text.
func readParts(t *testing.T, ctype, body string) (string, map[string]string, []textproto.MIMEHeader, []string) {
	t.Helper()
	kind, params, err := mime.ParseMediaType(ctype)
	if err != nil {
		t.Fatal(err)
	}
	var headers []textproto.MIMEHeader
	var texts []string
	for r := multipart.NewReader(strings.NewReader(body), params["boundary"]); ; {
		p, err := r.NextRawPart()
		if err == io.EOF {
			return kind, params, headers, texts
		}
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(p)
		if err != nil {
			t.Fatal(err)
		}
		headers, texts = append(headers, p.Header), append(texts, string(text))
	}
}

// TestRestMultipartFiles pins multipart/form-data: a field for each
// property in the order of the names, the file with its name and its type,
// a null left out, and no character of a name that could end a header.
func TestRestMultipartFiles(t *testing.T) {
	plan := onePlan(t, fileTool("multipart", "{type: object, properties: {comment: {type: string}, n: {type: [integer, 'null']}, on: {type: boolean}, file: {type: string, x-straza-file: {types: [image/*], maxBytes: 100, sendAs: image/X}}}}"))
	files := []filesend.File{sentFile(1, "a b;é.png", "image/png", "PNG\r\n--")}
	args := fileArgs(t, `{"body":{"comment":"two\r\nlines","n":null,"on":true,"file":%f1,"q\"\r\nX: y\\":1.50}}`, files)
	req, err := plan.build("https://api.example.com", nil, args, files, "")
	if err != nil {
		t.Fatal(err)
	}
	kind, _, headers, texts := readParts(t, req.Header.Get("Content-Type"), builtBody(t, req, []string{"PNG\r\n--"}))
	field := func(name string) textproto.MIMEHeader {
		return textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + name + `"`}}
	}
	wantHeaders := []textproto.MIMEHeader{field("comment"),
		{"Content-Disposition": {`form-data; name="file"; filename="a b;é.png"`}, "Content-Type": {"image/X"}},
		field("on"), field("q%22%0D%0AX: y%5C")}
	if kind != "multipart/form-data" || !reflect.DeepEqual(headers, wantHeaders) || !reflect.DeepEqual(texts, []string{"two\r\nlines", "PNG\r\n--", "true", "1.50"}) {
		t.Errorf("the body is %s with\n%q\n%q\nwant the headers\n%q", kind, headers, texts, wantHeaders)
	}

	// Without a file the call is an ordinary one, held in memory.
	req, err = plan.request("https://api.example.com", nil, json.RawMessage(`{"body":{"comment":"c"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.Pieces != nil {
		t.Error("a call without a file has pieces")
	}
	if _, _, headers, texts := readParts(t, req.Header.Get("Content-Type"), string(req.Body)); !reflect.DeepEqual(headers, []textproto.MIMEHeader{field("comment")}) || texts[0] != "c" {
		t.Errorf("the body without a file holds %q %q", headers, texts)
	}
}

// TestRestRelatedFile pins multipart/related: the object first as JSON, and
// {} for an object the call leaves out, then the file with its type.
func TestRestRelatedFile(t *testing.T) {
	plan := onePlan(t, fileTool("related", "{type: object, properties: {z: {type: object}, a: {type: string, x-straza-file: {types: ['*/*'], maxBytes: 100}}}}"))
	files := []filesend.File{sentFile(1, "a.txt", "text/plain", "hello")}
	for args, object := range map[string]string{`{"body":{"a":%f1,"z":{"n":1.0,"<":"&"}}}`: `{"<":"&","n":1.0}`, `{"body":{"a":%f1}}`: `{}`} {
		req, err := plan.build("https://api.example.com", nil, fileArgs(t, args, files), files, "")
		if err != nil {
			t.Fatal(err)
		}
		kind, params, headers, texts := readParts(t, req.Header.Get("Content-Type"), builtBody(t, req, []string{"hello"}))
		if want := []textproto.MIMEHeader{{"Content-Type": {"application/json"}}, {"Content-Type": {"text/plain"}}}; kind != "multipart/related" || params["type"] != "application/json" ||
			!reflect.DeepEqual(headers, want) || !reflect.DeepEqual(texts, []string{object, "hello"}) {
			t.Errorf("the body is %s %v with %q %q", kind, params, headers, texts)
		}
	}
}

// TestRestFileRefusals pins that the arguments of a call with files meet the
// same checks as any other call, before a file is read, and that a marked
// string holds nothing but a file that came with the call.
func TestRestFileRefusals(t *testing.T) {
	const lead, tail = "Straza did not send the call, because ", ". Correct the arguments and call the tool again."
	file := "{type: string, x-straza-file: {types: ['*/*'], maxBytes: 100}}"
	form := fileTool("multipart", "{type: object, properties: {f: "+file+", n: {type: integer}}}")
	twice := fileTool("json", "{type: array, uniqueItems: true, items: "+file+"}")
	f1, f2 := sentFile(1, "a.txt", "text/plain", "hello"), sentFile(2, "a.txt", "text/plain", "hello")
	other := sentFile(2, "b.txt", "text/plain", "hello")
	for _, tc := range []struct {
		name, tool, args string
		files            []filesend.File
		want             string // the refusal between lead and tail, or the whole text of another error
	}{
		{"a wrong field beside the file", form, `{"body":{"f":%f1,"n":"x"}}`, []filesend.File{f1}, lead + "body.n does not fit the tool's body: it must be a whole number" + tail},
		{"an object in a form", form, `{"body":{"f":%f1,"m":{"a":1}}}`, []filesend.File{f1}, lead + "body.m does not fit the tool's body: it must be a string, a number or true or false" + tail},
		{"a method in a form", form, `{"body":{"f":%f1,"[method":"DELETE"}}`, []filesend.File{f1}, lead + "body does not fit the tool's body: the property [method is not allowed" + tail},
		{"a method in a related body", fileTool("related", "{type: object, properties: {a: "+file+", z: {type: object}}}"), `{"body":{"a":%f1,"_method":"DELETE"}}`, []filesend.File{f1},
			lead + "body does not fit the tool's body: the property _method is not allowed" + tail},
		{"a raw tool without its file", fileTool("raw", file), `{}`, nil, lead + "the argument body is required" + tail},
		{"a related tool without its file", fileTool("related", "{type: object, properties: {a: "+file+", z: {type: object}}}"), `{"body":{"z":{}}}`, nil,
			lead + "body does not fit the tool's body: the property a is required" + tail},
		{"the same file twice in a list of different entries", twice, `{"body":[%f1,%f2]}`, []filesend.File{f1, f2}, lead + "body does not fit the tool's body: two of its entries are equal" + tail},
		{"two files in that list", twice, `{"body":[%f1,%f2]}`, []filesend.File{f1, other}, ""},
		{"a path in place of the file", fileTool("raw", file), `{"body":"/etc/passwd"}`, nil, "a file of the call did not come with it, so Straza did not send the call"},
		{"a file object with no file", fileTool("raw", file), `{"body":%f1}`, nil, "a file of the call did not come with it, so Straza did not send the call"},
		{"a file more than the call names", fileTool("raw", file), `{"body":%f1}`, []filesend.File{f1, f2}, "a file of the call did not come with it, so Straza did not send the call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := tc.files
			if objects == nil {
				objects = []filesend.File{f1}
			}
			_, err := onePlan(t, tc.tool).build("https://api.example.com", nil, fileArgs(t, tc.args, objects), tc.files, "")
			if got := fmt.Sprint(err); err == nil && tc.want != "" || err != nil && got != tc.want {
				t.Errorf("the call answered\n%v\nwant\n%s", err, tc.want)
			}
		})
	}
}

// TestRestFileBodyFails pins that a body whose file fails, or cannot be
// opened, answers that error and never an end, in each spelling.
func TestRestFileBodyFails(t *testing.T) {
	fault := errors.New("the file broke")
	for _, enc := range []string{"raw", "json"} {
		body := "{type: string, x-straza-file: {types: ['*/*'], maxBytes: 100000}}"
		args := `{"body":%f1}`
		if enc == "json" {
			body, args = "{type: object, properties: {f: "+body+"}}", `{"body":{"f":%f1}}`
		}
		files := []filesend.File{sentFile(1, "a.txt", "text/plain", strings.Repeat("x", 50000))}
		req, err := onePlan(t, fileTool(enc, body)).build("https://api.example.com", nil, fileArgs(t, args, files), files, "")
		if err != nil {
			t.Fatal(err)
		}
		for name, open := range map[string]func(int) (io.Reader, error){
			"opening": func(int) (io.Reader, error) { return nil, fault },
			"reading": func(int) (io.Reader, error) {
				return io.MultiReader(strings.NewReader(strings.Repeat("x", 40000)), &brokenReader{fault}), nil
			},
			"its end": func(int) (io.Reader, error) {
				return io.MultiReader(strings.NewReader(strings.Repeat("x", 50000)), &brokenReader{fault}), nil
			},
		} {
			var out bytes.Buffer
			n, err := io.Copy(&out, req.reader(open))
			if !errors.Is(err, fault) || n > req.length() {
				t.Errorf("%s: %s: the body gave %d of %d bytes and %v", enc, name, n, req.length(), err)
			}
		}
	}
}

// brokenReader fails every read with err.
type brokenReader struct{ err error }

func (b *brokenReader) Read([]byte) (int, error) { return 0, b.err }
