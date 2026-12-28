package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/store"
)

// The exact sentences of the gateway's limits on values and depth.
const (
	wantGatewayValuesMsg = "Straza: this MCP request was not read, because it holds more than 100,000 values, the most the Straza gateway takes in one request. Send the data in smaller calls, or pass a file's path or address instead of its content."
	wantGatewayDepthMsg  = "Straza: this MCP request was not read, because it is nested more than 128 levels deep, the most the Straza gateway takes in one request. Flatten the arguments."
	wantGatewayLimitLog  = "strazad refused an MCP request that holds more than 100,000 values or is nested more than 128 levels deep, the most it takes in one request. Both limits are fixed. Look at what this session's agent sends if this line repeats."
)

// zeroList answers a JSON list of n zeros.
func zeroList(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat("0,", n), ",") + "]"
}

// withValues answers head, a list of zeros and tail, with as many zeros as
// make the body count exactly total values by the rule of jsonlimit.Scan.
func withValues(t *testing.T, head, tail string, total int) string {
	t.Helper()
	k := total - store.CountValues(head+"[]"+tail) + 1
	body := head + zeroList(k) + tail
	if got := store.CountValues(body); got != total {
		t.Fatalf("the body counts %d values, want %d", got, total)
	}
	return body
}

// withDepth answers head, lists nested n deep and tail, and checks that the
// body nests exactly depth deep.
func withDepth(t *testing.T, head, tail string, n, depth int) string {
	t.Helper()
	body := head + strings.Repeat("[", n) + strings.Repeat("]", n) + tail
	if jsonlimit.Scan([]byte(body), 1<<30, depth) != jsonlimit.None || jsonlimit.Scan([]byte(body), 1<<30, depth-1) != jsonlimit.Depth {
		t.Fatalf("the body does not nest exactly %d deep", depth)
	}
	return body
}

// emptyListsNested answers a JSON list nested depth deep whose innermost
// list holds empty lists, about size bytes in all.
func emptyListsNested(depth, size int) string {
	inner := (size - 2*depth) / 3
	return strings.Repeat("[", depth-1) + "[" + strings.TrimSuffix(strings.Repeat("[],", inner), ",") + "]" + strings.Repeat("]", depth-1)
}

// TestGatewayValueAndDepthLimits pins the value and depth limits at the
// gateway's door, after the byte limit and before any decode: a body at each limit is
// read, one value or one level more is refused with JSON-RPC error -32600
// and the sentence that names the limit, on HTTP 200 with the request's id
// wherever the id stands, and on HTTP 413 with id null when the request has
// none. Each refusal logs one Warn line with the session and the limit. A
// body of 4 MB of empty lists nested 62 deep is refused.
func TestGatewayValueAndDepthLimits(t *testing.T) {
	t.Parallel()
	log, logs := captureLogger()
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.log = log }})
	seedGatewayUser(t, app, "kim", "dev")
	tok, sid := gatewaySession(t, base, "kim")
	const ping = `{"jsonrpc":"2.0","id":3,"method":"ping","params":{"pad":`
	rows := []struct {
		name   string
		path   string
		body   string
		status int
		id     any
		msg    string
		limit  string
	}{
		{"values at the limit are read", "/mcp", withValues(t, ping, `}}`, jsonlimit.MaxValues), http.StatusOK, 3.0, "", ""},
		{"one value over the limit", "/mcp", withValues(t, ping, `}}`, jsonlimit.MaxValues+1), http.StatusOK, 3.0, wantGatewayValuesMsg, "values"},
		{"depth at the limit is read", "/mcp", withDepth(t, ping, `}}`, jsonlimit.MaxDepth-2, jsonlimit.MaxDepth), http.StatusOK, 3.0, "", ""},
		{"one level over the limit", "/mcp", withDepth(t, ping, `}}`, jsonlimit.MaxDepth-1, jsonlimit.MaxDepth+1), http.StatusOK, 3.0, wantGatewayDepthMsg, "depth"},
		{"the id after params answers 200 with the id", "/mcp",
			withValues(t, `{"jsonrpc":"2.0","method":"ping","params":{"pad":`, `},"id":3}`, jsonlimit.MaxValues+1), http.StatusOK, 3.0, wantGatewayValuesMsg, "values"},
		{"a string id after params is kept", "/mcp",
			withDepth(t, `{"jsonrpc":"2.0","method":"ping","params":{"pad":`, `},"id":"call-9"}`, jsonlimit.MaxDepth, jsonlimit.MaxDepth+2), http.StatusOK, "call-9", wantGatewayDepthMsg, "depth"},
		{"a request with no id answers 413", "/mcp",
			withValues(t, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{"pad":`, `}}`, jsonlimit.MaxValues+1), http.StatusRequestEntityTooLarge, nil, wantGatewayValuesMsg, "values"},
		{"a server endpoint answers the same", "/mcp/nope", withValues(t, ping, `}}`, jsonlimit.MaxValues+1), http.StatusOK, 3.0, wantGatewayValuesMsg, "values"},
		{"4 MB of empty lists nested 62 deep", "/mcp",
			`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"bodyapp__echo","arguments":{"a":` + emptyListsNested(62, 4_000_000) + `}}}`,
			http.StatusOK, 9.0, wantGatewayValuesMsg, "values"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			logs.Reset()
			status, res := postRaw(t, base+row.path, tok, row.body)
			if status != row.status || res["id"] != row.id {
				t.Fatalf("answer = %d %v, want %d with id %v", status, res["id"], row.status, row.id)
			}
			var warns []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "level=WARN") && strings.Contains(line, "refused an MCP request") {
					warns = append(warns, line)
				}
			}
			if row.msg == "" {
				if res["result"] == nil || len(warns) != 0 {
					t.Errorf("answer = %v with Warn lines %q, want the ping's result and no line", res, warns)
				}
				return
			}
			errObj, _ := res["error"].(map[string]any)
			if errObj == nil || errObj["code"] != -32600.0 || errObj["message"] != row.msg {
				t.Errorf("error = %v, want -32600 %q", errObj, row.msg)
			}
			if len(warns) != 1 || !strings.Contains(warns[0], wantGatewayLimitLog) ||
				!strings.Contains(warns[0], "session="+sid) || !strings.Contains(warns[0], "limit="+row.limit) {
				t.Errorf("Warn lines = %q, want one %q with session=%s and limit=%s", warns, wantGatewayLimitLog, sid, row.limit)
			}
		})
	}
}

// TestWholeRequestID pins how the id of a whole request over a limit of
// values or depth is found: the top-level key id in any case, before or
// after params, a string or a number only, with every other value stepped
// over. Where encoding/json reads the body, it finds the same id.
func TestWholeRequestID(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, body, want string
	}{
		{"a number first", `{"id":7,"method":"ping","params":{}}`, `7`},
		{"the id after params", `{"jsonrpc":"2.0","method":"m","params":{"a":[1,{"b":"}"}],"c":"\""},"id":7}`, `7`},
		{"a string id after params", `{"params":[[[]]],"id":"call-9"}`, `"call-9"`},
		{"a negative number", `{"params":{},"id":-2.5e3}`, `-2.5e3`},
		{"a key in another case", `{"params":{},"ID":4}`, `4`},
		{"a key with an escape", `{"params":{},"` + "\\" + `u0069D":5}`, `5`},
		{"the last of two ids", `{"id":1,"params":{},"id":2}`, `2`},
		{"an id inside params is not the request's", `{"params":{"id":5}}`, ``},
		{"a key that only starts with id", `{"idx":5,"params":{}}`, ``},
		{"a null id", `{"params":{},"id":null}`, ``},
		{"an object id", `{"params":{},"id":{"x":1}}`, ``},
		{"a list id", `{"params":{},"id":[1]}`, ``},
		{"no id at all", `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`, ``},
		{"a batch", `[{"jsonrpc":"2.0","id":1}]`, ``},
		{"a body that ends inside the object", `{"params":{},"id":3`, ``},
		{"a body that ends inside params", `{"id":3,"params":[[`, ``},
		{"a number that is not one", `{"params":{},"id":1.2.3}`, ``},
		{"a string that does not end", `{"params":{},"id":"abc}`, ``},
		{"a member without a colon", `{"params" {},"id":3}`, ``},
		{"white space around everything", " \n{ \"params\" : [ ] ,\t\"id\" : 8 } ", `8`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := wholeRequestID([]byte(row.body))
			if string(got) != row.want {
				t.Fatalf("id = %q, want %q", got, row.want)
			}
			var req rpcRequest
			if json.Unmarshal([]byte(row.body), &req) == nil && row.want != "" && string(req.ID) != row.want {
				t.Errorf("encoding/json reads the id %q, and wholeRequestID %q", req.ID, row.want)
			}
		})
	}
}

// TestWholeRequestIDAllocatesNothing pins that finding the id of a body the
// gateway refuses builds nothing from it.
func TestWholeRequestIDAllocatesNothing(t *testing.T) {
	body := []byte(`{"jsonrpc":"2.0","method":"ping","params":{"pad":` + emptyListsNested(62, 1<<20) + `},"` + "\\" + `u0069d":"call-9"}`)
	var got []byte
	// AllocsPerRun counts every allocation of the process, and goroutines of
	// other tests in this binary allocate too. An allocation of
	// wholeRequestID itself shows in every round, so one clean round proves
	// there is none.
	n := 1.0
	for round := 0; round < 5 && n != 0; round++ {
		n = testing.AllocsPerRun(10, func() { got = wholeRequestID(body) })
	}
	if n != 0 {
		t.Errorf("wholeRequestID allocated %v times in each of 5 rounds, want 0", n)
	}
	if string(got) != `"call-9"` {
		t.Errorf("id = %q, want \"call-9\"", got)
	}
}
