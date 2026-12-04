package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// chunked hands out at most size bytes per Read, so a message boundary
// falls inside a chunk, at its edge and across two of them.
type chunked struct {
	r    io.Reader
	size int
}

func (c chunked) Read(p []byte) (int, error) {
	return c.r.Read(p[:min(len(p), c.size)])
}

// sseEvents answers n events of one data line each, whose line holds size
// bytes, each ended by sep.
func sseEvents(n, size int, sep string) []byte {
	var b bytes.Buffer
	for range n {
		b.WriteString("data: ")
		b.Write(bytes.Repeat([]byte("x"), size))
		b.WriteString(sep)
	}
	return b.Bytes()
}

// TestAnswerReader pins the cap on one message of an MCP server's answer:
// a JSON body is one message, an event stream counts from each blank line,
// so a stream that lives for hours passes, and a stdio stream counts from
// each newline. One byte over the cap fails with AnswerTooLargeError, which
// stays for every later read, and the trip runs once.
func TestAnswerReader(t *testing.T) {
	t.Parallel()
	x := func(n int) []byte { return bytes.Repeat([]byte("x"), n) }
	lines := func(n, size int) []byte { return bytes.Repeat(append(x(size), '\n'), n) }
	// Each input is made when its row runs, so the inputs, about 20 MiB
	// each, are never held at once.
	rows := []struct {
		name  string
		split answerSplit
		in    func() []byte
		over  bool
	}{
		{"a JSON body under the cap", splitNone, func() []byte { return x(maxAnswerBytes - 1) }, false},
		{"a JSON body exactly at the cap", splitNone, func() []byte { return x(maxAnswerBytes) }, false},
		{"a JSON body one byte over the cap", splitNone, func() []byte { return x(maxAnswerBytes + 1) }, true},
		{"a JSON body of many lines over the cap", splitNone, func() []byte { return lines(17, 1<<20) }, true},
		{"many small events that together pass the cap", splitEvent, func() []byte { return sseEvents(40, 512<<10, "\n\n") }, false},
		{"many small events ended by CRLF", splitEvent, func() []byte { return sseEvents(40, 512<<10, "\r\n\r\n") }, false},
		{"one event over the cap", splitEvent, func() []byte { return sseEvents(1, maxAnswerBytes, "\n\n") }, true},
		{"one event of many data lines over the cap", splitEvent, func() []byte { return append(sseEvents(40, 512<<10, "\n"), '\n') }, true},
		{"events whose separator holds a space are one event", splitEvent, func() []byte { return sseEvents(40, 512<<10, "\n \n") }, true},
		{"a line under the cap", splitLine, func() []byte { return append(x(maxAnswerBytes-1), '\n') }, false},
		{"a line exactly at the cap", splitLine, func() []byte { return append(x(maxAnswerBytes), '\n') }, false},
		{"a line one byte over the cap", splitLine, func() []byte { return append(x(maxAnswerBytes+1), '\n') }, true},
		{"a last line over the cap with no newline", splitLine, func() []byte { return x(maxAnswerBytes + 1) }, true},
		{"many lines that together pass the cap", splitLine, func() []byte { return lines(40, 512<<10) }, false},
	}
	for _, row := range rows {
		in := row.in()
		for _, size := range []int{4093, 64 << 10, len(in)} {
			trips := 0
			a := &answerReader{r: chunked{bytes.NewReader(in), size}, split: row.split, tripped: func() { trips++ }}
			n, err := io.Copy(io.Discard, a)
			var tooLarge *AnswerTooLargeError
			if got := errors.As(err, &tooLarge); got != row.over || (!row.over && err != nil) {
				t.Errorf("%s, read in chunks of %d: read %d bytes and %v, want over the cap %v", row.name, size, n, err, row.over)
				continue
			}
			if !row.over {
				if n != int64(len(in)) || trips != 0 {
					t.Errorf("%s, read in chunks of %d: read %d of %d bytes and tripped %d times", row.name, size, n, len(in), trips)
				}
				continue
			}
			if again, err := a.Read(make([]byte, 16)); again != 0 || !errors.As(err, &tooLarge) || trips != 1 {
				t.Errorf("%s, read in chunks of %d: a read after the trip = %d, %v, and it tripped %d times, want 0, the same error and once", row.name, size, again, err, trips)
			}
		}
	}
}

// TestAnswerTooLargeIsLogged pins strazad's log of an answer over the cap.
// On a remote server the answer belongs to the one call that asked for it,
// so the warning names its session. On a command server one line ends
// every call in flight on the process, here two calls of two sessions, so
// the warning is logged once with the server and no session, and each call
// ended gets the log line of a call that may have run.
func TestAnswerTooLargeIsLogged(t *testing.T) {
	t.Parallel()
	const capLine = `msg="the server sent an answer larger than 16 MiB, which Straza does not accept. Make the server answer in smaller pages."`
	const mayHaveRunLine = `msg="manager: a call may have run, and no answer Straza could read came back"`
	up := newCapUpstream(t, &mcp.StreamableHTTPOptions{JSONResponse: true})
	remote, err := Parse([]byte("apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: capped}\n" +
		"server: {name: straza.test/capped, version: \"1.0.0\"}\nstraza:\n  runtime:\n    kind: remote\n    remote: {url: " + up.URL + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		name        string
		mf          Manifest
		bystander   bool
		session     bool
		mayHaveRuns int
	}{
		{"remote", remote, false, true, 0},
		{"command", helperManifest(t, "capped", nil, EnvVar{Name: "STRAZA_HELPER_BIG", Value: "1"}, EnvVar{Name: "STRAZA_HELPER_SLOW", Value: "1"}), true, false, 2},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			mgr := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true,
				Log: slog.New(slog.NewTextHandler(logs, nil))})
			t.Cleanup(mgr.stopAll)
			ctx := context.Background()
			if _, err := mgr.Install(ctx, row.mf, store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr, "capped", StatusRunning)
			other := make(chan error, 1)
			if row.bystander {
				go func() {
					_, err := mgr.Call(ctx, "ses-other", "", "capped", "slow", json.RawMessage(`{"ms":30000}`), nil, nil)
					other <- err
				}()
				time.Sleep(300 * time.Millisecond)
			}
			if _, err := mgr.Call(ctx, "ses-big", "", "capped", "big", json.RawMessage(`{"size":16777216}`), nil, nil); !errors.As(err, new(*AnswerTooLargeError)) {
				t.Fatalf("the oversized call = %v, want one that wraps AnswerTooLargeError", err)
			}
			if row.bystander {
				<-other
			}
			var caps []string
			mayHaveRuns := 0
			for line := range strings.SplitSeq(logs.String(), "\n") {
				switch {
				case strings.Contains(line, capLine):
					caps = append(caps, line)
				case strings.Contains(line, mayHaveRunLine) && strings.Contains(line, "app=capped"):
					mayHaveRuns++
				}
			}
			if len(caps) != 1 || !strings.Contains(caps[0], "level=WARN") || !strings.Contains(caps[0], "app=capped") ||
				strings.Contains(caps[0], "session=ses-big") != row.session || strings.Contains(caps[0], "session=ses-other") {
				t.Errorf("the cap's warnings = %q, want one at WARN with the server, and with the session %v", caps, row.session)
			}
			if mayHaveRuns != row.mayHaveRuns {
				t.Errorf("the log holds %d lines of a call that may have run, want %d:\n%s", mayHaveRuns, row.mayHaveRuns, logs.String())
			}
		})
	}
}

// TestAnswerTooLargeText pins the text an administrator reads as the health
// reason of a server whose listing, ping or resource read passed the cap.
func TestAnswerTooLargeText(t *testing.T) {
	t.Parallel()
	const want = "the server sent an answer larger than 16 MiB, which Straza does not accept. Make the server answer in smaller pages."
	if got := (&AnswerTooLargeError{}).Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if maxAnswerBytes != 16<<20 {
		t.Errorf("maxAnswerBytes = %d, want 16 MiB, which the text names", maxAnswerBytes)
	}
}
