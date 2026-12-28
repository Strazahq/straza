package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// signInFaultStore cancels an armed request context right after the issuer
// read the break-glass row, and fails outbox inserts while failInserts is
// set.
type signInFaultStore struct {
	store.Store
	mu          sync.Mutex
	cancel      context.CancelFunc
	failInserts bool
	failed      int
}

func (s *signInFaultStore) Users() store.UserRepo { return signInFaultUsers{s.Store.Users(), s} }
func (s *signInFaultStore) Outbox() store.OutboxRepo {
	return signInFaultOutbox{s.Store.Outbox(), s}
}

type signInFaultUsers struct {
	store.UserRepo
	s *signInFaultStore
}

func (u signInFaultUsers) GetByUsernameAnyCase(ctx context.Context, name string) (store.User, error) {
	got, err := u.UserRepo.GetByUsernameAnyCase(ctx, name)
	u.s.mu.Lock()
	cancel := u.s.cancel
	u.s.mu.Unlock()
	if cancel != nil && name == BreakGlassUsername {
		cancel()
	}
	return got, err
}

type signInFaultOutbox struct {
	store.OutboxRepo
	s *signInFaultStore
}

func (o signInFaultOutbox) Insert(ctx context.Context, e store.OutboxEvent) (store.OutboxEvent, error) {
	o.s.mu.Lock()
	fail := o.s.failInserts
	if fail {
		o.s.failed++
	}
	o.s.mu.Unlock()
	if fail {
		return store.OutboxEvent{}, errors.New("the outbox refused the write")
	}
	return o.OutboxRepo.Insert(ctx, e)
}

// emergencyForm answers the break-glass form for page with password, and on
// the device page starts the grant it names through h.
func emergencyForm(t *testing.T, h http.Handler, page, password string) url.Values {
	t.Helper()
	form := url.Values{"username": {BreakGlassUsername}, "password": {password}}
	if page == "/oidc/authorize" {
		sum := sha256.Sum256([]byte("a verifier the test never sends"))
		for k, v := range map[string]string{
			"response_type": "code", "client_id": "straza", "redirect_uri": "http://127.0.0.1:43123/callback",
			"state": "s", "nonce": "n", "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]),
			"code_challenge_method": "S256",
		} {
			form.Set(k, v)
		}
		return form
	}
	req := httptest.NewRequest(http.MethodPost, "/oidc/device_authorization", strings.NewReader(url.Values{"client_id": {"straza"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var auth map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &auth); err != nil {
		t.Fatalf("device start: %v %s", err, rec.Body)
	}
	form.Set("user_code", auth["user_code"].(string))
	return form
}

// TestEmergencySignInRecordOutlivesTheRequest pins that the chained alarm
// of an emergency sign-in is written when the request's context ends right
// after the password check, and that a failing outbox does not fail the
// sign-in.
func TestEmergencySignInRecordOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	pages := []struct{ name, path string }{{"the authorize page", "/oidc/authorize"}, {"the device code page", "/oidc/device"}}
	for _, page := range pages {
		for _, mode := range []string{"the request's context ends", "the outbox fails"} {
			t.Run(page.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				var fs *signInFaultStore
				app, _ := testAppPreRun(t, []func(*App){func(a *App) {
					fs = &signInFaultStore{Store: a.store}
					a.store = fs
					a.http.Handler = a.routes()
				}})
				bg := setPasswordDirect(t, app, BreakGlassUsername, "vaulted-secret")
				h := app.http.Handler
				form := emergencyForm(t, h, page.path, "vaulted-secret")
				since := outboxSince(t, app)

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				fs.mu.Lock()
				if mode == "the request's context ends" {
					fs.cancel = cancel
				} else {
					fs.failInserts = true
				}
				fs.mu.Unlock()

				req := httptest.NewRequest(http.MethodPost, page.path, strings.NewReader(form.Encode())).WithContext(ctx)
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("User-Agent", strings.Repeat("\xc3\xa9", 400))
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				fs.mu.Lock()
				fs.cancel, fs.failInserts = nil, false
				failed := fs.failed
				fs.mu.Unlock()

				accepted := rec.Code == http.StatusSeeOther && strings.Contains(rec.Header().Get("Location"), "code=")
				if page.path == "/oidc/device" {
					accepted = strings.Contains(rec.Body.String(), "Signed in")
				}
				if !accepted {
					t.Fatalf("the sign-in was not accepted: %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body)
				}
				recs := since("straza.audit.authn", func(d map[string]any) bool { return d["via"] == "password" })
				alarms := since("straza.identity.updated", func(d map[string]any) bool { return d["action"] == "breakglass.login" })
				if mode == "the outbox fails" {
					if len(recs) != 0 || len(alarms) != 0 || failed < 4 {
						t.Fatalf("records %v alarms %v failed inserts %d, want none, none and 4", recs, alarms, failed)
					}
					return
				}
				if ctx.Err() == nil {
					t.Fatal("the request context was never cancelled, so the case proves nothing")
				}
				if len(recs) != 1 || len(alarms) != 1 {
					t.Fatalf("records %v alarms %v, want one each", recs, alarms)
				}
				d := recs[0]
				if d["outcome"] != "success" || d["user"] != BreakGlassUsername || d["userId"] != bg.ID || d["sourceIp"] != "192.0.2.1" {
					t.Errorf("record = %v", d)
				}
				ua, _ := d["userAgent"].(string)
				if len(ua) > maxUserAgentBytes+3 {
					t.Errorf("userAgent holds %d bytes", len(ua))
				}
				for _, k := range []string{"session", "harness", "reason", "actor", "actorId", "actorVia"} {
					if _, ok := d[k]; ok {
						t.Errorf("record carries %s: %v", k, d)
					}
				}
			})
		}
	}
}

// TestSignInCreatedRecordOutlivesTheRequest pins that the user.create
// record of a sign-in is written on a context that has ended, and that it
// replaces an actor the context already carries.
func TestSignInCreatedRecordOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t)
	ctx, cancel := context.WithCancel(withActor(context.Background(), auditActor{Name: "someone-else", ID: "other", Via: "api-token"}))
	cancel()
	app.signInCreated(ctx, store.User{ID: "u-1", Username: "dana"})
	var got []map[string]any
	for _, d := range adminAuditEvents(t, app) {
		if d["action"] == actionUserCreate {
			got = append(got, d)
		}
	}
	if len(got) != 1 {
		t.Fatalf("user.create records = %v, want 1", got)
	}
	d := got[0]
	if d["actor"] != "dana" || d["actorId"] != "u-1" || d["actorVia"] != "login" || d["origin"] != "sign-in" || d["target"] != "u-1" {
		t.Errorf("record = %v", d)
	}
}
