package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// manyTool is a tool of filesDoc that sends up to ten files in one form.
var manyTool = func() string {
	doc := `        - name: many_up
          access: write
          description: Sends a form with files.
          request: {method: POST, path: /many_up, encoding: multipart}
          body:
            type: object
            properties:
`
	for i := range 10 {
		doc += fmt.Sprintf("              f%d: {type: string, x-straza-file: {types: ['*/*'], maxBytes: 1000000}}\n", i)
	}
	return doc
}()

// manyCall is one call of many_up: its files, their objects, the message and
// the fields as the records name them.
type manyCall struct {
	files  []sending
	objs   []filesend.File
	msg    string
	fields []map[string]any
}

// many builds a call of many_up with a file of each size. No two files share
// a run of bytes.
func many(sizes ...int) *manyCall {
	c := &manyCall{}
	var args []string
	for i, size := range sizes {
		var b strings.Builder
		for j := 0; b.Len() < size; j++ {
			fmt.Fprintf(&b, "%c%d.", 'a'+i, j)
		}
		f := sending{fmt.Sprintf("%d.txt", i), "text/plain", b.String()[:size]}
		c.files, c.objs = append(c.files, f), append(c.objs, f.object(i+1))
		c.fields = append(c.fields, recordOf(fmt.Sprintf("body.f%d", i), c.objs[i]))
		args = append(args, fmt.Sprintf(`"f%d":%%f%d`, i, i+1))
	}
	c.msg = message("files__many_up", `{"body":{`+strings.Join(args, ",")+`}}`, c.objs...)
	return c
}

// ends answers the files whose end is in one of the bodies got.
func (c *manyCall) ends(got []arrival) (whole []int) {
	for i, f := range c.files {
		if slices.ContainsFunc(got, func(a arrival) bool {
			return len(f.content) > 0 && bytes.Contains(a.body, []byte(f.content[max(0, len(f.content)-40):]))
		}) {
			whole = append(whole, i)
		}
	}
	return whole
}

// opened answers the bytes of the files, with other ones for the file at.
func (c *manyCall) opened(at int, other func(int) (io.Reader, error)) func(int) (io.Reader, error) {
	return func(i int) (io.Reader, error) {
		if i == at {
			return other(i)
		}
		return strings.NewReader(c.files[i].content), nil
	}
}

// newManyRig is a fileRig whose tool many_up a person approves.
func newManyRig(t *testing.T) *fileRig {
	t.Helper()
	r := newFileRig(t, manyTool, nil)
	r.republish(t, swapped(t, "{allow: [hold_up]}", "{allow: [hold_up, many_up]}"))
	return r
}

// sizesOf is n times size.
func sizesOf(n, size int) []int { return slices.Repeat([]int{size}, n) }

// TestFileUploadOfSeveralFiles pins when a call with several files uses its
// approval: before the end of its first file goes out. A file that differs is
// never whole at the API. When it is the first one, the approval stays and
// the right files still go. When it is a later one, the approval is used, so
// no second call can give the API the files before it once more.
func TestFileUploadOfSeveralFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		sizes []int
		wrong int // the file with another last byte, -1 for a byte behind the last line
		used  bool
	}{
		{"two files, the first differs", sizesOf(2, 90_000), 0, false},
		{"two files, the second differs", sizesOf(2, 90_000), 1, true},
		{"ten files, the first differs", sizesOf(10, 80_000), 0, false},
		{"ten files, the second differs", sizesOf(10, 80_000), 1, true},
		{"ten files, the last differs", sizesOf(10, 80_000), 9, true},
		{"ten small files, the first differs", sizesOf(10, 1000), 0, false},
		{"ten small files, the last differs", sizesOf(10, 1000), 9, true},
		{"a first file of no bytes, the second differs", []int{0, 90_000}, 1, true},
		{"two files with a byte behind the last line", sizesOf(2, 90_000), -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, c := newManyRig(t), many(tc.sizes...)
			id := r.approved(t, c.msg)
			s := r.carry(c.msg, c.objs, c.opened(tc.wrong, func(i int) (io.Reader, error) {
				return strings.NewReader(c.files[i].content[:tc.sizes[i]-1] + "!"), nil
			}))
			want, held := fmt.Sprintf(partsText, "many_up"), len(tc.sizes)-1
			if tc.wrong < 0 {
				oneMore(s)
			} else {
				held = tc.wrong
				want = fmt.Sprintf("The file %q changed after it was checked, so files did not get the whole request. Call the tool again.", c.files[held].name)
			}
			ans, err := s.do(t.Context(), t)
			if err != nil || ans.status != http.StatusOK || ans.code != -32000 || ans.message != want {
				t.Errorf("the upload answered %d %s %v, want %q", ans.status, ans.raw, err, want)
			}
			r.idle(t)
			if r.used(t, id) != tc.used {
				t.Errorf("the approval is used = %v", !tc.used)
			}
			checkEnd(t, r.records(t, ofTool("many_up")), c.fields, "error", "file_mismatch", 0)
			ans, err = r.carry(c.msg, c.objs, contents(c.files...)).do(t.Context(), t)
			if want = "stored"; tc.used {
				want = unusedText
			}
			if err != nil || ans.text != want || !r.used(t, id) {
				t.Errorf("the right files answered %s %v, want %q", ans.raw, err, want)
			}
			// The API can see the first request after its answer, so what it
			// got is counted over both.
			wholes, times := 0, make([]int, len(c.files))
			for _, got := range r.api.take(t) {
				if got.whole {
					wholes++
				}
				for _, i := range c.ends([]arrival{got}) {
					times[i]++
				}
			}
			for i, n := range times {
				if tc.used && (n > 1 || n > 0 && i >= held) || !tc.used && n != 1 {
					t.Errorf("the API got the end of the file %d %d times", i, n)
				}
			}
			if (wholes == 1) == tc.used || wholes > 1 {
				t.Errorf("the API got %d whole requests", wholes)
			}
		})
	}
}

// TestFileUploadBetweenItsFiles pins what ends a call after its first file
// went out and before its second one did: a session, a rule, a server or a
// credential that changed, a client that leaves, and an API that answers. The
// API never gets the end of the second file, and the approval stays used. A
// server published again as it was ends nothing.
func TestFileUploadBetweenItsFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// answers has the API answer status once it has the first file, whose end
	// uses the approval, and the second one stands before its own end. The API
	// reads on after that, because one that closes with bytes of the request
	// unread can take its answer with it.
	answers := func(r *fileRig, status int, reached <-chan struct{}) {
		r.api.does(func(w http.ResponseWriter, req *http.Request, read func() arrival) {
			_, _ = io.ReadFull(req.Body, make([]byte, 90_500))
			<-reached
			_ = http.NewResponseController(w).EnableFullDuplex()
			w.Header().Set("Content-Length", "6")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "enough")
			_ = http.NewResponseController(w).Flush()
			read()
		})
	}
	for _, tc := range []struct {
		name           string
		change         func(t *testing.T, r *fileRig, leave context.CancelFunc)
		answer         int    // what the API answers in place of a change
		want           string // the text or the message, "" for a client that is gone
		outcome, class string
		status         int
	}{
		{name: "the session is revoked", change: func(_ *testing.T, r *fileRig, _ context.CancelFunc) { r.app.denylist.revokeSession(r.session) },
			want: fmt.Sprintf(accessText, "the session, the device or the user was revoked"), outcome: "error", class: "access_changed"},
		{name: "a newer rule denies", change: func(t *testing.T, r *fileRig, _ context.CancelFunc) {
			r.republish(t, swapped(t, "{deny: [deny_up]}", "{deny: [deny_up, many_up]}"))
		}, want: fmt.Sprintf(accessText, "the policy now denies the call: No file leaves this week"), outcome: "error", class: "access_changed"},
		{name: "the rule now asks other people", change: func(t *testing.T, r *fileRig, _ context.CancelFunc) {
			if _, err := r.app.store.Roles().Create(ctx, store.Role{Name: "others"}); err != nil {
				t.Error(err)
			}
			r.republish(t, strings.Replace(swapped(t, "{allow: [hold_up]}", "{allow: [hold_up, many_up]}"), "{roles: [file-approvers], timeoutSeconds: 60", "{roles: [others], timeoutSeconds: 60", 1))
		}, want: fmt.Sprintf(accessText, "the policy now asks for another approval"), outcome: "error", class: "access_changed"},
		{name: "the server has another document", change: func(t *testing.T, r *fileRig, _ context.CancelFunc) {
			r.install(t, strings.Replace(filesDoc(r.api.URL, manyTool), "Sends a file.", "Sends a file!", 1), "files")
		}, want: fmt.Sprintf(accessText, "the server was stopped or changed"), outcome: "error", class: "access_changed"},
		{name: "the server has the same document again", change: func(t *testing.T, r *fileRig, _ context.CancelFunc) {
			r.install(t, filesDoc(r.api.URL, manyTool), "files")
		}, want: "stored", outcome: "ok", status: 200},
		{name: "strazad stops", change: func(_ *testing.T, r *fileRig, _ context.CancelFunc) { r.app.uploads.close() },
			want: "The connection broke during the upload, so files did not get the whole request. Call the tool again.", outcome: "error", class: "upload_cut"},
		{name: "the client leaves", change: func(_ *testing.T, _ *fileRig, leave context.CancelFunc) { leave() }, outcome: "error", class: "upload_cut"},
		{name: "the API refuses", answer: 413, want: "The API answered HTTP 413 Request Entity Too Large.enough", outcome: "tool_error", status: 413},
		{name: "the API answers as if it had all", answer: 200,
			want: "Straza: the API of files took the call, but no answer Straza could read came back, so the call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more.", outcome: "unknown", class: "no_answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, c := newManyRig(t), many(90_000, 90_000)
			id := r.approved(t, c.msg)
			callCtx, leave := context.WithCancel(t.Context())
			defer leave()
			g, open := gated(c.files[1].content, 100)
			if tc.answer != 0 {
				answers(r, tc.answer, g.reached)
			}
			go func() {
				<-g.reached
				defer close(g.resume)
				waitFor(t, "the first file to use the approval", func() bool { return r.used(t, id) })
				if tc.answer == 0 {
					tc.change(t, r, leave)
				}
				if tc.want == "" || tc.answer != 0 {
					r.moving(t, 0)
				}
			}()
			ans, err := r.carry(c.msg, c.objs, c.opened(1, open)).do(callCtx, t)
			waitFor(t, "the change to be done", func() bool {
				select {
				case <-g.resume:
					return true
				default:
					return false
				}
			})
			if got := ans.text + ans.message; got != tc.want || (err != nil) != (tc.want == "") {
				t.Errorf("the upload answered %d %s %v, want %q", ans.status, ans.raw, err, tc.want)
			}
			r.idle(t)
			if got := r.api.take(t); slices.Contains(c.ends(got), 1) != (tc.want == "stored") {
				t.Errorf("the API got the ends of the files %v", c.ends(got))
			}
			if !r.used(t, id) {
				t.Error("the approval counts as unused")
			}
			checkEnd(t, r.records(t, ofTool("many_up")), c.fields, tc.outcome, tc.class, tc.status)
			if log := r.log.String(); strings.Contains(log, "could not be marked as used") {
				t.Error("strazad tried to use the approval twice")
			}
		})
	}
}

// TestFileUploadRaceOfSeveralFiles pins two uploads of the same two files that
// race for one approval, on one server and on two that share a Postgres
// database: one of them runs, and the API gets not even the end of the first
// file from the other one.
func TestFileUploadRaceOfSeveralFiles(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(t *testing.T) []*fileRig{
		"one server on sqlite": func(t *testing.T) []*fileRig {
			r := newFileRig(t, manyTool, nil)
			return []*fileRig{r, r}
		},
		"two servers on postgres": newFileReplicas,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rigs, c := open(t), many(90_000, 90_000)
			a, b := rigs[0], rigs[1]
			a.republish(t, swapped(t, "{allow: [hold_up]}", "{allow: [hold_up, many_up]}"))
			if b != a {
				catRecompile(t, b.app)
			}
			id := a.approved(t, c.msg)
			start, answers := make(chan struct{}), make(chan fileAnswer, 2)
			for _, r := range rigs {
				g, open := gated(c.files[0].content, 1000)
				go func() {
					<-g.reached
					<-start
					close(g.resume)
				}()
				go func() {
					ans, err := r.carry(c.msg, c.objs, c.opened(0, open)).do(t.Context(), t)
					if err != nil {
						t.Error(err)
					}
					answers <- ans
				}()
			}
			if b == a {
				a.moving(t, 2)
			} else {
				a.moving(t, 1)
				b.moving(t, 1)
			}
			close(start)
			ran, lost := <-answers, <-answers
			if ran.text != "stored" {
				ran, lost = lost, ran
			}
			if ran.text != "stored" || lost.message != goneText {
				t.Errorf("the uploads answered %s and %s", ran.raw, lost.raw)
			}
			firsts, wholes := 0, 0
			for _, got := range a.api.take(t) {
				if slices.Contains(c.ends([]arrival{got}), 0) {
					firsts++
				}
				if got.whole {
					wholes++
				}
			}
			if firsts != 1 || wholes != 1 || !a.used(t, id) {
				t.Errorf("the API got the first file %d times and %d whole requests, and the approval is used = %v", firsts, wholes, a.used(t, id))
			}
		})
	}
}

// TestFileUploadOutlivesTheServersToken pins an upload to a server that gets
// its token at a token address: the token runs out while the file is on its
// way, and the address answers or is down. The stored secret is the same, so
// the upload ends well, and nobody asks the address for it. A secret that is
// replaced meanwhile ends it.
func TestFileUploadOutlivesTheServersToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ name, secret, want string }{
		{"the address is down", "", "stored"},
		{"the secret is replaced", "another client secret", fmt.Sprintf(accessText, "the credential that the call runs on was removed or replaced")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var down atomic.Bool
			var asked atomic.Int32
			address := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if n := asked.Add(1); down.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"access_token":"token-%d-not-real","token_type":"Bearer","expires_in":2}`, n)
				}
			}))
			defer address.Close()
			r := newFileRig(t, fmt.Sprintf("  credential:\n    kind: service_token\n    serviceToken: {grant: secret, tokenUrl: %q, clientId: c1}\n", address.URL+"/token"), nil)
			set := func(secret string) {
				if _, err := r.app.broker.Set(ctx, r.row.ID, "", store.CredServiceToken, secret); err != nil {
					t.Error(err)
				}
				r.app.manager.SecretUpdated(ctx, r.row.ID)
			}
			set("the client secret of files")
			catWaitRunning(t, r.app, "files")
			f := zipFile(300_000)
			obj := f.object(1)
			g, open := gated(f.content, 1000)
			var before int32
			go func() {
				<-g.reached
				defer close(g.resume)
				r.moving(t, 1)
				time.Sleep(2500 * time.Millisecond) // the token runs out
				down.Store(true)
				if tc.secret != "" {
					set(tc.secret)
				}
				before = asked.Load()
			}()
			ans, err := r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, open).do(t.Context(), t)
			if err != nil || ans.text+ans.message != tc.want {
				t.Errorf("the upload answered %s %v, want %q", ans.raw, err, tc.want)
			}
			if n := asked.Load() - before; n != 0 {
				t.Errorf("the token address was asked %d times for the end of the upload", n)
			}
		})
	}
}
