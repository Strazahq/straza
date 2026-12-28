package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// keyServer is a fake strazad whose apps list holds a rest server that gets
// its own token with a private key, one that gets it with a client secret,
// one that signs it itself and one that sends a static secret. It records each secret set, and with
// failList it answers the list with a 500.
type keyServer struct {
	failList bool
	mu       sync.Mutex
	sets     []string
}

// keyApps is the apps list of keyServer, each row with its stored manifest.
const keyApps = `[` +
	`{"id":"a1","name":"gplay","runtime":"rest","status":"running","manifest":{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"gplay"},` +
	`"straza":{"runtime":{"kind":"rest"},"credential":{"kind":"service_token","serviceToken":{"grant":"assertion","tokenUrl":"https://oauth2.googleapis.com/token","clientId":"sa@p.iam.gserviceaccount.com"}}}}},` +
	`{"id":"a2","name":"graph","runtime":"rest","status":"running","manifest":{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"graph"},` +
	`"straza":{"runtime":{"kind":"rest"},"credential":{"kind":"service_token","serviceToken":{"grant":"secret","tokenUrl":"https://login.example/token","clientId":"c1"}}}}},` +
	`{"id":"a4","name":"appstore","runtime":"rest","status":"running","manifest":{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"appstore"},` +
	`"straza":{"runtime":{"kind":"rest"},"credential":{"kind":"service_token","serviceToken":{"grant":"self_signed","keyId":"ABC123DEFG","subject":"user"}}}}},` +
	`{"id":"a3","name":"notes","runtime":"rest","status":"running","manifest":{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"notes"},` +
	`"straza":{"runtime":{"kind":"rest"},"credential":{"kind":"static","inject":{"as":"header","name":"X-Key","template":"{{secret}}"}}}}}]`

func (s *keyServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/apps", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if s.failList {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"list apps failed"}`))
			return
		}
		_, _ = w.Write([]byte(keyApps))
	})
	mux.HandleFunc("POST /v1/admin/apps/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.sets = append(s.sets, r.PathValue("id")+" "+strings.TrimSpace(string(body)))
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"s1","app":"` + r.PathValue("id") + `","scope":"app","role":"","fingerprint":"a1c4"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestAppsSecretSetHelpNamesTheKeyFile pins the paragraph of the help of
// apps secret set for a server that gets its own token, after the one on
// the fingerprint and before the one on --listing.
func TestAppsSecretSetHelpNamesTheKeyFile(t *testing.T) {
	const want = `For a REST API server that gets its own token, the value is the client secret or the private key Straza gets or signs the token with. ` +
		`A private key has many lines and the prompt reads one, so set it from its file with STRAZA_SECRET_VALUE="$(cat FILE)".`
	stdout, _, err := runCLI(t, noCreds(t), "apps", "secret", "set", "--help")
	if err != nil {
		t.Fatal(err)
	}
	paragraphs := strings.Split(stdout, "\n\n")
	if len(paragraphs) < 4 || strings.ReplaceAll(paragraphs[2], "\n", " ") != want || !strings.HasPrefix(paragraphs[3], "With --listing") {
		t.Errorf("help = %q, want the third paragraph %q before the one on --listing", stdout, want)
	}
}

// TestAppsSecretSetRefusesThePromptForAPrivateKey pins that apps secret set
// asks nothing at the hidden prompt for a server that gets its own token
// with a private key, which has many lines, and refuses with the sentence
// that names STRAZA_SECRET_VALUE and the console, before anything reaches
// the server. A server that signs its own token takes no key for a role, and
// the command says that in place of the prompt. With STRAZA_SECRET_VALUE or --value it sends the value. A
// server that gets its token with a client secret, and one that sends a
// static secret, still prompt. A list that cannot be read stops the
// command before the prompt.
func TestAppsSecretSetRefusesThePromptForAPrivateKey(t *testing.T) {
	const key = "the first line of a key file\nits second line\n"
	const refusal = `gplay takes a private key, which has many lines, and the hidden prompt reads only one. ` +
		`Paste it on the server's page in the console, or set it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set gplay`
	const signs = `appstore takes a private key, which has many lines, and the hidden prompt reads only one. ` +
		`Paste it on the server's page in the console, or set it from its file: STRAZA_SECRET_VALUE="$(cat FILE)" strazactl apps secret set appstore`
	const oneKey = `appstore signs its own token under one key ID, so it takes one key for the whole server and none for a role. Store the key for the server itself.`
	tests := []struct {
		name      string
		env       string
		args      []string
		failList  bool
		wantErr   string
		wantReads int
		wantSets  []string
	}{
		{name: "a private key server refuses the prompt", args: []string{"apps", "secret", "set", "gplay"}, wantErr: refusal},
		{name: "the refusal names the role", args: []string{"apps", "secret", "set", "gplay", "--role", "gplay-readers"}, wantErr: refusal + " --role gplay-readers"},
		{name: "the server named by its id", args: []string{"apps", "secret", "set", "a1"}, wantErr: refusal},
		{name: "STRAZA_SECRET_VALUE sends the key", env: key, args: []string{"apps", "secret", "set", "gplay"},
			wantSets: []string{`gplay {"value":"the first line of a key file\nits second line\n"}`}},
		{name: "--value sends the key", args: []string{"apps", "secret", "set", "gplay", "--value", "k"}, wantSets: []string{`gplay {"value":"k"}`}},
		{name: "a server that signs its own token refuses the prompt", args: []string{"apps", "secret", "set", "appstore"}, wantErr: signs},
		{name: "a server that signs its own token takes no key for a role", args: []string{"apps", "secret", "set", "appstore", "--role", "appstore-readers"}, wantErr: oneKey},
		{name: "STRAZA_SECRET_VALUE sends the key of a server that signs its own token", env: key, args: []string{"apps", "secret", "set", "appstore"},
			wantSets: []string{`appstore {"value":"the first line of a key file\nits second line\n"}`}},
		{name: "a client secret server prompts", args: []string{"apps", "secret", "set", "graph"}, wantReads: 1, wantSets: []string{`graph {"value":"typed"}`}},
		{name: "a static server prompts", args: []string{"apps", "secret", "set", "notes"}, wantReads: 1, wantSets: []string{`notes {"value":"typed"}`}},
		{name: "a server the list does not hold prompts", args: []string{"apps", "secret", "set", "ghost"}, wantReads: 1, wantSets: []string{`ghost {"value":"typed"}`}},
		{name: "a list that cannot be read stops before the prompt", args: []string{"apps", "secret", "set", "graph"}, failList: true, wantErr: "list apps failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("STRAZA_SECRET_VALUE", tc.env)
			reads := stubSecretPrompt(t, true, "typed", nil)
			s := &keyServer{failList: tc.failList}
			srv := s.start(t)
			t.Setenv("STRAZA_SERVER", "")
			_, _, err := runCLI(t, onToken(t, srv.URL), tc.args...)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("%v: %v", tc.args, err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			case (tc.wantErr == refusal || tc.wantErr == signs || tc.wantErr == oneKey) && err.Error() != tc.wantErr:
				t.Fatalf("err = %q, want exactly %q", err, tc.wantErr)
			}
			if *reads != tc.wantReads {
				t.Errorf("hidden reads = %d, want %d", *reads, tc.wantReads)
			}
			if strings.Join(s.sets, "\n") != strings.Join(tc.wantSets, "\n") {
				t.Errorf("sets = %q, want %q", s.sets, tc.wantSets)
			}
		})
	}
}
