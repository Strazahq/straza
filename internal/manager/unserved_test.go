package manager

import (
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestUnserved pins why a server serves no tools, for every runtime and
// state. A degraded server whose tools were read once is served, and one
// whose tools never were is not, whatever its status says.
func TestUnserved(t *testing.T) {
	remote := func(mf Manifest) Runtime {
		return NewRemoteRuntime("github", RemoteSpec{URL: "http://127.0.0.1:9/mcp"}, nil, nil)
	}
	none := func(Manifest) Runtime { return nil }
	stored := &Secret{ID: "shared-1", Value: "not-a-real-secret"}
	for _, tc := range []struct {
		name, kind, runtime, status string
		rt                          func(Manifest) Runtime
		secret                      *Secret
		listed, paused              bool
		want                        Unserved
	}{
		{"running with tools", CredentialNone, RuntimeRemote, StatusRunning, remote, nil, true, false, ""},
		{"degraded with the tools of before", CredentialStatic, RuntimeRemote, StatusDegraded, remote, nil, true, false, ""},
		{"remote, never read, no secret", CredentialStatic, RuntimeRemote, StatusDegraded, remote, nil, false, false, UnservedNoSecret},
		{"remote, never read, with a secret", CredentialStatic, RuntimeRemote, StatusDegraded, remote, stored, false, false, UnservedUnread},
		{"remote, never read, needs no secret", CredentialNone, RuntimeRemote, StatusDegraded, remote, nil, false, false, UnservedUnread},
		{"remote, never read, each caller brings a token", CredentialToken, RuntimeRemote, StatusDegraded, remote, nil, false, false, UnservedUnread},
		{"remote, starting", CredentialNone, RuntimeRemote, StatusStarting, remote, nil, false, false, UnservedNotRunning},
		{"remote, failed", CredentialNone, RuntimeRemote, StatusFailed, remote, nil, true, false, UnservedNotRunning},
		{"remote, whose manifest lacks its block", CredentialNone, RuntimeRemote, StatusDegraded, none, nil, false, false, UnservedNotRunning},
		{"command, waiting for its secret", CredentialStatic, RuntimeCommand, StatusPending, none, nil, false, false, UnservedNoSecret},
		{"command, never read", CredentialStatic, RuntimeCommand, StatusDegraded, remote, stored, false, false, UnservedNotRunning},
		{"command, refused by the profile", CredentialStatic, RuntimeCommand, StatusDegraded, none, nil, false, false, UnservedNotRunning},
		{"paused while it waits", CredentialStatic, RuntimeCommand, StatusPending, none, nil, false, true, UnservedPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secrets := &tableSecrets{shared: map[string]*Secret{}, users: map[string]map[string]UserCredential{}}
			if tc.secret != nil {
				secrets.shared["app-1"] = tc.secret
			}
			mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour})
			mf := callerManifest(tc.kind, "", tc.runtime)
			mgr.byName["github"] = &instance{app: store.App{ID: "app-1", Name: "github"}, manifest: mf, runtime: tc.rt(mf), status: tc.status, invFilled: tc.listed}
			if tc.paused {
				mgr.paused = map[string]bool{"github": true}
			}
			if got := mgr.Unserved("github"); got != tc.want {
				t.Errorf("Unserved = %q, want %q", got, tc.want)
			}
		})
	}
	mgr := New(Options{Store: testStore(t), HealthInterval: time.Hour})
	mgr.paused = map[string]bool{"resting": true}
	for name, want := range map[string]Unserved{"resting": UnservedPaused, "nobody": UnservedNotRunning} {
		if got := mgr.Unserved(name); got != want {
			t.Errorf("with no live server Unserved(%s) = %q, want %q", name, got, want)
		}
	}
}
