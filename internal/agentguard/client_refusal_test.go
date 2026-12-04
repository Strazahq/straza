package agentguard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/oidcflow"
	"github.com/strazahq/straza/internal/policy"
)

// TestRefusalCarriesTheReason pins how a refused request reaches the
// person: a strazad refusal by its error sentence, an OAuth refusal by its
// description, else its error code, and a body that says nothing by its
// HTTP status. straza enroll's device sign-in start rides this path.
func TestRefusalCarriesTheReason(t *testing.T) {
	const (
		tooMany       = "Too many sign-in starts from this address. Wait a few seconds and sign in again."
		clientRefused = "client_id must be straza, strazactl or console, the Straza programs this server signs in. Start the sign-in again with straza enroll or strazactl login."
	)
	cases := []struct {
		name    string
		status  int
		body    string
		wantMsg string
	}{
		{name: "a strazad refusal", status: http.StatusTooManyRequests,
			body: `{"error":"` + tooMany + `"}`, wantMsg: tooMany},
		{name: "an OAuth refusal with a description", status: http.StatusBadRequest,
			body: `{"error":"invalid_client","error_description":"` + clientRefused + `"}`, wantMsg: clientRefused},
		{name: "an OAuth refusal without a description", status: http.StatusServiceUnavailable,
			body: `{"error":"temporarily_unavailable"}`, wantMsg: "temporarily_unavailable"},
		{name: "a body that is not JSON", status: http.StatusBadGateway,
			body: `<html>bad gateway</html>`, wantMsg: "HTTP 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			c := NewClient(srv.URL)
			_, err := c.StartDeviceFlow(context.Background(), oidcflow.Builtin(srv.URL, "straza"))
			var refused *StatusError
			if !errors.As(err, &refused) {
				t.Fatalf("StartDeviceFlow error = %v, want a *StatusError", err)
			}
			if refused.Status != tc.status || refused.Msg != tc.wantMsg {
				t.Errorf("StatusError = %d %q, want %d %q", refused.Status, refused.Msg, tc.status, tc.wantMsg)
			}
		})
	}
}

// TestRefusalCarriesRetryAfter pins the wait a refusal's Retry-After names
// in whole seconds, and 0 for no header, a date, a negative count and a
// count past 32 bits, which a Duration could not hold.
func TestRefusalCarriesRetryAfter(t *testing.T) {
	cases := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{"seconds", "2", 2 * time.Second},
		{"a minute", "60", time.Minute},
		{"no header", "", 0},
		{"a date", "Wed, 21 Oct 2026 07:28:00 GMT", 0},
		{"a negative count", "-1", 0},
		{"a count past 32 bits", "99999999999", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			t.Cleanup(srv.Close)
			_, err := NewClient(srv.URL).Decide(context.Background(), "tok", policy.Event{Kind: policy.EventToolPre}, "", "", nil)
			var refused *StatusError
			if !errors.As(err, &refused) || refused.Status != http.StatusTooManyRequests {
				t.Fatalf("Decide error = %v, want a 429 *StatusError", err)
			}
			if refused.RetryAfter != tc.want {
				t.Errorf("RetryAfter = %v, want %v", refused.RetryAfter, tc.want)
			}
		})
	}
}
