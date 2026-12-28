package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// TestRepeatsCountsWhatItLeavesOut pins the lines of one refusal that comes
// again and again: the first at once, then one a minute for the last of them,
// with its time and the count of those that got no line, and none after it
// stopped. Every one is accounted for.
func TestRepeatsCountsWhatItLeavesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &rigLog{}
		l := slog.New(slog.NewJSONHandler(logs, nil))
		var r repeats
		began := time.Now()
		for range 188 { // half a second apart, so for 94 seconds
			r.warn(l, time.Minute, "refused", "refused", "uid", "1000")
			time.Sleep(500 * time.Millisecond)
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		lines := loggedAt(t, &credRig{logs: logs}, "WARN", "refused")
		if len(lines) != 3 || lines[0]["left_out"] != nil || lines[0]["last"] != nil {
			t.Fatalf("188 refusals in 94 seconds wrote %v, want three lines, the first without a count and a time", lines)
		}
		if left := lines[1]["left_out"].(float64) + lines[2]["left_out"].(float64); left != 185 {
			t.Errorf("the three lines count %v left out of 188, want 185", left)
		}
		if last, err := time.Parse(time.RFC3339Nano, lines[2]["last"].(string)); err != nil || last.Sub(began) != 93500*time.Millisecond {
			t.Errorf("the last line names %v as the time of the last refusal, %v after the first, want 93.5 seconds", lines[2]["last"], last.Sub(began))
		}
		if len(r.held) != 0 {
			t.Errorf("%d refusals are still held after they stopped", len(r.held))
		}

		r.warn(l, time.Minute, "refused", "refused", "uid", "1000")
		if lines = loggedAt(t, &credRig{logs: logs}, "WARN", "refused"); len(lines) != 4 || lines[3]["left_out"] != nil {
			t.Errorf("the next refusal wrote %v, want a line of its own at once", lines[3:])
		}
		time.Sleep(time.Second)
		r.warn(l, time.Minute, "refused", "refused", "uid", "1000")
		time.Sleep(time.Minute)
		synctest.Wait()
		if lines = loggedAt(t, &credRig{logs: logs}, "WARN", "refused"); len(lines) != 5 || lines[4]["left_out"] != nil || lines[4]["last"] == nil {
			t.Errorf("a refusal that came once more wrote %v, want its line with its time and no count", lines[4:])
		}
	})
}

// TestRepeatsTellsRefusalsApart pins what counts as the same line again. The
// port of this end of a connection is another one at each try, so it makes no
// new line. What it cannot hold is written as it comes.
func TestRepeatsTellsRefusalsApart(t *testing.T) {
	cut := func(port int) string {
		return fmt.Sprintf("read tcp 10.0.0.7:%d->10.0.0.1:443: read: connection reset by peer", port)
	}
	for _, tc := range []struct {
		name  string
		keys  []string
		lines int
	}{
		{"the same", []string{"a", "a", "a"}, 1},
		{"two of them in turn", []string{"a", "b", "a", "b"}, 2},
		{"another local port", []string{cut(50001), cut(50002), cut(50003)}, 1},
		{"another server", []string{cut(50001), strings.ReplaceAll(cut(50001), "10.0.0.1:", "10.0.0.2:")}, 2},
		{"one too long to hold", []string{strings.Repeat("x", repeatKeyMax+1), strings.Repeat("x", repeatKeyMax+1)}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &rigLog{}
			l := slog.New(slog.NewJSONHandler(logs, nil))
			var r repeats
			for _, k := range tc.keys {
				r.warn(l, time.Hour, k, "refused")
			}
			if got := len(logs.messages()); got != tc.lines {
				t.Errorf("%d lines, want %d", got, tc.lines)
			}
		})
	}
	t.Run("more of them than it holds", func(t *testing.T) {
		logs := &rigLog{}
		l := slog.New(slog.NewJSONHandler(logs, nil))
		var r repeats
		for range 2 {
			for i := range repeatsMax + 1 {
				r.warn(l, time.Hour, fmt.Sprint(i), "refused")
			}
		}
		if got := len(logs.messages()); got != repeatsMax+2 || len(r.held) != repeatsMax {
			t.Errorf("%d lines and %d held, want each once and the last one, which has no room, twice", got, len(r.held))
		}
	})
}

// TestRefusedCallsAreLoggedOncePerMinute pins the service log of a window whose
// calls are refused one after the other: one line for the refusal, one a
// minute later for the last with the count, and a line of its own for another caller,
// another route and another refusal.
func TestRefusedCallsAreLoggedOncePerMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &apiDouble{sessionErr: &Refused{Status: http.StatusForbidden, Sentence: "session revoked (by an admin)."}}
		a := newAPI(f, Options{})
		logs := &rigLog{}
		a.log = slog.New(slog.NewJSONHandler(logs, nil))
		call := func(uid, route string) {
			t.Helper()
			w := httptest.NewRecorder()
			a.routes().ServeHTTP(w, asCaller(proxyReq(http.MethodPost, route, "{}"), uid))
			if w.Code != f.sessionErr.(*Refused).Status || refusalOf(t, w) == "" {
				t.Fatalf("the call was answered %d %s", w.Code, w.Body.String())
			}
		}
		lines := func() []map[string]any { return loggedAt(t, &credRig{logs: logs}, "WARN", "local API refusal") }
		for range 26 {
			call("1000", localapi.RouteMCP)
			time.Sleep(100 * time.Millisecond)
		}
		if got := lines(); len(got) != 1 || got[0]["uid"] != "1000" || got[0]["route"] != localapi.RouteMCP || got[0]["left_out"] != nil {
			t.Fatalf("26 refused calls in 2.6 seconds wrote %v, want one line", got)
		}
		call("1001", localapi.RouteMCP)
		call("1000", localapi.RouteMCP+"/views-demo")
		f.sessionErr = &Refused{Status: http.StatusForbidden, Sentence: "session revoked (by the server)."}
		call("1000", localapi.RouteMCP)
		if got := lines(); len(got) != 4 {
			t.Fatalf("another caller, another route and another refusal left %d lines, want 4", len(got))
		}
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		got := lines()
		if len(got) != 5 || got[4]["left_out"] != float64(24) || got[4]["reason"] != "session revoked (by an admin)." || got[4]["uid"] != "1000" {
			t.Fatalf("the lines after the minute are %v, want one more for the last of the 25 with 24 left out", got[4:])
		}
	})
}

// TestUnknownCallerIsLoggedOncePerMinute pins the same for a caller whom the
// system does not name.
func TestUnknownCallerIsLoggedOncePerMinute(t *testing.T) {
	a, logs := testAPI(&apiDouble{}, false)
	for range 5 {
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, localapi.BaseURL+localapi.RouteStatus, nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("a caller without a name was answered %d", w.Code)
		}
	}
	if lines := logLines(t, logs); len(lines) != 1 || lines[0]["uid"] != "unknown" {
		t.Errorf("five refusals wrote %v, want one line", lines)
	}
}

// TestFailedDrainsAreLoggedOncePerMinute pins the service log while something
// in front of strazad refuses every upload and each recorded call tries one.
// Another failure within the minute has a line of its own.
func TestFailedDrainsAreLoggedOncePerMinute(t *testing.T) {
	const line = "the audit drain failed, so its records stay in the spool for the next drain"
	synctest.Test(t, func(t *testing.T) {
		status, tries := http.StatusForbidden, 0
		s, a, _ := bubbleStore(t, func(req *http.Request) (*http.Response, error) {
			tries++
			return answerWith(req, status, proxyPage), nil
		})
		logs := &rigLog{}
		s.log = slog.New(slog.NewJSONHandler(logs, nil))
		if err := a.spool.AppendCE("straza.audit.tool", map[string]any{"session": "ses-1", "effect": "allow"}); err != nil {
			t.Fatal(err)
		}
		for range 188 {
			s.drainOnce(a)
			time.Sleep(484 * time.Millisecond)
		}
		lines := loggedAt(t, &credRig{logs: logs}, "WARN", line)
		if tries != 188 || len(lines) != 2 || lines[0]["uid"] != a.uid || !strings.HasSuffix(lines[0]["err"].(string), "/v1/audit/batch: HTTP 403") {
			t.Fatalf("%d uploads refused in 91 seconds wrote %v, want 188 of them in two lines", tries, lines)
		}
		status = http.StatusBadGateway
		s.drainOnce(a)
		if lines = loggedAt(t, &credRig{logs: logs}, "WARN", line); len(lines) != 3 || !strings.HasSuffix(lines[2]["err"].(string), "/v1/audit/batch: HTTP 502") {
			t.Fatalf("another failure wrote %v, want a line of its own at once", lines[2:])
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		left := 0
		lines = loggedAt(t, &credRig{logs: logs}, "WARN", line)
		for _, l := range lines {
			if n, ok := l["left_out"].(float64); ok {
				left += int(n)
			}
		}
		if left+len(lines) != 189 {
			t.Errorf("%d lines count %d uploads left out, want 189 in all", len(lines), left)
		}
	})
}

// TestBrokenAnswerInTheLog pins what the service log says of an answer of
// strazad that breaks off. The bridge opens a dropped notice stream again, so
// that one gets no line. A call's answer gets one in the log's own form, once
// a minute, with the caller and the route. Nothing goes to the standard log,
// whose lines have no level.
func TestBrokenAnswerInTheLog(t *testing.T) {
	for _, tc := range []struct {
		name, method, route string
		line                bool
	}{
		{"the notice stream", http.MethodGet, localapi.RouteMCP, false},
		{"the notice stream of one server", http.MethodGet, localapi.RouteMCP + "/views-demo", false},
		{"the answer to a call", http.MethodPost, localapi.RouteMCP, true},
		{"an answer on another route", http.MethodGet, localapi.RouteConnect + "views-demo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := &rigLog{}
			old := log.Writer()
			log.SetOutput(raw)
			t.Cleanup(func() { log.SetOutput(old) })
			f, _ := proxyDouble(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: message\n")
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			})
			a, logs := testAPI(f, false)
			for range 3 {
				w := httptest.NewRecorder()
				req := asCaller(proxyReq(tc.method, tc.route, ""), "1000")
				req = req.WithContext(context.WithValue(req.Context(), http.ServerContextKey, &http.Server{ReadHeaderTimeout: time.Second}))
				func() {
					// The proxy ends a broken answer with this panic, which net/http's server takes.
					defer func() {
						if p := recover(); p != nil && !errors.Is(p.(error), http.ErrAbortHandler) {
							panic(p)
						}
					}()
					a.routes().ServeHTTP(w, req)
				}()
			}
			if raw.buf.Len() != 0 {
				t.Errorf("the standard log has %q", raw.buf.String())
			}
			got := bytes.Count(logs.Bytes(), []byte("\n"))
			if !tc.line {
				if got != 0 {
					t.Errorf("the service log has %s", logs.String())
				}
				return
			}
			for _, want := range []string{`"level":"WARN"`, `"uid":"1000"`, `"route":"` + tc.route + `"`, "unexpected EOF"} {
				if got != 1 || !strings.Contains(logs.String(), want) {
					t.Errorf("the service log has %d lines, want one with %s: %s", got, want, logs.String())
				}
			}
		})
	}
}
