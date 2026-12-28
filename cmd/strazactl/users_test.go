package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// usersServer is the admin surface the status verbs walk: the users list
// with one user in the status the case sets, the revocation rows, none when the
// case sets none, and the status PATCH, whose bodies it records and which
// answers with notice when the case sets one.
type usersServer struct {
	mu      sync.Mutex
	status  string
	rows    string // the answer of the revocation list, "fails" for a 500
	notice  string
	patches []string // "<id> <body>"
}

func (s *usersServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"u-joe","username":"joe","status":"` + s.status + `"}]`))
	})
	mux.HandleFunc("GET /v1/admin/revocations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch s.rows {
		case "":
			_, _ = w.Write([]byte("[]"))
		case "fails":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"list revocations failed"}`))
		default:
			_, _ = w.Write([]byte(s.rows))
		}
	})
	mux.HandleFunc("PATCH /v1/admin/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.patches = append(s.patches, r.PathValue("id")+" "+strings.TrimSpace(string(body)))
		s.mu.Unlock()
		answer := map[string]string{"id": "u-joe", "username": "joe", "status": "active"}
		if s.notice != "" {
			answer["notice"] = s.notice
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestUsersStatusVerbs pins enable and disable: the status each one writes,
// the no-op when the user is already active and no disable in Straza outlived
// that, which an identity manager's enable leaves, the unknown username, the
// line that says what happened and what lifts it, and the server's notice
// in its place when a lock still refuses the user.
func TestUsersStatusVerbs(t *testing.T) {
	const locked = `joe is enabled and the disable is lifted, but Straza still refuses every check-in of joe, because joe is locked. An administrator locked joe with the reason "SOC hold". If the lock should end, run strazactl users unlock joe or press Unlock on joe's page in the console.`
	const enabled = "enabled joe. The status is active and the disable is lifted. Sessions revoked earlier stay ended. A device the user enrolled starts a new session at its next check-in with no new enrollment, unless it was revoked on its own or the sign-in it enrolled with grew older than governance.signInMaxAge meanwhile. Such a device needs straza enroll again\n"
	row := func(kind, target, origin string) string {
		return `{"id":"r1","kind":"` + kind + `","target_id":"` + target + `","reason":"why","origin":"` + origin + `","created_at":"2026-12-01T10:00:00Z"}`
	}
	tests := []struct {
		name        string
		status      string
		rows        string
		notice      string
		args        []string
		wantPatches []string
		wantOut     string
		wantErr     string
	}{
		{
			name:        "enable a disabled user",
			status:      "disabled",
			args:        []string{"users", "enable", "joe"},
			wantPatches: []string{`u-joe {"status":"active"}`},
			wantOut:     enabled,
		},
		{
			name:        "enable a disabled user a lock still refuses",
			status:      "disabled",
			notice:      locked,
			args:        []string{"users", "enable", "joe"},
			wantPatches: []string{`u-joe {"status":"active"}`},
			wantOut:     locked + "\n",
		},
		{
			name:    "enable an active user writes nothing",
			status:  "active",
			args:    []string{"users", "enable", "joe"},
			wantOut: "joe is already active. A lock is lifted with `strazactl users unlock joe`\n",
		},
		{
			name:        "enable an active user a disable in Straza still refuses",
			status:      "active",
			rows:        "[" + row("user", "u-ann", "admin") + "," + row("user", "u-joe", "admin-disable") + "]",
			args:        []string{"users", "enable", "joe"},
			wantPatches: []string{`u-joe {"status":"active"}`},
			wantOut:     enabled,
		},
		{
			name:        "enable an active user a disable in Straza and a lock still refuse",
			status:      "active",
			rows:        "[" + row("user", "u-joe", "admin") + "," + row("user", "u-joe", "admin-disable") + "]",
			notice:      locked,
			args:        []string{"users", "enable", "joe"},
			wantPatches: []string{`u-joe {"status":"active"}`},
			wantOut:     locked + "\n",
		},
		{
			name:   "enable an active user with other revocations writes nothing",
			status: "active",
			rows: "[" + row("user", "u-ann", "admin-disable") + "," + row("user", "u-joe", "admin") + "," + row("user", "u-joe", "external") + "," +
				row("session", "u-joe", "admin-disable") + "]",
			args:    []string{"users", "enable", "joe"},
			wantOut: "joe is already active. A lock is lifted with `strazactl users unlock joe`\n",
		},
		{
			name:    "enable an active user when the revocations cannot be read",
			status:  "active",
			rows:    "fails",
			args:    []string{"users", "enable", "joe"},
			wantErr: "list revocations failed",
		},
		{
			name:        "disable an active user",
			status:      "active",
			args:        []string{"users", "disable", "joe"},
			wantPatches: []string{`u-joe {"status":"disabled"}`},
			wantOut:     "disabled joe. Sessions revoked, lift with `strazactl users enable joe`\n",
		},
		{
			name:    "enable an unknown user names it",
			status:  "active",
			args:    []string{"users", "enable", "nobody"},
			wantErr: `no user named "nobody"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &usersServer{status: tc.status, rows: tc.rows, notice: tc.notice}
			srv := s.start(t)
			t.Setenv("STRAZA_SERVER", "")
			stdout, _, err := runCLI(t, onToken(t, srv.URL), tc.args...)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr || len(s.patches) != 0 {
					t.Fatalf("err = %v after the patches %v, want %q and none", err, s.patches, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v: %v", tc.args, err)
			}
			if stdout != tc.wantOut {
				t.Errorf("stdout = %q, want %q", stdout, tc.wantOut)
			}
			if strings.Join(s.patches, "\n") != strings.Join(tc.wantPatches, "\n") {
				t.Errorf("patches = %v, want %v", s.patches, tc.wantPatches)
			}
		})
	}
}
