package service

import (
	"context"
	"net/http"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// uploadBase returns the transport that the request of ctx goes out on when
// its body carries files, and nil for every other request. Such a body is
// never read before it is sent, because it can hold gigabytes.
func uploadBase(ctx context.Context) http.RoundTripper {
	base, _ := ctx.Value(uploadKey).(http.RoundTripper)
	return base
}

// UploadTransport sends one request that carries files for ses.
func (s *credStore) UploadTransport(ses Session) http.RoundTripper {
	return uploadTransport{sessionTransport{s: s, ses: ses}}
}

// uploadTransport is the RoundTripper UploadTransport returns.
type uploadTransport struct{ sessionTransport }

// RoundTrip sends req as sessionTransport does, with its body once.
func (t uploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.sessionTransport.RoundTrip(req.WithContext(context.WithValue(req.Context(), uploadKey, newUploadBase())))
}

// newUploadBase returns a transport for one request with files. Its connection
// is its own, so a slow API behind strazad holds up no other request of this
// machine.
func newUploadBase() http.RoundTripper {
	return localapi.UploadTransport(http.DefaultTransport.(*http.Transport).Clone())
}

// FileSession returns the session id of c for h, as Session gives it to c.
func (s *credStore) FileSession(c Caller, h localapi.Harness, id string) (Session, bool) {
	a := s.account(c.UID)
	var own *heldSession
	if h.Session == "" {
		own = a.processWindow(h.Name, c.Process)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, hs := range a.sessions {
		if k.name != h.Name || hs.s.ID != id {
			continue
		}
		ses := hs.s
		ses.CallerVersion = h.Version
		// A caller that named no window renews that of its process alone.
		ses.ByProcess = hs == own
		ses.Nameless = h.Session == "" && !ses.ByProcess
		return ses, true
	}
	return Session{}, false
}
