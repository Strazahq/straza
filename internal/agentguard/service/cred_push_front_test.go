package service

import (
	"io"
	"log/slog"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// inFrontLine is the log line of a push stream that something in front of
// strazad refused.
const inFrontLine = "something in front of strazad refused the push stream, so a revocation of a session here reaches it at its next " +
	"renewal, and a lock of its user or device with the next audit upload. Let GET /v1/push through to strazad"

// proxyPage is the body of a proxy's own refusal.
const proxyPage = "<html><body>403 Forbidden</body></html>"

// TestPushStreamRefused pins which refusal of a push stream renews the
// session. strazad refuses the stream of a revoked session with a 401, and
// that one has to renew at once, also when a proxy replaced its text. A 403
// comes from something in front of strazad unless it carries a sentence of
// strazad, so it renews nothing however often the stream is opened again, and
// the log says so once.
func TestPushStreamRefused(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
		renews bool
	}{
		{"strazad's 401 of a revoked session", http.StatusUnauthorized, `{"error":"session revoked"}`, true},
		{"strazad's 401 of a token it does not take", http.StatusUnauthorized, `{"error":"session token rejected"}`, true},
		{"a 401 whose text a proxy replaced", http.StatusUnauthorized, proxyPage, true},
		{"a 403 with a sentence of strazad", http.StatusForbidden, `{"error":"` + identityRefusal + `"}`, true},
		{"a proxy's 403 page", http.StatusForbidden, proxyPage, false},
		{"a proxy's 403 in JSON", http.StatusForbidden, `{"error":"forbidden","error_description":"blocked by policy 1142"}`, false},
		{"a proxy's 403 that quotes strazad", http.StatusForbidden, `{"error":"blocked Straza: not allowed"}`, false},
		{"a proxy's 403 with no body", http.StatusForbidden, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				connects, renewals := 0, 0
				s, a, hs := bubbleStore(t, func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == "/v1/push" {
						connects++
						return answerWith(req, row.status, row.body), nil
					}
					renewals++
					return answerWith(req, http.StatusForbidden, `{"error":"`+identityRefusal+`"}`), nil
				})
				logs := &rigLog{}
				s.log = slog.New(slog.NewJSONHandler(logs, nil))
				s.startPush(a, hs)
				time.Sleep(91 * time.Second)
				synctest.Wait()
				lines := loggedAt(t, &credRig{logs: logs}, "WARN", inFrontLine)
				if row.renews {
					if connects != 1 || renewals != 1 || a.revocation(hs) != identityReason || len(lines) != 0 {
						t.Fatalf("%d connects, %d renewals, revoked for %q, log %q, want one connect that renews at once and revokes the window",
							connects, renewals, a.revocation(hs), logs.messages())
					}
					return
				}
				if connects < 4 || renewals != 0 || a.revocation(hs) != "" {
					t.Fatalf("%d connects, %d renewals, revoked for %q, want the stream opened again and nothing renewed", connects, renewals, a.revocation(hs))
				}
				if len(lines) != 1 || lines[0]["uid"] != a.uid || lines[0]["status"] != float64(http.StatusForbidden) || len(logs.messages()) != 1 {
					t.Fatalf("log %v of %q, want one line with the uid and the status", lines, logs.messages())
				}

				time.Sleep(25 * time.Minute)
				hs.stopPush()
				synctest.Wait()
				lines = loggedAt(t, &credRig{logs: logs}, "WARN", inFrontLine)
				if len(lines) != 3 || renewals != 0 {
					t.Fatalf("%d lines and %d renewals after 26 minutes of refusals, want 3 lines", len(lines), renewals)
				}
				told := len(lines) + int(lines[1]["left_out"].(float64)) + int(lines[2]["left_out"].(float64))
				if told < 20 || told > connects {
					t.Errorf("the lines account for %d of %d refusals", told, connects)
				}
			})
		})
	}
}

// stuckBody is the body of an answer that never comes to its end.
type stuckBody struct{ req *http.Request }

func (b stuckBody) Read([]byte) (int, error) {
	<-b.req.Context().Done()
	return 0, b.req.Context().Err()
}

func (stuckBody) Close() error { return nil }

// TestPushRefusalThatNeverEnds pins that a refusal whose body does not end
// holds the stream's loop for as long as the wait for its headers may take,
// and that it counts as one of something in front of strazad.
func TestPushRefusalThatNeverEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connects, renewals := 0, 0
		s, a, hs := bubbleStore(t, func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/v1/push" {
				renewals++
				return answerWith(req, http.StatusForbidden, "{}"), nil
			}
			connects++
			resp := answerWith(req, http.StatusForbidden, "")
			resp.Body = io.ReadCloser(stuckBody{req})
			return resp, nil
		})
		s.startPush(a, hs)
		time.Sleep(2 * time.Minute)
		hs.stopPush()
		synctest.Wait()
		if connects < 3 || renewals != 0 || a.revocation(hs) != "" {
			t.Errorf("%d connects, %d renewals, revoked for %q, want the stream asked for again and nothing renewed", connects, renewals, a.revocation(hs))
		}
	})
}
