package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/authn"
)

// leftWarning is the start of the one line a request leaves that its own
// caller ended.
const leftWarning = `level=WARN msg="the caller ended the request before strazad answered" correlation_id=`

// TestAnswersToACallerWhoLeft pins the log line of each way to answer that
// Straza is temporarily unavailable. A request whose own caller ended it
// leaves one warning in words of its own. Every other failure keeps its
// Error line: a store that is down, also when the caller has left, a time
// limit, and a cancellation inside strazad while the caller waits.
func TestAnswersToACallerWhoLeft(t *testing.T) {
	t.Parallel()
	app, _, _ := testAppFault(t)
	left, leave := context.WithCancel(context.Background())
	leave()
	late, end := context.WithTimeout(context.Background(), 0)
	defer end()
	canceled := fmt.Errorf("read the user: %w", context.Canceled)
	const inside = "something inside strazad was cancelled while the caller waits"
	causes := []struct {
		name string
		ctx  context.Context
		err  error
		warn bool
	}{
		{"the caller left", left, canceled, true},
		{"the caller left while strazad waited for the provider's keys", left, &authn.ProviderUnavailableError{Err: canceled}, true},
		{"the database is down and the caller left", left, pgDown, false},
		{"the caller left and the cause is another", left, errors.New("boom"), false},
		{"the time of the request ran out", late, fmt.Errorf("read the user: %w", context.DeadlineExceeded), false},
		{"the database is down", context.Background(), pgDown, false},
		{inside, context.Background(), canceled, false},
	}
	for name, answer := range map[string]func(a *App, w http.ResponseWriter, r *http.Request, err error){
		"answerOutage": func(a *App, w http.ResponseWriter, r *http.Request, err error) { a.answerOutage(w, r, "lane", err) },
		"answerOutageCode": func(a *App, w http.ResponseWriter, r *http.Request, err error) {
			a.answerOutageCode(w, r, "lane", err)
		},
		"answerServiceOutageCode": func(a *App, w http.ResponseWriter, r *http.Request, err error) {
			a.answerServiceOutageCode(w, r, "lane", fmt.Errorf("%w: %w", approval.ErrStoreUnavailable, err))
		},
		"answerApproverStoreFailure": func(a *App, w http.ResponseWriter, r *http.Request, err error) {
			a.answerApproverStoreFailure(w, r, "lane", err)
		},
		"answerStoreOutage": func(a *App, w http.ResponseWriter, r *http.Request, err error) { a.answerStoreOutage(w, r, err) },
	} {
		for _, tc := range causes {
			if tc.name == inside && strings.HasPrefix(name, "answerOutage") {
				continue // the database answers, so these two leave the answer to their caller
			}
			log, buf := captureLogger()
			a := &App{store: app.store, cfg: app.cfg, log: log}
			w := httptest.NewRecorder()
			answer(a, w, httptest.NewRequest(http.MethodGet, "/v1/lane", nil).WithContext(ctxWithCapture(tc.ctx, log, "ref-1")), tc.err)
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != 1 || strings.Contains(lines[0], leftWarning+"ref-1") != tc.warn || strings.Contains(lines[0], "level=ERROR") == tc.warn {
				t.Errorf("%s, %s: the log holds %q, want one line, a warning %t", name, tc.name, lines, tc.warn)
			}
			if !strings.Contains(lines[0], "cause=") || w.Code < http.StatusInternalServerError {
				t.Errorf("%s, %s: answered %d with the line %q, want a 5xx and its cause", name, tc.name, w.Code, lines[0])
			}
		}
	}
}

// TestSignInWhoseCallerLeft pins the routes that a person who closes the
// window leaves behind: no Error line and one warning, and an Error line for
// the same request while the database is down.
func TestSignInWhoseCallerLeft(t *testing.T) {
	t.Parallel()
	log, buf := captureLogger()
	app, base, fs := testAppFaultLog(t, log)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	idToken := loginDeviceFlow(t, base, "kim", "hunter2!")
	session, _ := checkinToken(t, app, base)
	_, deviceID, approver := enrollApprover(t, app, kim.ID)
	harness := map[string]string{"name": "console", "version": "1.0"}

	for _, tc := range []struct {
		route, path, bearer, repo string
		body                      any
	}{
		{"POST /v1/checkin", "/v1/checkin", "", "users", map[string]any{"id_token": idToken, "harness": harness}},
		{"POST /v1/checkin", "/v1/checkin", "", "sessions", map[string]any{"session_token": session, "harness": harness}},
		{"POST /v1/enroll", "/v1/enroll", "", "users", map[string]any{"id_token": idToken, "client_kind": "human", "device": map[string]string{"name": "kim-laptop", "platform": "linux", "fingerprint": "sha256:fp-left"}}},
		{"GET /v1/admin/roles", "/v1/admin/roles", session, "sessions", nil},
		{"POST /v1/admin/roles", "/v1/admin/roles", session, "sessions", map[string]any{"name": "left"}},
		{"POST /v1/approvals/self/enroll-token", "/v1/approvals/self/enroll-token", session, "sessions", map[string]any{}},
		{"GET /v1/approver/pending", "/v1/approver/pending?scope=decidable", approver, "approvers", nil},
		{"POST /v1/approver/refresh/challenge", "/v1/approver/refresh/challenge", "", "approvers", map[string]any{"approver_device_id": deviceID}},
	} {
		for _, down := range []bool{false, true} {
			name := fmt.Sprintf("%s reading %s, database down %t", tc.route, tc.repo, down)
			if down {
				fs.arm(tc.repo, pgDown)
			}
			raw, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			ctx, leave := context.WithCancel(context.Background())
			leave()
			req := httptest.NewRequest(strings.Fields(tc.route)[0], tc.path, bytes.NewReader(raw)).WithContext(ctx)
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			before := httpErrorCounter(t, app, tc.route, "503")
			buf.Reset()
			w := httptest.NewRecorder()
			app.http.Handler.ServeHTTP(w, req)
			fs.disarm()

			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), loginOutageBody) {
				t.Errorf("%s answered %d %s, want 503 with the outage sentence", name, w.Code, w.Body)
			}
			id := w.Header().Get("X-Request-Id")
			if warned := strings.Count(buf.String(), leftWarning+id); warned != map[bool]int{false: 1, true: 0}[down] {
				t.Errorf("%s left %d warnings of a caller who left:\n%s", name, warned, buf)
			}
			if down {
				assertOneErrorWithCorrelation(t, buf, http.StatusServiceUnavailable, id)
			} else if recs := errorRecords(buf); len(recs) != 0 {
				t.Errorf("%s left Error lines: %q", name, recs)
			}
			if got := httpErrorCounter(t, app, tc.route, "503") - before; got != 1 {
				t.Errorf("%s counted %v times in straza_http_errors_total, want once, as each line of the log", name, got)
			}
		}
	}
}
