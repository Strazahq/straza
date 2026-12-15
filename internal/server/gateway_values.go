package server

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/jsonlimit"
)

// manyValuesMsg and deepBodyMsg are the agent's answer to an MCP request
// over a limit of jsonlimit, and overLimitLog the operator's Warn line of
// both.
var (
	manyValuesMsg = "Straza: this MCP request was not read, because it holds more than " + thousands(jsonlimit.MaxValues) +
		" values, the most the Straza gateway takes in one request. Send the data in smaller calls, or pass a file's path or address instead of its content."
	deepBodyMsg = fmt.Sprintf("Straza: this MCP request was not read, because it is nested more than %d levels deep, "+
		"the most the Straza gateway takes in one request. Flatten the arguments.", jsonlimit.MaxDepth)
	overLimitLog = fmt.Sprintf("strazad refused an MCP request that holds more than %s values or is nested more than %d levels deep, "+
		"the most it takes in one request. Both limits are fixed. Look at what this session's agent sends if this line repeats.",
		thousands(jsonlimit.MaxValues), jsonlimit.MaxDepth)
)

// refuseOverLimit answers an MCP request whose whole body passed the limit
// over, as refuseLargeBody answers one over the byte limit: JSON-RPC error
// -32600 with the sentence of the limit, HTTP 200 with the request's id and
// HTTP 413 with id null when it has none, one Warn line with the session
// and the limit, and no audit record, because the request is never decided.
func (a *App) refuseOverLimit(w http.ResponseWriter, r *http.Request, claims authn.Claims, body []byte, over jsonlimit.Limit) {
	a.reqlog(r.Context()).Warn(overLimitLog, "session", claims.Session, "limit", over.String())
	msg := manyValuesMsg
	if over == jsonlimit.Depth {
		msg = deepBodyMsg
	}
	status, id := http.StatusOK, wholeRequestID(body)
	if id == nil {
		status, id = http.StatusRequestEntityTooLarge, json.RawMessage("null")
	}
	writeJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcError{Code: -32600, Message: msg}})
}

// memoryFullMsg is the agent's answer to an MCP request that does not fit
// the memory budget of requests in flight, and memoryTooLargeMsg to one
// whose cost alone is above the whole budget while other requests run.
const (
	memoryFullMsg     = "Straza: this MCP request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was done. Try the call again in a few seconds, or send less data in one call."
	memoryTooLargeMsg = "Straza: this MCP request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was done. Send less data in one call, or ask an admin to raise the server's memory limit."
)

// refuseMemoryFull answers an MCP request that does not fit the memory
// budget as refuseOverLimit answers one over a limit: JSON-RPC error
// -32000, the code of a call an MCP server was too busy to take, with msg,
// on HTTP 200 with the request's id, and on HTTP 429 with Retry-After 2
// and id null when it has none or body is nil, unread. The request is
// never decided, so it writes no audit record. An answer the budget drops
// after its call ran has its outcome record instead. The budget counts the
// refusal and logs the operator's line.
func (a *App) refuseMemoryFull(w http.ResponseWriter, body []byte, msg string) {
	a.mem.refuse("gateway")
	status, id := http.StatusOK, wholeRequestID(body)
	if id == nil {
		w.Header().Set("Retry-After", "2")
		status, id = http.StatusTooManyRequests, json.RawMessage("null")
	}
	writeJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcError{Code: -32000, Message: msg}})
}

// wholeRequestID answers the id of a JSON-RPC request from its whole body:
// the value of the last top-level key that reads id without regard to
// case, as encoding/json fills rpcRequest.ID, before or after params, when
// it is a string or a number. It steps over every other value without
// decoding it and allocates nothing, so a body over a limit of values or
// depth costs one more pass. It answers nil for a body that is not one
// object, and for an id of another kind or that is not valid JSON.
func wholeRequestID(body []byte) json.RawMessage {
	i := skipSpace(body, 0)
	if i >= len(body) || body[i] != '{' {
		return nil
	}
	var id []byte
	for i = skipSpace(body, i+1); i < len(body) && body[i] != '}'; {
		if body[i] != '"' {
			return nil
		}
		keyEnd := valueEnd(body, i)
		if keyEnd < 0 {
			return nil
		}
		key := body[i:keyEnd]
		if i = skipSpace(body, keyEnd); i >= len(body) || body[i] != ':' {
			return nil
		}
		start := skipSpace(body, i+1)
		end := valueEnd(body, start)
		if end < 0 {
			return nil
		}
		if keyIsID(key) {
			id = body[start:end]
		}
		switch i = skipSpace(body, end); {
		case i < len(body) && body[i] == ',':
			i = skipSpace(body, i+1)
		case i >= len(body) || body[i] != '}':
			return nil
		}
	}
	if i >= len(body) || len(id) == 0 {
		return nil
	}
	if c := id[0]; (c == '"' || c == '-' || '0' <= c && c <= '9') && json.Valid(id) {
		return id
	}
	return nil
}

// skipSpace answers the index of the first byte of body at or after i that
// is not JSON white space.
func skipSpace(body []byte, i int) int {
	for i < len(body) && (body[i] == ' ' || body[i] == '\t' || body[i] == '\n' || body[i] == '\r') {
		i++
	}
	return i
}

// valueEnd answers the index just past the JSON value that starts at i in
// body: a string to its closing quote, a list or an object to the bracket
// or brace that closes it, outside strings, and any other value to the
// next comma, bracket, brace or white space. It answers -1 when the body
// ends first or no value starts at i.
func valueEnd(body []byte, i int) int {
	if i >= len(body) {
		return -1
	}
	switch body[i] {
	case '"':
		for i++; i < len(body); i++ {
			switch body[i] {
			case '\\':
				i++
			case '"':
				return i + 1
			}
		}
		return -1
	case '[', '{':
		depth := 0
		for ; i < len(body); i++ {
			switch body[i] {
			case '"':
				if i = valueEnd(body, i); i < 0 {
					return -1
				}
				i--
			case '[', '{':
				depth++
			case ']', '}':
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
		return -1
	}
	start := i
	for i < len(body) && skipSpace(body, i) == i && body[i] != ',' && body[i] != ']' && body[i] != '}' && body[i] != ':' {
		i++
	}
	if i == start {
		return -1
	}
	return i
}

// keyIsID reports whether the quoted key raw reads id without regard to
// case once its escapes are read. Every escape other than \u stands for a
// character that is not a letter, so such a key never reads id.
func keyIsID(raw []byte) bool {
	var got [2]rune
	n := 0
	for i := 1; i < len(raw)-1; n++ {
		if n == len(got) {
			return false
		}
		c := rune(raw[i])
		i++
		if c == '\\' {
			if i+5 > len(raw)-1 || raw[i] != 'u' {
				return false
			}
			c = 0
			for _, h := range raw[i+1 : i+5] {
				switch {
				case '0' <= h && h <= '9':
					c = c<<4 | rune(h-'0')
				case 'a' <= h|0x20 && h|0x20 <= 'f':
					c = c<<4 | rune(h|0x20-'a'+10)
				default:
					return false
				}
			}
			i += 5
		}
		got[n] = c
	}
	return n == 2 && got[0]|0x20 == 'i' && got[1]|0x20 == 'd'
}
