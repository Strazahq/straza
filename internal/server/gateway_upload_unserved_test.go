package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/secrets"
)

// stopFiles stops the server files as a replica does whose store says it is
// stopped.
func (r *fileRig) stopFiles(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := r.app.store.Apps().SetStatus(ctx, r.row.ID, "stopped"); err != nil {
		t.Error(err)
	}
	if err := r.app.manager.StopNamed(ctx, []string{"files"}, time.Now()); err != nil {
		t.Error(err)
	}
}

// pauseFiles pauses the server files as an administrator does.
func (r *fileRig) pauseFiles(t *testing.T) {
	t.Helper()
	if _, err := r.app.manager.Disable(context.Background(), "files"); err != nil {
		t.Error(err)
	}
}

// TestFileUploadLosesItsServer pins an upload whose server is paused or
// stopped, or loses its secret, before its last file is whole: the agent
// reads what changed in one sentence, which speaks of no approval, because
// the call may have none and an earlier file may have used it.
func TestFileUploadLosesItsServer(t *testing.T) {
	t.Parallel()
	gone, secret := fmt.Sprintf(accessText, "the server was stopped or changed"), fmt.Sprintf(accessText, "the credential that the call runs on was removed or replaced")
	remove := func(t *testing.T, r *fileRig) {
		if _, err := r.app.broker.Remove(context.Background(), r.row.ID, ""); err != nil {
			t.Error(err)
		}
	}
	eachUploadChange(t, []uploadChange{
		{"the server is paused", rolePool, func(t *testing.T, r *fileRig) { r.pauseFiles(t) }, gone, gone},
		{"the server is stopped", rolePool, func(t *testing.T, r *fileRig) { r.stopFiles(t) }, gone, gone},
		{"the secret is removed", rolePool, remove, secret, secret},
		{"the secret is removed and the server probed", rolePool, func(t *testing.T, r *fileRig) {
			remove(t, r)
			r.app.manager.SecretUpdated(context.Background(), r.row.ID)
		}, secret, secret},
	})
}

// TestFileUploadToAServerThatIsNotReady pins a server that is paused or
// stopped between the two requests of a call, on both endpoints: the request
// with the file reads why, as any call of that server does, no byte goes to
// the API, and the approval stays unused.
func TestFileUploadToAServerThatIsNotReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		change     func(*fileRig, *testing.T)
	}{{"paused", pausedText, (*fileRig).pauseFiles}, {"stopped", stoppedText, (*fileRig).stopFiles}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFileRig(t, "", nil)
			f := zipFile(1000)
			obj := f.object(1)
			id := r.approved(t, message("files__hold_up", `{"body":%f1}`, obj))
			tc.change(r, t)
			for url, tool := range map[string]string{"/mcp": "files__hold_up", "/mcp/files": "hold_up"} {
				s := r.carry(message(tool, `{"body":%f1}`, obj), []filesend.File{obj}, contents(f))
				s.url = r.base + url
				ans, err := s.do(t.Context(), t)
				if want := fmt.Sprintf(tc.text, "files") + callEndText; err != nil || ans.status != http.StatusOK || ans.code != -32602 || ans.message != want {
					t.Errorf("%s answered %s %v, want %q", url, ans.raw, err, want)
				}
			}
			if r.used(t, id) || len(r.api.take(t)) != 0 {
				t.Errorf("the approval is used = %v", r.used(t, id))
			}
			r.idle(t)
		})
	}
}

// TestFileUploadOutlivesASignIn pins a person's sign-in that runs out while
// the file is on its way. The call carries the token it began with, so it
// ends well, although a new call would be refused by then.
func TestFileUploadOutlivesASignIn(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, petTok, nil)
	ends := time.Now().Add(2 * time.Second)
	if _, err := r.app.broker.SetToken(t.Context(), r.row.ID, r.user.ID, "not-a-real-token", secrets.GrantMeta{ExpiresAt: &ends}); err != nil {
		t.Fatal(err)
	}
	f := zipFile(300_000)
	obj := f.object(1)
	msg := message("files__hold_up", `{"body":%f1}`, obj)
	id := r.approved(t, msg)
	g, open := gated(f.content, 1000)
	go func() {
		<-g.reached
		defer close(g.resume)
		r.moving(t, 1)
		time.Sleep(time.Until(ends) + 100*time.Millisecond)
	}()
	ans, err := r.carry(msg, []filesend.File{obj}, open).do(t.Context(), t)
	if err != nil || ans.text != "stored" || !r.used(t, id) || r.api.wholes(t) != 1 {
		t.Errorf("the upload answered %s %v, and the approval is used = %v", ans.raw, err, r.used(t, id))
	}
	if ans := r.describe(t, msg); ans.code == filesend.CodeSend || len(r.approvals(t)) != 1 {
		t.Errorf("a new call answered %s and opened %d requests, want it refused for the sign-in", ans.raw, len(r.approvals(t))-1)
	}
}
