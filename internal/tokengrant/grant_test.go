package tokengrant

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// counted counts the bytes read from a body, so a row can say how far Read
// read.
type counted struct {
	r io.ReadCloser
	n int
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func (c *counted) Close() error { return c.r.Close() }

// serve answers one request with h, reads the response with Read and
// reports how many bytes Read took from the body. The client follows no
// redirect, as both token lanes' clients do, and asks for no encoding, so the
// transport unpacks a gzip answer on its own as it does for those clients.
func serve(t *testing.T, h http.HandlerFunc) (Answer, int, *http.Response) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	client := &http.Client{
		Transport:     srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Post(srv.URL, "application/x-www-form-urlencoded", strings.NewReader("grant_type=client_credentials"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	c := &counted{r: resp.Body}
	resp.Body = c
	return Read(resp), c.n, resp
}

// reply answers with status, body and the headers given as name, value
// pairs.
func reply(status int, body []byte, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

// padded is a valid token answer of exactly size bytes.
func padded(size int) []byte {
	const head = `{"access_token":"tok","token_type":"Bearer","expires_in":300,"pad":"`
	const tail = `"}`
	return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
}

// unpacksLarge is a valid token answer behind 10 MiB of white space, packed
// with gzip. Deflate packs at most about 1,000 to 1, so it is about 10 KiB on
// the wire.
func unpacksLarge(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = zw.Write(bytes.Repeat([]byte(" "), 10<<20))
	_, _ = zw.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":300}`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// cutMidBody promises 1,000 bytes, sends 16 and closes the connection.
func cutMidBody(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "1000")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"access_token":`))
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func TestRead(t *testing.T) {
	gz := unpacksLarge(t)
	if len(gz) > 16<<10 {
		t.Fatalf("the packed answer is %d bytes on the wire, want it small", len(gz))
	}
	refusal := []byte(`{"error":"invalid_client","error_description":"Invalid client credentials"}`)
	ok := func(body string) http.HandlerFunc { return reply(http.StatusOK, []byte(body)) }

	type row struct {
		name     string
		h        http.HandlerFunc
		status   int
		want     Fault
		token    string
		lifetime time.Duration
		body     []byte // the Body a Refused answer carries
		read     int    // the bytes Read must take from the body, when not 0
		readMax  int    // the most bytes Read may take from the body, when not 0
		unpacked bool   // the transport unpacked a gzip answer
	}
	cases := []row{
		{name: "answer at the limit", h: reply(200, padded(MaxAnswer)), status: 200, want: OK, token: "tok", lifetime: 300 * time.Second, read: MaxAnswer},
		{name: "answer over the limit", h: reply(200, padded(MaxAnswer+1)), status: 200, want: TooLarge, read: MaxAnswer + 1},
		{name: "answer far over the limit", h: reply(200, padded(1<<20)), status: 200, want: TooLarge, read: MaxAnswer + 1},
		{name: "small on the wire, large unpacked", h: reply(200, gz, "Content-Encoding", "gzip"), status: 200, want: TooLarge, readMax: MaxAnswer + 1, unpacked: true},
		{name: "redirect over the cap", h: reply(302, bytes.Repeat([]byte("a"), 65<<10), "Location", "https://evil.example/token"), status: 302, want: TooLarge, read: MaxAnswer + 1},
		{name: "a failed read", h: cutMidBody, status: 200, want: Unread},
		{name: "refused", h: reply(400, refusal, "Content-Type", "application/json"), status: 400, want: Refused, body: refusal, read: len(refusal)},
		{name: "not JSON", h: ok("access_token=tok&token_type=bearer"), status: 200, want: NotJSON},
		{name: "a lifetime as a string", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":"300"}`), status: 200, want: OK, token: "tok", lifetime: 300 * time.Second},
		{name: "a lifetime as a string that holds no number", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":"soon"}`), status: 200, want: NoLifetime},
		{name: "a lifetime as a string of zero", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":"0"}`), status: 200, want: NoLifetime},
		{name: "a lifetime that is not a number", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":"NaN"}`), status: 200, want: NoLifetime},
		{name: "a lifetime of another JSON type", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":true}`), status: 200, want: NoLifetime},
		{name: "no token", h: ok(`{"token_type":"Bearer","expires_in":300}`), status: 200, want: NoToken},
		{name: "an empty token", h: ok(`{"access_token":"","token_type":"Bearer","expires_in":300}`), status: 200, want: NoToken},
		{name: "not Bearer", h: ok(`{"access_token":"tok","token_type":"mac","expires_in":300}`), status: 200, want: NotBearer},
		{name: "no token type", h: ok(`{"access_token":"tok","expires_in":300}`), status: 200, want: NotBearer},
		{name: "no lifetime", h: ok(`{"access_token":"tok","token_type":"Bearer"}`), status: 200, want: NoLifetime},
		{name: "a lifetime under one second", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":0.5}`), status: 200, want: NoLifetime},
		{name: "a lifetime of one second", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":1}`), status: 200, want: OK, token: "tok", lifetime: time.Second},
		{name: "Bearer in lower case", h: ok(`{"access_token":"tok","token_type":"bearer","expires_in":300}`), status: 200, want: OK, token: "tok", lifetime: 300 * time.Second},
		{name: "lifetime cap", h: ok(`{"access_token":"tok","token_type":"Bearer","expires_in":1e12}`), status: 200, want: OK, token: "tok", lifetime: 24 * time.Hour},
	}
	short := []byte("moved")
	for _, code := range []int{301, 302, 303, 307, 308} {
		cases = append(cases, row{name: "redirect " + http.StatusText(code), h: reply(code, short, "Location", "https://evil.example/token"),
			status: code, want: Redirect, read: len(short)})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, read, resp := serve(t, tc.h)
			if got.Fault != tc.want {
				t.Fatalf("Fault = %d, want %d", got.Fault, tc.want)
			}
			if got.Status != tc.status {
				t.Errorf("Status = %d, want %d", got.Status, tc.status)
			}
			if got.Token != tc.token || got.Lifetime != tc.lifetime {
				t.Errorf("Token, Lifetime = %q, %v, want %q, %v", got.Token, got.Lifetime, tc.token, tc.lifetime)
			}
			if !bytes.Equal(got.Body, tc.body) || (tc.want != Refused && got.Body != nil) {
				t.Errorf("Body = %q, want %q", got.Body, tc.body)
			}
			if (got.Err != nil) != (tc.want == Unread) {
				t.Errorf("Err = %v, want one on Unread only", got.Err)
			}
			if tc.read != 0 && read != tc.read {
				t.Errorf("Read took %d bytes of the body, want %d", read, tc.read)
			}
			if tc.readMax != 0 && read > tc.readMax {
				t.Errorf("Read took %d bytes of the body, want at most %d", read, tc.readMax)
			}
			if tc.unpacked && !resp.Uncompressed {
				t.Error("the transport did not unpack the gzip answer, so the row tested nothing")
			}
		})
	}
}

func TestPause(t *testing.T) {
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i, w := range want {
		if got := Pause(i + 1); got != w*time.Second {
			t.Errorf("Pause(%d) = %v, want %v", i+1, got, w*time.Second)
		}
	}
}
