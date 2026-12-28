package server

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/filesend"
)

// TestFileUploadServerLeaves pins an API that closes the connection in the
// middle of a file and answers nothing: the agent reads that the server left,
// in plain words and with none of the network's, the log has one Warn line
// with the network's words, the record says upstream_failed, and the approval
// stays for the same call.
func TestFileUploadServerLeaves(t *testing.T) {
	t.Parallel()
	const want = "Straza: the server of files closed the connection before it had the whole request, so the call did not run to its end. Try the call once more. If it fails again, tell the user."
	r := newFileRig(t, "", nil)
	f := zipFile(8_000_000)
	obj := f.object(1)
	msg := message("files__hold_up", `{"body":%f1}`, obj)
	id := r.approved(t, msg)
	for name, leave := range map[string]func(c *net.TCPConn){
		"it closes": func(*net.TCPConn) {},
		"it resets": func(c *net.TCPConn) { _ = c.SetLinger(0) },
		"it ends its side": func(c *net.TCPConn) {
			_ = c.CloseWrite()
			_, _ = io.Copy(io.Discard, c)
		},
	} {
		r.api.does(func(w http.ResponseWriter, req *http.Request, _ func() arrival) {
			_, _ = io.ReadFull(req.Body, make([]byte, 1<<20))
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				leave(c.(*net.TCPConn))
				_ = c.Close()
			}
		})
		before, lines := len(r.records(t, ofTool("hold_up"))), len(r.log.String())
		ans, err := r.carry(msg, []filesend.File{obj}, contents(f)).do(t.Context(), t)
		if err != nil || ans.status != http.StatusOK || ans.code != -32000 || ans.message != want {
			t.Errorf("%s: the upload answered %d %s %v, want %q", name, ans.status, ans.raw, err, want)
		}
		r.idle(t)
		checkEnd(t, r.records(t, ofTool("hold_up"))[before:], []map[string]any{recordOf("body", obj)}, "error", "upstream_failed", 0)
		if r.used(t, id) {
			t.Errorf("%s: the approval is used", name)
		}
		logged := 0
		for line := range strings.Lines(r.log.String()[lines:]) {
			var rec map[string]any
			if json.Unmarshal([]byte(line), &rec) != nil || !strings.Contains(line, "closed the connection before it had the whole request") {
				continue
			}
			logged++
			if cause, _ := rec["cause"].(string); rec["level"] != "WARN" || !strings.Contains(cause, "whole request: Post ") {
				t.Errorf("%s: the log line is %s", name, line)
			}
		}
		if logged != 1 {
			t.Errorf("%s: the log has %d lines about it, want 1", name, logged)
		}
	}
	r.api.does(nil)
	if ans, err := r.carry(msg, []filesend.File{obj}, contents(f)).do(t.Context(), t); err != nil || ans.text != "stored" || !r.used(t, id) {
		t.Errorf("the same call after that answered %s %v", ans.raw, err)
	}
}

// TestFileOneByteOver pins the refusal of a file whose size reads as the
// limit does in the short words: both stand there in bytes.
func TestFileOneByteOver(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	f := sending{"a.txt", "text/plain", strings.Repeat("a", 1001)}
	const want = `The file "a.txt" is text/plain with 1,001 bytes, and the tool files__form_up takes every type up to 1,000 bytes. Nothing was sent. Give another file.`
	if ans := r.describe(t, message("files__form_up", `{"body":{"comment":"c","file":%f1}}`, f.object(1))); ans.text != want {
		t.Errorf("a file one byte over the limit answered %s, want %q", ans.raw, want)
	}
}

// TestFileUploadBesidePublishes pins that a pipeline which publishes the
// unchanged document of a server again and again stops no upload to it: the
// server that runs stays, so every look at it finds the document, and with it
// the check at the end of a file.
func TestFileUploadBesidePublishes(t *testing.T) {
	t.Parallel()
	const limits = "  limits: {rps: 10000}\n"
	r := newFileRig(t, limits, nil)
	grantAdmin(t, r.app, mkHuman(t, r.app, "root").ID)
	root := loginDeviceFlow(t, r.base, "root", "hunter2!")
	served := r.app.manager.ServedDocument("files")
	var over atomic.Bool
	var looks, others int
	watched, published := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		for ; !over.Load(); looks++ {
			if r.app.manager.ServedDocument("files") != served {
				others++
			}
			time.Sleep(50 * time.Microsecond)
		}
	}()
	go func() {
		defer close(published)
		for range 10 {
			code, out, _ := adminBytes(t, http.MethodPost, r.base+"/v1/admin/apps", root, "application/yaml", []byte(filesDoc(r.api.URL, limits)))
			if code != http.StatusOK && code != http.StatusCreated {
				t.Errorf("the publish answered %d %s", code, out)
			}
		}
		over.Store(true)
	}()
	f, uploads := zipFile(300_000), 0
	for ; !over.Load(); uploads++ {
		if ans := r.upload(t, "files__raw_up", f); ans.text != "stored" {
			t.Errorf("the upload %d answered %s", uploads, ans.raw)
		}
	}
	<-published
	if <-watched; served == "" || others != 0 || looks < 100 || uploads < 3 {
		t.Errorf("%d of %d looks beside %d uploads found another document or none", others, looks, uploads)
	}
}
