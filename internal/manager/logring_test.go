package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/store"
)

// TestRingEntriesCarryReceiveTimes pins the 0.94.0 shape the console's log
// gutter reads: every entry carries the time the ring received it, the
// times never go backwards, the entry lines equal the plain lines, and a
// full ring still returns oldest first.
func TestRingEntriesCarryReceiveTimes(t *testing.T) {
	ring := NewRing(3)
	before := time.Now()
	ring.Append("one")
	_, _ = ring.Write([]byte("two\nthree\n"))

	entries := ring.Entries(0)
	lines := ring.Last(0)
	if len(entries) != 3 || len(lines) != 3 {
		t.Fatalf("entries = %d lines = %d, want 3 each", len(entries), len(lines))
	}
	for i, e := range entries {
		if e.Line != lines[i] {
			t.Errorf("entry %d line = %q, Last = %q", i, e.Line, lines[i])
		}
		if e.At.Before(before) || e.At.After(time.Now()) {
			t.Errorf("entry %d time %v outside the test window", i, e.At)
		}
		if i > 0 && e.At.Before(entries[i-1].At) {
			t.Errorf("entry %d time %v precedes entry %d time %v", i, e.At, i-1, entries[i-1].At)
		}
	}

	ring.Append("four")
	got := ring.Entries(0)
	want := []string{"two", "three", "four"}
	if len(got) != len(want) {
		t.Fatalf("after overflow entries = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Line != want[i] {
			t.Errorf("after overflow entry %d = %q, want %q", i, got[i].Line, want[i])
		}
	}
	if last := ring.Entries(1); len(last) != 1 || last[0].Line != "four" {
		t.Errorf("Entries(1) = %+v, want the newest line", last)
	}
}

// TestRingBoundsLines pins what one line may take in the ring: a line of 8
// KiB stays whole, and a longer one keeps its two ends around a mark, cut on
// a character and only once its secrets are masked. A line that a process
// writes takes no more than 64 KiB until it ends, and one that is longer
// keeps its head alone.
func TestRingBoundsLines(t *testing.T) {
	t.Parallel()
	const limit, held = 8 << 10, 64 << 10
	token := "ghp_" + strings.Repeat("0aB", 12)
	long := "first " + strings.Repeat("x", 1<<20) + " last"
	for _, tc := range []struct {
		name, line string
		whole      bool
	}{
		{name: "an empty line", line: "", whole: true},
		{name: "an ordinary line", line: "first connected last", whole: true},
		{name: "a line at the limit", line: "first " + strings.Repeat("x", limit-len("first  last")) + " last", whole: true},
		{name: "a line one byte over the limit", line: "first " + strings.Repeat("x", limit-len("first  last")+1) + " last"},
		{name: "a line of 1 MiB", line: long},
		{name: "a line of characters of three bytes", line: "first " + strings.Repeat("日", 1<<16) + " last"},
		{name: "tokens that fill the line once masked", line: "first " + strings.Repeat(token+" ", 1000) + "last"},
		{name: "tokens past what a line may take until it ends", line: "first " + strings.Repeat(token+" ", 1<<12) + "last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appended, written := NewRing(4), NewRing(4)
			appended.Append(tc.line)
			for rest := tc.line + "\n"; rest != ""; {
				n := min(len(rest), 32<<10)
				_, _ = written.Write([]byte(rest[:n]))
				if rest = rest[n:]; written.part.Len() > held {
					t.Fatalf("the ring holds %d bytes of a line that has not ended, over %d", written.part.Len(), held)
				}
			}
			for how, ring := range map[string]*Ring{"Append": appended, "Write": written} {
				lines := ring.Last(0)
				if len(lines) != 1 {
					t.Fatalf("%s: %d lines, want 1", how, len(lines))
				}
				got := lines[0]
				if len(got) > limit || !utf8.ValidString(got) {
					t.Errorf("%s: the line holds %d bytes, want at most %d of valid UTF-8", how, len(got), limit)
				}
				if tc.whole != (got == tc.line) {
					t.Errorf("%s: the line is whole = %v, want %v", how, got == tc.line, tc.whole)
				}
				tail := " last"
				if how == "Write" && len(tc.line) > held {
					tail = "…"
				}
				if !tc.whole && (!strings.HasPrefix(got, "first ") || !strings.HasSuffix(got, tail) || !strings.Contains(got, "…")) {
					t.Errorf("%s: the line lost an end or its mark: %.40q to %q", how, got, got[len(got)-40:])
				}
				if strings.Contains(strings.ReplaceAll(got, redact.Mark, ""), "0aB") {
					t.Errorf("%s: a part of a token shows", how)
				}
			}
		})
	}
}

// TestRingCutHidesPartOfAToken moves the end of what Write holds of a line
// over every byte of a token. The part of the token before the cut has no
// shape redact knows, so the ring leaves it out.
func TestRingCutHidesPartOfAToken(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"ghp_" + strings.Repeat("0aB", 12), "github_pat_" + strings.Repeat("0aB", 27), "wat_" + strings.Repeat("0aB", 14)} {
		for pad := range len(token) + 1 {
			ring := NewRing(1)
			_, _ = ring.Write([]byte(strings.Repeat("x", 64<<10-pad) + " " + token + " more\nnext"))
			got := ring.Last(1)[0]
			if strings.Contains(got, token[:4]) || strings.Contains(got, "0aB") || !strings.HasSuffix(got, "…") {
				t.Errorf("%d bytes of a token before the cut: the line ends in %q", pad, got[len(got)-60:])
			}
			_, _ = ring.Write([]byte(" line\n"))
			if got := ring.Last(1)[0]; got != "next line" {
				t.Errorf("the line after a cut one = %q", got)
			}
		}
	}
}

// TestLongConnectErrorIsCut pins what a server's answer to the connect
// handshake may leave behind: with a JSON-RPC error of 1 MiB the ring's
// lines, the health reason, strazad's log and the error of a call and of a
// token probe are all short, and the reason still says what failed and what
// to do.
func TestLongConnectErrorIsCut(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(body, &msg)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"%s"}}`, msg.ID,
			"it broke "+strings.Repeat("ghp_"+strings.Repeat("0aB", 12)+" ", 1<<20/41)+"at the end")
	}))
	t.Cleanup(up.Close)
	logs := &lockedBuffer{}
	mgr := New(Options{AllowLoopbackUpstreams: true, Store: testStore(t), HealthInterval: time.Hour, Log: slog.New(slog.NewTextHandler(logs, nil))})
	t.Cleanup(mgr.stopAll)
	ctx := context.Background()
	if _, err := mgr.Install(ctx, remoteManifest(t, "up", up.URL), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "up", StatusDegraded)
	_, call := mgr.Call(ctx, "ses-1", "", "up", "echo", nil, nil, nil)
	_, probe := mgr.ProbeWith(ctx, "up", nil)
	v, _ := mgr.View("up")
	surfaces := map[string]string{"the health reason": v.Detail, "the error of a call": errText(call), "the error of a token probe": errText(probe)}
	entries, _ := mgr.LogEntries("up", 0)
	for i, e := range entries {
		if strings.Contains(e.Line, "it broke") {
			surfaces[fmt.Sprintf("line %d of the ring", i)] = e.Line
		}
	}
	if len(surfaces) < 5 {
		t.Errorf("the ring names the error in %d lines, want the failed connect and the status", len(surfaces)-3)
	}
	for name, text := range surfaces {
		if !strings.Contains(text, "it broke") || !strings.Contains(text, "at the end") || len(text) > 8<<10 {
			t.Errorf("%s holds %d bytes, want both ends of the error in at most 8 KiB: %.200q", name, len(text), text)
		}
		if strings.Contains(text, "0aB") {
			t.Errorf("%s shows a part of a token", name)
		}
	}
	if !strings.HasPrefix(v.Detail, "the connection to MCP server up failed: ") || !strings.HasSuffix(v.Detail, "An administrator checks that the server runs and answers at the address in its manifest") {
		t.Errorf("the health reason lost its words: %.80q to %q", v.Detail, v.Detail[max(0, len(v.Detail)-120):])
	}
	if n := len(logs.String()); n > 32<<10 {
		t.Errorf("strazad's log took %d bytes for a failed connect", n)
	}
}

// TestLongPingAndListingErrorIsCut pins what a server that connects and then
// answers a ping or its tool list with a long JSON-RPC error may leave
// behind: the health reason, the ring's lines, strazad's log and the error
// of a token probe are short and keep both ends of the error with no part of
// a token, and the error still reads as the server's own answer. A short
// error stays as the server sent it.
func TestLongPingAndListingErrorIsCut(t *testing.T) {
	t.Parallel()
	long := "it broke " + strings.Repeat("ghp_"+strings.Repeat("0aB", 12)+" ", 1<<20/41) + "at the end"
	for _, tc := range []struct{ name, method, message string }{
		{"a ping", "ping", long},
		{"a tool list", "tools/list", long},
		{"a short error of a ping", "ping", "it broke at the end"},
		{"a short error of a tool list", "tools/list", "it broke at the end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			up := newMethodUpstream(t)
			refuse := func(w http.ResponseWriter, id string) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":%q}}`, id, tc.message)
			}
			up.answerNext(tc.method, refuse)
			logs := &lockedBuffer{}
			mgr := New(Options{AllowLoopbackUpstreams: true, Store: testStore(t), HealthInterval: time.Hour, Log: slog.New(slog.NewTextHandler(logs, nil))})
			t.Cleanup(mgr.stopAll)
			ctx := context.Background()
			if _, err := mgr.Install(ctx, remoteManifest(t, "up", up.URL), store.AppSourceAPI); err != nil {
				t.Fatal(err)
			}
			if tc.method == "ping" {
				mgr.HealthCheck(ctx)
			}
			waitStatus(t, mgr, "up", StatusDegraded)
			v, _ := mgr.View("up")
			surfaces := map[string]string{"the health reason": v.Detail}
			entries, _ := mgr.LogEntries("up", 0)
			for i, e := range entries {
				if strings.Contains(e.Line, "it broke") {
					surfaces[fmt.Sprintf("line %d of the ring", i)] = e.Line
				}
			}
			if tc.method == "ping" {
				up.answerNext(tc.method, refuse)
				_, probe := mgr.ProbeWith(ctx, "up", nil)
				if !ServerAnswered(probe) {
					t.Errorf("the error of a token probe no longer reads as the server's answer: %.200v", probe)
				}
				surfaces["the error of a token probe"] = errText(probe)
			}
			for name, text := range surfaces {
				if !strings.Contains(text, "it broke") || !strings.Contains(text, "at the end") || len(text) > 8<<10 {
					t.Errorf("%s holds %d bytes, want both ends of the error in at most 8 KiB: %.200q", name, len(text), text)
				}
				if strings.Contains(text, "0aB") {
					t.Errorf("%s shows a part of a token", name)
				}
				if whole := strings.Contains(text, "it broke at the end"); whole != (tc.message != long) {
					t.Errorf("%s holds the error whole = %v: %.200q", name, whole, text)
				}
			}
			if n := len(logs.String()); n > 32<<10 {
				t.Errorf("strazad's log holds %d bytes of one failed check, want at most 32 KiB", n)
			}
		})
	}
}
