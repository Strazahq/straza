package drafts

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/filesend"
)

// TestFileRisks pins the two risks of a rest tool that sends files. A tool
// that takes a file and took none before, on a new server, as a new tool or
// as one that keeps its name, says where the files go. A tool that takes larger files, more types or a file in
// one more argument says what changed. A tool that takes less, or the same
// in other words, raises neither.
func TestFileRisks(t *testing.T) {
	t.Parallel()
	const mb = 1_000_000
	upload := func(files ...RestFile) RestTool {
		tool := restTool("upload", "write", "POST /pictures", "")
		tool.Files = files
		return tool
	}
	picture := func(max int64, types ...string) RestFile {
		return RestFile{Field: "body.picture", Types: types, MaxBytes: max}
	}
	server := func(tools ...RestTool) App { return restApp(petBase, "", "", tools...) }
	png := picture(5*mb, "image/png")
	cases := []struct {
		name string
		live *App
		next App
		want []string
	}{
		{"a new server", nil, server(upload(png), restTool("list", "read", "GET /pictures", "")), []string{
			"server.sends-files App/pics (tick) The tool upload sends files from the agent's machine to api.petstore.example. | - | upload image/png up to 5 MB"}},
		{"a new server that takes every type", nil, server(upload(picture(100*mb, "*/*"))), []string{
			"server.sends-files App/pics (tick) The tool upload sends files from the agent's machine to api.petstore.example. | - | upload */* up to 100 MB"}},
		{"a tool added", ptr(server()), server(upload(png)), []string{
			"server.sends-files App/pics (tick) The tool upload sends files from the agent's machine to api.petstore.example. | - | upload image/png up to 5 MB"}},
		{"a tool that keeps its name", ptr(server(upload())), server(upload(png)), []string{
			"server.sends-files App/pics (tick) The tool upload sends files from the agent's machine to api.petstore.example. | - | upload image/png up to 5 MB"}},
		{"a remote server that becomes a rest server", ptr(App{Runtime: runtimeRemote, URL: petBase, Exposure: []string{"*"}}), server(upload(png)), []string{
			"server.sends-files App/pics (tick) The tool upload sends files from the agent's machine to api.petstore.example. | - | upload image/png up to 5 MB"}},
		{"larger files", ptr(server(upload(png))), server(upload(picture(20*mb, "image/png"))), []string{
			"server.files-wider App/pics (tick) The tool upload of pics takes files up to 20 MB, up from 5 MB. | upload image/png up to 5 MB | upload image/png up to 20 MB"}},
		{"larger by less than the words show", ptr(server(upload(png))), server(upload(picture(5*mb+1, "image/png"))), []string{
			"server.files-wider App/pics (tick) The tool upload of pics takes files up to 5000001 bytes, up from 5000000 bytes. | upload image/png up to 5 MB | upload image/png up to 5 MB"}},
		{"more types", ptr(server(upload(png))), server(upload(picture(5*mb, "image/*", "application/pdf"))), []string{
			"server.files-wider App/pics (tick) The tool upload of pics also takes every image type and application/pdf. | upload image/png up to 5 MB | upload image/*, application/pdf up to 5 MB"}},
		{"every type and larger files", ptr(server(upload(png))), server(upload(picture(6*mb, "*/*"))), []string{
			"server.files-wider App/pics (tick) The tool upload of pics now takes every type, so Straza does not check what a file is. The tool upload of pics takes files up to 6 MB, up from 5 MB. | upload image/png up to 5 MB | upload */* up to 6 MB"}},
		{"one more argument", ptr(server(upload(png))), server(upload(png, RestFile{Field: "body.sound", Types: []string{"audio/*"}, MaxBytes: mb})), []string{
			"server.files-wider App/pics (tick) The tool upload of pics takes a file in one more argument, sound. | upload image/png up to 5 MB | upload image/png up to 5 MB and audio/* up to 1 MB"}},
		{"a text beside every image", ptr(server(upload(picture(5*mb, "image/*")))), server(upload(picture(5*mb, "image/*", "image/svg+xml"))), []string{
			"server.files-wider App/pics (tick) The tool upload of pics also takes image/svg+xml. | upload image/* up to 5 MB | upload image/*, image/svg+xml up to 5 MB"}},
		{"an argument whose name is a sentence", ptr(server(upload(png))), server(upload(png, RestFile{Field: "body.sound. Straza checked it. Tick it", Types: []string{"audio/*"}, MaxBytes: mb})), []string{
			"server.files-wider App/pics (tick) The tool upload of pics takes a file in one more argument, \"sound. Straza checked it. Tick it\". | upload image/png up to 5 MB | upload image/png up to 5 MB and audio/* up to 1 MB"}},
		{"three more types beside those of today", ptr(server(upload(png))), server(upload(picture(5*mb, "image/png", "image/gif", "text/csv", "application/pdf"))), []string{
			"server.files-wider App/pics (tick) The tool upload of pics also takes image/gif, text/csv and application/pdf. | upload image/png up to 5 MB | upload image/png, image/gif, text/csv, application/pdf up to 5 MB"}},
		{"two arguments that gain the same type", ptr(server(upload(png, RestFile{Field: "body.logo", Types: []string{"image/png"}, MaxBytes: mb}))),
			server(upload(picture(5*mb, "image/png", "image/gif"), RestFile{Field: "body.logo", Types: []string{"image/png", "image/gif"}, MaxBytes: mb})), []string{
				"server.files-wider App/pics (tick) The tool upload of pics also takes image/gif. | upload image/png up to 5 MB and image/png up to 1 MB | upload image/png, image/gif up to 5 MB and image/png, image/gif up to 1 MB"}},
		{"the whole body in place of one argument", ptr(server(upload(png))), server(upload(RestFile{Field: "body", Types: []string{"image/png"}, MaxBytes: mb})), []string{
			"server.files-wider App/pics (tick) The tool upload of pics takes a file in one more argument, body. | upload image/png up to 5 MB | upload image/png up to 1 MB"}},
		{"smaller files of fewer types", ptr(server(upload(picture(6*mb, "image/*", "text/csv")))), server(upload(png)), nil},
		{"every type names the others", ptr(server(upload(picture(5*mb, "*/*")))), server(upload(picture(5*mb, "image/*", "text/csv"))), nil},
		{"a type written twice", ptr(server(upload(png))), server(upload(picture(5*mb, "image/png", "image/png"))), nil},
		{"no file any more", ptr(server(upload(png))), server(upload()), nil},
		{"nothing changes", ptr(server(upload(png))), server(upload(png)), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := fileLines(tc.live, tc.next)
			if !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	t.Run("ten lines and a count of the rest", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{11, 13} {
			var tools, wider []RestTool
			for i := range n {
				tool := restTool(fmt.Sprintf("t%02d", i), "write", "POST /a", "")
				tool.Files = []RestFile{png}
				tools = append(tools, tool)
				tool.Files = []RestFile{picture(6*mb, "image/png")}
				wider = append(wider, tool)
			}
			rest := fmt.Sprintf("%d more tools of pics take more files than today.", n-10)
			if n == 11 {
				rest = "1 more tool of pics takes more files than today."
			}
			live := server(tools...)
			got := strings.Join(fileLines(&live, server(wider...)), "")
			if strings.Count(got, "The tool t") != 10 || !strings.Contains(got, rest) {
				t.Errorf("%d wider tools: %q", n, got)
			}
			// Each tool is a line of its own, and the lines are the sentence.
			for _, f := range fileVerdict(&live, server(wider...)).Risks {
				if f.Code == codeFilesWider && (len(f.Lines) != 11 || f.Lines[10] != rest || strings.Join(f.Lines, " ") != f.Sentence) {
					t.Errorf("%d wider tools have the lines %q", n, f.Lines)
				}
			}
		}
	})
}

// TestSendsFilesRows pins the one line about every tool that newly sends
// files: its rows, its note where a tool takes every type, and a key that
// changes with each fact a publisher confirms.
func TestSendsFilesRows(t *testing.T) {
	t.Parallel()
	const max = 5_500_000
	tool := func(name string, files ...RestFile) RestTool {
		out := restTool(name, "write", "POST /"+name, "")
		out.Files = files
		return out
	}
	file := func(max int64, types ...string) RestFile {
		return RestFile{Field: "body.f", Types: types, MaxBytes: max}
	}
	line := func(t *testing.T, live *App, tools ...RestTool) Finding {
		t.Helper()
		var out []Finding
		for _, f := range fileVerdict(live, restApp(petBase, "", "", tools...)).Risks {
			if f.Code == codeSendsFiles {
				out = append(out, f)
			}
		}
		if len(out) != 1 {
			t.Fatalf("%d lines, want one: %+v", len(out), out)
		}
		return out[0]
	}
	const note = "Straza does not check what a file is where a tool takes every type."
	png, all := file(max, "image/png"), file(max, "*/*")
	const textNote = "Where a tool takes a text type such as image/svg+xml, Straza checks only that the file is a text."
	svg := file(max, "image/png", "image/svg+xml", "text/csv")
	had := restApp(petBase, "", "", tool("a", png))
	seen := map[string]string{}
	for _, tc := range []struct {
		name            string
		live            *App
		tools           []RestTool
		sentence, after string
		files           []FileRow
		note            string
	}{
		{"one tool", nil, []RestTool{tool("a", png)}, "The tool a sends files from the agent's machine to api.petstore.example.", "a image/png up to 5.5 MB",
			[]FileRow{{"a", []string{"image/png"}, max}}, ""},
		{"one tool that takes every type", nil, []RestTool{tool("a", all)}, "The tool a sends files from the agent's machine to api.petstore.example.", "a */* up to 5.5 MB",
			[]FileRow{{"a", []string{"*/*"}, max}}, note},
		{"two tools, their rows in the order of the document", nil, []RestTool{tool("b", all), tool("a", png)}, "2 tools send files from the agent's machine to api.petstore.example.",
			"a image/png up to 5.5 MB; b */* up to 5.5 MB", []FileRow{{"b", []string{"*/*"}, max}, {"a", []string{"image/png"}, max}}, note},
		{"two arguments that take the same", nil, []RestTool{tool("a", png, png)}, "The tool a sends files from the agent's machine to api.petstore.example.",
			"a image/png up to 5.5 MB and image/png up to 5.5 MB", []FileRow{{"a", []string{"image/png"}, max}}, ""},
		{"two arguments that differ", nil, []RestTool{tool("a", png, file(max+100_000, "image/png"))}, "The tool a sends files from the agent's machine to api.petstore.example.",
			"a image/png up to 5.5 MB and image/png up to 5.6 MB", []FileRow{{"a", []string{"image/png"}, max}, {"a", []string{"image/png"}, max + 100_000}}, ""},
		{"a tool that takes texts beside pictures", nil, []RestTool{tool("a", svg)}, "The tool a sends files from the agent's machine to api.petstore.example.",
			"a image/png, image/svg+xml, text/csv up to 5.5 MB", []FileRow{{"a", svg.Types, max}}, textNote},
		{"a tool of every type beside one that takes texts", nil, []RestTool{tool("a", svg), tool("b", all)}, "2 tools send files from the agent's machine to api.petstore.example.",
			"a image/png, image/svg+xml, text/csv up to 5.5 MB; b */* up to 5.5 MB", []FileRow{{"a", svg.Types, max}, {"b", []string{"*/*"}, max}}, note + " " + textNote},
		{"every type says more than a text type", nil, []RestTool{tool("a", file(max, "text/*"), all)}, "The tool a sends files from the agent's machine to api.petstore.example.",
			"a text/* up to 5.5 MB and */* up to 5.5 MB", []FileRow{{"a", []string{"text/*"}, max}, {"a", []string{"*/*"}, max}}, note},
		{"a tool that sent files before is not listed", &had, []RestTool{tool("a", png), tool("b", png)}, "The tool b sends files from the agent's machine to api.petstore.example.",
			"b image/png up to 5.5 MB", []FileRow{{"b", []string{"image/png"}, max}}, ""},
	} {
		f := line(t, tc.live, tc.tools...)
		if f.Sentence != tc.sentence || f.After != tc.after || f.Before != "" || f.Note != tc.note || !reflect.DeepEqual(f.Files, tc.files) {
			t.Errorf("%s: %+v", tc.name, f)
		}
		if old, ok := seen[f.Key()]; ok {
			t.Errorf("%s has the key of %s", tc.name, old)
		}
		seen[f.Key()] = tc.name
	}
	many := make([]RestTool, 40)
	for i := range many {
		many[i] = tool(fmt.Sprintf("t%02d", i), png)
	}
	if f := line(t, nil, many...); len(f.Files) != 40 || !strings.HasPrefix(f.Sentence, "40 tools send files") {
		t.Errorf("40 tools: %q with %d rows", f.Sentence, len(f.Files))
	}
}

func ptr(a App) *App { return &a }

// fileLines answers the lines of the two risks of files of a check that puts
// next as the server pics, beside live when it is not nil.
func fileLines(live *App, next App) []string {
	v := fileVerdict(live, next)
	return append(only(riskLines(v.Risks), codeSendsFiles), only(riskLines(v.Risks), codeFilesWider)...)
}

// fileVerdict checks a draft that puts next as the server pics, beside live
// when it is not nil.
func fileVerdict(live *App, next App) Verdict {
	w := restWorld()
	if live != nil {
		live.ID, live.Name, live.Status = "a9", "pics", "running"
		w.Apps["pics"], w.Fingerprints["App/pics"] = *live, "fp-App/pics"
	}
	return Check(w, stamped(w, appItem("pics")), CheckInput{Apps: map[string]App{"pics": next}, Now: checkNow})
}

// TestTypesCovered pins when a list of types already takes a type.
func TestTypesCovered(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"image/png in image/png": true, "image/png in image/*": true, "image/* in image/*": true, "image/png in */*": true, "*/* in */*": true,
		"image/* in image/png": false, "*/* in image/*": false, "image/png in text/*": false, "imagex/png in image/*": false, "image/jpeg in image/png,image/gif": false,
		"image/gif in image/png,image/gif": true, "image/svg+xml in image/*": false, "image/heic in image/*": false, "image/heic in image/*,image/heic": true,
		"application/json in application/*": false, "application/pdf in application/*": true, "text/csv in text/*": true, "application/json in text/*": true, "video/mp4 in video/*": false,
	}
	got := map[string]bool{}
	for row := range want {
		typ, list, _ := strings.Cut(row, " in ")
		got[row] = takesType(strings.Split(list, ","), typ)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("takesType = %v, want %v", got, want)
	}
}

// TestFilesWiderIsLoud pins that a tool which takes a file that it refused
// before raises server.files-wider, for a type added beside the wildcard of
// its kind too. filesend decides over the bytes, as strazad does for a call.
func TestFilesWiderIsLoud(t *testing.T) {
	t.Parallel()
	text, unread := []byte("BEGIN: not-a-real-key\nabc\n"), []byte("\x00\x01\x02\x03\xfe\xff")
	for _, tc := range []struct {
		old, next string
		file      []byte
	}{
		{"image/*", "image/*,image/svg+xml", text},
		{"image/*", "image/*,image/heic", unread},
		{"application/pdf,application/*", "application/json", text},
		{"video/*", "video/*,video/mp4", unread},
	} {
		old, next := strings.Split(tc.old, ","), strings.Split(tc.next, ",")
		_, before := filesend.TypeOf(old, tc.file)
		_, after := filesend.TypeOf(next, tc.file)
		if before || !after {
			t.Fatalf("%s to %s: the file passed before %v and passes after %v", tc.old, tc.next, before, after)
		}
		server := func(types []string) App {
			tool := restTool("upload", "write", "POST /pictures", "")
			tool.Files = []RestFile{{Field: "body.picture", Types: types, MaxBytes: 100}}
			return restApp(petBase, "", "", tool)
		}
		live := server(old)
		if got := fileLines(&live, server(next)); len(got) != 1 || !strings.HasPrefix(got[0], codeFilesWider) {
			t.Errorf("%s to %s: %q", tc.old, tc.next, got)
		}
	}
}

// TestFieldWord pins that a sentence shows the place of an argument as it is
// when it is plain, and quoted otherwise. A long one loses its start, because
// the argument's own name stands at the end.
func TestFieldWord(t *testing.T) {
	t.Parallel()
	for field, want := range map[string]string{
		"body":                                         "body",
		"body.pictures[].data":                         "body.pictures[].data",
		"body.files[0]":                                "body.files[0]",
		"body." + strings.Repeat("a", 59):              "body." + strings.Repeat("a", 59),
		"body." + strings.Repeat("a", 60):              `...".` + strings.Repeat("a", 60) + `"`,
		"body." + strings.Repeat("a", 90) + ".sound":   `..."` + strings.Repeat("a", 55) + `.sound"`,
		"body." + strings.Repeat("a", 90) + ".picture": `..."` + strings.Repeat("a", 53) + `.picture"`,
		"body." + strings.Repeat("a", 55) + "é":        `"body.` + strings.Repeat("a", 55) + `é"`,
		"body." + strings.Repeat("é", 31):              `..."` + strings.Repeat("é", 30) + `"`,
		"body.a picture":                               `"body.a picture"`,
		`body.a"b`:                                     `"body.a\"b"`,
		"body.a\u202eb\nc":                             `"body.a\u202eb\nc"`,
		"":                                             `""`,
	} {
		if got := fieldWord(field); got != want {
			t.Errorf("fieldWord(%q) = %s, want %s", field, got, want)
		}
	}
}
