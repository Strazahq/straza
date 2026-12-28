package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// unreadBody counts what a client takes of a body to send it.
type unreadBody struct {
	r io.Reader
	n atomic.Int64
}

func (u *unreadBody) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	u.n.Add(int64(n))
	return n, err
}

// TestFileUploadLimits pins the refusals of a request with files that this
// strazad has no room for: a third file of one person, one more file than the
// slots, and a file whose memory is not there. Each answers 429 with a time to
// come back and its sentence before the client sends a byte of the body, and
// the operator's line of full slots is written once a minute.
func TestFileUploadLimits(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", func(a *App) { a.uploads = newUploads(1, a.log) })
	f := zipFile(1000)
	obj := f.object(1)
	msg := message("files__raw_up", `{"body":%f1}`, obj)
	fill := func(t *testing.T, users ...string) {
		for _, u := range users {
			release, refusal := r.app.uploads.take(u)
			if refusal != "" {
				t.Fatalf("a slot for %s was refused: %s", u, refusal)
			}
			t.Cleanup(release)
		}
	}
	others := make([]string, 15)
	for i := range others {
		others[i] = fmt.Sprintf("other-%d", i)
	}
	for _, tc := range []struct {
		name string
		fill func(t *testing.T)
		want string // empty when the upload runs
		line bool
	}{
		{name: "one file of the person on its way", fill: func(t *testing.T) { fill(t, r.user.ID) }},
		{name: "two files of the person on their way", fill: func(t *testing.T) { fill(t, r.user.ID, r.user.ID) }, want: twoText},
		{name: "one slot left", fill: func(t *testing.T) { fill(t, others...) }},
		{name: "no slot left", fill: func(t *testing.T) { fill(t, append(others, "other-15")...) }, want: busyText, line: true},
		{name: "no memory left", fill: func(t *testing.T) {
			lease, ok := r.app.mem.charge(r.app.mem.size - uploadCharge + 1)
			if !ok {
				t.Fatal("the memory cannot be taken")
			}
			t.Cleanup(lease.release)
		}, want: busyText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fill(t)
			for range 2 {
				s := r.carry(msg, []filesend.File{obj}, contents(f))
				body := &unreadBody{r: s.body}
				s.body = body
				ans, err := s.do(t.Context(), t)
				if tc.want == "" {
					if err != nil || ans.text != "stored" {
						t.Fatalf("the upload answered %s %v", ans.raw, err)
					}
					continue
				}
				if err != nil || ans.status != http.StatusTooManyRequests || ans.code != -32000 || ans.message != tc.want || ans.header.Get("Retry-After") != "2" || !strings.Contains(ans.raw, `"id":null`) {
					t.Errorf("the upload answered %d %s %v, want 429 with %q", ans.status, ans.raw, err, tc.want)
				}
				if n := body.n.Load(); n > 0 {
					t.Errorf("the client sent %d bytes of a body that nobody reads", n)
				}
			}
			const line = "strazad refused a file, because all 16 upload slots are taken. If this line repeats, give strazad more processors or add replicas."
			if got := strings.Count(r.log.String(), line); got != map[bool]int{true: 1}[tc.line] {
				t.Errorf("the log has the operator's line %d times", got)
			}
			r.log.Reset()
		})
	}
	r.idle(t)
	for procs, want := range map[int]int{0: 16, 1: 16, 4: 64} {
		if got := newUploads(procs, r.app.log); got.max != want || got.pace.rate != float64(want)/16*50e6 || got.window != time.Minute {
			t.Errorf("%d processors have %d slots and %.0f bytes a second", procs, got.max, got.pace.rate)
		}
	}
}

// TestFileUploadCallOverItsMemory pins that the call in front of the files
// spends memory on top of the file's: with room for the file alone the
// request is refused once its call was read, as any other call without room
// is, and nothing is kept.
func TestFileUploadCallOverItsMemory(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	lease, ok := r.app.mem.charge(r.app.mem.size - uploadCharge)
	if !ok {
		t.Fatal("the memory cannot be taken")
	}
	ans := r.upload(t, "files__raw_up", zipFile(1000))
	if ans.status != http.StatusOK || ans.code != -32000 || ans.message != busyText || !strings.Contains(ans.raw, `"id":7`) {
		t.Errorf("the upload answered %d %s, want 200 with %q", ans.status, ans.raw, busyText)
	}
	lease.release()
	r.idle(t)
}

// TestUploadPace pins that all files together get no more than their bytes a
// second, however many readers share them, and that a reader whose call ended
// waits no longer.
func TestUploadPace(t *testing.T) {
	t.Parallel()
	p := pacer{rate: 1e6}
	start := time.Now()
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			for range 10 {
				p.wait(t.Context(), 10_000)
			}
		})
	}
	all.Wait()
	if took := time.Since(start); took < 390*time.Millisecond || took > 5*time.Second {
		t.Errorf("400 kB at 1 MB a second took %s", took)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	start = time.Now()
	if p.wait(ended, 1e9); time.Since(start) > 5*time.Second {
		t.Error("a reader whose call ended waited on")
	}
}

// TestFileUploadRepeats pins the repeats of a client. A server that takes one
// call a second takes a first request and its file at once, because the two
// spend from different buckets, and refuses the next ones of each. A request
// whose nonce is stale is refused before its body is read, twice as often as
// it comes, and runs with the fresh nonce.
func TestFileUploadRepeats(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "  limits: {rps: 1}\n", nil)
	f := zipFile(1000)
	obj := f.object(1)
	msg := message("files__raw_up", `{"body":%f1}`, obj)
	if ans := r.describe(t, msg); ans.code != -31413 {
		t.Errorf("the first request answered %s", ans.raw)
	}
	if ans := r.upload(t, "files__raw_up", f); ans.text != "stored" {
		t.Errorf("the file right behind it answered %s", ans.raw)
	}
	const limit = "Straza: "
	for what, ans := range map[string]fileAnswer{"a first request": r.describe(t, msg), "a file": r.upload(t, "files__raw_up", f)} {
		if !ans.isError || !strings.HasPrefix(ans.text, limit) || !strings.Contains(ans.text, "rate limit") {
			t.Errorf("%s over the rate answered %s", what, ans.raw)
		}
	}

	key := newProofKey(t)
	tok, _ := mintSession(t, r.app, store.Session{UserID: r.user.ID, HarnessName: "claude-code", HarnessVersion: "2.1.0"}, key)
	nonce := "stale"
	for i := range 3 {
		if i == 2 {
			time.Sleep(1100 * time.Millisecond) // a second for the rate
		}
		s := r.carry(msg, []filesend.File{obj}, contents(f))
		proof, err := dpop.NewProof(key, http.MethodPost, s.url, nonce, tok, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		s.header.Set("Authorization", dpop.Scheme+" "+tok)
		s.header.Set(dpop.HeaderProof, proof)
		body := &unreadBody{r: s.body}
		s.body = body
		ans, err := s.do(t.Context(), t)
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if ans.text != "stored" {
				t.Errorf("the file with a fresh nonce answered %d %s", ans.status, ans.raw)
			}
			continue
		}
		if ans.status != http.StatusUnauthorized || ans.header.Get(dpop.HeaderNonce) == "" || body.n.Load() > 0 {
			t.Errorf("a stale nonce answered %d %s, and the client sent %d bytes", ans.status, ans.raw, body.n.Load())
		}
		if i == 1 {
			nonce = ans.header.Get(dpop.HeaderNonce)
		}
	}
	r.idle(t)
}

// pattern gives n bytes that no part of strazad holds at once: the first
// bytes of a zip file and then its counter.
type pattern struct{ n, at int64 }

func (p *pattern) Read(b []byte) (int, error) {
	if p.at == p.n {
		return 0, io.EOF
	}
	b = b[:min(int64(len(b)), p.n-p.at)]
	for i := range b {
		at := p.at + int64(i)
		if b[i] = byte(at >> (at % 5 * 8)); at < 4 {
			b[i] = "PK\x03\x04"[at]
		}
	}
	p.at += int64(len(b))
	return len(b), nil
}

// TestFileUploadHoldsItsCharge sends a file of 300 MB to a strazad with a
// memory limit of 64 MB and holds two things against the 2 MiB that one file
// is charged: what the budget counts while the file passes, and how far the
// heap grows, sampled each millisecond, with the client and the API of the
// test in it. It runs alone, so that no other test adds to the heap.
func TestFileUploadHoldsItsCharge(t *testing.T) {
	const size = 300_000_000
	r := newFileRig(t, "", func(a *App) { a.mem = newMemBudget(64<<20, a.log, a.metrics) })
	sum := sha256.New()
	if _, err := io.Copy(sum, &pattern{n: size}); err != nil {
		t.Fatal(err)
	}
	obj := filesend.File{ID: "f1", Name: "big.zip", MimeType: "application/zip", Size: size,
		Digest: filesend.Digest{Algorithm: "sha-256", Value: base64.RawURLEncoding.EncodeToString(sum.Sum(nil))}}
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	var held atomic.Int64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			runtime.ReadMemStats(&m)
			peak.Store(max(peak.Load(), m.HeapAlloc))
			held.Store(max(held.Load(), r.app.mem.inFlight.Load()))
		}
	}()
	open := func(int) (io.Reader, error) { return &pattern{n: size}, nil }
	ans, err := r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, open).do(t.Context(), t)
	close(stop)
	<-done
	got := r.api.take(t)
	if err != nil || ans.text != "stored" || len(got) != 1 || !bytes.Equal(got[0].sum[:], sum.Sum(nil)) || got[0].bytes != size {
		t.Fatalf("the upload answered %s %v, and the API got %d requests", ans.raw, err, len(got))
	}
	grew := peak.Load() - min(base.HeapAlloc, peak.Load())
	t.Logf("a file of %d bytes took %d KiB of the budget and grew the heap by %d KiB", int64(size), held.Load()>>10, grew>>10)
	if held.Load() < uploadCharge || held.Load() > uploadCharge+1<<20 {
		t.Errorf("the budget counted %d bytes for the file, want the %d of a file and its call", held.Load(), int64(uploadCharge))
	}
	// The heap grows by a tenth between two collections, which is garbage.
	if limit := uint64(uploadCharge) + base.HeapAlloc/5 + 2<<20; grew > limit {
		t.Errorf("the heap grew by %d KiB while the file passed, want at most %d", grew>>10, limit>>10)
	}
	r.idle(t)
}
