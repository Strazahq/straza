package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/secrets"
	"github.com/strazahq/straza/internal/store"
)

// lateTool is a tool of filesDoc whose text goes out behind its file, because
// the fields of a form go out in the order of their names. lateArgs are the
// arguments of a call of it, with a text far longer than what strazad holds.
const lateTool = `        - name: late_up
          access: write
          description: Sends a form whose text follows the file.
          request: {method: POST, path: /late_up, encoding: multipart}
          body:
            type: object
            properties:
              file:
                type: string
                x-straza-file: {types: ['*/*'], maxBytes: 1000000}
              zcomment: {type: string}
`

var lateArgs = `{"body":{"file":%f1,"zcomment":"` + strings.Repeat("x", 200_000) + `"}}`

// holdLate has a person approve each call of late_up, as of hold_up.
func (r *fileRig) holdLate(t *testing.T) {
	t.Helper()
	r.republish(t, swapped(t, "{allow: [hold_up]}", "{allow: [hold_up, late_up]}"))
}

// TestFileUploadHoldsTheFileAndNotTheBody pins that the end of the last file
// stays here until its check passed, also when a long text follows the
// file: a body in the wrong form, sent again and again, and a session revoked
// while the file comes never give the API the end of the file and leave the
// approval, which then still runs the right upload, once.
func TestFileUploadHoldsTheFileAndNotTheBody(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, lateTool, nil)
	r.holdLate(t)
	for _, size := range []int{1, 1000, 64 << 10, 64<<10 + 1, 200_000} {
		f := zipFile(300_000)
		f.content, f.mime = f.content[len(f.content)-size:], "text/plain"
		obj := f.object(1)
		msg := message("files__late_up", lateArgs, obj)
		id := r.approved(t, msg)
		never := func(what string) {
			t.Helper()
			for _, got := range r.api.take(t) {
				if got.whole || got.bytes > int64(max(size-64<<10, 0))+300 {
					t.Errorf("%s of %d bytes: the API got %d bytes, whole = %v", what, size, got.bytes, got.whole)
				}
			}
			if r.used(t, id) {
				t.Errorf("%s of %d bytes used the approval", what, size)
			}
			r.idle(t)
		}
		for range 3 {
			ans, err := oneMore(r.carry(msg, []filesend.File{obj}, contents(f))).do(t.Context(), t)
			if err != nil || ans.message != fmt.Sprintf(partsText, "late_up") {
				t.Errorf("a byte behind the last line answered %s %v", ans.raw, err)
			}
			never("a file with a byte behind the last line")
		}
		if ans := r.upload(t, "files__late_up", f); ans.text == "stored" {
			t.Fatal("a call with other arguments ran")
		}
		r.api.take(t)
		ans, err := r.carry(msg, []filesend.File{obj}, contents(f)).do(t.Context(), t)
		if err != nil || ans.text != "stored" || !r.used(t, id) || r.api.wholes(t) != 1 {
			t.Errorf("the right upload of %d bytes answered %s %v", size, ans.raw, err)
		}
	}
	f := zipFile(200_000)
	obj := f.object(1)
	msg := message("files__late_up", lateArgs, obj)
	r.republish(t, swapped(t, "[raw_up, json_up, form_up]", "[raw_up, json_up, form_up, late_up]"))
	g, open := gated(f.content, 100)
	go func() {
		<-g.reached
		defer close(g.resume)
		r.moving(t, 1)
		r.app.denylist.revokeSession(r.session)
	}()
	ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t)
	if want := fmt.Sprintf(accessText, "the session, the device or the user was revoked"); err != nil || ans.message != want {
		t.Errorf("a session revoked during the upload answered %s %v, want %q", ans.raw, err, want)
	}
	for _, got := range r.api.take(t) {
		if got.whole || strings.Contains(string(got.body), f.content[len(f.content)-1000:]) {
			t.Error("the API got the end of the file of a revoked session")
		}
	}
}

// TestFileUploadOnWhatItBeganWith pins that an upload ends only on the server
// and the credential it began with: a server that is paused, removed or
// published with another document, a secret that is replaced or removed, and
// a sponsor who is locked or takes the leave for agents back break it off
// with what changed, and the API never gets the whole file. The same document
// published again, another server, and a secret stored again with the same
// value change nothing.
func TestFileUploadOnWhatItBeganWith(t *testing.T) {
	t.Parallel()
	const static = "  credential:\n    kind: static\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"
	ctx := context.Background()
	server, credential := "the server was stopped or changed", "the credential that the call runs on was removed or replaced"
	set := func(value string) func(*testing.T, *fileRig, string) {
		return func(t *testing.T, r *fileRig, _ string) {
			if _, err := r.app.broker.Set(ctx, r.row.ID, "", store.CredStatic, value); err != nil {
				t.Error(err)
			}
		}
	}
	for _, tc := range []struct {
		name, tail string
		change     func(t *testing.T, r *fileRig, sponsor string)
		want       []string // what changed, one of these, or none for an upload that runs
	}{
		{name: "the server is paused", change: func(t *testing.T, r *fileRig, _ string) {
			if _, err := r.app.manager.Disable(ctx, "files"); err != nil {
				t.Error(err)
			}
		}, want: []string{server, "the tool is not in your catalog any more"}},
		{name: "the server is removed", change: func(t *testing.T, r *fileRig, _ string) {
			if _, err := r.app.manager.Remove(ctx, "files"); err != nil {
				t.Error(err)
			}
		}, want: []string{server, "the tool is not in your catalog any more"}},
		{name: "the server has another document", change: func(t *testing.T, r *fileRig, _ string) {
			r.install(t, strings.Replace(filesDoc(r.api.URL, ""), "Sends a file.", "Sends a file!", 1), "files")
		}, want: []string{server}},
		{name: "the server has the same document again", change: func(t *testing.T, r *fileRig, _ string) {
			r.install(t, filesDoc(r.api.URL, ""), "files")
		}},
		{name: "another server is published", change: func(t *testing.T, r *fileRig, _ string) {
			r.install(t, strings.NewReplacer("name: files", "name: other", "straza.test/files", "straza.test/other").Replace(filesDoc(r.api.URL, "")), "other")
		}},
		{name: "the secret is replaced", tail: static, change: set("another-not-real-secret"), want: []string{credential}},
		{name: "the secret is stored again", tail: static, change: set("not-a-real-secret")},
		{name: "the secret is removed", tail: static, change: func(t *testing.T, r *fileRig, _ string) {
			if _, err := r.app.broker.Remove(ctx, r.row.ID, ""); err != nil {
				t.Error(err)
			}
		}, want: []string{credential}},
		{name: "the sponsor is locked", tail: petTok + "    agents: sponsor\n", change: func(_ *testing.T, r *fileRig, sponsor string) {
			r.app.denylist.revokeUser(sponsor)
		}, want: []string{"your sponsor is locked or disabled in Straza"}},
		{name: "the sponsor allows no agents any more", tail: petTok + "    agents: sponsor\n", change: func(t *testing.T, r *fileRig, sponsor string) {
			if _, err := r.app.broker.SetAllowAgents(ctx, r.row.ID, sponsor, false); err != nil {
				t.Error(err)
			}
		}, want: []string{credential}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFileRig(t, tc.tail, nil)
			sponsor := r.user.ID
			switch {
			case strings.Contains(tc.tail, "sponsor"):
				joe := seedAgent(t, r.app, "joe", "kim", "dev")
				if _, err := r.app.broker.SetToken(ctx, r.row.ID, sponsor, "not-a-real-token", secrets.GrantMeta{AllowAgents: true}); err != nil {
					t.Fatal(err)
				}
				r.tok, r.session = agentCheckin(t, r.app, r.base, "joe")
				r.user = joe
			case tc.tail != "":
				set("not-a-real-secret")(t, r, "")
			}
			f := zipFile(300_000)
			obj := f.object(1)
			g, open := gated(f.content, 1000)
			go func() {
				<-g.reached
				defer close(g.resume)
				r.moving(t, 1)
				tc.change(t, r, sponsor)
			}()
			ans, err := r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, open).do(t.Context(), t)
			if len(tc.want) == 0 {
				if err != nil || ans.text != "stored" || r.api.wholes(t) != 1 {
					t.Errorf("the upload answered %s %v", ans.raw, err)
				}
				return
			}
			ok := false
			for _, why := range tc.want {
				ok = ok || ans.message == fmt.Sprintf(accessText, why)
			}
			if err != nil || ans.status != http.StatusOK || !ok {
				t.Errorf("the upload answered %d %s %v, want one of %q", ans.status, ans.raw, err, tc.want)
			}
			if n := r.api.wholes(t); n != 0 {
				t.Errorf("the API got %d whole requests", n)
			}
			checkEnd(t, r.records(t, ofTool("raw_up")), []map[string]any{recordOf("body", obj)}, "error", "access_changed", 0)
			r.idle(t)
		})
	}
}

// install publishes the document doc of the server name and waits until it
// runs.
func (r *fileRig) install(t *testing.T, doc, name string) {
	t.Helper()
	mf, err := managerParse(t, doc)
	if err == nil {
		_, err = r.app.manager.Install(context.Background(), mf, store.AppSourceAPI)
	}
	if err != nil {
		t.Error(err)
	}
	catWaitRunning(t, r.app, name)
}
