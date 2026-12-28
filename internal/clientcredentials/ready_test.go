package clientcredentials

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
)

// TestReadyKnowsWhatNeedsNoRequest pins that Ready answers, in Token's words
// and without a request to the provider, every refusal that this process
// knows by itself, and nil when only the provider can tell or a token is in
// memory.
func TestReadyKnowsWhatNeedsNoRequest(t *testing.T) {
	refuse := func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
	}
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, r *rig, q *Request)
		want string // in the refusal, "" for none
	}{
		{"nothing asked yet", func(*testing.T, *rig, *Request) {}, ""},
		{"a request that names no session", func(_ *testing.T, _ *rig, q *Request) { q.Session = "" }, "which agent, server or session"},
		{"a provider without the settings", func(_ *testing.T, _ *rig, q *Request) { q.Provider = "okta" }, "the provider okta has no clientCredentials settings"},
		{"no key that signs", func(_ *testing.T, r *rig, _ *Request) { r.signer.err = authn.ErrNoAssertionKey }, "has no client assertion key that signs"},
		{"the keys not read for too long", func(_ *testing.T, r *rig, _ *Request) { r.signer.err = authn.ErrAssertionKeysStale }, "lost contact with its key store"},
		{"a key that is only staged", func(_ *testing.T, r *rig, _ *Request) { r.signer.err = &authn.StagedKeyError{KID: "k-1"} }, "key k-1 is staged"},
		{"a signature that fails for another reason", func(_ *testing.T, r *rig, _ *Request) { r.signer.err = errors.New("boom") }, "could not sign the client assertion"},
		{"the pause after a refusal", func(t *testing.T, r *rig, q *Request) {
			r.idp.setHandler(refuse)
			if _, err := r.tokens.Token(bg, *q); err == nil {
				t.Fatal("the refused client got a token")
			}
		}, "Straza asks keycloak again in 1 seconds."},
		{"the pause is over", func(t *testing.T, r *rig, q *Request) {
			r.idp.setHandler(refuse)
			_, _ = r.tokens.Token(bg, *q)
			r.idp.setHandler(nil)
			r.clock.add(time.Second)
		}, ""},
		{"a live token, and no key that signs since", func(t *testing.T, r *rig, q *Request) {
			if _, err := r.tokens.Token(bg, *q); err != nil {
				t.Fatal(err)
			}
			r.signer.err = authn.ErrNoAssertionKey
		}, ""},
		{"an expired token, and no key that signs since", func(t *testing.T, r *rig, q *Request) {
			if _, err := r.tokens.Token(bg, *q); err != nil {
				t.Fatal(err)
			}
			r.clock.add(time.Hour)
			r.signer.err = authn.ErrNoAssertionKey
		}, "has no client assertion key that signs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, q := newRig(t), sam()
			tc.prep(t, r, &q)
			asked := r.idp.requests.Load()
			err := r.tokens.Ready(q)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Ready = %v, want %q", err, tc.want)
			}
			if n := r.idp.requests.Load() - asked; n != 0 {
				t.Errorf("Ready made %d requests, want none", n)
			}
			token, tokenErr := r.tokens.Token(bg, q)
			if err != nil && (tokenErr == nil || tokenErr.Error() != err.Error()) || err == nil && token == "" {
				t.Errorf("Token = %q, %v after Ready answered %v, want the same words", token, tokenErr, err)
			}
		})
	}
}

// TestReadyOnEntra pins Ready on a provider that runs the Entra exchange: an
// agent without an Entra agent identity is refused, and so is every agent
// while the blueprint's certificate cannot sign, with no request to Entra.
func TestReadyOnEntra(t *testing.T) {
	r := newEntraRig(t)
	unmapped := entraSam()
	unmapped.EntraAgentID = ""
	check := func(when string, q Request, want string) {
		t.Helper()
		err := r.tokens.Ready(q)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s Ready = %v, want %q", when, err, want)
		}
	}
	check("without an agent identity", unmapped, "The agent has no Entra agent identity on its Straza record.")
	check("with one", entraSam(), "")
	r.signer.err = &authn.StagedKeyError{KID: "k-1"}
	check("with a staged key", entraSam(), "to the Entra blueprint "+testBlueprint)
	r.signer.err = &authn.CertificateExpiredError{KID: "k-1", NotAfter: r.clock.now()}
	check("with an expired certificate", entraSam(), "The certificate of client assertion key k-1 expired")
	if n := len(r.entra.asked()); n != 0 {
		t.Errorf("Ready made %d requests to Entra, want none", n)
	}
}
