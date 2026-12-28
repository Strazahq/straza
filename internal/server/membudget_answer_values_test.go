package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/manager"
)

// structuredUpstream is a remote MCP server on loopback whose tool wide
// answers sent as its structured content, written to the wire byte for byte
// as a JSON body, or as one event of an event stream when stream is set.
type structuredUpstream struct {
	*httptest.Server
	sent   string
	stream bool
}

func startStructuredUpstream(t *testing.T) *structuredUpstream {
	t.Helper()
	u := &structuredUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&m) != nil {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "s1")
		result := map[string]string{
			"initialize": `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"wide","version":"1"}}`,
			"tools/list": `{"tools":[{"name":"wide","description":"wide","inputSchema":{"type":"object"}}]}`,
			"ping":       `{}`,
		}[m.Method]
		switch {
		case m.Method == "tools/call" && u.stream:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: "+`{"jsonrpc":"2.0","id":%s,"result":{"content":[],"structuredContent":`, m.ID)
			_, _ = io.WriteString(w, u.sent)
			_, _ = io.WriteString(w, "}}\n\n")
		case m.Method == "tools/call":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[],"structuredContent":`, m.ID)
			_, _ = io.WriteString(w, u.sent)
			_, _ = io.WriteString(w, "}}")
		case result == "":
			w.WriteHeader(http.StatusAccepted)
		default:
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
		}
	}))
	t.Cleanup(u.Close)
	return u
}

// jsonListOf answers a JSON list of about size bytes that repeats unit.
func jsonListOf(unit string, size int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(unit+",", size/(len(unit)+1)), ",") + "]"
}

// rowUnit is one row of a table as a query tool answers it.
const rowUnit = `{"id":12345,"name":"alice.example","email":"alice@example.com","active":true,"created_at":"2026-11-02T10:00:00Z","score":12.5,"note":null}`

// TestAnswerCostCoversDecodedValues holds what the read of a remote server's
// answer books, before the SDK decodes it, against the live heap that the
// decoded result then holds, for 4 MiB of short numbers and of lists of two,
// and for 1 MiB of other small values, as a JSON body, and for one of them as
// an event stream. The read counts the values as they arrive, so its last
// booking covers them. The test does not run beside others, because it reads
// the heap of the whole process.
func TestAnswerCostCoversDecodedValues(t *testing.T) {
	app, _ := testApp(t)
	seedGatewayUser(t, app, "kim", "dev")
	up := startStructuredUpstream(t)
	deploySlowApp(t, app, "wideapp", up.URL, 0)
	rows := []struct {
		name, unit string
		size       int
		stream     bool
	}{
		{"short numbers", "1", 4 << 20, false},
		{"lists of two numbers", "[1,2]", 4 << 20, false},
		{"lists of two numbers in an event stream", "[1,2]", 1 << 20, true},
		{"numbers of three digits", "123", 1 << 20, false},
		{"short texts", `"a"`, 1 << 20, false},
		{"lists of 41 numbers", "[" + strings.Repeat("1,", 40) + "1]", 1 << 20, false},
		{"empty lists", "[]", 1 << 20, false},
		{"empty objects", "{}", 1 << 20, false},
		{"objects of one number", `{"a":1}`, 1 << 20, false},
		{"objects of nine numbers", `{"a":1,"b":2,"c":3,"d":4,"e":5,"f":6,"g":7,"h":8,"i":9}`, 1 << 20, false},
		{"rows of short numbers", `{"t":1700000000,"v":12.5}`, 1 << 20, false},
		{"rows of a table", rowUnit, 1 << 20, false},
	}
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			up.sent, up.stream = jsonListOf(row.unit, row.size), row.stream
			var booked []int64
			ctx := manager.WithAnswerCharge(context.Background(), func(answer, printed, values int64, scan bool) bool {
				booked = append(booked, answerCost(answer, printed, values, scan))
				return true
			})
			before := heap()
			res, err := app.manager.Do(ctx, "wideapp", manager.CallInput{Tool: "wide", Session: "ses-heap"})
			if err != nil {
				t.Fatal(err)
			}
			holds := heap() - before
			if len(booked) < 2 {
				t.Fatalf("the answer was booked %d times, want the read and the full price", len(booked))
			}
			// The last booking is the full price, which comes after the decode.
			if read := booked[len(booked)-2]; read < holds {
				t.Errorf("the read booked %.1f MiB, and the decoded result holds %.1f MiB", float64(read)/(1<<20), float64(holds)/(1<<20))
			}
			runtime.KeepAlive(res)
		})
	}
}

// TestGatewayAnswerOfManyValues pins the charge of an answer of many small
// values through the gateway's handler. An answer whose cost is exactly the
// room left is served, and with one byte less it is dropped before it is
// decoded, with the sentence that there is no room now. An answer that is
// small on the wire and large in memory, empty lists of 3 MiB, needs more
// than the whole budget of a 512 MiB pod and reads the sentence for that,
// while 15.9 MiB of ordinary rows are still served there.
func TestGatewayAnswerOfManyValues(t *testing.T) {
	t.Parallel()
	app, _ := testAppPreRun(t, []func(*App){budgetSize(noLimitBudget)})
	kim := seedGatewayUser(t, app, "kim", "dev")
	up := startStructuredUpstream(t)
	deploySlowApp(t, app, "wideapp", up.URL, 0)
	call := func() []byte {
		served := make(chan struct{})
		close(served)
		agent := newSlowAgent(served)
		callAsKim(app, agent, kim.ID, "ses-values", "wideapp__wide", 1)
		return agent.written()
	}
	// What the call holds while its agent has not read the answer is the most
	// it booked.
	numbers := "[" + strings.TrimSuffix(strings.Repeat("1,", 200_000), ",") + "]"
	up.sent = numbers
	read, done := make(chan struct{}), make(chan struct{})
	slow := newSlowAgent(read)
	go func() {
		defer close(done)
		callAsKim(app, slow, kim.ID, "ses-values", "wideapp__wide", 1)
	}()
	select {
	case <-slow.wrote:
	case <-done:
		t.Fatalf("the call ended before its result was written: %.400s", slow.written())
	case <-time.After(30 * time.Second):
		t.Fatal("the result was never written")
	}
	need := app.mem.inFlight.Load()
	close(read)
	<-done
	waitInFlightZero(t, app)
	wire := int64(len(numbers))
	if text := answerCost(wire, wire, 0, false); need < 2*text {
		t.Errorf("an answer of numbers holds a charge of %d, want over twice the %d of a text of its size", need, text)
	}
	rows := []struct {
		name, sent string
		room       int64 // the room left beside a filler, 0 for no filler
		failed     string
	}{
		{"exactly the room", numbers, need, ""},
		{"one byte less than it needs", numbers, need - 1, fmt.Sprintf(wantAnswerNoRoomMsg, "wideapp")},
		{"3 MiB of empty lists", jsonListOf("[]", 3<<20), 0, fmt.Sprintf(wantAnswerOverBudgetMsg, "wideapp")},
		{"15.9 MiB of rows", jsonListOf(rowUnit, 159<<20/10), 0, ""},
	}
	for _, row := range rows {
		up.sent = row.sent
		var filler *memLease
		if row.room > 0 {
			filler = fillBudget(t, app, row.room)
		}
		got := call()
		filler.release()
		switch msg, _ := rpcFailure(got); {
		case msg != row.failed:
			t.Errorf("%s: the agent read %.300q, want the sentence %q", row.name, got, row.failed)
		case row.failed == "" && len(got) < len(row.sent):
			t.Errorf("%s: the agent read %d bytes, want the %d bytes of the answer", row.name, len(got), len(row.sent))
		}
		waitInFlightZero(t, app)
	}
}
