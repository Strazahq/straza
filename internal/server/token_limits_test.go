package server

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/jsonlimit"
)

// wantTokenMsg is the refusal of a check-in token over checkinTokenMax,
// with the field and its article, and the length sent.
const wantTokenMsg = "This check-in carries %s of %d bytes, and strazad accepts at most 32768, because it reads a token before it can check who sent it. " +
	"A straza client sends tokens of a few thousand bytes, so a program other than a straza client likely made this check-in. Find out what sent it, or reinstall straza."

// listsToken answers a JWT of three parts whose header, or payload when
// inPayload is set, holds n empty lists, a token small on the wire and large
// once parsed.
func listsToken(n int, inPayload bool) string {
	b64 := base64.RawURLEncoding.EncodeToString
	lists := "[" + strings.TrimSuffix(strings.Repeat("[],", n), ",") + "]"
	if inPayload {
		return b64([]byte(`{"alg":"EdDSA","typ":"JWT","kid":"k"}`)) + "." + b64([]byte(`{"iss":"x","x":`+lists+`}`)) + ".AAAA"
	}
	return b64([]byte(`{"alg":"EdDSA","typ":"JWT","kid":"k","x":`+lists+`}`)) + "." + b64([]byte(`{"iss":"x"}`)) + ".AAAA"
}

// allocatedDuring answers the bytes the process allocated while f ran.
func allocatedDuring(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestCheckinTokenLimit pins the bound on the three tokens of a check-in,
// before any token is parsed: a token of checkinTokenMax bytes is not
// refused for its length, and one byte more answers 400 with the sentence
// that names the field, on a session start and on a refresh.
func TestCheckinTokenLimit(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) { c.Server.MaxBodyBytes = 1 << 20 })
	seedIdentity(t, app)
	session, _ := checkinToken(t, app, base)
	const rest = `"harness":{"name":"console","version":"2.1.0"},"attestation":{"managed":false,"hashes":{"self":"sha256:x"}}}`
	start := func(field, tok string) string { return `{"` + field + `":` + strconv.Quote(tok) + `,` + rest }
	refresh := func(field, tok string) string {
		if field == "session_token" {
			return start(field, tok)
		}
		return `{"session_token":` + strconv.Quote(session) + `,"` + field + `":` + strconv.Quote(tok) + `,` + rest
	}
	rows := []struct {
		field, article string
		lanes          map[string]func(field, tok string) string
	}{
		{"id_token", "an id_token", map[string]func(string, string) string{"a session start": start, "a refresh": refresh}},
		{"device_token", "a device_token", map[string]func(string, string) string{"a session start": start, "a refresh": refresh}},
		{"session_token", "a session_token", map[string]func(string, string) string{"a refresh": refresh}},
	}
	for _, row := range rows {
		for lane, body := range row.lanes {
			t.Run(row.field+" on "+lane, func(t *testing.T) {
				status, res := postBody(t, base+"/v1/checkin", "", body(row.field, strings.Repeat("a", checkinTokenMax)))
				if status == http.StatusBadRequest || strings.Contains(fmt.Sprint(res["error"]), "strazad accepts at most 32768") {
					t.Errorf("a token of %d bytes = %d %v, want it not refused for its length", checkinTokenMax, status, res)
				}
				status, res = postBody(t, base+"/v1/checkin", "", body(row.field, strings.Repeat("a", checkinTokenMax+1)))
				if want := fmt.Sprintf(wantTokenMsg, row.article, checkinTokenMax+1); status != http.StatusBadRequest || res["error"] != want {
					t.Errorf("a token of %d bytes = %d %v, want 400 %q", checkinTokenMax+1, status, res["error"], want)
				}
			})
		}
	}
}

// TestCheckinTokenAmplification sends a check-in on each lane, a body within
// 1,000 values and 16 levels whose token of about 1 MB holds 250,000 empty
// lists in its JWT header or payload. Each is refused for the token's
// length, and the request allocates a few times its body. The test runs
// alone, because the count is the whole process's.
func TestCheckinTokenAmplification(t *testing.T) {
	app, base := testApp(t, func(c *config.Config) { c.Server.MaxBodyBytes = 1 << 20 })
	seedIdentity(t, app)
	const rest = `"harness":{"name":"claude-code","version":"2.1.0"},"attestation":{"managed":false,"hashes":{"self":"sha256:x"}}}`
	for _, field := range []string{"id_token", "session_token", "device_token"} {
		for _, inPayload := range []bool{false, true} {
			tok := listsToken(250_000, inPayload)
			body := `{"` + field + `":` + strconv.Quote(tok) + `,` + rest
			if len(body) > 1<<20 || jsonlimit.Scan([]byte(body), checkinMaxValues, checkinMaxDepth) != jsonlimit.None {
				t.Fatalf("the body of %d bytes is not within the check-in's other limits", len(body))
			}
			postBody(t, base+"/v1/checkin", "", body)
			var status int
			var res map[string]any
			n := allocatedDuring(func() { status, res = postBody(t, base+"/v1/checkin", "", body) })
			t.Logf("%s, lists in the JWT %s: body %d bytes, HTTP %d, allocated %.1f MB", field,
				map[bool]string{false: "header", true: "payload"}[inPayload], len(body), status, float64(n)/1e6)
			if status != http.StatusBadRequest || !strings.HasPrefix(fmt.Sprint(res["error"]), "This check-in carries a") {
				t.Errorf("%s: answer = %d %v, want 400 for the token's length", field, status, res["error"])
			}
			if n > 8<<20 {
				t.Errorf("%s: the check-in allocated %.1f MB, want at most 8 MiB for a body of %d bytes", field, float64(n)/1e6, len(body))
			}
		}
	}
}

// TestHeaderLimit pins MaxHeaderBytes on strazad's listener: a request to
// /v1/decide or /mcp whose Authorization header carries a token of 960 KB
// gets 431 from net/http, and strazad's handler is never reached. A header
// just under the limit still reaches the handler, which answers 401 to a
// token that does not verify.
func TestHeaderLimit(t *testing.T) {
	t.Parallel()
	var reached atomic.Int64
	_, base := testAppPreRun(t, []func(*App){func(a *App) {
		inner := a.http.Handler
		a.http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached.Add(1)
			inner.ServeHTTP(w, r)
		})
	}})
	big := listsToken(240_000, false)
	small := strings.Repeat("a", 60<<10)
	for _, path := range []string{"/v1/decide", "/mcp"} {
		t.Run(path, func(t *testing.T) {
			before := reached.Load()
			status, _ := postBody(t, base+path, big, `{"event":{"kind":"tool.pre"}}`)
			if status != http.StatusRequestHeaderFieldsTooLarge || reached.Load() != before {
				t.Errorf("a header of %d bytes = %d with %d requests at the handler, want 431 and none", len(big), status, reached.Load()-before)
			}
			status, _ = postBody(t, base+path, small, `{"event":{"kind":"tool.pre"}}`)
			if status != http.StatusUnauthorized || reached.Load() != before+1 {
				t.Errorf("a header of %d bytes = %d with %d requests at the handler, want 401 and one", len(small), status, reached.Load()-before)
			}
		})
	}
}
