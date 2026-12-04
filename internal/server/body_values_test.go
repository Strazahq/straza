package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/jsonlimit"
)

// The exact sentences of the limits of /v1/decide and /v1/checkin, under a
// server.maxBodyBytes of 1 MiB.
const (
	wantDecideValuesMsg = "Straza: this tool call was not decided, because its input holds more than 100,000 values, the most Straza takes for one decision. Split the input into smaller calls."
	wantDecideDepthMsg  = "Straza: this tool call was not decided, because its input is nested more than 128 levels deep, the most Straza takes for one decision. Flatten the input."
	wantDecideSizeMsg   = "Straza: this tool call was not decided, because its input is larger than 1048576 bytes, the most Straza reads for one decision (server.maxBodyBytes). Send less in one call, for example a file's path instead of its content, or ask a Straza administrator to raise server.maxBodyBytes."
	wantDecideLimitLog  = "strazad refused a decision request over a limit of one request: 100,000 values, 128 levels or server.maxBodyBytes. Look at what this session's client sends if this line repeats."

	wantCheckinValuesMsg = "This check-in was not read, because it holds more than 1,000 values, the most strazad takes at check-in. A Straza client sends fewer than twenty, so find out what sent this request."
	wantCheckinDepthMsg  = "This check-in was not read, because it is nested more than 16 levels deep, the most strazad takes at check-in. A Straza client never nests this deep, so find out what sent this request."
	wantCheckinSizeMsg   = "This check-in was not read, because it is larger than 1048576 bytes, the most strazad reads at check-in (server.maxBodyBytes). A Straza client sends far less, so find out what sent this request."
)

// postBody posts body as it stands to url, with token as the bearer when
// it is not empty, and returns the status and the decoded answer.
func postBody(t *testing.T, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// paddedTo answers head, a string of 'a' and tail, size bytes in all.
func paddedTo(head, tail string, size int) string {
	return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
}

// listOf answers a JSON list of copies of item, about size bytes in all.
func listOf(item string, size int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(item+",", (size-2)/(len(item)+1)), ",") + "]"
}

// shortKeys answers an object of unique short keys, each with an empty
// string, about size bytes in all.
func shortKeys(size int) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; b.Len() < size-24; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + strconv.FormatInt(int64(i), 36) + `":""`)
	}
	b.WriteByte('}')
	return b.String()
}

// TestDecideValueAndDepthLimits pins the value and depth limits at
// /v1/decide, after the session token and before the body is decoded: a body at each limit
// is decided, one value or one level more answers 413 with the sentence
// that names the limit, and a body over server.maxBodyBytes answers 413
// with the size sentence. Each refusal logs one Warn line with the session
// and the limit. A body of 1 MiB of empty objects is refused, and a caller
// without a token still gets the 401 first.
func TestDecideValueAndDepthLimits(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }},
		func(c *config.Config) { c.Server.MaxBodyBytes = 1 << 20 })
	seedIdentity(t, app)
	tok, sid := checkinToken(t, app, base)
	const head, tail = `{"event":{"kind":"tool.pre","tool":"other","toolName":"X","args":`, `}}`
	rows := []struct {
		name   string
		token  string
		body   string
		status int
		msg    string
		limit  string
	}{
		{"values at the limit are decided", tok, withValues(t, head, tail, jsonlimit.MaxValues), http.StatusOK, "", ""},
		{"one value over the limit", tok, withValues(t, head, tail, jsonlimit.MaxValues+1), http.StatusRequestEntityTooLarge, wantDecideValuesMsg, "values"},
		{"depth at the limit is decided", tok, withDepth(t, head, tail, jsonlimit.MaxDepth-2, jsonlimit.MaxDepth), http.StatusOK, "", ""},
		{"one level over the limit", tok, withDepth(t, head, tail, jsonlimit.MaxDepth-1, jsonlimit.MaxDepth+1), http.StatusRequestEntityTooLarge, wantDecideDepthMsg, "depth"},
		{"1 MiB of empty objects", tok, head + listOf("{}", 1<<20-200) + tail, http.StatusRequestEntityTooLarge, wantDecideValuesMsg, "values"},
		{"a body at server.maxBodyBytes is decided", tok, paddedTo(`{"event":{"kind":"tool.pre","tool":"shell.exec","command":"`, `"}}`, 1<<20), http.StatusOK, "", ""},
		{"a body over server.maxBodyBytes", tok, paddedTo(`{"event":{"kind":"tool.pre","tool":"shell.exec","command":"`, `"}}`, 1<<20+1), http.StatusRequestEntityTooLarge, wantDecideSizeMsg, "bytes"},
		{"a caller without a token gets the 401 first", "", withValues(t, head, tail, jsonlimit.MaxValues+1), http.StatusUnauthorized, "missing session token", ""},
		{"bytes after the JSON are malformed", tok, head + `0` + tail + ` {}`, http.StatusBadRequest, "malformed JSON body", ""},
		{"an empty body is malformed", tok, "", http.StatusBadRequest, "malformed JSON body", ""},
		{"an event with no kind names the kind", tok, `{"event":{"tool":"other"}}`, http.StatusBadRequest, "event.kind is required", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			logs.Reset()
			status, res := postBody(t, base+"/v1/decide", row.token, row.body)
			var warns []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "level=WARN") && strings.Contains(line, "refused a decision request") {
					warns = append(warns, line)
				}
			}
			if status != row.status {
				t.Fatalf("answer = %d %v, want %d", status, res, row.status)
			}
			if row.msg == "" {
				if res["effect"] == nil || len(warns) != 0 {
					t.Errorf("answer = %v with Warn lines %q, want a decision and no line", res, warns)
				}
				return
			}
			if res["error"] != row.msg {
				t.Errorf("error = %v, want %q", res["error"], row.msg)
			}
			if row.limit == "" {
				if len(warns) != 0 {
					t.Errorf("Warn lines = %q, want none", warns)
				}
				return
			}
			if len(warns) != 1 || !strings.Contains(warns[0], wantDecideLimitLog) ||
				!strings.Contains(warns[0], "session="+sid) || !strings.Contains(warns[0], "limit="+row.limit) {
				t.Errorf("Warn lines = %q, want one %q with session=%s and limit=%s", warns, wantDecideLimitLog, sid, row.limit)
			}
		})
	}
}

// TestCheckinValueAndDepthLimits pins the limits at /v1/checkin, which
// callers reach before they sign in: before any credential is read, on
// every lane, a body over 1,000 values or 16 levels answers 413 with the
// sentence that names the limit, and a body over server.maxBodyBytes 413
// with the size sentence. A check-in at each limit starts a session. A
// refusal logs no Warn or Error line, as a malformed body logs none. A body
// of 1 MiB with about 110,000 hash keys is refused.
func TestCheckinValueAndDepthLimits(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }},
		func(c *config.Config) { c.Server.MaxBodyBytes = 1 << 20 })
	seedIdentity(t, app)
	session, _ := checkinToken(t, app, base)
	// checkin answers the head of an ID-token check-in for the token, with an
	// unknown member x last, which the check-in does not read.
	checkin := func(idToken string) string {
		return `{"id_token":` + strconv.Quote(idToken) + `,"harness":{"name":"console","version":"2.1.0"},` +
			`"attestation":{"managed":false,"hashes":{"self":"sha256:x"}},"x":`
	}
	bad := checkin("not-a-token")
	rows := []struct {
		name   string
		body   func() string
		status int
		msg    string
	}{
		{"values at the limit start a session", func() string {
			return withValues(t, checkin(loginDeviceFlow(t, base, "kim", "hunter2!")), `}`, checkinMaxValues)
		}, http.StatusOK, ""},
		{"one value over the limit", func() string { return withValues(t, bad, `}`, checkinMaxValues+1) }, http.StatusRequestEntityTooLarge, wantCheckinValuesMsg},
		{"depth at the limit starts a session", func() string {
			return withDepth(t, checkin(loginDeviceFlow(t, base, "kim", "hunter2!")), `}`, checkinMaxDepth-1, checkinMaxDepth)
		}, http.StatusOK, ""},
		{"one level over the limit", func() string { return withDepth(t, bad, `}`, checkinMaxDepth, checkinMaxDepth+1) }, http.StatusRequestEntityTooLarge, wantCheckinDepthMsg},
		{"1 MiB with about 110,000 hash keys", func() string {
			return `{"id_token":"not-a-token","harness":{"name":"claude-code","version":"2.1.0"},"client":{"version":"1"},` +
				`"attestation":{"managed":false,"hashes":` + shortKeys(1<<20-400) + `}}`
		}, http.StatusRequestEntityTooLarge, wantCheckinValuesMsg},
		{"a body over server.maxBodyBytes", func() string { return paddedTo(bad+`"`, `"}`, 1<<20+1) }, http.StatusRequestEntityTooLarge, wantCheckinSizeMsg},
		{"a refresh over the limit", func() string {
			return withValues(t, `{"session_token":`+strconv.Quote(session)+`,"x":`, `}`, checkinMaxValues+1)
		}, http.StatusRequestEntityTooLarge, wantCheckinValuesMsg},
		{"a malformed body keeps its answer", func() string { return `{"id_token":` }, http.StatusBadRequest, "malformed JSON body"},
		{"bytes after the JSON are malformed", func() string { return bad + `0} {}` }, http.StatusBadRequest, "malformed JSON body"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			body := row.body()
			logs.Reset()
			status, res := postBody(t, base+"/v1/checkin", "", body)
			if status != row.status {
				t.Fatalf("answer = %d %v, want %d", status, res, row.status)
			}
			if row.msg == "" {
				if res["session_token"] == nil {
					t.Errorf("answer = %v, want a session", res)
				}
				return
			}
			if res["error"] != row.msg {
				t.Errorf("error = %v, want %q", res["error"], row.msg)
			}
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
					t.Errorf("the refusal logged %q, want no Warn or Error line", line)
				}
			}
		})
	}
}

// TestCheckinFixturesPassTheLimits pins that every check-in of the spec's
// examples is within the check-in's limits, and within what its sentence
// says a Straza client sends: fewer than twenty values, nested at most
// eight deep.
func TestCheckinFixturesPassTheLimits(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("..", "..", "spec", "attestation", "examples", "checkin-*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no check-in examples: %v", err)
	}
	for _, path := range paths {
		body, err := os.ReadFile(path) // #nosec G304 -- the spec's own examples
		if err != nil {
			t.Fatal(err)
		}
		if got := jsonlimit.Scan(body, checkinMaxValues, checkinMaxDepth); got != jsonlimit.None {
			t.Errorf("%s passes the %s limit of a check-in", filepath.Base(path), got)
		}
		if got := jsonlimit.Scan(body, 19, 8); got != jsonlimit.None {
			t.Errorf("%s holds twenty values or more, or nests past eight levels (%s)", filepath.Base(path), got)
		}
	}
}
