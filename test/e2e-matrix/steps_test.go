package e2ematrix

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestBodyAfter pins the bodyAfter assertion of an admin or scim step: the
// value at each path must be an RFC 3339 time later than the one given,
// compared as times and not as text, and a missing or unreadable value
// fails the step.
func TestBodyAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"last_seen":"2026-11-21T10:03:10.25Z","started_at":"2026-11-21T10:00:00Z","status":"active"}]`))
	}))
	defer srv.Close()
	s := &scenarioRun{stack: &stack{server: &strazad{URL: srv.URL}}}
	cases := []struct {
		name   string
		after  map[string]any
		pass   bool
		detail string
	}{
		{"a later time", map[string]any{"0.last_seen": "2026-11-21T10:00:10.5Z"}, true, ""},
		{"the same time", map[string]any{"0.last_seen": "2026-11-21T10:03:10.25Z"}, false, "want a time later than 2026-11-21T10:03:10.25Z"},
		{"the same time in another zone", map[string]any{"0.last_seen": "2026-11-21T11:03:10.25+01:00"}, false, "want a time later than"},
		{"a later reference", map[string]any{"0.last_seen": "2026-11-21T10:04:00Z"}, false, "body.0.last_seen = 2026-11-21T10:03:10.25Z"},
		{"a whole second is earlier than a fraction past it", map[string]any{"0.started_at": "2026-11-21T10:00:00.5Z"}, false, "want a time later than"},
		{"a path the answer lacks", map[string]any{"1.last_seen": "2026-11-21T10:00:00Z"}, false, "body.1.last_seen = , want a time later than"},
		{"a value that is not a time", map[string]any{"0.status": "2026-11-21T10:00:00Z"}, false, "body.0.status = active"},
		{"a reference that is not a time", map[string]any{"0.last_seen": "soon"}, false, "want a time later than soon"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, err := s.httpStep(context.Background(), map[string]any{"method": "GET", "path": "/v1/admin/sessions"},
				map[string]any{"status": 200, "bodyAfter": tc.after}, "")
			if err != nil {
				t.Fatal(err)
			}
			if a.ok != tc.pass || !strings.Contains(a.detail, tc.detail) {
				t.Fatalf("httpStep with bodyAfter %v = %v %q, want %v and a detail with %q", tc.after, a.ok, a.detail, tc.pass, tc.detail)
			}
		})
	}
}

// TestApproverDecideSession pins who an approver decide step is to strazad:
// it checks the person in as the self-service page does, reads the queue
// with the browser's approver token and that session, and decides with both.
// signedOut leaves the session out of the decision alone, which carries a
// signature over a real challenge all the same.
func TestApproverDecideSession(t *testing.T) {
	type sent struct{ route, bearer, session string }
	for _, tc := range []struct {
		name   string
		args   map[string]any
		want   map[string]any
		decide sent
	}{
		{"signed in", map[string]any{}, map[string]any{"status": 200, "body": map[string]any{"state": "approved"}},
			sent{"POST /v1/approver/decide", "Bearer device-token", "person-session"}},
		{"signed out", map[string]any{"signedOut": true}, map[string]any{"status": 401, "body": map[string]any{"code": "session_required"}},
			sent{"POST /v1/approver/decide", "Bearer device-token", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []sent
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				c := sent{r.Method + " " + r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Straza-Session")}
				calls = append(calls, c)
				switch {
				case r.URL.Path == "/v1/checkin":
					harness, _ := body["harness"].(map[string]any)
					if body["id_token"] != "kim-login" || harness["name"] != "self-service" {
						t.Errorf("check-in body = %v, want kim's login under self-service", body)
					}
					_, _ = w.Write([]byte(`{"session_token":"person-session","user":"kim"}`))
				case c.session != "person-session":
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"code":"session_required"}`))
				case r.URL.Path == "/v1/approver/pending":
					_, _ = w.Write([]byte(`[{"id":"apr-1","challenge":"nonce-1"}]`))
				default:
					if body["challenge"] != "nonce-1" || body["signature"] == "" {
						t.Errorf("decision = %v, want one signed over the challenge", body)
					}
					_, _ = w.Write([]byte(`{"state":"approved"}`))
				}
			}))
			defer srv.Close()
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			s := &scenarioRun{stack: &stack{server: &strazad{URL: srv.URL}}, tokens: map[string]string{"kim": "kim-login"},
				approvers: map[string]*approverDevice{"kim": {key: key, token: "device-token"}}}
			args := map[string]any{"as": "kim", "action": "decide", "request": "apr-1", "verdict": "approve"}
			for k, v := range tc.args {
				args[k] = v
			}
			a, err := s.approverStep(context.Background(), args, tc.want)
			if err != nil || !a.ok {
				t.Fatalf("approverStep = %v %q, %v", a.ok, a.detail, err)
			}
			want := []sent{{"POST /v1/checkin", "", ""}, {"GET /v1/approver/pending", "Bearer device-token", "person-session"}, tc.decide}
			if !slices.Equal(calls, want) {
				t.Errorf("calls = %v, want %v", calls, want)
			}
		})
	}
}
