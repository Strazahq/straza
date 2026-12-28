package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// The sentences of an upload that was broken off.
const (
	changedText = `The file "app.zip" changed after it was checked, so files did not get the whole request. Call the tool again.`
	partsText   = "This client sent the files for files__%s in a form that strazad does not know, so files did not get the whole request." + newerClient
	unusedText  = "This call needs an approval that it does not have any more, so nothing was sent. Call the tool again to ask for a new one."
	brokeText   = "The connection broke during the upload, so files did not get the whole request. Call the tool again."
	slowText    = "The upload moved less than 1 MB in a minute and was stopped, so files did not get the whole request. Check the network, then call the tool again."
	goneText    = "The approval for this file does not count any more, so files did not get the whole request. Call the tool again to ask for a new one."
	accessText  = "Straza: your access changed during the upload (%s), so files did not get the whole request. Tell the user."
	busyText    = "The Straza server is busy with other files, so nothing was sent. Call the tool again in a few seconds."
	twoText     = "Two of your files are being sent already, so this one was not. Call the tool again when one of them is done."
)

// ofTool takes the records of the tool toolName.
func ofTool(toolName string) func(map[string]any) bool {
	return func(d map[string]any) bool { return d["toolName"] == toolName }
}

// checkEnd fails unless recs are one allow record that names the files and
// one outcome record of it with the outcome, the class and the status.
func checkEnd(t *testing.T, recs []map[string]any, files []map[string]any, outcome, class string, status int) {
	t.Helper()
	if len(recs) != 2 {
		t.Fatalf("the call left %d records, want an allow and an outcome: %v", len(recs), recs)
	}
	allow, end := recs[0], recs[1]
	want, _ := json.Marshal(files)
	if got, _ := json.Marshal(allow["files"]); allow["event"] != "tool.pre" || allow["effect"] != "allow" || string(got) != string(want) {
		t.Errorf("the first record is %v, want an allow with the files %s", allow, want)
	}
	var cls, code any
	if class != "" {
		cls = class
	}
	if status > 0 {
		code = float64(status)
	}
	if end["event"] != "tool.post" || end["call"] != allow["id"] || end["outcome"] != outcome || end["errorClass"] != cls || end["httpStatus"] != code || end["files"] != nil {
		t.Errorf("the outcome record is %v, want %s %s with the status %d", end, outcome, class, status)
	}
}

// recordOf is the member of files that describes the object o in field.
func recordOf(field string, o filesend.File) map[string]any {
	sum, _ := base64.RawURLEncoding.DecodeString(o.Digest.Value)
	return map[string]any{"field": field, "name": o.Name, "type": o.MimeType, "size": o.Size, "sha256": hex.EncodeToString(sum)}
}

// TestFileUploadArrives pins the way of a file from the client to the API,
// in each encoding and on both endpoints: the API gets it whole and once,
// the agent reads the API's answer, and the chain has one allow record that
// names each file and one outcome record. No byte of the file, and no base64
// form of it, stands in a record, an approval or a log line.
func TestFileUploadArrives(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	const secret = "the words that only the file holds"
	f := zipFile(300_000)
	f.content = f.content[:1000] + secret + f.content[1000:]
	png := sending{"b.png", "image/png", "\x89PNG\r\n\x1a\n" + secret}
	raw, one, two, small := f.object(1), png.object(1), png.object(2), sending{"n.txt", "text/plain", secret}
	for _, tc := range []struct {
		name, tool, url, args string
		files                 []sending
		records               []map[string]any
		check                 func(a arrival) string
	}{
		{"raw", "raw_up", "/mcp", `{"body":%f1}`, []sending{f}, []map[string]any{recordOf("body", raw)}, func(a arrival) string {
			if a.sum != sha256.Sum256([]byte(f.content)) || a.header.Get("Content-Type") != "application/zip" {
				return "another file"
			}
			return ""
		}},
		{"raw on the server's own endpoint", "raw_up", "/mcp/files", `{"body":%f1}`, []sending{f}, []map[string]any{recordOf("body", raw)}, func(a arrival) string {
			if a.sum != sha256.Sum256([]byte(f.content)) {
				return "another file"
			}
			return ""
		}},
		{"json", "json_up", "/mcp", `{"body":{"pics":[{"data":%f1},{"data":%f2}],"note":"n"}}`, []sending{png, png},
			[]map[string]any{recordOf("body.pics[0].data", one), recordOf("body.pics[1].data", two)}, func(a arrival) string {
				data := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(png.content))
				if want := `{"note":"n","pics":[{"data":"` + data + `"},{"data":"` + data + `"}]}`; string(a.body) != want {
					return string(a.body)
				}
				return ""
			}},
		{"a form", "form_up", "/mcp", `{"body":{"comment":"c","file":%f1}}`, []sending{small}, []map[string]any{recordOf("body.file", small.object(1))}, func(a arrival) string {
			if b := string(a.body); !strings.Contains(b, `name="file"; filename="n.txt"`+"\r\nContent-Type: text/plain\r\n\r\n"+secret+"\r\n") {
				return b
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := "files__" + tc.tool
			if tc.url != "/mcp" {
				tool = tc.tool
			}
			objects := make([]filesend.File, len(tc.files))
			for i, f := range tc.files {
				objects[i] = f.object(i + 1)
			}
			before := len(r.records(t, ofTool(tc.tool)))
			s := r.carry(message(tool, tc.args, objects...), objects, contents(tc.files...))
			s.url = r.base + tc.url
			ans, err := s.do(t.Context(), t)
			if err != nil || ans.status != http.StatusOK || ans.isError || ans.text != "stored" {
				t.Fatalf("the upload answered %d %s %v", ans.status, ans.raw, err)
			}
			got := r.api.take(t)
			if len(got) != 1 || !got[0].whole || got[0].path != "/"+tc.tool {
				t.Fatalf("the API got %d requests, want one whole one", len(got))
			}
			if diff := tc.check(got[0]); diff != "" {
				t.Errorf("the API got %.500s", diff)
			}
			checkEnd(t, r.records(t, ofTool(tc.tool))[before:], tc.records, "ok", "", 200)
			r.idle(t)
		})
	}
	r.holdsNothingOf(t, secret)
}

// TestFileUploadSizes pins that a file of any length arrives whole: an empty
// one, those around the first bytes that show its type, and those around the
// piece that is kept back for the check.
func TestFileUploadSizes(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	words := strings.Repeat("a line of a plain text file\n", 5000)
	for _, n := range []int{0, 1, 2, 3, 511, 512, 513, 64<<10 - 1, 64 << 10, 64<<10 + 1, 128<<10 + 1} {
		f := sending{"n.txt", "text/plain", words[:n]}
		if ans := r.upload(t, "files__raw_up", f); ans.text != "stored" {
			t.Errorf("a file of %d bytes answered %s", n, ans.raw)
		}
		if got := r.api.take(t); len(got) != 1 || !got[0].whole || got[0].sum != sha256.Sum256([]byte(f.content)) {
			t.Errorf("a file of %d bytes reached the API in %d requests, and not as it was", n, len(got))
		}
	}
	r.idle(t)
}

// holdsNothingOf fails when a table or the log holds the text, or its base64
// form at any of the three places it can begin.
func (r *fileRig) holdsNothingOf(t *testing.T, text string) {
	t.Helper()
	parts := map[string]string{"the log": r.log.String()}
	rows, err := r.app.store.Outbox().ListAfter(context.Background(), "", nil, 100000)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		parts["the outbox"] += row.CE
	}
	made := len(r.records(t, func(map[string]any) bool { return true }))
	var chain []store.AuditRecord
	waitFor(t, "the audit log to hold the records", func() bool {
		if chain, err = r.app.store.Audit().List(context.Background(), 0, 1000); err != nil {
			t.Fatal(err)
		}
		return len(chain) >= made
	})
	for _, row := range chain {
		parts["the audit log"] += row.CE
	}
	for _, row := range r.approvals(t) {
		parts["the approvals"] += fmt.Sprintf("%+v", row)
	}
	for at := range 3 {
		form := base64.StdEncoding.EncodeToString([]byte(text[at : at+(len(text)-at)/3*3]))
		for where, held := range parts {
			if strings.Contains(held, text) || strings.Contains(held, form) {
				t.Errorf("%s holds the file's content", where)
			}
		}
	}
}

// TestFileUploadThatDiffers pins that the API never gets a whole request
// whose file differs from the one that was decided in a byte, its length,
// its type or its part. The agent reads that the file changed, the outcome is
// file_mismatch, and the approval of the call stays, so that the right file
// after them all still runs on it, once.
func TestFileUploadThatDiffers(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	for _, size := range []int{3000, 500_000} {
		f := zipFile(size)
		obj := f.object(1)
		msg := message("files__hold_up", `{"body":%f1}`, obj)
		id := r.approved(t, msg)
		flip := func(at int) func(int) (io.Reader, error) {
			b := []byte(f.content)
			b[at] ^= 1
			return func(int) (io.Reader, error) { return strings.NewReader(string(b)), nil }
		}
		resized := func(n int) *carriedCall {
			o := obj
			o.Size = int64(size + n)
			return r.carry(msg, []filesend.File{o}, contents(sending{content: (f.content + "xx")[:size+n]}))
		}
		image, second := obj, obj
		image.MimeType, second.ID = "text/plain", "f2"
		parts := fmt.Sprintf(partsText, "hold_up")
		for name, row := range map[string]struct {
			s    *carriedCall
			want string
		}{
			"another first byte":           {r.carry(msg, []filesend.File{obj}, flip(0)), changedText},
			"another byte in the middle":   {r.carry(msg, []filesend.File{obj}, flip(size/2)), changedText},
			"another last byte":            {r.carry(msg, []filesend.File{obj}, flip(size-1)), changedText},
			"one byte less":                {resized(-1), changedText},
			"a byte behind the last line":  {oneMore(r.carry(msg, []filesend.File{obj}, contents(f))), parts},
			"one byte more":                {resized(1), changedText},
			"no part for the file":         {r.carry(msg, nil, nil), parts},
			"a part of another type":       {r.carry(msg, []filesend.File{image}, contents(f)), parts},
			"a part that nobody asked for": {r.carry(msg, []filesend.File{obj, second}, contents(f, f)), parts},
		} {
			t.Run(fmt.Sprintf("%s of %d", name, size), func(t *testing.T) {
				before := len(r.records(t, ofTool("hold_up")))
				ans, err := row.s.do(t.Context(), t)
				if err != nil || ans.status != http.StatusOK || ans.code != -32000 || ans.message != row.want {
					t.Errorf("the upload answered %d %s %v, want %q", ans.status, ans.raw, err, row.want)
				}
				for _, got := range r.api.take(t) {
					if got.whole || got.bytes > int64(size-64<<10) {
						t.Errorf("the API got %d of %d bytes, whole = %v", got.bytes, size, got.whole)
					}
				}
				checkEnd(t, r.records(t, ofTool("hold_up"))[before:], []map[string]any{recordOf("body", obj)}, "error", "file_mismatch", 0)
				if r.used(t, id) {
					t.Error("the broken upload used the approval")
				}
				r.idle(t)
			})
		}
		if ans := r.upload(t, "files__hold_up", f); ans.text != "stored" || !r.used(t, id) || r.api.wholes(t) != 1 {
			t.Errorf("the right file answered %s, and the approval is used = %v", ans.raw, r.used(t, id))
		}
		if ans := r.upload(t, "files__hold_up", f); !ans.isError || ans.text != unusedText || len(r.api.take(t)) != 0 {
			t.Errorf("the same file again answered %s, want %q and nothing at the API", ans.raw, unusedText)
		}
	}
	// The type that the client names is the one the bytes show.
	f := zipFile(3000)
	f.mime = "text/plain"
	if ans := r.upload(t, "files__raw_up", f); ans.message != changedText || len(r.api.take(t)) != 0 {
		t.Errorf("a zip file described as text answered %s", ans.raw)
	}
}

// oneMore puts one byte behind the last line of s.
func oneMore(s *carriedCall) *carriedCall {
	s.body, s.length = io.MultiReader(s.body, strings.NewReader("x")), s.length+1
	return s
}

// TestFileUploadCut pins a client that leaves while it sends: in the call, in
// the file and before the last line. The API gets no whole request, the slot
// and the memory are free at once, the approval stays, and a call that was
// allowed has the outcome upload_cut.
func TestFileUploadCut(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	f := zipFile(400_000)
	obj := f.object(1)
	msg := message("files__hold_up", `{"body":%f1}`, obj)
	id := r.approved(t, msg)
	for name, cut := range map[string]struct {
		at      func(length int64) int64
		allowed bool
	}{
		"in the call":          {func(int64) int64 { return 150 }, false},
		"at the first byte":    {func(n int64) int64 { return n - 400_000 }, true},
		"in the file":          {func(n int64) int64 { return n - 200_000 }, true},
		"before the last line": {func(n int64) int64 { return n - 10 }, true},
		"before the last byte": {func(n int64) int64 { return n - 1 }, true},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(r.records(t, ofTool("hold_up")))
			s := r.carry(msg, []filesend.File{obj}, contents(f))
			ctx, cancel := context.WithCancel(t.Context())
			s.body = io.MultiReader(io.LimitReader(s.body, cut.at(s.length)), gateFunc(func() {
				time.AfterFunc(50*time.Millisecond, cancel)
				<-ctx.Done()
			}))
			if ans, err := s.do(ctx, t); err == nil {
				t.Errorf("the client that left read %s", ans.raw)
			}
			r.idle(t)
			if n := r.api.wholes(t); n != 0 {
				t.Errorf("the API got %d whole requests", n)
			}
			recs := r.records(t, ofTool("hold_up"))[before:]
			if cut.allowed {
				checkEnd(t, recs, []map[string]any{recordOf("body", obj)}, "error", "upload_cut", 0)
			} else if len(recs) != 0 {
				t.Errorf("a request that broke off in its call left the records %v", recs)
			}
			if r.used(t, id) {
				t.Error("the upload that was cut used the approval")
			}
		})
	}
	if ans := r.upload(t, "files__hold_up", f); ans.text != "stored" || !r.used(t, id) {
		t.Errorf("the upload after them answered %s", ans.raw)
	}
}

// gateFunc is a reader that runs once and then fails.
type gateFunc func()

func (g gateFunc) Read([]byte) (int, error) {
	g()
	return 0, io.ErrClosedPipe
}

// TestFileUploadSlow pins that an upload which stalls is broken off after one
// window, whether the client or the API stalls, with its sentence and its
// class, and that one which moves enough in each window is not.
func TestFileUploadSlow(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", func(a *App) { a.uploads.window = 400 * time.Millisecond })
	f := zipFile(6_000_000)
	obj := f.object(1)
	msg := message("files__raw_up", `{"body":%f1}`, obj)

	g, open := gated(f.content, 1_000_000)
	ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t)
	close(g.resume)
	if err != nil || ans.code != -32000 || ans.message != slowText {
		t.Errorf("a client that stalls read %s %v, want %q", ans.raw, err, slowText)
	}
	if n := r.api.wholes(t); n != 0 {
		t.Errorf("the API got %d whole requests", n)
	}
	checkEnd(t, r.records(t, ofTool("raw_up")), []map[string]any{recordOf("body", obj)}, "error", "upload_slow", 0)

	stall := make(chan struct{})
	r.api.does(func(_ http.ResponseWriter, req *http.Request, _ func() arrival) {
		_, _ = io.ReadFull(req.Body, make([]byte, 1000))
		<-stall
	})
	ans, err = r.carry(msg, []filesend.File{obj}, contents(f)).do(t.Context(), t)
	close(stall)
	if err != nil || ans.message != slowText {
		t.Errorf("the client of an API that stalls read %s %v, want %q", ans.raw, err, slowText)
	}
	r.api.does(nil)
	r.api.take(t)

	// Two seconds for six windows with a megabyte each.
	paced := func(int) (io.Reader, error) {
		var parts []io.Reader
		for i := range 6 {
			parts = append(parts, strings.NewReader(f.content[i*1_000_000:(i+1)*1_000_000]), pauseReader(200*time.Millisecond))
		}
		return io.MultiReader(parts...), nil
	}
	if ans, err := r.carry(msg, []filesend.File{obj}, paced).do(t.Context(), t); err != nil || ans.text != "stored" || r.api.wholes(t) != 1 {
		t.Errorf("an upload with a megabyte in each window answered %s %v", ans.raw, err)
	}
	r.idle(t)
}

// pauseReader waits once and gives nothing.
type pauseReader time.Duration

func (p pauseReader) Read([]byte) (int, error) {
	time.Sleep(time.Duration(p))
	return 0, io.EOF
}

// TestFileUploadEarlyAnswer pins an API that answers before it has the whole
// file. A 4xx is its answer and leaves the approval, a 5xx and a connection
// it closes are failures that leave it too, and an answer below 400 uses the
// approval, because the call may have run.
func TestFileUploadEarlyAnswer(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	early := func(code int) func(http.ResponseWriter, *http.Request, func() arrival) {
		return func(w http.ResponseWriter, req *http.Request, read func() arrival) {
			_, _ = io.ReadFull(req.Body, make([]byte, 1000))
			if code == 0 {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			_ = http.NewResponseController(w).EnableFullDuplex()
			w.Header().Set("Content-Length", "7")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, "too big")
			_ = http.NewResponseController(w).Flush()
			read()
		}
	}
	size, id := 3_000_000, "" // the approval that an earlier case left
	const mayRun = "Straza: the API of files took the call, but no answer Straza could read came back, so the call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more."
	for _, tc := range []struct {
		code                 int
		outcome, class, text string
		status               int
		used                 bool
	}{
		{413, "tool_error", "", "The API answered HTTP 413 Request Entity Too Large.too big", 413, false},
		{429, "error", "rate_limited", "", 429, false},
		{503, "error", "upstream_failed", "Straza: the call to the MCP server files failed: The API answered HTTP 503 Service Unavailable. Try the call once more in a minute. If it fails again, tell the user.", 0, false},
		{0, "error", "upstream_failed", "", 0, false},
		{201, "unknown", "no_answer", mayRun, 0, true},
		{302, "unknown", "no_answer", mayRun, 0, true},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			if id == "" {
				size++
			}
			f := zipFile(size)
			obj := f.object(1)
			msg := message("files__hold_up", `{"body":%f1}`, obj)
			if id == "" {
				id = r.approved(t, msg)
			}
			r.api.does(early(tc.code))
			before := len(r.records(t, ofTool("hold_up")))
			g, open := gated(f.content, 500_000)
			time.AfterFunc(400*time.Millisecond, func() { close(g.resume) })
			ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t)
			if err != nil || tc.text != "" && ans.text+ans.message != tc.text {
				t.Errorf("the upload answered %s %v, want %q", ans.raw, err, tc.text)
			}
			if n := r.api.wholes(t); n != 0 {
				t.Errorf("the API got %d whole requests", n)
			}
			checkEnd(t, r.records(t, ofTool("hold_up"))[before:], []map[string]any{recordOf("body", obj)}, tc.outcome, tc.class, tc.status)
			if got := r.used(t, id); got != tc.used {
				t.Errorf("the approval is used = %v, want %v", got, tc.used)
			}
			if r.idle(t); tc.used {
				id = ""
			}
		})
	}
}

// TestFileUploadRefusedWithoutAText pins an API that refuses a file early and
// whose text then breaks off or stalls: the agent reads the status, the
// record says what one for a whole 4xx says, and the approval stays.
func TestFileUploadRefusedWithoutAText(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "  limits: {timeoutSeconds: 1}\n", nil)
	f := zipFile(3_000_000)
	obj := f.object(1)
	msg := message("files__hold_up", `{"body":%f1}`, obj)
	id := r.approved(t, msg)
	for name, wait := range map[string]time.Duration{"breaks off": 100 * time.Millisecond, "stalls": 4 * time.Second} {
		r.api.does(func(w http.ResponseWriter, req *http.Request, _ func() arrival) {
			_, _ = io.ReadFull(req.Body, make([]byte, 1000))
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 413 Request Entity Too Large\r\nContent-Length: 100\r\n\r\ntoo big")
			time.Sleep(wait)
			_ = conn.Close()
		})
		before := len(r.records(t, ofTool("hold_up")))
		g, open := gated(f.content, 500_000)
		time.AfterFunc(3*time.Second, func() { close(g.resume) })
		ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t)
		if err != nil || !ans.isError || ans.text != "The API answered HTTP 413 Request Entity Too Large." {
			t.Errorf("a refusal whose text %s answered %s %v", name, ans.raw, err)
		}
		checkEnd(t, r.records(t, ofTool("hold_up"))[before:], []map[string]any{recordOf("body", obj)}, "tool_error", "", 413)
		if r.used(t, id) {
			t.Errorf("a refusal whose text %s used the approval", name)
		}
		r.idle(t)
	}
}

// TestFileUploadTimeout pins that the time of the tool starts when the API
// has the whole file: a file that takes longer than it arrives, and an API
// that does not answer after the file ends the call as a timeout.
func TestFileUploadTimeout(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "  limits: {timeoutSeconds: 1}\n", nil)
	f := zipFile(300_000)
	obj := f.object(1)
	msg := message("files__raw_up", `{"body":%f1}`, obj)
	g, open := gated(f.content, 100_000)
	time.AfterFunc(1500*time.Millisecond, func() { close(g.resume) })
	if ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t); err != nil || ans.text != "stored" {
		t.Errorf("a file that took longer than the tool's time answered %s %v", ans.raw, err)
	}
	r.api.does(func(_ http.ResponseWriter, req *http.Request, read func() arrival) {
		read()
		<-req.Context().Done()
	})
	start := time.Now()
	ans := r.upload(t, "files__raw_up", f)
	const want = "Straza: the MCP server files did not answer the call within 1s, so the call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more."
	if ans.message != want || time.Since(start) > 5*time.Second {
		t.Errorf("an API that does not answer read as %s after %s, want %q", ans.raw, time.Since(start), want)
	}
	recs := r.records(t, ofTool("raw_up"))
	checkEnd(t, recs[2:], []map[string]any{recordOf("body", obj)}, "timeout", "", 0)
}

// TestFileUploadStop pins that strazad cuts the files on their way when it
// stops, because its stop waits a few seconds only, and takes no more.
func TestFileUploadStop(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	f := zipFile(300_000)
	obj := f.object(1)
	g, open := gated(f.content, 100_000)
	done := make(chan fileAnswer, 1)
	go func() {
		ans, _ := r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, open).do(t.Context(), t)
		done <- ans
	}()
	<-g.reached
	r.moving(t, 1)
	r.app.uploads.close()
	if ans := <-done; ans.message != brokeText {
		t.Errorf("the upload that the stop cut answered %s, want %q", ans.raw, brokeText)
	}
	close(g.resume)
	checkEnd(t, r.records(t, ofTool("raw_up")), []map[string]any{recordOf("body", obj)}, "error", "upload_cut", 0)
	if ans := r.upload(t, "files__raw_up", f); ans.status != http.StatusTooManyRequests || ans.message != busyText {
		t.Errorf("an upload to a strazad that stops answered %d %s", ans.status, ans.raw)
	}
	if n := r.api.wholes(t); n != 0 {
		t.Errorf("the API got %d whole requests", n)
	}
}

// TestFileUploadForm pins the answers to a second request that is not in the
// form of the specification up to the end of its call, or whose call is over
// a limit of an MCP request. None of them is decided, so none leaves a
// record.
func TestFileUploadForm(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil, func(cfg *config.Config) { cfg.Server.MCPMaxBodyBytes = 1 << 20 })
	f := zipFile(1000)
	obj := f.object(1)
	good := message("files__raw_up", `{"body":%f1}`, obj)
	carry := func(msg string, change func(*carriedCall)) *carriedCall {
		s := r.carry(msg, []filesend.File{obj}, contents(f))
		if change != nil {
			change(s)
		}
		return s
	}
	for name, tc := range map[string]struct {
		s      *carriedCall
		status int
		code   int
		want   string
	}{
		"no Straza-Files":        {carry(good, func(s *carriedCall) { s.header.Del(filesend.HeaderFiles) }), 400, -32600, "invalid request: the header Straza-Files: 1 is missing"},
		"a type without type=":   {carry(good, func(s *carriedCall) { s.ctype, _, _ = strings.Cut(s.ctype, "; type") }), 400, -32600, `invalid request: the Content-Type is not multipart/related with a boundary and the type "application/json" alone`},
		"another boundary":       {carry(good, func(s *carriedCall) { s.ctype = strings.Replace(s.ctype, "boundary=", "boundary=x", 1) }), 400, -32600, "invalid request: the body does not begin with the boundary"},
		"another method":         {carry(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil), 400, -32600, "invalid request: a request that carries files holds a tools/call with an id"},
		"no id":                  {carry(strings.Replace(good, `"id":7,`, "", 1), nil), 400, -32600, "invalid request: a request that carries files holds a tools/call with an id"},
		"a call that is no JSON": {carry(good[:len(good)-1], nil), 400, -32600, "invalid request: a request that carries files holds a tools/call with an id"},
		"a call over the limit":  {carry(message("files__raw_up", `{"x":"`+strings.Repeat("x", 1<<20)+`"}`), nil), 413, -32600, fmt.Sprintf(largeBodyMsg, 1<<20)},
		"a call too deep":        {carry(message("files__raw_up", `{"x":`+strings.Repeat("[", 200)+strings.Repeat("]", 200)+`}`), nil), 200, -32600, deepBodyMsg},
		"a server not in the catalog": {carry(good, func(s *carriedCall) { s.url = r.base + "/mcp/other" }), 200, -32602,
			`Straza: no MCP server named "other" is in your catalog. Check the name, or ask an administrator for access to it.`},
		"a call without a file": {carry(message("files__form_up", `{"body":{"comment":"c"}}`), nil), 200, 0,
			fmt.Sprintf(otherForm, "form_up", "the call gives no file")},
		"a file for a tool that takes none": {carry(message("straza__whoami", `{}`), nil), 200, 0,
			"Straza: this client describes the file for the tool straza__whoami in a form that strazad does not know (the call gives no file)." + updateClient},
	} {
		t.Run(name, func(t *testing.T) {
			ans, err := tc.s.do(t.Context(), t)
			if err != nil || ans.status != tc.status || ans.code != tc.code || ans.message+ans.text != tc.want {
				t.Errorf("the request answered %d %s %v, want %d %d %q", ans.status, ans.raw, err, tc.status, tc.code, tc.want)
			}
		})
	}
	r.idle(t)
	if got := r.api.take(t); len(got) != 0 {
		t.Errorf("the API got %d requests", len(got))
	}
	if recs := r.records(t, func(d map[string]any) bool { return d["effect"] == "allow" }); len(recs) != 0 {
		t.Errorf("the requests left the allow records %v", recs)
	}
}
