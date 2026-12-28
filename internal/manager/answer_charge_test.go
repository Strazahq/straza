package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/store"
)

// booking is one call of an AnswerCharge.
type booking struct {
	answer, printed, values int64
	scan                    bool
}

// chargeLog is an AnswerCharge that records each booking and refuses one
// for which refuse, when set, answers true.
type chargeLog struct {
	mu     sync.Mutex
	calls  []booking
	refuse func(booking) bool
}

func (l *chargeLog) charge(answer, printed, values int64, scan bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := booking{answer, printed, values, scan}
	l.calls = append(l.calls, b)
	return l.refuse == nil || !l.refuse(b)
}

// ctx answers a context that carries the log's charge.
func (l *chargeLog) ctx() context.Context {
	return WithAnswerCharge(context.Background(), l.charge)
}

// all answers the bookings so far.
func (l *chargeLog) all() []booking {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

// accepted answers the largest booking of a read that the charge accepted,
// and 0 for none. A read books its bytes as their printed length too.
func (l *chargeLog) accepted() int64 {
	most := int64(0)
	for _, b := range l.all() {
		if b.printed == b.answer && (l.refuse == nil || !l.refuse(b)) {
			most = max(most, b.answer)
		}
	}
	return most
}

// readFree is how much of a message a read takes before its first booking:
// 4 KiB free, and one byte more that shows whether the message ends there.
const readFree = 4<<10 + 1

// refuseAll refuses every booking, refuseOver refuses a booking over n
// bytes, and refuseFull refuses the full price, which Manager.Call books
// after the read: the one booking whose printed length differs from its
// bytes, since JSON prints every answer longer than its bytes.
func refuseAll(booking) bool { return true }

func refuseOver(n int64) func(booking) bool {
	return func(b booking) bool { return b.answer > n }
}

func refuseFull(b booking) bool { return b.printed != b.answer }

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// checkReadBookings checks the bookings of one read of one message: each
// with its bytes as the printed length and the call's scan, the first
// 8 KiB, doubled up to 256 KiB, each later one the booked size plus
// 256 KiB, and none over most.
func checkReadBookings(t *testing.T, name string, calls []booking, most int64, scan bool) {
	t.Helper()
	booked := int64(4 << 10)
	for i, b := range calls {
		if b.printed != b.answer || b.scan != scan {
			t.Errorf("%s: booking %d of the read = %+v, want its bytes as the printed length and the scan %v", name, i, b, scan)
		}
		want := booked + 256<<10
		if booked < 256<<10 {
			want = 2 * booked
		}
		want = min(want, most)
		if b.answer != want {
			t.Errorf("%s: booking %d of the read = %d, want %d", name, i, b.answer, want)
		}
		booked = want
	}
}

// TestRestAnswerBooking pins how answer books the body of a rest server's
// answer: the first 4 KiB free, then ahead of the bytes, growing, never past
// the tool's limit plus one byte, never before the free bytes arrived, and
// the read goes no further than the booked size, nor its bookings more than
// 256 KiB above the bytes it took. An answer of 4 KiB books nothing. A
// refusal at the first booking, in the middle and at the limit plus one byte
// answers ErrAnswerNoMemory, the body of an error status is booked too, an
// answer at the limit is served and one over it is an AnswerTooLargeError. A
// context with no charge books nothing and keeps the tool's limit.
func TestRestAnswerBooking(t *testing.T) {
	t.Parallel()
	wideTool := restTool("items_all", "read", "GET", "/items")
	wideTool.MaxResponseBytes = 4 << 20
	rt := startedRest(t, "http://127.0.0.1:9", nil, restTool("items_get", "read", "GET", "/items"), wideTool)
	p := rt.state.Load().plans.byName["items_get"]
	limit := p.limit
	rows := []struct {
		name    string
		status  int
		body    int64
		charged bool
		refuse  func(booking) bool
		want    string // served, nomemory or toolarge
		wide    bool   // the tool's limit is 4 MiB
	}{
		{"an answer of 2 MiB and one byte books at most 256 KiB ahead", 200, 2<<20 + 1, true, nil, "served", true},
		{"no charge and an answer at the limit", 200, limit, false, nil, "served", false},
		{"an answer at the limit", 200, limit, true, nil, "served", false},
		{"an empty answer", 200, 0, true, refuseAll, "served", false},
		{"an answer of 4 KiB", 200, 4 << 10, true, refuseAll, "served", false},
		{"an answer one byte over the limit", 200, limit + 1, true, nil, "toolarge", false},
		{"no charge and an answer one byte over the limit", 200, limit + 1, false, nil, "toolarge", false},
		{"a refusal at the first booking", 200, limit, true, refuseAll, "nomemory", false},
		{"a refusal in the middle", 200, limit, true, refuseOver(200 << 10), "nomemory", false},
		{"a refusal at the limit plus one byte", 200, limit, true, refuseOver(limit), "nomemory", false},
		{"a refusal before the bytes passed the limit", 200, 2 * limit, true, refuseOver(limit), "nomemory", false},
		{"a refusal of an error status's body", 503, limit, true, refuseOver(100 << 10), "nomemory", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p, limit := p, limit
			if row.wide {
				p = rt.state.Load().plans.byName["items_all"]
				limit = p.limit
			}
			log := &chargeLog{refuse: row.refuse}
			body := &countingReader{r: bytes.NewReader(bytes.Repeat([]byte("a"), int(row.body)))}
			early := 0
			ctx := context.Background()
			if row.charged {
				ctx = WithAnswerCharge(ctx, func(answer, printed, values int64, scan bool) bool {
					if body.n < readFree {
						early++
					}
					return log.charge(answer, printed, values, scan)
				})
			}
			resp := &http.Response{StatusCode: row.status, Header: http.Header{}, Body: io.NopCloser(body)}
			res, err := rt.answer(ctx, p, resp, restWay{})
			switch row.want {
			case "served":
				if err != nil || len(strings.Join(restTexts(res), "")) != int(row.body) && row.body > 0 {
					t.Fatalf("answer = %d bytes, %v, want the %d bytes", len(strings.Join(restTexts(res), "")), err, row.body)
				}
			case "toolarge":
				if tooLarge := (*AnswerTooLargeError)(nil); !errors.As(err, &tooLarge) || tooLarge.Limit != limit || res != nil {
					t.Fatalf("answer = %v, %v, want an AnswerTooLargeError with the limit %d", restTexts(res), err, limit)
				}
			case "nomemory":
				if !errors.Is(err, ErrAnswerNoMemory) || res != nil {
					t.Fatalf("answer = %v, %v, want ErrAnswerNoMemory", restTexts(res), err)
				}
			}
			calls := log.all()
			if !row.charged {
				if len(calls) != 0 {
					t.Errorf("a context with no charge booked %d times", len(calls))
				}
				return
			}
			checkReadBookings(t, row.name, calls, limit+1, false)
			if early > 0 {
				t.Errorf("the read booked %d times before its first %d bytes arrived", early, readFree)
			}
			if row.body <= 4<<10 && len(calls) != 0 {
				t.Errorf("an answer of %d bytes booked %+v, want nothing", row.body, calls)
			}
			booked := max(log.accepted(), readFree)
			if body.n > booked {
				t.Errorf("the read took %d bytes, past the booked %d", body.n, booked)
			}
			for _, b := range calls {
				if b.answer > body.n+256<<10 {
					t.Errorf("a booking of %d, more than 256 KiB above the %d bytes the read took", b.answer, body.n)
				}
			}
			if row.want == "nomemory" && body.n != booked {
				t.Errorf("the read took %d bytes before the refusal, want the booked %d", body.n, booked)
			}
		})
	}
}

// restAnswerManager answers a manager that runs the rest server api, with
// the static credential when cred is set, whose tools answer the bytes the
// tests below read: small (300 KiB), tiny (4 KiB), at and over (the
// default limit and one byte past it), and fill and angle, n bytes of a and
// of <.
func restAnswerManager(t *testing.T, cred bool) *Manager {
	t.Helper()
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		n := 300 << 10
		fill := "a"
		switch name, size, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); name {
		case "tiny":
			n = 4 << 10
		case "at":
			n = restDefaultAnswerBytes
		case "over":
			n = restDefaultAnswerBytes + 1
		case "fill":
			n, _ = strconv.Atoi(size)
		case "angle":
			n, _ = strconv.Atoi(size)
			fill = "<"
		}
		_, _ = io.WriteString(w, strings.Repeat(fill, n))
	})
	tool := func(name, path, params string) string {
		return "{name: " + name + ", access: read, description: Answers., request: {method: GET, path: '" + path + "'}" + params + "}"
	}
	size := ", params: {n: {in: path, type: string, required: true}}"
	block := ""
	if cred {
		block = restBearer
	}
	mf := restManifest(t, api.URL, block, tool("small", "/small", ""), tool("tiny", "/tiny", ""), tool("at", "/at", ""), tool("over", "/over", ""),
		tool("fill", "/fill/{n}", size), tool("angle", "/angle/{n}", size))
	mgr := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
	t.Cleanup(mgr.stopAll)
	if _, err := mgr.Install(context.Background(), mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "api", StatusRunning)
	return mgr
}

// TestRestCallAnswerCharge pins the charge of a rest server's answer through
// Manager.Call. Every booking carries the scan exactly when the call carries
// a credential the echo scan looks for, the read's too. The read books
// growing sizes with its bytes as the printed length. The last booking
// carries the answer's bytes and printed length as answerSize counts them, or
// the text of the error the runtime ended with. An answer of 4 KiB reaches
// the charge only with its full price. A refusal at the first booking, in the
// middle of the read and at the full price drops the answer with
// ErrAnswerNoMemory and hands the record no HTTP status. An answer at the
// limit is served, one over it is still an AnswerTooLargeError, and a call
// with no charge is served and books nothing.
func TestRestCallAnswerCharge(t *testing.T) {
	t.Parallel()
	managers := map[bool]*Manager{false: restAnswerManager(t, false), true: restAnswerManager(t, true)}
	tooLarge := (&AnswerTooLargeError{Limit: restDefaultAnswerBytes}).Error()
	rows := []struct {
		name    string
		cred    bool
		tool    string
		charged bool
		refuse  func(booking) bool
		want    string // served, nomemory or toolarge
		ended   string // the text of the runtime's error, booked last, or "" for a result
	}{
		{"an answer with no credential", false, "small", true, nil, "served", ""},
		{"an answer with a credential", true, "small", true, nil, "served", ""},
		{"an answer of 4 KiB with no credential", false, "tiny", true, nil, "served", ""},
		{"an answer of 4 KiB with a credential", true, "tiny", true, nil, "served", ""},
		{"an answer at the limit", true, "at", true, nil, "served", ""},
		{"an answer over the limit", true, "over", true, nil, "toolarge", tooLarge},
		{"no charge", true, "small", false, nil, "served", ""},
		{"a refusal at the first booking", true, "small", true, refuseAll, "nomemory", ErrAnswerNoMemory.Error()},
		{"a refusal in the middle of the read", false, "small", true, refuseOver(100 << 10), "nomemory", ErrAnswerNoMemory.Error()},
		{"a refusal at the full price", true, "small", true, refuseFull, "nomemory", ""},
		{"a refusal at the full price with no credential", false, "small", true, refuseFull, "nomemory", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			log := &chargeLog{refuse: row.refuse}
			ctx := context.Background()
			if row.charged {
				ctx = log.ctx()
			}
			var secret *Secret
			if row.cred {
				secret = restSecret
			}
			res, err := managers[row.cred].Call(ctx, "ses-1", "", "api", row.tool, nil, secret, nil)
			switch row.want {
			case "served":
				if err != nil || res == nil {
					t.Fatalf("Call = %v, want a result", err)
				}
			case "toolarge":
				if !errors.As(err, new(*AnswerTooLargeError)) {
					t.Fatalf("Call = %v, want an AnswerTooLargeError", err)
				}
			case "nomemory":
				if !errors.Is(err, ErrAnswerNoMemory) || res != nil {
					t.Fatalf("Call = %v, %v, want ErrAnswerNoMemory and no result", restTexts(res), err)
				}
				if s := AnswerStatus(res, err); s != 0 {
					t.Errorf("the record gets the HTTP status %d, want none", s)
				}
			}
			calls := log.all()
			if !row.charged {
				if len(calls) != 0 {
					t.Errorf("a context with no charge booked %d times", len(calls))
				}
				return
			}
			if len(calls) == 0 {
				t.Fatal("the charge saw no booking, want the full price")
			}
			reads, last := calls[:len(calls)-1], calls[len(calls)-1]
			if last.scan != row.cred || last.printed == last.answer {
				t.Errorf("the full price = %+v, want its printed length and the scan %v", last, row.cred)
			}
			if read := len(reads) > 0; read != (row.tool != "tiny") {
				t.Errorf("the read booked %+v, want a booking exactly when the answer is over 4 KiB", reads)
			}
			if row.ended != "" {
				if want := (booking{int64(len(row.ended)), printedLen(row.ended), 0, row.cred}); last != want {
					t.Errorf("the full price = %+v, want the error's text, %+v", last, want)
				}
			} else if res != nil {
				if answer, printed, _ := answerSize(res); last.answer != answer || last.printed != printed {
					t.Errorf("the full price = %+v, want %d bytes and %d printed", last, answer, printed)
				}
			}
			checkReadBookings(t, row.name, reads, restDefaultAnswerBytes+1, row.cred)
		})
	}
}

// TestRestAnswerChargeAtTheLimit pins the three tests each limit gets for the
// answer's charge, against a budget in a stand-in for the gateway's formula:
// an answer that just fits is served, one byte more is dropped, and a text of
// only < with half the bytes of the one that fits is dropped, because it
// prints six times its bytes. The answer that fits ends one byte short of a
// booking of its read, which books ahead at the price of plain text.
func TestRestAnswerChargeAtTheLimit(t *testing.T) {
	t.Parallel()
	mgr := restAnswerManager(t, false)
	const fits = 256<<10 - 1
	cost := func(answer, printed, _ int64) int64 { return 2*answer + 3*printed }
	budget := cost(answerSize(restResult(200, false, "", strings.Repeat("a", fits))))
	charge := func(answer, printed, values int64, _ bool) bool { return cost(answer, printed, values) <= budget }
	ctx := WithAnswerCharge(context.Background(), charge)
	rows := []struct {
		name   string
		path   string
		served bool
	}{
		{"an answer that just fits", "fill/" + strconv.Itoa(fits), true},
		{"an answer one byte over", "fill/" + strconv.Itoa(fits+1), false},
		{"a text of only < with half the bytes", "angle/" + strconv.Itoa(fits/2), false},
	}
	for _, row := range rows {
		tool, n, _ := strings.Cut(row.path, "/")
		res, err := mgr.Call(ctx, "ses-1", "", "api", tool, json.RawMessage(`{"n":"`+n+`"}`), nil, nil)
		if served := err == nil && res != nil; served != row.served {
			t.Errorf("%s: Call = %v, served %v, want %v", row.name, err, served, row.served)
		}
		if !row.served && !errors.Is(err, ErrAnswerNoMemory) {
			t.Errorf("%s: Call = %v, want ErrAnswerNoMemory", row.name, err)
		}
	}
}

// TestAnswerReaderBooksEachMessage pins the booking of a remote server's
// answer read through answerReader: each message is booked ahead of its
// bytes from its free 4 KiB again, so over many events the charge sees each
// event's own bytes and never their sum, a message of 4 KiB books nothing,
// and no booking comes before the free bytes of the first message arrived.
// A refusal in the middle of an event or of a JSON body fails the read with
// ErrAnswerNoMemory, which stays for every later read, runs starved once
// and reads no byte past the booked size.
func TestAnswerReaderBooksEachMessage(t *testing.T) {
	t.Parallel()
	const event = 200 << 10
	events := sseEvents(8, event, "\n\n")
	rows := []struct {
		name   string
		split  answerSplit
		in     []byte
		refuse func(booking) bool
		atMost int64 // the most any booking may hold, 0 for no bound, -1 for no booking
	}{
		{"many events", splitEvent, events, nil, event + event/2},
		{"a refusal in the middle of an event", splitEvent, events, refuseOver(100 << 10), 0},
		{"a refusal in the middle of a JSON body", splitNone, bytes.Repeat([]byte("x"), 1<<20), refuseOver(300 << 10), 0},
		{"a JSON body", splitNone, bytes.Repeat([]byte("x"), 1<<20), nil, 0},
		{"a message of 4 KiB", splitNone, bytes.Repeat([]byte("x"), 4<<10), refuseAll, -1},
		{"events of 4 KiB", splitEvent, sseEvents(8, 4<<10-8, "\n\n"), refuseAll, -1},
	}
	for _, row := range rows {
		for _, size := range []int{4093, 64 << 10, len(row.in)} {
			log := &chargeLog{refuse: row.refuse}
			starved, early := 0, 0
			src := &countingReader{r: chunked{bytes.NewReader(row.in), size}}
			ctx := WithAnswerCharge(context.Background(), func(answer, printed, values int64, scan bool) bool {
				if src.n < readFree {
					early++
				}
				return log.charge(answer, printed, values, scan)
			})
			a := &answerReader{r: src, split: row.split, book: &answerBook{ctx: ctx, most: maxAnswerBytes + 1}, starved: func() { starved++ }}
			n, err := io.Copy(io.Discard, a)
			calls := log.all()
			if early > 0 {
				t.Errorf("%s, in chunks of %d: the read booked %d times before its first %d bytes arrived", row.name, size, early, readFree)
			}
			if row.refuse == nil || row.atMost < 0 {
				if err != nil || n != int64(len(row.in)) || starved != 0 {
					t.Errorf("%s, in chunks of %d: read %d of %d bytes, %v, starved %d times", row.name, size, n, len(row.in), err, starved)
				}
				for _, b := range calls {
					if row.atMost != 0 && b.answer > row.atMost {
						t.Errorf("%s, in chunks of %d: a booking of %d, want at most %d, the message's own bytes", row.name, size, b.answer, row.atMost)
					}
				}
				if row.split == splitEvent && row.atMost > 0 && countFirst(calls) < 8 {
					t.Errorf("%s, in chunks of %d: the booking started %d times, want once for each of the 8 events", row.name, size, countFirst(calls))
				}
				continue
			}
			if !errors.Is(err, ErrAnswerNoMemory) || starved != 1 {
				t.Errorf("%s, in chunks of %d: read %v and starved %d times, want ErrAnswerNoMemory once", row.name, size, err, starved)
			}
			if booked := max(log.accepted(), readFree); src.n > booked {
				t.Errorf("%s, in chunks of %d: the read took %d bytes, past the booked %d", row.name, size, src.n, booked)
			}
			if again, err := a.Read(make([]byte, 16)); again != 0 || !errors.Is(err, ErrAnswerNoMemory) || starved != 1 {
				t.Errorf("%s, in chunks of %d: a read after the refusal = %d, %v, starved %d times", row.name, size, again, err, starved)
			}
			checkReadBookings(t, row.name, calls, maxAnswerBytes+1, false)
		}
	}
}

// countFirst counts the bookings that start a message, the first after its
// free 4 KiB.
func countFirst(calls []booking) int {
	n := 0
	for _, b := range calls {
		if b.answer == 8<<10 {
			n++
		}
	}
	return n
}

// TestRemoteCallAnswerNoMemory pins a tool call of a remote server whose
// answer the charge refuses in the middle, as a JSON body and in the middle
// of an event: the call fails with ErrAnswerNoMemory, and the session
// behaves as after the cap. The SDK neither sends the call again nor
// resumes the stream, at most one notice cancels it, the session is
// closed, and the next call of the same caller runs on a new session.
func TestRemoteCallAnswerNoMemory(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		opts *mcp.StreamableHTTPOptions
	}{
		{"a JSON answer", &mcp.StreamableHTTPOptions{JSONResponse: true}},
		{"an event stream", nil},
		{"an event stream the server can resume", &mcp.StreamableHTTPOptions{EventStore: mcp.NewMemoryEventStore(nil)}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			up := newCapUpstream(t, row.opts)
			r := besideRuntime("big", RemoteSpec{URL: up.URL, Auth: AuthInject}, nil)
			t.Cleanup(r.Stop)
			log := &chargeLog{refuse: refuseOver(256 << 10)}
			_, err := r.Call(log.ctx(), CallInput{Tool: "big", Session: "ses-1", Args: json.RawMessage(`{"size":1048576}`)})
			if !errors.Is(err, ErrAnswerNoMemory) {
				t.Fatalf("the refused call = %v, want ErrAnswerNoMemory", err)
			}
			res, err := r.Call(context.Background(), CallInput{Tool: "big", Session: "ses-1", Args: json.RawMessage(`{"size":5}`)})
			if err != nil || textOf(res) != "xxxxx" {
				t.Fatalf("the next call = %v, %v, want xxxxx", res, err)
			}
			waitFor(t, 10*time.Second, "the DELETE of the closed session", func() bool { return up.deletes.Load() == 1 })
			// The SDK waits a second or more before it resumes a stream, so
			// a resume would show by now.
			time.Sleep(2500 * time.Millisecond)
			if got := up.calls.Load(); got != 2 {
				t.Errorf("the server got %d tools/call POSTs, want 2: the refused call went out again", got)
			}
			if got := up.resumes.Load(); got != 0 {
				t.Errorf("the SDK resumed the stream %d times with a Last-Event-ID, want none", got)
			}
			if got := up.cancels.Load(); got > 1 {
				t.Errorf("the server got %d cancel notices, want at most 1", got)
			}
			if got := up.inits.Load(); got != 2 {
				t.Errorf("the server got %d initialize POSTs, want 2: the next call did not run on a new session", got)
			}
			for _, b := range log.all() {
				if b.answer > 256<<10+256<<10 {
					t.Errorf("a booking of %d, past the first one the charge refused", b.answer)
				}
			}
		})
	}
}

// TestCommandAnswerNoMemory pins a command server's answer that the charge
// refuses at the full price: the call fails with ErrAnswerNoMemory, the
// stdio read booked nothing, and the process serves the next call.
func TestCommandAnswerNoMemory(t *testing.T) {
	t.Parallel()
	mgr := New(Options{Store: testStore(t), Secrets: &fakeSecrets{byApp: map[string]*Secret{}}, HealthInterval: time.Hour})
	t.Cleanup(mgr.stopAll)
	ctx := context.Background()
	if _, err := mgr.Install(ctx, helperManifest(t, "cmd", nil, EnvVar{Name: "STRAZA_HELPER_BIG", Value: "1"}), store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "cmd", StatusRunning)
	log := &chargeLog{refuse: refuseFull}
	if res, err := mgr.Call(log.ctx(), "ses-1", "", "cmd", "big", json.RawMessage(`{"size":300000}`), nil, nil); !errors.Is(err, ErrAnswerNoMemory) || res != nil {
		t.Fatalf("the refused call = %v, %v, want ErrAnswerNoMemory", res, err)
	}
	if calls := log.all(); len(calls) != 1 || calls[0].printed == calls[0].answer || calls[0].scan {
		t.Errorf("the charge saw %+v, want only the full price with no scan", calls)
	}
	res, err := mgr.Call(ctx, "ses-1", "", "cmd", "big", json.RawMessage(`{"size":5}`), nil, nil)
	if err != nil || textOf(res) != "xxxxx" {
		t.Fatalf("the next call = %v, %v, want xxxxx", res, err)
	}
}
