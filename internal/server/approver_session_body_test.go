package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// lateBody is a request body of which nothing arrives before arrive ran.
type lateBody struct {
	io.Reader
	arrive func()
}

func (b *lateBody) Read(p []byte) (int, error) {
	if b.arrive != nil {
		b.arrive()
		b.arrive = nil
	}
	return b.Reader.Read(p)
}

// TestBrowserSessionJudgedAfterBody pins that a browser's session is judged
// once the whole body is there: what ends the session while the body is on
// its way refuses the request, on both routes that take one. A phone is
// judged as before.
func TestBrowserSessionJudgedAfterBody(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	kim := seedIdentity(t, app)
	ctx := context.Background()
	for _, tc := range []struct {
		name, platform string
		meanwhile      func(t *testing.T, sid string)
		decide, device int
		code           string
	}{
		{"nothing happens", "browser", func(*testing.T, string) {}, http.StatusOK, http.StatusForbidden, codeNotAuthorized},
		{"the person signs out", "browser", func(t *testing.T, sid string) {
			if err := app.store.Sessions().SetStatus(ctx, sid, store.SessionRevoked); err != nil {
				t.Error(err)
			}
		}, http.StatusUnauthorized, http.StatusUnauthorized, codeSessionRequired},
		{"an admin revokes the session", "browser", func(_ *testing.T, sid string) { app.denylist.revokeSession(sid) },
			http.StatusUnauthorized, http.StatusUnauthorized, codeSessionRequired},
		{"a phone, whose person signs out in a browser", "android", func(_ *testing.T, sid string) { app.denylist.revokeSession(sid) },
			http.StatusOK, http.StatusNotFound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestOf(t, app, "late "+tc.name)
			dev := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: tc.platform}, time.Hour)
			ch := "late-" + dev.ID
			insertChallenge(t, app, dev.ID, rec.ID, ch)
			call := func(path string, body any) (int, map[string]any) {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				sid, tok := storedSession(t, app, kim.ID, "", "self-service")
				req := httptest.NewRequest("POST", path, &lateBody{Reader: bytes.NewReader(raw), arrive: func() { tc.meanwhile(t, sid) }})
				req.Header.Set("Authorization", "Bearer "+dev.token)
				for k, v := range withSession(tok) {
					req.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				app.http.Handler.ServeHTTP(w, req)
				var out map[string]any
				_ = json.Unmarshal(w.Body.Bytes(), &out)
				return w.Code, out
			}
			code, out := call("/v1/approver/device-requests/apd_none", map[string]any{"verdict": "allow", "ts": time.Now().Unix(), "signature": "AA=="})
			if got, _ := out["code"].(string); code != tc.device || got != tc.code {
				t.Errorf("device-requests/{id} = %d %v, want %d %q", code, out, tc.device, tc.code)
			}
			if code, out := call("/v1/approver/decide", approveBody(t, dev.priv, rec.ID, ch)); code != tc.decide {
				t.Errorf("decide = %d %v, want %d", code, out, tc.decide)
			}
			want := approval.StatePending
			if tc.decide == http.StatusOK {
				want = approval.StateApproved
			}
			if got, err := app.approval.Get(ctx, rec.ID); err != nil || got.State != want {
				t.Errorf("the request reads %q %v, want %s", got.State, err, want)
			}
		})
	}
}

// TestBrowserDecideBodyBounds pins that a browser's body has the bound and
// the answers of a phone's, and that a browser without a session reads
// session_required whatever its body holds.
func TestBrowserDecideBodyBounds(t *testing.T) {
	t.Parallel()
	const limit = 4096
	app, base := testApp(t, func(c *config.Config) { c.Server.MaxBodyBytes = limit })
	kim := seedIdentity(t, app)
	own := signedInAs(t, app, kim.ID)
	for _, tc := range []struct{ name, body string }{
		{"a body over the bound", `{"request_id":"` + strings.Repeat("a", 2*limit) + `"}`},
		{"a body cut short", `{"request_id":"a`},
		{"no body", ""},
	} {
		for _, dev := range []struct{ platform, session string }{{"android", ""}, {"browser", own}, {"browser", ""}} {
			row := putDevice(t, app, store.ApproverDevice{UserID: kim.ID, Platform: dev.platform}, time.Hour)
			req, err := http.NewRequest("POST", base+"/v1/approver/decide", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+row.token)
			for k, v := range withSession(dev.session) {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			_ = resp.Body.Close()
			if dev.platform == "browser" && dev.session == "" {
				requireSessionRefusal(t, tc.name, resp.StatusCode, out, http.StatusUnauthorized, "session_required", sessionRequiredSays)
				continue
			}
			if resp.StatusCode != http.StatusBadRequest || out["error"] != "malformed JSON body" {
				t.Errorf("%s from %s = %d %v, want 400 malformed JSON body", tc.name, dev.platform, resp.StatusCode, out)
			}
		}
	}
}
