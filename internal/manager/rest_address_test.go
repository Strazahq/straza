package manager

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5" // #nosec G501 -- the checksum under test
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// uploadHost is a stand-in for the host of somebody else that takes uploads,
// under every name and at port 443. The runtime reaches it through a proxy on
// loopback, so no test needs that port or a name server. It keeps the bytes of
// each request as they came.
type uploadHost struct {
	proxy  string
	roots  *x509.CertPool
	answer http.HandlerFunc
	early  bool // it answers after the first bytes of a body, and reads on

	mu    sync.Mutex
	raw   [][]byte
	whole []bool
	asked []string // the hosts that the proxy was asked for
}

func newUploadHost(t *testing.T, answer http.HandlerFunc) *uploadHost {
	t.Helper()
	h := &uploadHost{answer: answer, roots: x509.NewCertPool()}
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		return ln
	}
	storage, proxy := listen(), listen()
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.early {
			_, _ = io.ReadFull(r.Body, make([]byte, 1000))
			_ = http.NewResponseController(w).EnableFullDuplex()
			h.answer(w, r)
			_ = http.NewResponseController(w).Flush()
		}
		_, err := io.Copy(io.Discard, r.Body)
		h.mu.Lock()
		h.whole = append(h.whole, err == nil)
		h.mu.Unlock()
		if !h.early {
			h.answer(w, r)
		}
	})}
	trust := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certOfEveryName(t, h.roots)}
	go func() { _ = srv.Serve(&rawListener{Listener: tls.NewListener(storage, trust), host: h}) }()
	t.Cleanup(func() { _ = srv.Close() })
	h.proxy = "http://" + proxy.Addr().String()
	go func() {
		for {
			c, err := proxy.Accept()
			if err != nil {
				return
			}
			go h.tunnel(c, storage.Addr().String())
		}
	}()
	return h
}

// certOfEveryName answers a certificate for whatever name a client asks for,
// signed by an authority that it adds to roots.
func certOfEveryName(t *testing.T, roots *x509.CertPool) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "a test authority"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(signed)
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{strings.ToLower(hello.ServerName)}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), key)
		return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, err
	}
}

// tunnel serves one CONNECT of the proxy.
func (h *uploadHost) tunnel(c net.Conn, to string) {
	defer func() { _ = c.Close() }()
	in := bufio.NewReader(c)
	req, err := http.ReadRequest(in)
	if err != nil || req.Method != http.MethodConnect {
		return
	}
	h.mu.Lock()
	h.asked = append(h.asked, req.Host)
	h.mu.Unlock()
	up, err := net.Dial("tcp", to)
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
	go func() {
		_, _ = io.Copy(up, in)
		_ = up.(*net.TCPConn).CloseWrite()
	}()
	_, _ = io.Copy(c, up)
}

// rawListener hands out connections that keep what is read from them.
type rawListener struct {
	net.Listener
	host *uploadHost
}

func (r *rawListener) Accept() (net.Conn, error) {
	c, err := r.Listener.Accept()
	if err != nil {
		return nil, err
	}
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	r.host.raw = append(r.host.raw, nil)
	return &rawConn{Conn: c, host: r.host, i: len(r.host.raw) - 1}, nil
}

type rawConn struct {
	net.Conn
	host *uploadHost
	i    int
}

func (c *rawConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.host.mu.Lock()
	c.host.raw[c.i] = append(c.host.raw[c.i], p[:n]...)
	c.host.mu.Unlock()
	return n, err
}

// got answers the requests that arrived, each as its bytes, and how many of
// them had a whole body.
func (h *uploadHost) got() ([]string, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, raw := range h.raw {
		if len(raw) > 0 {
			out = append(out, string(raw))
		}
	}
	whole := 0
	for _, w := range h.whole {
		if w {
			whole++
		}
	}
	return out, whole
}

// serves lets the runtime rt reach the host.
func (h *uploadHost) serves(t *testing.T, rt *RestRuntime) {
	t.Helper()
	proxy, err := url.Parse(h.proxy)
	if err != nil {
		t.Fatal(err)
	}
	rt.once.Proxy = http.ProxyURL(proxy)
	rt.once.TLSClientConfig.RootCAs = h.roots
}

// The tools of the tests: reserve answers {"data":{"url":ADDRESS}}, and send
// and send_form take that address, at uploads.example.com and below
// blob.example.com.
const (
	uploadAt    = "address: {hosts: [uploads.example.com, '*.blob.example.com'], from: {reserve: data.url}}"
	uploadFile  = "{type: string, x-straza-file: {types: ['*/*'], maxBytes: 5000000}}"
	uploadTools = "{name: reserve, access: write, description: Reserves., request: {method: POST, path: /uploads}, body: {type: object}}, " +
		"{name: send, access: write, description: Sends., request: {method: PUT, encoding: raw, " + uploadAt + "}, params: {kind: {in: header, name: X-Blob-Kind, type: string}}, responseHeaders: [ETag, Location], body: " + uploadFile + "}, " +
		"{name: send_form, access: write, description: Sends a form., request: {method: POST, encoding: multipart, " + uploadAt + "}, body: {type: object, properties: {key: {type: string}, file: " + uploadFile + "}}}"
)

// uploadRig is a manager with the server api over a stand-in API that answers
// each reservation with the address next.
type uploadRig struct {
	mgr   *Manager
	api   *restAPI
	next  atomic.Value // string
	seen  atomic.Value // http.Header of the last request to the API
	appID string
	logs  *lockedBuffer
}

// newUploadRig installs the server with the credential block cred. Its fixed
// header X-Api-Team is meant for the API alone.
func newUploadRig(t *testing.T, secrets SecretSource, cred string, key []byte) *uploadRig {
	t.Helper()
	r := &uploadRig{logs: &lockedBuffer{}}
	r.api = newRestAPI(t, func(w http.ResponseWriter, req *http.Request) {
		r.seen.Store(req.Header)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"url": r.next.Load(), "name": r.next.Load()}})
	})
	extra := ""
	if cred != "" {
		extra = "  credential: " + cred + "\n"
	}
	mf, err := Parse([]byte(restDoc("api", "{baseUrl: '"+r.api.URL+"', headers: [{name: X-Api-Team, value: the-fixed-header}], tools: ["+uploadTools+"]}", extra)))
	if err != nil {
		t.Fatal(err)
	}
	r.mgr = New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true, AddressKey: key, Log: slog.New(slog.NewTextHandler(r.logs, nil))})
	t.Cleanup(r.mgr.stopAll)
	row, err := r.mgr.Install(context.Background(), mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	r.appID = row.ID
	waitSettled(t, r.mgr, "api")
	return r
}

// uploader is the ID of the user of these tests.
const uploader = "u-kim"

// reserve calls the tool reserve as uploader while the API hands out address,
// and answers the address as the agent reads it in the answer.
func (r *uploadRig) reserve(t *testing.T, address string, secret *Secret) string {
	t.Helper()
	return r.reserveAs(t, uploader, address, secret)
}

func (r *uploadRig) reserveAs(t *testing.T, user, address string, secret *Secret) string {
	t.Helper()
	r.next.Store(address)
	res, err := r.mgr.Do(context.Background(), "api", CallInput{Tool: "reserve", Args: json.RawMessage(`{"body":{}}`), Secret: secret, Session: "ses-1", User: user})
	if err != nil || res.IsError {
		t.Fatalf("reserve = %v, %v", restTexts(res), err)
	}
	var answer struct{ Data struct{ URL, Name string } }
	if err := json.Unmarshal([]byte(restTexts(res)[0]), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Data.Name != address {
		t.Fatalf("the address at another place reads %s", answer.Data.Name)
	}
	return answer.Data.URL
}

// uploadCall is one call that sends files, with what the gateway's hooks saw.
type uploadCall struct {
	tool, address, more string // more goes beside the address in the arguments
	contents            []string
	user, session       string // uploader and ses-1 when both are empty
	ended               func(int) error
	ends, sents         atomic.Int32
}

func (c *uploadCall) args(t *testing.T, files []filesend.File) json.RawMessage {
	t.Helper()
	address, _ := json.Marshal(c.address)
	body := "%f1"
	if c.tool == "send_form" {
		body = `{"key":"the key","file":%f1}`
	}
	return fileArgs(t, `{"address":`+string(address)+c.more+`,"body":`+body+`}`, files)
}

func (c *uploadCall) run(t *testing.T, mgr *Manager, secret *Secret) (*mcp.CallToolResult, error) {
	t.Helper()
	files := make([]filesend.File, len(c.contents))
	for i, content := range c.contents {
		files[i] = sentFile(i+1, "shot.png", "text/plain", content)
	}
	// A guard that lets a dial through would wait for the network.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	user, session := c.user, c.session
	if user == "" && session == "" {
		user, session = uploader, "ses-1"
	}
	return mgr.Do(ctx, "api", CallInput{Tool: c.tool, Args: c.args(t, files), Secret: secret, Session: session, User: user, Files: &FileSend{
		Files: files,
		Open:  func(i int) (io.Reader, error) { return strings.NewReader(c.contents[i]), nil },
		Ended: func(i int) error {
			c.ends.Add(1)
			if c.ended != nil {
				return c.ended(i)
			}
			return nil
		},
		Sent: func() { c.sents.Add(1) },
		Stop: func() {},
	}})
}

// sentLine is the text about a file that was sent.
func sentLine(content, size string) string {
	return fmt.Sprintf("Straza sent shot.png, %s. MD5 %x, SHA-256 %x.", size, md5.Sum([]byte(content)), sha256.Sum256([]byte(content))) // #nosec G401 -- the checksum under test
}

// signedPath is a path and a query that a client which reads them would write
// another way.
const signedPath = "/a%2Fb//c%20d/../e+f?X-Amz-Signature=0a1b2c3d4e5f60718293&k=v%2Fw+x%20y=&z=%zz&&"

// TestAddressWire pins what leaves for an upload address, for every kind of
// credential: the path and the query byte for byte, the tool's own headers and
// the file, and no credential, no header of the document and no mark, while
// the API itself still gets its credential and its headers.
func TestAddressWire(t *testing.T) {
	t.Parallel()
	const value = "the-credential-of-the-api"
	person := func(kind string) string {
		return "{kind: " + kind + `, inject: {as: header, name: X-Api-Key, template: "Key {{secret}}"}`
	}
	for _, tc := range []struct {
		kind, cred, carries string
		service             bool
	}{
		{"none", "", "", false},
		{"static", restBearer, "Bearer " + value, false},
		{"token", person("token") + "}", "Key " + value, false},
		{"oauth", person("oauth") + ", oauth: {provider: corp, scopes: [files]}}", "Key " + value, false},
		{"service_token", "", "Bearer " + value, true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			host := newUploadHost(t, answerWith(200, "stored", "ETag", "e-1", "X-Other", "o"))
			var r *uploadRig
			var secret *Secret
			if tc.service {
				addr := newTokenAddr(t, issueToken(value))
				secrets := &fakeSecrets{byApp: map[string]*Secret{}}
				r = newUploadRig(t, secrets, serviceCred("secret", addr.url()), uploadKey)
				secrets.set(r.appID, &Secret{ID: "cred-1", Value: "the client secret of api"})
				got, err := r.mgr.Credential(context.Background(), "api", kim)
				if err != nil {
					t.Fatal(err)
				}
				secret = got.Secret
			} else {
				r = newUploadRig(t, &fakeSecrets{byApp: map[string]*Secret{}}, tc.cred, uploadKey)
				if tc.cred != "" {
					secret = &Secret{ID: "cred-1", Value: value}
				}
			}
			host.serves(t, restRuntimeOf(t, r.mgr, "api"))
			address := r.reserve(t, "https://eu.blob.example.com"+signedPath, secret)
			if h := r.seen.Load().(http.Header); h.Get("X-Api-Team") != "the-fixed-header" || h.Get("Authorization")+h.Get("X-Api-Key") != tc.carries {
				t.Errorf("the API got the headers %v", h)
			}
			c := &uploadCall{tool: "send", address: address, more: `,"kind":"block"`, contents: []string{"the content"}}
			res, err := c.run(t, r.mgr, secret)
			if err != nil || res.IsError || AnswerStatus(res, err) != 200 {
				t.Fatalf("send = %v, %v", restTexts(res), err)
			}
			if got, want := strings.Join(restTexts(res), "|"), "stored|Response headers:\nETag: e-1|"+sentLine("the content", "11 bytes"); got != want {
				t.Errorf("the answer is\n%s\nwant\n%s", got, want)
			}
			reqs, whole := host.got()
			const want = "PUT " + signedPath + " HTTP/1.1\r\nHost: eu.blob.example.com\r\nUser-Agent: straza\r\nContent-Length: 11\r\nAccept: application/json\r\n" +
				"Content-Type: text/plain\r\nX-Blob-Kind: block\r\nAccept-Encoding: gzip\r\nConnection: close\r\n\r\nthe content"
			if len(reqs) != 1 || whole != 1 || reqs[0] != want {
				t.Errorf("the address got %d requests\n%q\nwant\n%q", len(reqs), reqs, want)
			}
			if len(host.asked) != 1 || host.asked[0] != "eu.blob.example.com:443" {
				t.Errorf("the proxy was asked for %v", host.asked)
			}
			if c.ends.Load() != 1 || c.sents.Load() != 1 {
				t.Errorf("Ended ran %d times and Sent %d", c.ends.Load(), c.sents.Load())
			}
			if n := r.api.hits.Load(); n != 1 {
				t.Errorf("the API got %d requests, want the reservation alone", n)
			}
		})
	}
}

// TestAddressForm pins a file in a form at an upload address, and a call of
// that tool without its file, which carries no credential either.
func TestAddressForm(t *testing.T) {
	t.Parallel()
	host := newUploadHost(t, answerWith(204, ""))
	r := newUploadRig(t, &fakeSecrets{byApp: map[string]*Secret{}}, restBearer, uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	address := r.reserve(t, "HTTPS://Uploads.Example.com:443", restSecret)
	res, err := (&uploadCall{tool: "send_form", address: address, contents: []string{"abc"}}).run(t, r.mgr, restSecret)
	if want := "The upload address answered HTTP 204 No Content with an empty body.|" + sentLine("abc", "3 bytes"); err != nil || strings.Join(restTexts(res), "|") != want {
		t.Fatalf("send_form = %v, %v, want %s", restTexts(res), err, want)
	}
	quoted, _ := json.Marshal(address)
	res, err = r.mgr.Do(context.Background(), "api", CallInput{Tool: "send_form", Args: json.RawMessage(`{"address":` + string(quoted) + `,"body":{"key":"k"}}`), Secret: restSecret, Session: "ses-1", User: uploader})
	if err != nil || strings.Join(restTexts(res), "|") != "The upload address answered HTTP 204 No Content with an empty body." {
		t.Errorf("send_form without a file = %v, %v", restTexts(res), err)
	}
	reqs, whole := host.got()
	if len(reqs) != 2 || whole != 2 {
		t.Fatalf("the address got %d requests, %d of them whole", len(reqs), whole)
	}
	for i, want := range []string{"Content-Disposition: form-data; name=\"file\"; filename=\"shot.png\"\r\nContent-Type: text/plain\r\n\r\nabc\r\n", "name=\"key\"\r\n\r\nk\r\n"} {
		if !strings.HasPrefix(reqs[i], "POST / HTTP/1.1\r\nHost: Uploads.Example.com:443\r\n") || !strings.Contains(reqs[i], want) || strings.Contains(reqs[i], "Authorization") || strings.Contains(reqs[i], restSecret.Value) {
			t.Errorf("the request %d is\n%s", i, reqs[i])
		}
	}
}

// TestAddressSums pins the MD5 and the SHA-256 of an empty file, a small one
// and one of 3 MB, and that the answer of a tool with a path stays as it was.
func TestAddressSums(t *testing.T) {
	t.Parallel()
	host := newUploadHost(t, answerWith(201, "\xff\xfe"))
	r := newUploadRig(t, nil, "", uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	address := r.reserve(t, "https://uploads.example.com/a", nil)
	for size, words := range map[int]string{0: "0 bytes", 1: "1 byte", 3_000_000: "3 MB"} {
		content := text(size)
		res, err := (&uploadCall{tool: "send", address: address, contents: []string{content}}).run(t, r.mgr, nil)
		want := "The upload address answered HTTP 201 Created with 2 bytes that are not text, and a tool of a REST API server returns text only, so Straza dropped the answer." + restWentOK + "|" + sentLine(content, words)
		if err != nil || strings.Join(restTexts(res), "|") != want {
			t.Errorf("a file of %d bytes = %v, %v\nwant %s", size, restTexts(res), err, want)
		}
	}
	if _, whole := host.got(); whole != 3 {
		t.Errorf("%d files arrived whole, want 3", whole)
	}
}

// TestAddressAnswers pins what the agent reads of the other answers of an
// upload address: a redirect is not followed, a 401 is an answer and leaves
// the server's own token where it is, and none of them has the line of a file
// that was sent. No error, log line or status holds the query.
func TestAddressAnswers(t *testing.T) {
	t.Parallel()
	addr := newTokenAddr(t, issueTokens(3600))
	secrets := &fakeSecrets{byApp: map[string]*Secret{}}
	r := newUploadRig(t, secrets, serviceCred("secret", addr.url()), uploadKey)
	secrets.set(r.appID, &Secret{ID: "cred-1", Value: "the client secret of api"})
	got, err := r.mgr.Credential(context.Background(), "api", kim)
	if err != nil {
		t.Fatal(err)
	}
	const moved = "The upload address answered HTTP %d %s, a redirect, and Straza follows none, so that the file reaches only hosts a person reviewed. Ask the API for a new address."
	const took = ", so the call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more"
	const query = "X-Amz-Signature=0a1b2c3d4e5f60718293"
	host := newUploadHost(t, nil)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	address := r.reserve(t, "https://uploads.example.com/a?"+query, got.Secret)
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
		want   string // the texts of the result, or the error
		status int
		failed bool
	}{
		{"a redirect to the same host", answerWith(307, "gone", "Location", "https://uploads.example.com/b", "ETag", "e"), fmt.Sprintf(moved, 307, "Temporary Redirect") + "|Response headers:\nETag: e", 307, false},
		{"a redirect of another method", answerWith(303, "", "Location", "%zz?"+query), fmt.Sprintf(moved, 303, "See Other"), 303, false},
		{"a 304", answerWith(304, ""), fmt.Sprintf(moved, 304, "Not Modified"), 304, false},
		{"a 401", answerWith(401, "who are you"), "The upload address answered HTTP 401 Unauthorized.|who are you", 401, false},
		{"a 403", answerWith(403, ""), "The upload address answered HTTP 403 Forbidden.", 403, false},
		{"a 500", answerWith(500, ""), "The upload address answered HTTP 500 Internal Server Error." + restMayRun, 500, false},
		{"a 429", answerWith(429, "", "Retry-After", "7"), "the MCP server api answered the call with HTTP 429 Too Many Requests, so the call did not run", 429, true},
		{"no answer", hangUp, "the upload address took the file, but no answer Straza could read came back" + took, 0, true},
		{"a status that is none", answerWith(600, ""), "the upload address took the file, but no answer Straza could read came back" + took, 0, true},
	} {
		host.answer = tc.answer
		res, err := (&uploadCall{tool: "send", address: address, contents: []string{"abc"}}).run(t, r.mgr, got.Secret)
		if tc.failed {
			if err == nil || err.Error() != tc.want {
				t.Errorf("%s = %v, %v, want the error %s", tc.name, restTexts(res), err, tc.want)
			}
		} else if err != nil || strings.Join(restTexts(res), "|") != tc.want || !res.IsError {
			t.Errorf("%s = %q, %v\nwant %q", tc.name, restTexts(res), err, tc.want)
		}
		if AnswerStatus(res, err) != tc.status {
			t.Errorf("%s has the status %d, want %d", tc.name, AnswerStatus(res, err), tc.status)
		}
		if err != nil && strings.Contains(err.Error(), "0a1b2c3d") {
			t.Errorf("%s: the error holds the query: %v", tc.name, err)
		}
	}
	if reqs, _ := host.got(); len(reqs) != 9 {
		t.Errorf("the address got %d requests, want one for each call", len(reqs))
	}
	if again, err := r.mgr.Credential(context.Background(), "api", kim); err != nil || again.Secret.Value != got.Secret.Value || addr.count() != 1 {
		t.Errorf("after a 401 of the address the server's token was asked for %d times, %v", addr.count(), err)
	}
	if held := r.logs.String(); !strings.Contains(held, "the upload address answered with the status 600, which is not an HTTP status") {
		t.Errorf("no log line says what the address answered:\n%s", held)
	}
	lines, _ := r.mgr.Logs("api", 0)
	if held := r.logs.String() + strings.Join(lines, "\n"); strings.Contains(held, "0a1b2c3d") || strings.Contains(held, "straza-") {
		t.Errorf("a log holds the query or the mark:\n%s", held)
	}
}

// TestAddressAnswersEarly pins what the agent reads when the address answers
// before it has the whole file.
func TestAddressAnswersEarly(t *testing.T) {
	t.Parallel()
	host := newUploadHost(t, nil)
	host.early = true
	r := newUploadRig(t, nil, "", uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	address := r.reserve(t, "https://uploads.example.com/a", nil)
	const took = "the upload address took the file, but no answer Straza could read came back, so the call may have taken effect, and Straza does not send it again. Check whether it took effect before you try it once more"
	for status, want := range map[int]string{413: "The upload address answered HTTP 413 Request Entity Too Large.|too big", 503: "The upload address answered HTTP 503 Service Unavailable", 201: took,
		307: "The upload address answered HTTP 307 Temporary Redirect, a redirect, and Straza follows none, so that the file reaches only hosts a person reviewed. Ask the API for a new address."} {
		host.answer = answerWith(status, "too big", "Content-Length", "7")
		stop := make(chan struct{})
		c := &uploadCall{tool: "send", address: address, contents: []string{text(3_000_000)}, ended: func(int) error { <-stop; return nil }}
		time.AfterFunc(300*time.Millisecond, func() { close(stop) })
		res, err := c.run(t, r.mgr, nil)
		got := strings.Join(restTexts(res), "|")
		if err != nil {
			got = err.Error()
		}
		if errors.Is(err, ErrMayHaveRun) != (status == 201) {
			t.Errorf("an early %d reads as a call that may have run", status)
		}
		if got != want {
			t.Errorf("an early %d = %q\nwant %q", status, got, want)
		}
	}
}

// TestAddressAnswersAndHangsUp pins that the agent gets the answer of an
// address that has a part of the file and ends the connection, which is how a
// storage may refuse an address that ran out. One that ends it without an
// answer ends the call at once, and not after the wait for an answer.
func TestAddressAnswersAndHangsUp(t *testing.T) {
	t.Parallel()
	leave := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(c, answer)
			_ = c.Close()
		}
	}
	host := newUploadHost(t, leave("HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Type: text/plain\r\nContent-Length: 19\r\n\r\nthe address ran out"))
	host.early = true
	r := newUploadRig(t, nil, "", uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	address := r.reserve(t, "https://uploads.example.com/a", nil)
	lost := map[string]int{}
	for range 20 {
		res, err := (&uploadCall{tool: "send", address: address, contents: []string{text(3_000_000)}}).run(t, r.mgr, nil)
		if got := strings.Join(restTexts(res), "|"); err != nil || got != "The upload address answered HTTP 403 Forbidden.|the address ran out" {
			lost[fmt.Sprintf("%s, %v", got, err)]++
		}
	}
	if len(lost) > 0 {
		t.Errorf("the answer was lost in some of 20 calls: %v", lost)
	}
	host.answer = leave("")
	start := time.Now()
	// The end of the file goes out after the address hung up.
	late := func(int) error { time.Sleep(200 * time.Millisecond); return nil }
	_, err := (&uploadCall{tool: "send", address: address, contents: []string{text(3_000_000)}, ended: late}).run(t, r.mgr, nil)
	if took := time.Since(start); !errors.As(err, new(*ServerLeftError)) || took > restRefusalWait/2 {
		t.Errorf("an address that hangs up answered %v after %s", err, took)
	}
}

// TestAddressCountsForItsCaller pins that an address counts for the user whose
// call got it alone: not for a colleague, not for the person behind an agent,
// and for the same user in another session. A call without a user gets no mark
// and sends to no address.
func TestAddressCountsForItsCaller(t *testing.T) {
	t.Parallel()
	const at = "https://uploads.example.com/a?x=1"
	const refused = "Straza did not send the call, because the address is not one that reserve answered to a call of yours. Reserve the upload first, then give the address whole, with the part after #. Correct the arguments and call the tool again."
	host := newUploadHost(t, answerWith(200, "stored"))
	r := newUploadRig(t, nil, "", uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	for _, tc := range []struct {
		name, reserves, sends, session string
		taken                          bool
	}{
		{"the same person", "u-kim", "u-kim", "ses-1", true},
		{"the same person in another session", "u-kim", "u-kim", "ses-2", true},
		{"a colleague", "u-kim", "u-lee", "ses-2", false},
		{"the person behind the agent", "u-agent", "u-kim", "ses-2", false},
		{"the agent of the person", "u-kim", "u-agent", "ses-2", false},
		{"a call without a user", "u-kim", "", "ses-2", false},
	} {
		address := r.reserveAs(t, tc.reserves, at, nil)
		c := &uploadCall{tool: "send", address: address, contents: []string{"abc"}, user: tc.sends, session: tc.session}
		want := refused
		if tc.taken {
			want = "stored|" + sentLine("abc", "3 bytes")
		}
		if res, err := c.run(t, r.mgr, nil); err != nil || strings.Join(restTexts(res), "|") != want {
			t.Errorf("%s = %q, %v\nwant %q", tc.name, restTexts(res), err, want)
		}
		raw, _ := json.Marshal(map[string]string{"address": address})
		if refusal, _ := r.mgr.AddressRefusal("api", "send", tc.sends, raw); (refusal == "") != tc.taken || !tc.taken && refusal != refused {
			t.Errorf("%s: AddressRefusal = %q", tc.name, refusal)
		}
	}
	if got := r.reserveAs(t, "", at, nil); got != at {
		t.Errorf("a call without a user reads %s", got)
	}
	if reqs, _ := host.got(); len(reqs) != 2 {
		t.Errorf("the address got %d requests, want 2", len(reqs))
	}
}

// TestAddressBreaksOff pins that an upload whose last check fails never gives
// the address a whole request, for a file that is held back whole and for one
// of which some bytes went out, and that a host which does not answer names
// neither the query nor the mark.
func TestAddressBreaksOff(t *testing.T) {
	t.Parallel()
	host := newUploadHost(t, answerWith(200, "stored"))
	r := newUploadRig(t, nil, "", uploadKey)
	rt := restRuntimeOf(t, r.mgr, "api")
	host.serves(t, rt)
	address := r.reserve(t, "https://uploads.example.com/a/b?sig=the-signature-of-it", nil)
	fault := errors.New("the file differs")
	for _, size := range []int{100, 3_000_000} {
		c := &uploadCall{tool: "send", address: address, contents: []string{text(size)}, ended: func(int) error { return fault }}
		if res, err := c.run(t, r.mgr, nil); !errors.Is(err, fault) || res != nil {
			t.Errorf("a file of %d bytes that differs = %v, %v", size, restTexts(res), err)
		}
	}
	reqs, whole := host.got()
	if whole != 0 || len(reqs) != 1 || len(reqs[0]) > 3_000_000-restHoldBytes+1000 {
		t.Errorf("the address got %d requests, %d of them whole", len(reqs), whole)
	}
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = gone.Close()
	rt.once.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: gone.Addr().String()})
	_, err = (&uploadCall{tool: "send", address: address, contents: []string{"abc"}}).run(t, r.mgr, nil)
	if err == nil || !strings.Contains(err.Error(), `Put "https://uploads.example.com/a/b?…": `) || strings.Contains(err.Error(), "the-signature") || strings.Contains(err.Error(), "straza-") {
		t.Errorf("a host that cannot be reached = %v", err)
	}
}

// TestAddressRefused pins each refusal of the argument address with its exact
// text, in the order form, host, mark. The gateway's check says the same words
// before anybody is asked, and nothing leaves.
func TestAddressRefused(t *testing.T) {
	t.Parallel()
	host := newUploadHost(t, answerWith(200, "stored"))
	r := newUploadRig(t, nil, "", uploadKey)
	host.serves(t, restRuntimeOf(t, r.mgr, "api"))
	const sound = "https://uploads.example.com/a?x=1"
	good := r.reserve(t, sound, nil)
	marks := addressMarks{key: uploadKey, app: r.appID, user: uploader}
	if good != sound+"#"+marks.of(sound) {
		t.Fatalf("the API's address reads %s", good)
	}
	const (
		unplain = "the address is not a plain https address on port 443. Give it exactly as reserve answered it"
		unmade  = "the address is not one that reserve answered to a call of yours. Reserve the upload first, then give the address whole, with the part after #"
	)
	at := func(host string) string {
		return "the address is at " + host + ", and the tool send sends files only to uploads.example.com or any host below blob.example.com"
	}
	marked := func(address string) string { return address + "#" + marks.of(address) }
	flip := func(s string, i int) string {
		b := []byte(s)
		if b[i]++; b[i] == 'z'+1 || b[i] == 'Z'+1 || b[i] == '9'+1 {
			b[i] = 'a'
		}
		return string(b)
	}
	quote := func(s string) string {
		raw, _ := json.Marshal(s)
		return string(raw)
	}
	for _, tc := range []struct {
		name, address string // address is JSON, "" for none
		want          string // the middle of the refusal, "" for none
		read          bool
	}{
		{"the API's own", quote(good), "", true},
		{"below a wildcard at one depth", quote(marked("https://a.blob.example.com/x")), "", true},
		{"below a wildcard at three depths", quote(marked("https://a.b.c.blob.example.com/x")), "", true},
		{"a label with an underscore", quote(marked("https://my_bucket.blob.example.com/x")), "", true},
		{"in upper case", quote(marked("HTTPS://UPLOADS.example.COM/x")), "", true},
		{"with escapes in the arguments", `"` + strings.ReplaceAll(strings.ReplaceAll(good, "/", `\/`), "#", `\u0023`) + `"`, "", true},
		{"punycode", quote(marked("https://xn--bcher-kva.blob.example.com/x")), "", true},

		{"none", "", "the argument address is required", false},
		{"a number", "5", "the argument address must be a string", false},
		{"null", "null", "the argument address must be a string", false},
		{"a list", "[" + quote(good) + "]", "the argument address must be a string", false},
		{"an empty one", `""`, unplain, true},
		{"8,192 bytes", quote(marked(sound + strings.Repeat("a", 8192-len(sound)))), "", true},
		{"8,193 bytes", quote(marked(sound + strings.Repeat("a", 8193-len(sound)))), "the address is longer than 8,192 characters", true},
		{"http", quote(marked("http://uploads.example.com/a")), unplain, true},
		{"a user", quote(marked("https://kim@uploads.example.com/a")), unplain, true},
		{"another port", quote(marked("https://uploads.example.com:8443/a")), unplain, true},
		{"a space in front", quote(" " + good), unplain, true},
		{"a backslash", quote(marked(`https://evil.example\@uploads.example.com/a`)), unplain, true},
		{"another host", quote(marked("https://evil.example/a")), at("evil.example"), true},
		{"the bare name of a wildcard", quote(marked("https://blob.example.com/a")), at("blob.example.com"), true},
		{"a host that ends like the name", quote(marked("https://evilblob.example.com/a")), at("evilblob.example.com"), true},
		{"a host that begins like the name", quote(marked("https://a.blob.example.com.evil.example/a")), at("a.blob.example.com.evil.example"), true},
		{"a host below an exact one", quote(marked("https://a.uploads.example.com/a")), at("a.uploads.example.com"), true},
		{"a trailing dot", quote(marked("https://uploads.example.com./a")), at("uploads.example.com."), true},
		{"an empty label", quote(marked("https://a..blob.example.com/a")), at("a..blob.example.com"), true},
		{"an address in digits", quote(marked("https://127.0.0.1/a")), at("127.0.0.1"), true},
		{"IPv6", quote(marked("https://[::1]/a")), at("::1"), true},
		{"a long host", quote(marked("https://" + strings.Repeat("a", 63) + ".evil.example/a")), at(strings.Repeat("a", 63) + "."), true},

		{"no mark", quote(sound), unmade, true},
		{"an empty mark", quote(sound + "#"), unmade, true},
		{"the mark of another server", quote(sound + "#" + addressMarks{key: uploadKey, app: "another", user: uploader}.of(sound)), unmade, true},
		{"the mark of another key", quote(sound + "#" + addressMarks{key: []byte("another"), app: r.appID, user: uploader}.of(sound)), unmade, true},
		{"the mark of another user", quote(sound + "#" + marks.by("u-lee").of(sound)), unmade, true},
		{"the mark of no user", quote(sound + "#" + marks.by("").of(sound)), unmade, true},
		{"the mark of another address", quote(sound + "#" + marks.of(sound+"0")), unmade, true},
		{"a letter changed in the path", quote(flip(good, strings.Index(good, "/a?")+1)), unmade, true},
		{"a letter changed in the query", quote(flip(good, strings.Index(good, "x="))), unmade, true},
		{"a letter changed in the mark", quote(flip(good, len(good)-10)), unmade, true},
		{"a letter less in the mark", quote(good[:len(good)-1]), unmade, true},
		{"two marks", quote(good + "#" + marks.of(sound)), unmade, true},
		{"another mark in front", quote(sound + "#x" + good[len(sound):]), unmade, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := ""
			if tc.want != "" {
				want = "Straza did not send the call, because " + tc.want + ". Correct the arguments and call the tool again."
			}
			args := "{"
			if tc.address != "" {
				args += `"address":` + tc.address + ","
			}
			file := sentFile(1, "shot.png", "text/plain", "abc")
			raw := fileArgs(t, args+`"body":%f1}`, []filesend.File{file})
			if refusal, read := r.mgr.AddressRefusal("api", "send", uploader, raw); refusal != want || read != tc.read {
				t.Errorf("AddressRefusal = %.300q, %v\nwant %.300q, %v", refusal, read, want, tc.read)
			}
			before, _ := host.got()
			res, err := r.mgr.Do(context.Background(), "api", CallInput{Tool: "send", Args: raw, Session: "ses-1", User: uploader, Files: &FileSend{Files: []filesend.File{file},
				Open: func(int) (io.Reader, error) { return strings.NewReader("abc"), nil }, Ended: func(int) error { return nil }, Sent: func() {}, Stop: func() {}}})
			after, _ := host.got()
			if want == "" {
				if err != nil || res.IsError || len(after) != len(before)+1 {
					t.Errorf("the call = %v, %v", restTexts(res), err)
				}
				return
			}
			if err != nil || !res.IsError || strings.Join(restTexts(res), "|") != want || len(after) != len(before) {
				t.Errorf("the call = %.300q, %v with %d requests\nwant %.300q and none", restTexts(res), err, len(after)-len(before), want)
			}
		})
	}
	if refusal, read := r.mgr.AddressRefusal("api", "reserve", uploader, []byte(`{}`)); refusal != "" || !read {
		t.Errorf("a tool with a path = %q, %v", refusal, read)
	}
	if r.mgr.SendsToAddress("api", "reserve") || r.mgr.SendsToAddress("api", "none") || r.mgr.SendsToAddress("other", "send") || !r.mgr.SendsToAddress("api", "send") {
		t.Error("SendsToAddress names other tools than the one with an address")
	}
}

// TestAddressAcrossManagers pins that the managers of two replicas take each
// other's addresses, because they share the key and the server, and that one
// without the key marks none and takes none.
func TestAddressAcrossManagers(t *testing.T) {
	t.Parallel()
	const address = "https://uploads.example.com/a?x=1"
	one, two, bare := newUploadRig(t, nil, "", uploadKey), newUploadRig(t, nil, "", uploadKey), newUploadRig(t, nil, "", nil)
	// The replicas share the store, so the server has one app ID on both.
	rt := restRuntimeOf(t, two.mgr, "api")
	rt.marks.app = one.appID
	rt.state.Load().plans.setMarks(rt.marks)
	args := func(address string) json.RawMessage {
		quoted, _ := json.Marshal(address)
		return json.RawMessage(`{"address":` + string(quoted) + `}`)
	}
	for name, pair := range map[string][2]*uploadRig{"the first to the second": {one, two}, "the second to the first": {two, one}} {
		if refusal, _ := pair[1].mgr.AddressRefusal("api", "send", uploader, args(pair[0].reserve(t, address, nil))); refusal != "" {
			t.Errorf("%s: %s", name, refusal)
		}
	}
	if got := bare.reserve(t, address, nil); got != address {
		t.Errorf("a manager without the key answers %s", got)
	}
	for _, a := range []string{address, one.reserve(t, address, nil), address + "#" + addressMarks{app: bare.appID, user: uploader}.of(address)} {
		if refusal, _ := bare.mgr.AddressRefusal("api", "send", uploader, args(a)); !strings.Contains(refusal, "is not one that reserve answered") {
			t.Errorf("a manager without the key takes %s", a)
		}
	}
}

// TestMarksOfAnswers pins which answers of a tool that hands out addresses get
// a mark: a 2xx with a JSON body alone. The mark comes on top of the tool's
// limit, and the charge of the answer books it.
func TestMarksOfAnswers(t *testing.T) {
	t.Parallel()
	const a = "https://uploads.example.com/a"
	body := `{"data":{"url":"` + a + `"}}`
	marked := `{"data":{"url":"` + a + "#" + addressMarks{key: uploadKey, app: "app-1", user: uploader}.of(a) + `"}}`
	padded := func(s string, n int) string { return s + strings.Repeat(" ", n-len(body)) }
	for _, tc := range []struct {
		name, body string
		code       int
		want       string
	}{
		{"200", body, 200, marked},
		{"201", body, 201, marked},
		{"400", body, 400, "The API answered HTTP 400 Bad Request.|" + body},
		{"500", body, 500, "The API answered HTTP 500 Internal Server Error." + restMayRun + "|" + body},
		{"an empty answer", "", 200, "The API answered HTTP 200 OK with an empty body."},
		{"no JSON", "url: " + a, 200, "url: " + a},
		{"an answer at the limit", padded(body, 1024), 200, padded(marked, 1024)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := newRestAPI(t, answerWith(tc.code, tc.body))
			m, err := Parse([]byte(restDoc("api", "{baseUrl: '"+api.URL+"', tools: ["+strings.Replace(uploadTools, "body: {type: object}}", "maxResponseBytes: 1024, body: {type: object}}", 1)+"]}", "")))
			if err != nil {
				t.Fatal(err)
			}
			rt := NewRestRuntime("api", *m.Straza.Runtime.Rest, nil, nil)
			rt.AllowLoopback, rt.marks = true, addressMarks{key: uploadKey, app: "app-1"}
			if err := rt.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rt.Stop)
			res, err := rt.Call(context.Background(), CallInput{Tool: "reserve", Args: json.RawMessage(`{"body":{}}`), Session: "ses-1", User: uploader})
			if err != nil || strings.Join(restTexts(res), "|") != tc.want {
				t.Errorf("the answer is %q, %v\nwant %q", restTexts(res), err, tc.want)
			}
		})
	}
	t.Run("the charge", func(t *testing.T) {
		t.Parallel()
		r := newUploadRig(t, nil, "", uploadKey)
		r.next.Store(a)
		var most atomic.Int64
		ctx := WithAnswerCharge(context.Background(), func(answer, _, _ int64, _ bool) bool {
			most.Store(max(most.Load(), answer))
			return true
		})
		res, err := r.mgr.Do(ctx, "api", CallInput{Tool: "reserve", Args: json.RawMessage(`{"body":{}}`), Session: "ses-1", User: uploader})
		if err != nil {
			t.Fatal(err)
		}
		if got := restTexts(res)[0]; !strings.Contains(got, "#straza-") || most.Load() < int64(len(got)) {
			t.Errorf("%d bytes were booked for an answer of %d", most.Load(), len(got))
		}
	})
}

// TestToolWithAPathIsAsBefore pins that a tool with a path sends the same
// request as before beside one with an address, and adds no line to the
// answer of its file.
func TestToolWithAPathIsAsBefore(t *testing.T) {
	t.Parallel()
	var got bytes.Buffer
	api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.Write(&got)
		_, _ = io.WriteString(w, `{"url":"https://uploads.example.com/a"}`)
	})
	m, err := Parse([]byte(restDoc("api", "{baseUrl: '"+api.URL+"', headers: [{name: X-Api-Team, value: t}], tools: ["+uploadTools+", {name: up, access: write, description: d, request: {method: POST, path: '/up/{id}', encoding: raw}, params: {id: {in: path, type: string, required: true}, address: {in: query, type: string}}, body: "+uploadFile+"}]}", "")))
	if err != nil {
		t.Fatal(err)
	}
	rt := NewRestRuntime("api", *m.Straza.Runtime.Rest, restKey, nil)
	rt.AllowLoopback, rt.marks = true, addressMarks{key: uploadKey, app: "app-1"}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Stop)
	file := sentFile(1, "a.txt", "text/plain", "abc")
	res, err := rt.Call(context.Background(), CallInput{Tool: "up", Args: fileArgs(t, `{"id":"a/b","address":"Main 5#6","body":%f1}`, []filesend.File{file}), Secret: restSecret, Session: "ses-1", Files: &FileSend{
		Files: []filesend.File{file}, Open: func(int) (io.Reader, error) { return strings.NewReader("abc"), nil }, Ended: func(int) error { return nil }, Sent: func() {}, Stop: func() {}}})
	if err != nil || strings.Join(restTexts(res), "|") != `{"url":"https://uploads.example.com/a"}` {
		t.Errorf("the answer is %q, %v", restTexts(res), err)
	}
	host := strings.TrimPrefix(api.URL, "http://")
	want := "POST /up/a%2Fb?address=Main%205%236 HTTP/1.1\r\nHost: " + host + "\r\nUser-Agent: straza\r\nContent-Length: 3\r\nAccept: application/json\r\nAccept-Encoding: gzip\r\n" +
		"Authorization: Bearer the stored key\r\nConnection: close\r\nContent-Type: text/plain\r\nX-Api-Team: t\r\n\r\nabc"
	if got.String() != want {
		t.Errorf("the API got\n%q\nwant\n%q", got.String(), want)
	}
}
