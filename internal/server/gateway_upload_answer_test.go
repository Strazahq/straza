package server

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/filesend"
)

// slowLink passes connections on to addr as a slow and distant network does:
// rate bytes a second go up, and what comes down arrives a while after it was
// sent. A connection that the server resets is reset for the client too, and
// what is still on its way down is lost with it.
func slowLink(t *testing.T, addr string, rate int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", addr)
			if err != nil {
				_ = client.Close()
				return
			}
			go func() {
				buf := make([]byte, 64<<10)
				for {
					n, err := client.Read(buf)
					if err != nil {
						// The client is done, which the server learns at once.
						_ = server.Close()
						return
					}
					if _, err := server.Write(buf[:n]); err != nil {
						_ = client.(*net.TCPConn).SetLinger(0)
						_ = client.Close()
						return
					}
					time.Sleep(time.Duration(n) * time.Second / time.Duration(rate))
				}
			}()
			go func() {
				defer func() { _ = client.Close() }()
				buf := make([]byte, 64<<10)
				for {
					time.Sleep(100 * time.Millisecond)
					n, err := server.Read(buf)
					if n > 0 {
						if _, err := client.Write(buf[:n]); err != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestFileUploadAnswerArrives pins that the client reads the sentence of
// every refusal of a request with files, wherever in a body of 50 MB it falls:
// before the first byte, in the call, in the file and after the last byte.
// The connection is slow, and there is a reverse proxy on it or none.
func TestFileUploadAnswerArrives(t *testing.T) {
	t.Parallel()
	const size = 50_000_000
	f := zipFile(size)
	obj := f.object(1)
	other := f
	other.content = f.content[:size-1] + "x"
	text := f
	text.mime = "text/plain"
	const notSent = "Straza: your access changed during the upload (the session, the device or the user was revoked), so files did not get the whole request. Tell the user."
	for _, way := range []string{"direct", "through a proxy"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			r := newFileRig(t, "", nil)
			front, client := strings.TrimPrefix(r.base, "http://"), fileClientHTTP
			if way != "direct" {
				to, err := url.Parse(r.base)
				if err != nil {
					t.Fatal(err)
				}
				proxy := httputil.NewSingleHostReverseProxy(to)
				proxy.Transport = &http.Transport{ExpectContinueTimeout: 10 * time.Second}
				srv := httptest.NewServer(proxy)
				t.Cleanup(srv.Close)
				front = srv.Listener.Addr().String()
				// This client does not say that it closes the connection. A
				// proxy written in Go that hears so resets the connection
				// right after an early answer, and strazad cannot help that.
				client = &http.Client{Transport: &http.Transport{ExpectContinueTimeout: 10 * time.Second}}
				t.Cleanup(client.CloseIdleConnections)
			}
			base := slowLink(t, front, 40_000_000)
			for _, tc := range []struct {
				name    string
				prepare func(t *testing.T) *carriedCall
				status  int
				want    string
			}{
				{"no slot, before the body", func(t *testing.T) *carriedCall {
					for range 2 {
						release, refusal := r.app.uploads.take(r.user.ID)
						if refusal != "" {
							t.Fatal(refusal)
						}
						t.Cleanup(release)
					}
					return r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, contents(f))
				}, 429, twoText},
				{"the call is no call", func(*testing.T) *carriedCall {
					return r.carry(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, []filesend.File{obj}, contents(f))
				}, 400, "invalid request: a request that carries files holds a tools/call with an id"},
				{"the policy denies, before the file", func(*testing.T) *carriedCall {
					return r.carry(message("files__deny_up", `{"body":%f1}`, obj), []filesend.File{obj}, contents(f))
				}, 200, "Straza: No file leaves this week"},
				{"no approval, before the file", func(*testing.T) *carriedCall {
					return r.carry(message("files__hold_up", `{"body":%f1}`, obj), []filesend.File{obj}, contents(f))
				}, 200, unusedText},
				{"another type, at the first bytes", func(*testing.T) *carriedCall {
					o := text.object(1)
					return r.carry(message("files__raw_up", `{"body":%f1}`, o), []filesend.File{o}, contents(f))
				}, 200, changedText},
				{"the API refuses in the middle", func(*testing.T) *carriedCall {
					r.api.does(func(w http.ResponseWriter, req *http.Request, _ func() arrival) {
						_, _ = io.CopyN(io.Discard, req.Body, 20_000_000)
						w.Header().Set("Content-Length", "7")
						w.WriteHeader(http.StatusRequestEntityTooLarge)
						_, _ = io.WriteString(w, "too big")
					})
					return r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, contents(f))
				}, 200, "The API answered HTTP 413 Request Entity Too Large.too big"},
				{"another last byte", func(*testing.T) *carriedCall {
					r.api.does(nil)
					return r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, contents(other))
				}, 200, changedText},
				{"revoked, after the last byte", func(t *testing.T) *carriedCall {
					g, open := gated(f.content, 0)
					go func() {
						<-g.reached
						defer close(g.resume)
						r.moving(t, 1)
						r.app.denylist.revokeSession(r.session)
					}()
					return r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, open)
				}, 200, notSent},
				{"revoked, before the body", func(*testing.T) *carriedCall {
					return r.carry(message("files__raw_up", `{"body":%f1}`, obj), []filesend.File{obj}, contents(f))
				}, 403, "Straza: this session has been revoked. Start a new session: its check-in uses this device's existing enrollment, so re-enrolling is not needed"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := tc.prepare(t)
					s.url, s.client = base+"/mcp", client
					start := time.Now()
					ans, err := s.do(t.Context(), t)
					if err != nil || ans.status != tc.status || !strings.Contains(ans.raw, quotedText(tc.want)) && ans.text != tc.want {
						t.Errorf("the client read %d %s %v after %s, want %d %q", ans.status, ans.raw, err, time.Since(start), tc.status, tc.want)
					}
				})
			}
			r.api.does(nil)
			if n := r.api.wholes(t); n != 0 {
				t.Errorf("the API got %d whole requests", n)
			}
			r.idle(t)
		})
	}
}

// quotedText is text as JSON writes it.
func quotedText(text string) string { return strings.Trim(jsonString(text), `"`) }
