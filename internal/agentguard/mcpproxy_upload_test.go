package agentguard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/agentguard/localapi"
)

// answerWith answers a second request with status, header and body before it
// reads anything of it.
func answerWith(status int, body string, header ...string) func(http.ResponseWriter, *http.Request, int) bool {
	return func(w http.ResponseWriter, _ *http.Request, _ int) bool {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return true
	}
}

// firstOnly runs f for the first second request alone.
func firstOnly(f func(http.ResponseWriter, *http.Request, int) bool) func(http.ResponseWriter, *http.Request, int) bool {
	return func(w http.ResponseWriter, r *http.Request, n int) bool { return n == 1 && f(w, r, n) }
}

// cutAfter reads n bytes of the body and then drops the connection.
func cutAfter(n int64) func(http.ResponseWriter, *http.Request, int) bool {
	return func(_ http.ResponseWriter, r *http.Request, _ int) bool {
		_, _ = io.CopyN(io.Discard, r.Body, n)
		panic(http.ErrAbortHandler)
	}
}

// slowFor reads a part of the file and then answers with status and body, as
// a proxy does whose time for a request is over.
func slowFor(status int, body string) func(http.ResponseWriter, *http.Request, int) bool {
	return func(w http.ResponseWriter, r *http.Request, n int) bool {
		_, _ = io.CopyN(io.Discard, r.Body, 64<<10)
		return answerWith(status, body)(w, r, n)
	}
}

// slowUpload is what the agent reads for such an answer.
func slowUpload(status int) string {
	return fmt.Sprintf("A proxy in front of the Straza server broke off the upload, probably because it took too long (HTTP %d), "+
		"so play__bundle_upload did not get the whole request. Tell the user that an administrator raises that proxy's time limit for a request.", status)
}

func rpcFault(code int, message string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":"x","error":{"code":%d,"message":%q}}`, code, message)
}

// Endings of the sentences the agent reads without an answer to its call.
const (
	uploadCut = "The connection broke during the upload, so play__bundle_upload did not get the whole request. Call the tool again."
	unknown   = "The gateway's answer to this call did not arrive. The call may or may not have run. " +
		"Check whether its effect happened, or ask the user, before you send the call again"
)

// TestFileCallAnswers pins what the agent reads for each answer to the second
// request, and how often the bridge sends it: once, and once more only after
// a 401.
func TestFileCallAnswers(t *testing.T) {
	expired := `{"error":"` + SessionStateExpired + `"}`
	for _, tc := range []struct {
		name   string
		second func(http.ResponseWriter, *http.Request, int) bool
		want   string // the whole text, or its end when it begins with ...
		failed bool
		tries  int
	}{
		{name: "a result", second: answerWith(200, `{"jsonrpc":"2.0","id":"x","result":{"content":[{"type":"text","text":"done"}]}}`), want: "done", tries: 1},
		{name: "an error of the call", second: answerWith(200, rpcFault(-32000, "Straza: the API answered 500.")),
			want: "Straza: the API answered 500.", failed: true, tries: 1},
		{name: "an upload that strazad broke off", second: answerWith(200, rpcFault(-32000, "The upload moved less than 1 MB in a minute.")),
			want: "The upload moved less than 1 MB in a minute.", failed: true, tries: 1},
		{name: "a busy strazad", second: answerWith(429, rpcFault(-32000, "The Straza server is busy with other files."), "Retry-After", "2"),
			want: "The Straza server is busy with other files.", failed: true, tries: 1},
		{name: "a form that strazad does not know", second: answerWith(400, rpcFault(-32600, "Straza: bad form.")),
			want: "Straza: bad form.", failed: true, tries: 1},
		{name: "send the file once more", second: func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			sendTheFile(w, json.RawMessage(`"x"`))
			return true
		}, want: "The call may run. Send the file now.", failed: true, tries: 1},
		{name: "a revoked session", second: answerWith(403, `{"error":"Straza: this session's access has been revoked"}`),
			want: "Straza: this session's access has been revoked", failed: true, tries: 1},
		{name: "the service's refusal", second: answerWith(403, `{"error":"session revoked (by an admin)."}`, localapi.HeaderNotSent, "1"),
			want: "Straza: session revoked (by an admin).", failed: true, tries: 1},
		{name: "a stale nonce, then a result", second: firstOnly(answerWith(401, `{"error":"a fresh nonce is needed"}`)), want: "uploaded", tries: 2},
		{name: "a stale nonce twice", second: answerWith(401, `{"error":"Straza: a fresh nonce is needed"}`),
			want: "Straza: a fresh nonce is needed", failed: true, tries: 2},
		{name: "a lost session state twice, renewed in between", second: answerWith(401, expired, localapi.HeaderRenewed, localapi.RenewedSince),
			want: stillRefused, failed: true, tries: 2},
		{name: "renewed after the first refusal alone", second: func(w http.ResponseWriter, r *http.Request, n int) bool {
			if n == 1 {
				return answerWith(401, expired, localapi.HeaderRenewed, localapi.RenewedSince)(w, r, n)
			}
			return answerWith(401, expired)(w, r, n)
		}, want: stillRefused, failed: true, tries: 2},
		{name: "a lost session state twice, never renewed", second: answerWith(401, expired), want: SessionStateExpired, failed: true, tries: 2},
		{name: "a 401, then busy", second: func(w http.ResponseWriter, r *http.Request, n int) bool {
			if n == 1 {
				return answerWith(401, `{"error":"Straza: not this one"}`)(w, r, n)
			}
			return answerWith(429, rpcFault(-32000, "Busy."))(w, r, n)
		}, want: "Busy.", failed: true, tries: 2},
		{name: "a 401, then a cut after the last byte", second: func(w http.ResponseWriter, r *http.Request, n int) bool {
			if n == 1 {
				return answerWith(401, `{"error":"Straza: not this one"}`)(w, r, n)
			}
			return cutAfter(1<<20)(w, r, n)
		}, want: "..." + unknown, failed: true, tries: 2},
		{name: "a proxy's size limit", second: answerWith(413, "<html>too large</html>"),
			want: fileTooLarge, failed: true, tries: 1},
		{name: "a proxy that took the whole file and then refused its size", second: func(w http.ResponseWriter, r *http.Request, n int) bool {
			_, _ = io.Copy(io.Discard, r.Body)
			return answerWith(413, `{"message":"Request size limit exceeded"}`)(w, r, n)
		}, want: fileTooLarge, failed: true, tries: 1},
		{name: "a 401, then a proxy's size limit", second: func(w http.ResponseWriter, r *http.Request, n int) bool {
			if n == 1 {
				return answerWith(401, `{"error":"Straza: not this one"}`)(w, r, n)
			}
			return answerWith(413, "")(w, r, n)
		}, want: fileTooLarge, failed: true, tries: 2},
		{name: "Traefik's time limit after the call", second: slowFor(499, "Client Closed Request"), want: slowUpload(499), failed: true, tries: 1},
		{name: "NGINX's time limit after the call", second: slowFor(408, "<html>408 Request Time-out</html>"), want: slowUpload(408), failed: true, tries: 1},
		{name: "a proxy that took the whole file and then answered 499", second: func(w http.ResponseWriter, r *http.Request, n int) bool {
			_, _ = io.Copy(io.Discard, r.Body)
			return answerWith(499, "Client Closed Request")(w, r, n)
		}, want: "Straza: gateway call failed: HTTP 499. " + unknown, failed: true, tries: 1},
		{name: "a proxy that gave up on strazad after the call", second: slowFor(524, "<html>524</html>"), want: uploadCut, failed: true, tries: 1},
		{name: "strazad's own size limit", second: answerWith(413, `{"error":"Straza: this request is too large."}`),
			want: "Straza: this request is too large.", failed: true, tries: 1},
		{name: "strazad's own size limit without an id", second: answerWith(413, rpcFault(-32600, "Straza: this MCP request was not read.")),
			want: "Straza: this MCP request was not read.", failed: true, tries: 1},
		{name: "a call that came too slowly", second: answerWith(408, rpcFault(-32600, "Straza: this MCP request came too slowly.")),
			want: "Straza: this MCP request came too slowly.", failed: true, tries: 1},
		{name: "strazad out of reach of the service", second: answerWith(503, `{"error":"no route to strazad"}`, localapi.HeaderNotSent, "1"),
			want: "Straza: gateway call failed: Service Unavailable. Try the call once more in a minute. If it fails again, tell the user to run `straza doctor`.", failed: true, tries: 1},
		{name: "a refusal after the call was read", second: func(w http.ResponseWriter, r *http.Request, _ int) bool {
			_, _ = io.CopyN(io.Discard, r.Body, 64<<10)
			fileResult(w, json.RawMessage(`"x"`), "Straza: denied by policy")
			return true
		}, want: "Straza: denied by policy", tries: 1},
		{name: "a broken way to strazad", second: answerWith(502, `{"error":"no answer from strazad"}`), want: uploadCut, failed: true, tries: 1},
		{name: "a cut in the call", second: cutAfter(100), want: uploadCut, failed: true, tries: 1},
		{name: "a cut in the file", second: cutAfter(600), want: uploadCut, failed: true, tries: 1},
		{name: "a cut after the last byte", second: cutAfter(1 << 20), want: "..." + unknown, failed: true, tries: 1},
		{name: "no answer that is JSON after the last byte", second: func(w http.ResponseWriter, r *http.Request, _ int) bool {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, "<html>")
			return true
		}, want: "..." + unknown, failed: true, tries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &fileGateway{second: tc.second}
			b := newFileBridge(t, g)
			b.inProject(t, "app.aab", zipped(1500))
			// The tool takes 2,000 bytes, which fit the buffers between the
			// bridge and strazad, so a cut in the file needs a larger one.
			if tc.want == uploadCut || strings.Contains(tc.name, "after the call") {
				b.p.files.schemas["play__bundle_upload"]["properties"].(map[string]any)["body"].(map[string]any)["x-straza-file"].(map[string]any)["maxBytes"] = float64(1 << 30)
				b.inProject(t, "app.aab", zipped(20<<20))
			}
			said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "app.aab"})
			tail, isTail := strings.CutPrefix(tc.want, "...")
			if (err != nil) != tc.failed || !isTail && said != tc.want || isTail && !strings.HasSuffix(said, tail) {
				t.Errorf("the agent reads %q, %v\nwant %q", said, err, tc.want)
			}
			if calls, _, tries := g.took(); len(calls) != 1 || tries != tc.tries {
				t.Errorf("strazad got %d calls and %d uploads, want 1 and %d", len(calls), tries, tc.tries)
			}
		})
	}
}

// TestFileCallRefusedForItsSize pins what the agent reads for a 413 to the
// first request, which holds no byte of a file: a proxy's own page is worded
// as one, strazad's word stays, and a call without a file reads what it always
// did.
func TestFileCallRefusedForItsSize(t *testing.T) {
	const plain = "Straza: gateway call failed: calling \"tools/call\": sending \"tools/call\": rejected by transport: Post \"http://straza-service/local/v1/mcp\": Request Entity Too Large. The gateway's answer to this call did not arrive. The call may or may not have run. " +
		"Check whether its effect happened, or ask the user, before you send the call again"
	for _, tc := range []struct{ name, body, args, want string }{
		{"a proxy's page", "<html>413</html>", "app.aab", "A proxy in front of the Straza server refused the call because of its size (HTTP 413), so the tool did not run. " +
			"Tell the user that an administrator raises that proxy's limit for request bodies."},
		{"strazad's sentence", `{"error":"Straza: too many values."}`, "app.aab", "Straza: too many values."},
		{"strazad's error without an id", rpcFault(-32600, "Straza: too many values."), "app.aab", "Straza: too many values."},
		{"another server's error", `{"error":{"code":413,"message":"too large"}}`, "app.aab", callTooLarge},
		{"strazad's error to a call without a file", rpcFault(-32600, "Straza: too many values."), "", plain},
		{"a proxy's page for a call without a file", "<html>413</html>", "", plain},
	} {
		g := &fileGateway{first: func(w http.ResponseWriter, _ rpcCall) bool { return answerWith(413, tc.body)(w, nil, 1) }}
		b := newFileBridge(t, g)
		args := map[string]any{"track": "beta"}
		if tc.args != "" {
			args["body"] = tc.args
			b.inProject(t, tc.args, zipped(100))
		}
		if said, err := b.call(t, "play__bundle_upload", args); err == nil || said != tc.want {
			t.Errorf("%s: the agent reads %q, %v\nwant %q", tc.name, said, err, tc.want)
		}
	}
}

// TestFileCallRepeatsFromTheFile pins that the repeat after a 401 carries the
// whole file again.
func TestFileCallRepeatsFromTheFile(t *testing.T) {
	g := &fileGateway{second: firstOnly(func(w http.ResponseWriter, r *http.Request, n int) bool {
		_, _ = io.CopyN(io.Discard, r.Body, 900) // a proxy that read some of it
		return answerWith(401, `{"error":"no"}`)(w, r, n)
	})}
	b := newFileBridge(t, g)
	b.inProject(t, "app.aab", zipped(1999))
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "app.aab"}); err != nil || said != "uploaded" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	_, uploads, tries := g.took()
	if tries != 2 || len(uploads) != 1 || uploads[0].fault != nil || uploads[0].files[0] != zipped(1999) {
		t.Errorf("strazad got %d uploads, the last one %+v", tries, uploads)
	}
}

// TestFileCallChangedFile pins that a file that changes after the check never
// arrives whole, however it changes, and that one that is only replaced under
// its name arrives as it was checked.
func TestFileCallChangedFile(t *testing.T) {
	const size = 3 << 20
	text := strings.Repeat("0123456789abcdef", size/16)
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T, path string)
		whole bool
	}{
		{"one byte at the start", func(t *testing.T, path string) {
			change(t, path, func(f *os.File) error { _, err := f.WriteAt([]byte("X"), 0); return err })
		}, false},
		{"one byte at the end", func(t *testing.T, path string) {
			change(t, path, func(f *os.File) error { _, err := f.WriteAt([]byte("X"), size-1); return err })
		}, false},
		{"one byte more", func(t *testing.T, path string) {
			change(t, path, func(f *os.File) error { _, err := f.WriteAt([]byte("X"), size); return err })
		}, false},
		{"one byte less", func(t *testing.T, path string) {
			change(t, path, func(f *os.File) error { return f.Truncate(size - 1) })
		}, false},
		{"nothing left", func(t *testing.T, path string) {
			change(t, path, func(f *os.File) error { return f.Truncate(0) })
		}, false},
		{"another file under its name", func(t *testing.T, path string) {
			if runtime.GOOS == "windows" {
				t.Skip("an open file keeps its name there")
			}
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
			write(t, path, "another one")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &fileGateway{}
			b := newFileBridge(t, g)
			path := b.inProject(t, "data.txt", text)
			g.asked = func() { tc.edit(t, path) }
			said, err := b.call(t, "ads__assets_mutate", map[string]any{"body": map[string]any{"cover": "data.txt"}})
			waitTries(t, g, 1)
			_, uploads, tries := g.took()
			if tc.whole {
				if err != nil || said != "uploaded" || uploads[0].files[0] != text {
					t.Errorf("the agent reads %q, %v, want the file as it was checked to arrive", said, err)
				}
				return
			}
			if want := "The file data.txt changed after it was checked, so ads__assets_mutate did not get the whole request. Call the tool again."; err == nil || said != want {
				t.Errorf("the agent reads %q, %v\nwant %q", said, err, want)
			}
			if tries != 1 || uploads[0].fault == nil {
				t.Errorf("strazad got %d uploads, and the one of the changed file whole", tries)
			}
		})
	}
	// An empty file that grew shows it too.
	g := &fileGateway{}
	b := newFileBridge(t, g)
	path := b.inProject(t, "data.txt", "")
	g.asked = func() { change(t, path, func(f *os.File) error { _, err := f.WriteString("X"); return err }) }
	if said, err := b.call(t, "ads__assets_mutate", map[string]any{"body": map[string]any{"cover": "data.txt"}}); err == nil || !strings.Contains(said, "changed after it was checked") {
		t.Errorf("an empty file that grew: the agent reads %q, %v", said, err)
	}
}

// waitTries waits until g has read n uploads to their end.
func waitTries(t *testing.T, g *fileGateway, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, uploads, _ := g.took(); len(uploads) >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("strazad did not end %d uploads", n)
		}
	}
}

// TestFileCallStopsAtAnswer pins that the bridge stops sending once strazad
// answered, and that the agent reads that answer whole.
func TestFileCallStopsAtAnswer(t *testing.T) {
	refusal := strings.Repeat("The approval was used. ", 4000)
	var mu sync.Mutex
	var after int64
	g := &fileGateway{second: func(w http.ResponseWriter, r *http.Request, _ int) bool {
		_, _ = io.CopyN(io.Discard, r.Body, 1<<20)
		w.Header().Set("Content-Type", "application/json")
		half := rpcFault(-32000, refusal)
		_, _ = io.WriteString(w, half[:100])
		_ = http.NewResponseController(w).Flush()
		time.Sleep(200 * time.Millisecond) // the bridge has the header of the answer by now
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _ := io.Copy(io.Discard, r.Body)
		mu.Lock()
		after = n
		mu.Unlock()
		_, _ = io.WriteString(w, half[100:])
		return true
	}}
	b := newFileBridge(t, g)
	big(t, filepath.Join(b.project, "big.bin"), 300<<20)
	said, err := b.call(t, "ads__assets_mutate", map[string]any{"body": map[string]any{"cover": "big.bin"}})
	if err == nil || said != refusal {
		t.Errorf("the agent reads %d bytes, %v, want the whole refusal of %d", len(said), err, len(refusal))
	}
	mu.Lock()
	defer mu.Unlock()
	if after > 16<<20 {
		t.Errorf("the bridge sent %d bytes after the answer", after)
	}
}

// big makes a file of n zero bytes that takes no room on the disk.
func big(t *testing.T, path string, n int64) {
	t.Helper()
	write(t, path, "")
	change(t, path, func(f *os.File) error { return f.Truncate(n) })
}

// TestFileCallHoldsNoFile pins that the bridge keeps no file in memory: a
// call with 300 MB costs less than 32 MB of allocations, those of the
// stand-in strazad and the harness in this process included.
func TestFileCallHoldsNoFile(t *testing.T) {
	g := &fileGateway{big: true}
	b := newFileBridge(t, g)
	const size = 300 << 20
	big(t, filepath.Join(b.project, "big.bin"), size)
	b.inProject(t, "small.txt", "x")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	said, err := b.call(t, "ads__assets_mutate", map[string]any{"body": map[string]any{"cover": "big.bin"}})
	runtime.ReadMemStats(&after)
	if err != nil || said != "uploaded" {
		t.Fatalf("the agent reads %q, %v", said, err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 32<<20 {
		t.Errorf("a file of %d bytes cost %d bytes of memory", size, used)
	} else {
		t.Logf("a file of %d bytes cost %d bytes of memory", size, used)
	}
	if _, uploads, _ := g.took(); uploads[0].files[0] != filesOfCall(uploads[0].call.Params.Arguments)[0].Digest.Value {
		t.Error("strazad read other bytes than the bridge hashed")
	}
}

// TestFileCallProgress pins the notices of progress: only for a harness that
// asked, each one more than the one before, also over a repeat, up to the size
// of all files.
func TestFileCallProgress(t *testing.T) {
	g := &fileGateway{big: true, second: firstOnly(func(w http.ResponseWriter, r *http.Request, n int) bool {
		_, _ = io.CopyN(io.Discard, r.Body, 40<<20)
		time.Sleep(progressEvery + 50*time.Millisecond)
		_, _ = io.CopyN(io.Discard, r.Body, 40<<20)
		return answerWith(401, `{"error":"no"}`)(w, r, n)
	})}
	b := newFileBridge(t, g)
	const size = 100 << 20
	big(t, filepath.Join(b.project, "big.bin"), size)
	b.inProject(t, "small.txt", "12345")
	params := &mcp.CallToolParams{Name: "ads__assets_mutate", Arguments: map[string]any{"body": map[string]any{
		"cover": "big.bin", "pictures": []any{map[string]any{"data": "small.txt"}}}}}
	if _, err := b.harness.CallTool(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if len(b.noticed()) != 0 {
		t.Fatalf("a harness that did not ask got %d notices", len(b.noticed()))
	}
	g.mu.Lock()
	g.tries = 0
	g.mu.Unlock()
	params.SetProgressToken("tok-1")
	if _, err := b.harness.CallTool(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	var notices []mcp.ProgressNotificationParams
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if notices = b.noticed(); len(notices) > 0 && notices[len(notices)-1].Progress == size+5 {
			break
		}
	}
	last := 0.0
	for _, n := range notices {
		if n.ProgressToken != "tok-1" || n.Total != size+5 || n.Progress <= last {
			t.Errorf("a notice says %+v after %v", n, last)
		}
		last = n.Progress
	}
	if last != size+5 || len(notices) < 2 {
		t.Errorf("%d notices end at %v, want the size of both files, %d", len(notices), last, size+5)
	}
}

// TestProgressReports pins which reports become a notice: never one that says
// no more than the last, none within progressEvery of it but for the end, and
// none once the call was answered.
func TestProgressReports(t *testing.T) {
	var told []int64
	p := &progress{total: 10, notify: func(sent, _ int64) { told = append(told, sent) }}
	report := func(sent int64, later bool) {
		if later {
			p.at = time.Now().Add(-progressEvery)
		}
		p.report(sent)
	}
	report(3, false)
	report(4, false) // too soon
	report(5, true)
	report(2, true) // the repeat after a 401 begins again
	report(5, true)
	report(10, false)
	report(10, true)
	if want := []int64{3, 5, 10}; !slices.Equal(told, want) {
		t.Errorf("the harness was told %v, want %v", told, want)
	}
	p.total = 20
	p.stop()
	report(20, true)
	if len(told) != 3 {
		t.Errorf("a notice followed the answer: %v", told)
	}
}

func (b *fileBridge) noticed() []mcp.ProgressNotificationParams {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]mcp.ProgressNotificationParams(nil), b.progress...)
}

// TestFileCallCancelled pins that a call the harness gave up on stops its
// upload.
func TestFileCallCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	g := &fileGateway{second: func(_ http.ResponseWriter, r *http.Request, _ int) bool {
		_, _ = io.CopyN(io.Discard, r.Body, 1<<20)
		cancel()
		_, err := io.Copy(io.Discard, r.Body)
		ended <- err
		return true
	}}
	b := newFileBridge(t, g)
	big(t, filepath.Join(b.project, "big.bin"), 4<<30)
	go func() {
		_, _ = b.harness.CallTool(ctx, &mcp.CallToolParams{Name: "ads__assets_mutate", Arguments: map[string]any{"body": map[string]any{"cover": "big.bin"}}})
	}()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("strazad got the whole file of a cancelled call")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the upload of a cancelled call goes on")
	}
}

// TestFileCallOlderStrazad pins a call with a file that reaches a strazad
// which knows nothing of files, as in the middle of an update: the agent reads
// that server's answer, and no byte of the file is sent.
func TestFileCallOlderStrazad(t *testing.T) {
	const refusal = "Straza: play:bundle_upload is not a tool this session can call."
	g := &fileGateway{first: func(w http.ResponseWriter, call rpcCall) bool {
		writeRPC(w, call.ID, map[string]any{"result": map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": refusal}}}})
		return true
	}}
	b := newFileBridge(t, g)
	b.inProject(t, "app.aab", zipped(100))
	if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "app.aab"}); err != nil || said != refusal {
		t.Errorf("the agent reads %q, %v, want the server's own answer", said, err)
	}
	if _, _, tries := g.took(); tries != 0 {
		t.Errorf("the bridge sent %d uploads to a server that asked for none", tries)
	}
}

// TestFileCallBadAnswer pins the answers that look like "send the file" and
// are not: without a session, or with one that no header can carry.
func TestFileCallBadAnswer(t *testing.T) {
	for _, data := range []string{`null`, `{}`, `{"session":""}`, `{"session":7}`, `{"session":"a b"}`, `{"session":"a\nb"}`, `{"session":"` + strings.Repeat("a", 129) + `"}`} {
		g := &fileGateway{first: func(w http.ResponseWriter, call rpcCall) bool {
			writeRPC(w, call.ID, map[string]any{"error": map[string]any{"code": -31413, "message": "Send it.", "data": json.RawMessage(data)}})
			return true
		}}
		b := newFileBridge(t, g)
		b.inProject(t, "app.aab", zipped(100))
		if said, err := b.call(t, "play__bundle_upload", map[string]any{"body": "app.aab"}); err == nil || said != "Send it." {
			t.Errorf("%s: the agent reads %q, %v", data, said, err)
		}
		if _, _, tries := g.took(); tries != 0 {
			t.Errorf("%s: the bridge sent %d uploads", data, tries)
		}
	}
}
