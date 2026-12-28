package manager

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// fileAPI is an API on loopback that takes a file and records what of each
// request arrived.
type fileAPI struct {
	*httptest.Server
	mu    sync.Mutex
	got   []fileArrived
	conns atomic.Int32
}

// fileArrived is one request as the API saw it: the bytes that came, their
// SHA-256, whether the body reached its end, and its headers.
type fileArrived struct {
	bytes  int64
	sum    [32]byte
	whole  bool
	header http.Header
	length int64
}

// newFileAPI starts an API that answers with answer. read reads the rest of
// the request's body and records it, and an answer that never calls it is an
// early one.
func newFileAPI(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, read func())) *fileAPI {
	t.Helper()
	a := &fileAPI{}
	a.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, func() {
			h := sha256.New()
			n, err := io.Copy(h, r.Body)
			got := fileArrived{bytes: n, whole: err == nil, header: r.Header, length: r.ContentLength}
			copy(got.sum[:], h.Sum(nil))
			a.mu.Lock()
			a.got = append(a.got, got)
			a.mu.Unlock()
		})
	}))
	a.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			a.conns.Add(1)
		}
	}
	a.Start()
	t.Cleanup(a.Close)
	return a
}

// arrived answers the requests that reached the API, once none is read any
// more.
func (a *fileAPI) arrived() []fileArrived {
	a.Close()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got
}

// fileCall is one call of the raw tool up against an API, with what the
// gateway's hooks saw.
type fileCall struct {
	content string
	// open replaces the bytes of the file, and last what the gateway does
	// before the end of the file.
	open func() (io.Reader, error)
	last func() error
	// limit is the tool's maxResponseBytes, 0 for the default.
	limit int

	lasts, sents, stops atomic.Int32
}

// run sends the call and answers what came back.
func (c *fileCall) run(ctx context.Context, t *testing.T, api *fileAPI) (*mcp.CallToolResult, error) {
	t.Helper()
	tool := RestTool{Name: "up", Access: "write", Description: "Uploads.", Request: RestRequest{Method: "POST", Path: "/up", Encoding: "raw"},
		Body: map[string]any{"type": "string", "x-straza-file": map[string]any{"types": []any{"*/*"}, "maxBytes": float64(5 << 30)}}}
	tool.MaxResponseBytes = c.limit
	rt := startedRest(t, api.URL, restKey, tool)
	files := []filesend.File{sentFile(1, "a.bin", "text/plain", c.content)}
	return rt.Call(ctx, CallInput{Tool: "up", Args: fileArgs(t, `{"body":%f1}`, files), Secret: restSecret, Session: "ses-1", Files: &FileSend{
		Files: files,
		Open: func(int) (io.Reader, error) {
			if c.open != nil {
				return c.open()
			}
			return strings.NewReader(c.content), nil
		},
		Ended: func(int) error {
			c.lasts.Add(1)
			if c.last != nil {
				return c.last()
			}
			return nil
		},
		Sent: func() { c.sents.Add(1) },
		Stop: func() { c.stops.Add(1) },
	}})
}

// text answers n bytes of text that no compression shortens.
func text(n int) string {
	b := make([]byte, n)
	r := rand.New(rand.NewSource(1)) // #nosec G404 -- the content of a test's file
	for i := range b {
		b[i] = 'a' + byte(r.Intn(26))
	}
	return string(b)
}

// TestRestSendsAFile pins that a file of every size around the hold arrives
// whole and once, with its length, the credential and its type, after the
// last check and never before it.
func TestRestSendsAFile(t *testing.T) {
	for _, size := range []int{0, 1, restHoldBytes - 1, restHoldBytes, restHoldBytes + 1, 3*restHoldBytes + 7, 5 << 20} {
		api := newFileAPI(t, func(w http.ResponseWriter, _ *http.Request, read func()) {
			read()
			_, _ = io.WriteString(w, "stored")
		})
		c := &fileCall{content: text(size)}
		c.last = func() error {
			if size <= restHoldBytes && api.conns.Load() != 0 {
				t.Errorf("%d bytes: the API was dialed before the last check", size)
			}
			return nil
		}
		res, err := c.run(t.Context(), t, api)
		if err != nil || res.IsError || fmt.Sprint(restTexts(res)) != "[stored]" {
			t.Fatalf("%d bytes: the call answered %v %v", size, restTexts(res), err)
		}
		got := api.arrived()
		if len(got) != 1 || !got[0].whole || got[0].bytes != int64(size) || got[0].sum != sha256.Sum256([]byte(c.content)) || got[0].length != int64(size) {
			t.Errorf("%d bytes: the API got %d requests, the first %d bytes with the length %d, whole %v", size, len(got), got[0].bytes, got[0].length, got[0].whole)
		}
		if h := got[0].header; h.Get("Authorization") != "Bearer the stored key" || h.Get("Content-Type") != "text/plain" {
			t.Errorf("%d bytes: the API got the headers %v", size, h)
		}
		if c.lasts.Load() != 1 || c.sents.Load() != 1 || c.stops.Load() != 0 {
			t.Errorf("%d bytes: the last check ran %d times, sent %d and stop %d", size, c.lasts.Load(), c.sents.Load(), c.stops.Load())
		}
	}
}

// TestRestBreaksAFileOff pins that a call which fails before its last check
// passed never gives the API a whole body, whether the file or the check
// failed, that the API misses at least what the runtime holds back, and that
// a short one is not sent at all.
func TestRestBreaksAFileOff(t *testing.T) {
	fault := errors.New("the file differs")
	broken := func(content string, at int) func() (io.Reader, error) {
		return func() (io.Reader, error) {
			return io.MultiReader(strings.NewReader(content[:at]), &brokenReader{fault}), nil
		}
	}
	for _, size := range []int{1000, 1 << 20} {
		content := text(size)
		for name, c := range map[string]*fileCall{
			"the file cannot be opened":   {content: content, open: func() (io.Reader, error) { return nil, fault }},
			"the file breaks at once":     {content: content, open: broken(content, 0)},
			"the file breaks half way":    {content: content, open: broken(content, size/2)},
			"the file differs at its end": {content: content, open: broken(content, size)},
			"the last check refuses":      {content: content, last: func() error { return fault }},
		} {
			t.Run(fmt.Sprintf("%s at %d bytes", name, size), func(t *testing.T) {
				api := newFileAPI(t, func(w http.ResponseWriter, _ *http.Request, read func()) { read() })
				if res, err := c.run(t.Context(), t, api); !errors.Is(err, fault) || res != nil {
					t.Fatalf("the call answered %v %v, want the fault", restTexts(res), err)
				}
				for _, got := range api.arrived() {
					if got.whole || got.bytes > int64(size-restHoldBytes) || got.length != int64(size) {
						t.Errorf("the API got %d of %d bytes, whole %v", got.bytes, size, got.whole)
					}
				}
				if size <= restHoldBytes && api.conns.Load() != 0 {
					t.Error("the API was dialed for a call that was broken off first")
				}
				if c.sents.Load() != 0 {
					t.Error("the request counts as sent")
				}
			})
		}
	}
}

// TestRestEarlyAnswer pins an answer that comes before the API has the whole
// file. A 4xx answers the call as it always does, a 5xx is a failure, and
// anything below 400 may have run the call. In no case does the last check
// run, because the file never went out whole.
func TestRestEarlyAnswer(t *testing.T) {
	const size = 4 << 20
	for _, tc := range []struct {
		code int
		want func(t *testing.T, res *mcp.CallToolResult, err error)
	}{
		{413, func(t *testing.T, res *mcp.CallToolResult, err error) {
			if err != nil || !res.IsError || fmt.Sprint(restTexts(res)) != "[The API answered HTTP 413 Request Entity Too Large. too big]" || AnswerStatus(res, err) != 413 {
				t.Errorf("a 413 answered %q %v", restTexts(res), err)
			}
		}},
		{401, func(t *testing.T, _ *mcp.CallToolResult, err error) {
			if refused := (*RefusedError)(nil); !errors.As(err, &refused) || refused.Status != 401 {
				t.Errorf("a 401 answered %v", err)
			}
		}},
		{503, func(t *testing.T, _ *mcp.CallToolResult, err error) {
			if err == nil || !ServerEnded(err) || errors.Is(err, ErrMayHaveRun) || err.Error() != "The API answered HTTP 503 Service Unavailable" {
				t.Errorf("a 503 answered %v", err)
			}
		}},
		{200, func(t *testing.T, _ *mcp.CallToolResult, err error) {
			if !errors.Is(err, ErrMayHaveRun) {
				t.Errorf("a 200 answered %v", err)
			}
		}},
		{307, func(t *testing.T, _ *mcp.CallToolResult, err error) {
			if !errors.Is(err, ErrMayHaveRun) {
				t.Errorf("a 307 answered %v", err)
			}
		}},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			// The API answers after the first bytes and then reads on, so the
			// file waits for the answer to be read and not for the API.
			api := newFileAPI(t, func(w http.ResponseWriter, r *http.Request, read func()) {
				_, _ = io.ReadFull(r.Body, make([]byte, 1000))
				_ = http.NewResponseController(w).EnableFullDuplex()
				w.Header().Set("Location", "/elsewhere")
				w.Header().Set("Content-Length", "7")
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, "too big")
				_ = http.NewResponseController(w).Flush()
				read()
			})
			c := &fileCall{content: text(size)}
			// The client of the gateway is slower than the API's answer.
			c.open = func() (io.Reader, error) {
				return io.MultiReader(strings.NewReader(c.content[:size/2]), &slowReader{r: strings.NewReader(c.content[size/2:]), wait: 300 * time.Millisecond}), nil
			}
			res, err := c.run(t.Context(), t, api)
			tc.want(t, res, err)
			if c.lasts.Load() != 0 || c.sents.Load() != 1 || c.stops.Load() != 1 {
				t.Errorf("the last check ran %d times, sent %d and stop %d, want 0, 1 and 1", c.lasts.Load(), c.sents.Load(), c.stops.Load())
			}
			for _, got := range api.arrived() {
				if got.whole {
					t.Error("the API got the whole file after its answer")
				}
			}
		})
	}
}

// slowReader waits once before its first byte.
type slowReader struct {
	r    io.Reader
	wait time.Duration
}

func (s *slowReader) Read(p []byte) (int, error) {
	time.Sleep(s.wait)
	s.wait = 0
	return s.r.Read(p)
}

// TestRestFileNoAnswer pins what the end of a connection means: before the
// API has the whole file the call failed, and after it the call may have
// run. A call whose time ends has the context's error.
func TestRestFileNoAnswer(t *testing.T) {
	hang := func(read bool) *fileAPI {
		return newFileAPI(t, func(w http.ResponseWriter, _ *http.Request, all func()) {
			if read {
				all()
			}
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		})
	}
	c := &fileCall{content: text(8 << 20)}
	if _, err := c.run(t.Context(), t, hang(false)); err == nil || errors.Is(err, ErrMayHaveRun) || c.lasts.Load() != 0 {
		t.Errorf("a connection closed before the file answered %v, and the last check ran %d times", err, c.lasts.Load())
	}
	c = &fileCall{content: text(100)}
	if _, err := c.run(t.Context(), t, hang(true)); !errors.Is(err, ErrMayHaveRun) || c.sents.Load() != 1 {
		t.Errorf("a connection closed after the file answered %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	c = &fileCall{content: text(100)}
	api := newFileAPI(t, func(_ http.ResponseWriter, r *http.Request, read func()) {
		read()
		<-r.Context().Done()
	})
	if _, err := c.run(ctx, t, api); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrMayHaveRun) {
		t.Errorf("a call out of time answered %v", err)
	}
}

// TestRestFileStopsReading pins that a call that ends while a file's reader
// waits for bytes stops that read, and answers only once no read of the file
// runs any more, because the reader belongs to the request of the client.
func TestRestFileStopsReading(t *testing.T) {
	var reading atomic.Bool
	unblock := make(chan struct{})
	api := newFileAPI(t, func(_ http.ResponseWriter, _ *http.Request, read func()) { read() })
	content := text(1 << 20)
	ctx, cancel := context.WithCancel(t.Context())
	files := []filesend.File{sentFile(1, "a.bin", "text/plain", content)}
	tool := RestTool{Name: "up", Access: "write", Description: "Uploads.", Request: RestRequest{Method: "POST", Path: "/up", Encoding: "raw"},
		Body: map[string]any{"type": "string", "x-straza-file": map[string]any{"types": []any{"*/*"}, "maxBytes": 5e9}}}
	rt := startedRest(t, api.URL, nil, tool)
	var stopped sync.Once
	_, err := rt.Call(ctx, CallInput{Tool: "up", Args: fileArgs(t, `{"body":%f1}`, files), Files: &FileSend{
		Files: files,
		Open: func(int) (io.Reader, error) {
			return io.MultiReader(strings.NewReader(content[:size1M/2]), readerFunc(func([]byte) (int, error) {
				reading.Store(true)
				defer reading.Store(false)
				cancel()
				<-unblock
				return 0, errors.New("the read was stopped")
			})), nil
		},
		Ended: func(int) error { t.Error("the check ran"); return nil },
		Sent:  func() { t.Error("the request counts as sent") },
		Stop: func() {
			stopped.Do(func() { time.AfterFunc(20*time.Millisecond, func() { close(unblock) }) })
		},
	}})
	if err == nil || reading.Load() {
		t.Errorf("the call answered %v while a read of the file runs = %v", err, reading.Load())
	}
}

const size1M = 1 << 20

// readerFunc is a Read as a func.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestManagerSendsFilesToRestAlone pins that the manager hands files to a
// REST API server and refuses them for any other runtime, whose server would
// get the file object as an argument.
func TestManagerSendsFilesToRestAlone(t *testing.T) {
	api := newFileAPI(t, func(w http.ResponseWriter, _ *http.Request, read func()) {
		read()
		_, _ = io.WriteString(w, "stored")
	})
	m := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(m.stopAll)
	if _, err := m.Install(t.Context(), restManifest(t, api.URL, "", fileTool("raw", "{type: string, x-straza-file: {types: [text/plain], maxBytes: 100}}")), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, "api", StatusRunning)
	files := []filesend.File{sentFile(1, "a.txt", "text/plain", "hello")}
	up := func() *FileSend {
		return &FileSend{Files: files, Open: func(int) (io.Reader, error) { return strings.NewReader("hello"), nil },
			Ended: func(int) error { return nil }, Sent: func() {}, Stop: func() {}}
	}
	args := fileArgs(t, `{"body":%f1}`, files)
	res, err := m.Do(t.Context(), "api", CallInput{Tool: "up", Args: args, Session: "ses-1", Files: up()})
	if err != nil || fmt.Sprint(restTexts(res)) != "[stored]" {
		t.Errorf("the REST API server answered %v %v", restTexts(res), err)
	}
	// The same call without its file reaches no API.
	if _, err := m.Call(t.Context(), "ses-1", "", "api", "up", args, nil, nil); err == nil || !strings.Contains(err.Error(), "did not come with it") {
		t.Errorf("a file object without its file answered %v", err)
	}
	m.mu.Lock()
	m.byName["api"].runtime = NewRemoteRuntime("api", RemoteSpec{URL: api.URL}, nil, nil)
	m.mu.Unlock()
	if _, err := m.Do(t.Context(), "api", CallInput{Tool: "up", Args: args, Session: "ses-1", Files: up()}); !errors.Is(err, ErrNotReady) {
		t.Errorf("a remote server answered %v, want the call not sent", err)
	}
	if got := api.arrived(); len(got) != 1 {
		t.Errorf("the API got %d requests, want 1", len(got))
	}
}
