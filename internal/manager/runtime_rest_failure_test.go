package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestRestRuntimeFailureTextIsBounded pins that the error of a request that
// got no answer names the server's base address and not the URL Straza
// built, which holds the agent's arguments: the text of a dial no server
// answers, of a written request with no answer and its cause, which
// Manager.Call logs, of a timeout, and of a refused address holds nothing
// of a long path argument or a long query argument, and stays under 1 KiB.
func TestRestRuntimeFailureTextIsBounded(t *testing.T) {
	t.Parallel()
	const marker = "ZQXJ"
	tool := func(name, access, method string) RestTool {
		tl := restTool(name, access, method, "/files/{name}")
		tl.Params = map[string]RestParam{"name": {In: "path", Type: "string", Required: true}, "q": {In: "query", Type: "string"}}
		return tl
	}
	args := func(n int) json.RawMessage {
		b, err := json.Marshal(map[string]string{"name": strings.Repeat(marker, n/4), "q": strings.Repeat(marker, n/4)})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + ln.Addr().String()
	_ = ln.Close() // nothing listens there now
	silent := newRestAPI(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	gone := newRestAPI(t, hangUp)
	rows := []struct {
		name    string
		base    string
		allow   bool
		tool    RestTool
		args    json.RawMessage
		timeout time.Duration
	}{
		{"a dial no server answers", closed, true, tool("files_get", "read", "GET"), args(1 << 20), 0},
		{"a written request with no answer", gone.URL, true, tool("files_put", "write", "POST"), args(64 << 10), 0},
		{"a timeout", silent.URL, true, tool("files_get", "read", "GET"), args(64 << 10), 200 * time.Millisecond},
		{"a refused address", "http://127.0.0.1:9", false, tool("files_get", "read", "GET"), args(1 << 20), 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rt := NewRestRuntime("api", RestSpec{BaseURL: row.base, Tools: []RestTool{row.tool}}, nil, nil)
			rt.AllowLoopback = row.allow
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			ctx := context.Background()
			if row.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, row.timeout)
				defer cancel()
			}
			_, err := rt.Call(ctx, CallInput{Tool: row.tool.Name, Args: row.args, Session: "ses-1"})
			if err == nil {
				t.Fatal("the call answered no error")
			}
			texts := []string{err.Error()}
			if mhr := (*mayHaveRun)(nil); errors.As(err, &mhr) {
				texts = append(texts, mhr.cause.Error())
			}
			for _, text := range texts {
				if strings.Contains(text, marker) || len(text) >= 1<<10 {
					t.Errorf("the text holds %d bytes and the arguments %v, want under 1 KiB and none: %.200q", len(text), strings.Contains(text, marker), text)
				}
			}
		})
	}

	// The dial hook refuses an address after the host of the base URL
	// passed, and send still answers the refusal itself.
	rt := NewRestRuntime("api", RestSpec{BaseURL: "http://localhost:9", Tools: []RestTool{tool("files_get", "read", "GET")}}, nil, nil)
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	st := rt.state.Load()
	req, err := http.NewRequest(http.MethodGet, "http://localhost:9/files/"+strings.Repeat(marker, 1<<18), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.send(context.Background(), st, st.plans.byName["files_get"], req)
	if !errors.Is(err, ErrDialRefused) || refusalOf(err) == nil || strings.Contains(err.Error(), marker) || len(err.Error()) >= 1<<10 {
		t.Errorf("a refusal of the dial hook = %.200v, want the refusal's own sentence", err)
	}
}

// rawAPI is an API that reads each request and answers it with the bytes
// answer, a status line and headers as the test writes them, and closes.
func rawAPI(t *testing.T, answer string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				_, _ = c.Write([]byte(answer))
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestRestRuntimeStatusOutsideHTTP pins that an answer whose status is
// below 200 or above 599, which net/http still reads, is a failed send:
// the request counts as written, so a tool that does not only read gets
// the error of a call that may have run, whose cause names the status, a
// read tool gets the cause itself, and neither carries a status that the
// outcome record would read.
func TestRestRuntimeStatusOutsideHTTP(t *testing.T) {
	t.Parallel()
	read := restTool("items_get", "read", "GET", "/items")
	rows := []struct {
		name, status string
		tool         RestTool
		cause        string
	}{
		{"000 to a destructive DELETE", "000 ", restTool("items_purge", "destructive", "DELETE", "/items"), "the API of api answered with the status 0, which is not an HTTP status"},
		{"000 to a read GET", "000 ", read, "the API of api answered with the status 0, which is not an HTTP status"},
		{"999 to a write POST", "999 Odd", restTool("items_add", "write", "POST", "/items"), "the API of api answered with the status 999, which is not an HTTP status"},
		{"600 to a read GET", "600 Odd", read, "the API of api answered with the status 600, which is not an HTTP status"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base := rawAPI(t, "HTTP/1.1 "+row.status+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			rt := startedRest(t, base, nil, row.tool)
			res, err := rt.Call(context.Background(), CallInput{Tool: row.tool.Name, Session: "ses-1"})
			if res != nil || AnswerStatus(res, err) != 0 {
				t.Errorf("Call = %v, %v with the status %d, want an error and no status", restTexts(res), err, AnswerStatus(res, err))
			}
			if row.tool.Access == "read" {
				if err == nil || err.Error() != row.cause || errors.Is(err, ErrMayHaveRun) {
					t.Errorf("Call err = %v\nwant %q", err, row.cause)
				}
				return
			}
			want := mayHaveRunErr("the API of api took the call, but no answer Straza could read came back", nil).Error()
			mhr := (*mayHaveRun)(nil)
			if !errors.As(err, &mhr) || err.Error() != want || mhr.cause == nil || mhr.cause.Error() != row.cause {
				t.Errorf("Call err = %v, want ErrMayHaveRun with the cause %q", err, row.cause)
			}
		})
	}
}
