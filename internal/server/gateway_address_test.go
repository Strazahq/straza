//go:debug x509usefallbackroots=1

package server

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/md5" // #nosec G501 -- the checksum under test
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// The upload addresses of these tests lie below blobZone, at 443 of a host that
// no name server knows. strazad reaches the stand-in through the proxy of the
// default transport, which every runtime copies when its server starts, and
// trusts its certificate through the roots of this test binary. Both are set
// here, before a test runs, and every other address takes the proxy of the
// environment as before.
const blobZone = ".blob.straza.test"

var (
	blobProxies   sync.Map // the first label of a host → the *url.URL of its stand-in
	blobAuthority = newBlobAuthority()
)

func init() {
	http.DefaultTransport.(*http.Transport).Proxy = func(r *http.Request) (*url.URL, error) {
		if label, ok := strings.CutSuffix(r.URL.Hostname(), blobZone); ok {
			if proxy, known := blobProxies.Load(label); known {
				return proxy.(*url.URL), nil
			}
		}
		return http.ProxyFromEnvironment(r)
	}
	roots := x509.NewCertPool()
	roots.AddCert(blobAuthority.Leaf)
	x509.SetFallbackRoots(roots)
}

// newBlobAuthority signs a certificate for every host below blobZone.
func newBlobAuthority() tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "a test authority"}, DNSNames: []string{"*" + blobZone},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		panic(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// blobHost is the stand-in of the host that takes the uploads of one test.
type blobHost struct {
	name   string // the host in the address
	mu     sync.Mutex
	status int
	got    []arrival
	lines  []string // the method and the target of each request
}

func newBlobHost(t *testing.T) *blobHost {
	t.Helper()
	label := strings.ToLower(rand.Text())
	h := &blobHost{name: label + blobZone, status: http.StatusCreated}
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
		sum := sha256.New()
		n, err := io.Copy(sum, r.Body)
		got := arrival{bytes: n, whole: err == nil, header: r.Header}
		copy(got.sum[:], sum.Sum(nil))
		h.mu.Lock()
		h.got, h.lines = append(h.got, got), append(h.lines, r.Method+" "+r.RequestURI)
		status := h.status
		h.mu.Unlock()
		w.WriteHeader(status)
	})}
	go func() {
		_ = srv.Serve(tls.NewListener(storage, &tls.Config{Certificates: []tls.Certificate{blobAuthority}, MinVersion: tls.VersionTLS12}))
	}()
	t.Cleanup(func() { _ = srv.Close() })
	go func() {
		for {
			c, err := proxy.Accept()
			if err != nil {
				return
			}
			go tunnel(c, storage.Addr().String())
		}
	}()
	blobProxies.Store(label, &url.URL{Scheme: "http", Host: proxy.Addr().String()})
	t.Cleanup(func() { blobProxies.Delete(label) })
	return h
}

// tunnel serves one CONNECT on c, to the address to whatever it names.
func tunnel(c net.Conn, to string) {
	defer func() { _ = c.Close() }()
	in := bufio.NewReader(c)
	if req, err := http.ReadRequest(in); err != nil || req.Method != http.MethodConnect {
		return
	}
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

// take answers the requests that arrived since the last take.
func (h *blobHost) take() (got []arrival, lines []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	got, lines, h.got, h.lines = h.got, h.lines, nil, nil
	return got, lines
}

// The signature that no record may hold, and the query it stands in.
const (
	blobSignature = "a-signature-that-nobody-else-gets"
	blobQuery     = "?X-Amz-Signature=" + blobSignature + "&part=1"
)

// blobKey is the stored key of the API of these tests.
const blobKey = "not-a-real-key-of-the-api"

// addressRig is a fileRig whose server files runs on blobKey and answers
// json_up with an upload address, and whose tools raw_up, hold_up, ticket_up and deny_up send a file
// to it, each under the rule of its name. The tools forms send a form, in which
// the file can be left out.
type addressRig struct {
	*fileRig
	blob *blobHost
}

func newAddressRig(t *testing.T, forms ...string) *addressRig {
	t.Helper()
	r := &addressRig{fileRig: newFileRig(t, "", nil), blob: newBlobHost(t)}
	doc := `apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: files}
server: {name: straza.test/files, version: "2.0.0"}
straza:
  limits: {rps: 10000}
  runtime:
    kind: rest
    rest:
      baseUrl: ` + fmt.Sprintf("%q", r.api.URL) + `
      headers: [{name: X-Api-Team, value: the-fixed-header}]
      tools:
        - name: json_up
          access: write
          description: Reserves an upload.
          request: {method: POST, path: /json_up}
          body: {type: object, properties: {at: {type: string}}}
`
	for _, name := range []string{"raw_up", "hold_up", "ticket_up", "deny_up"} {
		encoding, body := "raw", "{type: string, x-straza-file: {types: [application/zip, text/plain], maxBytes: 400000000}}"
		if slices.Contains(forms, name) {
			encoding, body = "multipart", "{type: object, properties: {key: {type: string}, file: "+body+"}}"
		}
		doc += `        - name: ` + name + `
          access: write
          description: Sends a file to an upload address.
          request: {method: PUT, encoding: ` + encoding + `, address: {hosts: ['*` + blobZone + `'], from: {json_up: data.url}}}
          body: ` + body + `
`
	}
	mf, err := managerParse(t, doc+staticTail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.app.broker.Set(t.Context(), r.row.ID, "", store.CredStatic, blobKey); err != nil {
		t.Fatal(err)
	}
	r.api.does(func(w http.ResponseWriter, _ *http.Request, read func() arrival) {
		var in struct{ At string }
		_ = json.Unmarshal(read().body, &in)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"url": "https://" + r.blob.name + in.At + blobQuery}})
	})
	if _, err := r.app.manager.Install(t.Context(), mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the server with the addresses", func() bool { return r.app.manager.SendsToAddress("files", "raw_up") })
	return r
}

// reserve has the API hand out the address at path, with blobQuery, and answers
// what the agent reads.
func (r *addressRig) reserve(t *testing.T, path string) string {
	t.Helper()
	at, _ := json.Marshal(map[string]any{"body": map[string]string{"at": path}})
	ans := r.describe(t, message("files__json_up", string(at)))
	var answer struct{ Data struct{ URL string } }
	if err := json.Unmarshal([]byte(ans.text), &answer); err != nil || !strings.Contains(answer.Data.URL, "#straza-") {
		t.Fatalf("the reservation answered %s", ans.raw)
	}
	return answer.Data.URL
}

// addressArgs are the arguments of a call that sends one file to address.
func addressArgs(address string) string {
	raw, _ := json.Marshal(address)
	return `{"address":` + string(raw) + `,"body":%f1}`
}

// ticketArgs are the arguments of an approval_request for the call args of
// ticket_up.
func ticketArgs(args string) string {
	return `{"reason":"r","action":{"tool":"mcp.call","app":"files","tool_name":"ticket_up","args":` + args + `}}`
}

// addressIn answers the address in the arguments of a record of the tool, or of
// the call that an approval_request describes.
func addressIn(rec map[string]any) any {
	var args map[string]any
	raw, _ := rec["arguments"].(string)
	_ = json.Unmarshal([]byte(raw), &args)
	if action, ok := args["action"].(map[string]any); ok {
		args, _ = action["args"].(map[string]any)
	}
	return args["address"]
}

// TestAddressRefusedBeforeAnApproval pins that an address which this server's
// API did not hand out is refused in the first request already, before anybody
// is asked, also for a call that an approval_request describes, with one deny
// record that holds the address without its query and nothing sent.
func TestAddressRefusedBeforeAnApproval(t *testing.T) {
	t.Parallel()
	r := newAddressRig(t)
	good, other := r.reserve(t, "/a"), r.reserve(t, "/b")
	r.api.take(t)
	address, mark, _ := strings.Cut(good, "#")
	_, otherMark, _ := strings.Cut(other, "#")
	key, err := loadAddressKey(t.Context(), r.app.store.Settings())
	if err != nil {
		t.Fatal(err)
	}
	// The mark as spec/app-manifest section 9.8 writes it, for the server app
	// and the caller user.
	markOf := func(app, user string) string {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(app + "\x00" + user + "\x00" + address))
		return "straza-" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	}
	if want := markOf(r.row.ID, r.user.ID); want != mark {
		t.Fatalf("the mark is %s, want %s", mark, want)
	}
	last := byte('A')
	if good[len(good)-2] == last {
		last = 'B'
	}
	const (
		head    = "Straza did not send the call, because "
		tail    = ". Correct the arguments and call the tool again."
		unmade  = head + "the address is not one that json_up answered to a call of yours. Reserve the upload first, then give the address whole, with the part after #" + tail
		unplain = head + "the address is not a plain https address on port 443. Give it exactly as json_up answered it" + tail
	)
	shown := "https://" + r.blob.name + "/a?…"
	f := zipFile(2000)
	for _, tc := range []struct {
		name, args string
		want       string
		recorded   any // the address in the record, nil for a record without arguments
	}{
		{"no mark", addressArgs(address), unmade, shown},
		{"the mark of another address", addressArgs(address + "#" + otherMark), unmade, shown + "#…"},
		{"the mark of another server", addressArgs(address + "#" + markOf("another", r.user.ID)), unmade, shown + "#…"},
		{"the mark of another person", addressArgs(address + "#" + markOf(r.row.ID, r.approver.ID)), unmade, shown + "#…"},
		{"a letter changed in the address", addressArgs(strings.Replace(good, "part=1", "part=2", 1)), unmade, shown + "#…"},
		{"a letter changed in the mark", addressArgs(good[:len(good)-2] + string(last) + good[len(good)-1:]), unmade, shown + "#…"},
		{"another host", addressArgs(strings.Replace(good, r.blob.name, "evil.example", 1)), head + "the address is at evil.example, and the tool %s sends files only to any host below blob.straza.test" + tail, "https://evil.example/a?…#…"},
		{"http", addressArgs(strings.Replace(good, "https:", "http:", 1)), unplain, "http://" + r.blob.name + "/a?…#…"},
		{"another port", addressArgs(strings.Replace(good, blobZone, blobZone+":8443", 1)), unplain, "https://" + r.blob.name + ":8443/a?…#…"},
		{"no address", `{"body":%f1}`, head + "the argument address is required" + tail, nil},
		{"a list", `{"address":["` + good + `"],"body":%f1}`, head + "the argument address must be a string" + tail, nil},
	} {
		for _, tool := range []string{"raw_up", "hold_up", "ticket_up"} {
			t.Run(tc.name+", "+tool, func(t *testing.T) {
				msg, recorded := message("files__"+tool, tc.args, f.object(1)), tool
				if tool == "ticket_up" {
					msg, recorded = message("straza__approval_request", ticketArgs(tc.args), f.object(1)), "approval_request"
				}
				sel := func(d map[string]any) bool { return d["toolName"] == recorded && d["event"] == "tool.pre" }
				before := len(r.records(t, sel))
				want := strings.ReplaceAll(tc.want, "%s", tool)
				if ans := r.describe(t, msg); !ans.isError || ans.text != want {
					t.Errorf("the call answered\n%s\nwant\n%s", ans.raw, want)
				}
				recs := r.records(t, sel)[before:]
				if len(recs) != 1 || recs[0]["effect"] != "deny" || recs[0]["reason"] != want {
					t.Fatalf("the call left the records %v, want one deny with the refusal", recs)
				}
				if got := addressIn(recs[0]); got != tc.recorded {
					t.Errorf("the record holds the address %v, want %v", got, tc.recorded)
				}
			})
		}
	}
	if rows := r.approvals(t); len(rows) != 0 {
		t.Errorf("%d approvals were asked for refused addresses", len(rows))
	}
	if got, _ := r.blob.take(); len(got)+len(r.api.take(t)) != 0 {
		t.Errorf("a refused call was sent")
	}
	r.holdsNothingOf(t, blobSignature)
}

// TestAddressTakesTheFile pins the whole way: the API hands an address out,
// the agent passes it on, a person approves the call for that address and no
// other, and the file arrives there without a header of the API. The person
// and every record see the address without its query, and the outcome record
// has the status of the address.
func TestAddressTakesTheFile(t *testing.T) {
	t.Parallel()
	r := newAddressRig(t)
	address, other := r.reserve(t, "/a%2Fb"), r.reserve(t, "/other")
	r.api.take(t)
	shown := "https://" + r.blob.name + "/a%2Fb?…#…"
	f := sending{"shot.txt", "text/plain", strings.Repeat("a line of the file\n", 30)}
	obj := f.object(1)
	send := func(tool, address string) fileAnswer {
		t.Helper()
		return r.uploadTo(t, tool, address, obj, contents(f))
	}
	taken := fmt.Sprintf("Straza sent shot.txt, 570 bytes. MD5 %x, SHA-256 %x.", md5.Sum([]byte(f.content)), sha256.Sum256([]byte(f.content))) // #nosec G401 -- the checksum under test
	arrived := func(step string) {
		t.Helper()
		got, lines := r.blob.take()
		if len(got) == 1 && strings.Contains(fmt.Sprint(got[0].header), blobKey) {
			t.Errorf("%s: the address got the key of the API", step)
		}
		if len(got) != 1 || !got[0].whole || got[0].sum != sha256.Sum256([]byte(f.content)) || lines[0] != "PUT /a%2Fb"+blobQuery || got[0].header.Get("X-Api-Team") != "" {
			t.Errorf("%s: the address got %q %+v", step, lines, got)
		}
	}
	records := func(tool, event string) []map[string]any {
		t.Helper()
		return r.records(t, func(d map[string]any) bool { return d["toolName"] == tool && d["event"] == event })
	}

	if ans := send("raw_up", address); ans.isError || !strings.Contains(ans.raw, taken) {
		t.Errorf("the file answered %s\nwant the text %s", ans.raw, taken)
	}
	arrived("raw_up")
	if got := r.records(t, func(d map[string]any) bool { return d["toolName"] == "json_up" && d["event"] == "tool.pre" }); len(got) != 2 || got[0]["credentialId"] == nil || got[0]["credentialSource"] != "shared" {
		t.Errorf("the calls of the API name no credential: %v", got)
	}
	if pre, post := records("raw_up", "tool.pre"), records("raw_up", "tool.post"); len(pre) != 1 || pre[0]["effect"] != "allow" || addressIn(pre[0]) != shown || len(post) != 1 || post[0]["httpStatus"] != 201.0 {
		t.Errorf("the call left %v and %v", pre, post)
	}

	msg := message("files__hold_up", addressArgs(address), obj)
	id := r.approved(t, msg)
	rows := r.approvals(t)
	if p := rows[0].ArgsPreview; !strings.Contains(p, shown) || strings.Contains(rows[0].Summary, "?X-Amz") {
		t.Errorf("the person read %s, %s", rows[0].Summary, p)
	}
	if ans := send("hold_up", other); ans.text != unusedText || r.used(t, id) {
		t.Errorf("the approval counts for another address: %s", ans.raw)
	}
	if got, _ := r.blob.take(); len(got) != 0 {
		t.Errorf("the other address got %d requests", len(got))
	}
	if ans := send("hold_up", address); !strings.Contains(ans.raw, taken) || !r.used(t, id) {
		t.Errorf("the approved call answered %s", ans.raw)
	}
	arrived("hold_up")
	if pre := records("hold_up", "tool.pre"); len(pre) == 0 || addressIn(pre[len(pre)-1]) != shown || pre[len(pre)-1]["effect"] != "allow" {
		t.Errorf("the approved call left %v", pre)
	}

	asked := r.describe(t, message("straza__approval_request", ticketArgs(addressArgs(address)), obj))
	rows = r.approvals(t)
	if asked.isError || !strings.Contains(rows[len(rows)-1].ArgsPreview, shown) {
		t.Errorf("the ticket answered %s with the preview %s", asked.raw, rows[len(rows)-1].ArgsPreview)
	}
	if pre := records("approval_request", "tool.pre"); len(pre) != 1 || addressIn(pre[0]) != shown {
		t.Errorf("the ticket left %v", pre)
	}
	r.approve(t, rows[len(rows)-1].ID)
	if ans := send("ticket_up", address); !strings.Contains(ans.raw, taken) {
		t.Errorf("the call of the ticket answered %s", ans.raw)
	}
	arrived("ticket_up")
	if ans := r.describe(t, message("files__deny_up", addressArgs(address), obj)); ans.text != "Straza: No file leaves this week" {
		t.Errorf("a denied call answered %s", ans.raw)
	}
	if pre := records("deny_up", "tool.pre"); len(pre) != 1 || addressIn(pre[0]) != shown {
		t.Errorf("the denied call left %v", pre)
	}
	for _, rec := range r.records(t, func(d map[string]any) bool { return d["app"] == "files" && d["toolName"] != "json_up" }) {
		for _, field := range []string{"credentialId", "credentialSource", "credentialOwner"} {
			if rec[field] != nil {
				t.Errorf("the record of %v names a credential that did not go out: %v", rec["toolName"], rec)
			}
		}
	}
	r.holdsNothingOf(t, blobSignature)
	r.holdsNothingOf(t, strings.SplitN(address, "#", 2)[1])
	r.idle(t)
}

// as answers the rig for the calls of another session: of name, a person with
// the role dev, or of an agent that kim sponsors.
func (r *addressRig) as(t *testing.T, name string, agent bool) *addressRig {
	t.Helper()
	files := *r.fileRig
	if name != r.user.Username {
		files.user = seedGatewayUser(t, r.app, name, "dev")
	}
	if agent {
		files.user.UserType, files.user.Sponsor, files.user.PasswordHash = store.UserTypeAgent, r.user.Username, ""
		var err error
		if files.user, err = r.app.store.Users().Update(t.Context(), files.user); err != nil {
			t.Fatal(err)
		}
		files.tok, files.session = agentCheckin(t, r.app, r.base, name)
	} else {
		files.tok, files.session = gatewaySession(t, r.base, name)
	}
	return &addressRig{fileRig: &files, blob: r.blob}
}

// TestAddressCountsForItsCaller pins that an address counts for the user whose
// call got it alone: a colleague, the person behind an agent and the agent of a
// person are refused in the first request and in the second one, before anybody
// is asked and also in a described call, and the same person in another session
// is not.
func TestAddressCountsForItsCaller(t *testing.T) {
	t.Parallel()
	kim := newAddressRig(t)
	lee, eva, again := kim.as(t, "lee", false), kim.as(t, "eva", true), kim.as(t, "kim", false)
	f := zipFile(2000)
	obj := f.object(1)
	for _, tc := range []struct {
		name            string
		reserves, sends *addressRig
		taken           bool
	}{
		{"a colleague", kim, lee, false},
		{"the person behind the agent", eva, kim, false},
		{"the agent of the person", kim, eva, false},
		{"the same person in another session", kim, again, true},
		{"the agent itself", eva, eva, true},
	} {
		address := tc.reserves.reserve(t, "/a")
		const refusal = "Straza did not send the call, because the address is not one that json_up answered to a call of yours. Reserve the upload first, then give the address whole, with the part after #. Correct the arguments and call the tool again."
		described := map[string]fileAnswer{"raw_up": tc.sends.describe(t, message("files__raw_up", addressArgs(address), obj))}
		if !tc.taken { // a call that is taken would wait for its approval
			described["hold_up"] = tc.sends.describe(t, message("files__hold_up", addressArgs(address), obj))
			described["a ticket"] = tc.sends.describe(t, message("straza__approval_request", ticketArgs(addressArgs(address)), obj))
		}
		for tool, ans := range described {
			if (ans.text == refusal) == tc.taken || tc.taken && ans.code != filesend.CodeSend {
				t.Errorf("%s, %s answered %s", tc.name, tool, ans.raw)
			}
		}
		ans := tc.sends.uploadTo(t, "raw_up", address, obj, contents(f))
		if got, _ := kim.blob.take(); (len(got) == 1) != tc.taken || (ans.text == refusal) == tc.taken {
			t.Errorf("%s: the upload answered %s and the address got %d requests", tc.name, ans.raw, len(got))
		}
	}
	for _, r := range []*addressRig{kim, lee, eva} {
		if rows := r.approvals(t); len(rows) != 0 {
			t.Errorf("%d approvals were asked for refused addresses", len(rows))
		}
	}
}

// TestAddressWithoutItsFile pins that a call which leaves its file out hides the
// query as one with a file does: in the preview of a call that waits, in that of
// a ticket, and in the records.
func TestAddressWithoutItsFile(t *testing.T) {
	t.Parallel()
	r := newAddressRig(t, "hold_up", "ticket_up")
	args := strings.Replace(addressArgs(r.reserve(t, "/a")), "%f1", `{"key":"k"}`, 1)
	if ans := r.describe(t, message("straza__approval_request", ticketArgs(args))); ans.isError {
		t.Errorf("the ticket answered %s", ans.raw)
	}
	got := make(chan fileAnswer, 1)
	go func() { got <- r.describe(t, message("files__hold_up", args)) }()
	waitFor(t, "the request for an approval", func() bool { return len(r.approvals(t)) == 2 })
	shown := "https://" + r.blob.name + "/a?…#…"
	for _, row := range r.approvals(t) {
		if !strings.Contains(row.ArgsPreview, shown) {
			t.Errorf("the person read %s", row.ArgsPreview)
		}
	}
	r.approve(t, r.approvals(t)[1].ID)
	if ans := <-got; ans.isError || ans.text != "The upload address answered HTTP 201 Created with an empty body." {
		t.Errorf("the approved call answered %s", ans.raw)
	}
	recs := r.records(t, func(d map[string]any) bool {
		return d["event"] == "tool.pre" && (d["toolName"] == "hold_up" || d["toolName"] == "approval_request")
	})
	if len(recs) != 2 || addressIn(recs[0]) != shown || addressIn(recs[1]) != shown {
		t.Errorf("the calls left the records %v", recs)
	}
	if got, _ := r.blob.take(); len(got) != 1 || got[0].header.Get("X-Api-Team") != "" {
		t.Errorf("the address got %+v", got)
	}
	r.holdsNothingOf(t, blobSignature)
}

// TestAddressBreaksOff pins that the checks at the end of a file hold for an
// address too: a file that differs, a revoked session and an approval that is
// used break the upload off, and the address gets no whole request. A 401 of
// the address is the answer of the call.
func TestAddressBreaksOff(t *testing.T) {
	t.Parallel()
	r := newAddressRig(t)
	address := r.reserve(t, "/a")
	for _, size := range []int{3000, 500_000} {
		f := zipFile(size)
		obj := f.object(1)
		id := r.approved(t, message("files__hold_up", addressArgs(address), obj))
		changed := sending{content: "x" + f.content[1:]}
		for _, step := range []struct {
			name   string
			sent   sending
			want   string // what the answer holds
			wholes int
			used   bool
		}{
			{"a file that differs", changed, changedText, 0, false},
			{"the right file", f, "Straza sent app.zip, ", 1, true},
			{"the same file again", f, unusedText, 0, true},
		} {
			ans := r.uploadTo(t, "hold_up", address, obj, contents(step.sent))
			got, _ := r.blob.take()
			whole := 0
			for _, a := range got {
				if a.whole {
					whole++
				}
			}
			if !strings.Contains(ans.text+ans.message, step.want) || whole != step.wholes || r.used(t, id) != step.used {
				t.Errorf("%s of %d bytes answered %s, the address got %d whole requests, and the approval is used = %v", step.name, size, ans.raw, whole, r.used(t, id))
			}
		}
	}
	f := zipFile(500_000)
	obj := f.object(1)
	r.blob.mu.Lock()
	r.blob.status = http.StatusUnauthorized
	r.blob.mu.Unlock()
	if ans := r.uploadTo(t, "raw_up", address, obj, contents(f)); !ans.isError || ans.text != "The upload address answered HTTP 401 Unauthorized." {
		t.Errorf("a 401 of the address answered %s", ans.raw)
	}
	r.blob.take()
	reader, open := gated(f.content, 1000)
	got := make(chan fileAnswer, 1)
	go func() {
		ans, _ := r.carry(message("files__raw_up", addressArgs(address), obj), []filesend.File{obj}, open).do(context.Background(), t)
		got <- ans
	}()
	<-reader.reached
	r.moving(t, 1)
	r.app.denylist.revokeSession(r.session)
	close(reader.resume)
	if ans := <-got; !strings.Contains(ans.raw, "your access changed during the upload") {
		t.Errorf("a revoked session answered %s", ans.raw)
	}
	r.idle(t)
	if got, _ := r.blob.take(); len(got) == 1 && got[0].whole {
		t.Error("the address got the whole file of a revoked session")
	}
	r.holdsNothingOf(t, blobSignature)
}

// uploadTo sends the file obj with the bytes that open answers to address with
// tool.
func (r *addressRig) uploadTo(t *testing.T, tool, address string, obj filesend.File, open func(int) (io.Reader, error)) fileAnswer {
	t.Helper()
	ans, err := r.carry(message("files__"+tool, addressArgs(address), obj), []filesend.File{obj}, open).do(t.Context(), t)
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

// TestAddressInTheReason pins that an address which the agent quotes in its
// reason keeps its query from the records and from the person: the reason of a
// ticket, the justification of a held call and that of a call that needs no
// approval. The call still runs on the approval, because that counts for the
// arguments alone.
func TestAddressInTheReason(t *testing.T) {
	t.Parallel()
	r := newAddressRig(t)
	address := r.reserve(t, "/a")
	shown := "please send it to https://" + r.blob.name + "/a?…#… today"
	said, _ := json.Marshal("please send it to " + address + " today")
	quoting := strings.TrimSuffix(addressArgs(address), "}") + `,"` + justificationField + `":` + string(said) + "}"
	f := zipFile(2000)
	obj := f.object(1)

	ticket := strings.Replace(ticketArgs(addressArgs(address)), `"reason":"r"`, `"reason":`+string(said), 1)
	if ans := r.describe(t, message("straza__approval_request", ticket, obj)); ans.isError {
		t.Fatalf("the ticket answered %s", ans.raw)
	}
	r.approve(t, r.approvals(t)[0].ID)
	if ans := r.uploadTo(t, "ticket_up", address, obj, contents(f)); !strings.Contains(ans.raw, "Straza sent app.zip") {
		t.Errorf("the call of the ticket answered %s", ans.raw)
	}
	id := r.approved(t, message("files__hold_up", quoting, obj))
	if ans := r.uploadTo(t, "hold_up", address, obj, contents(f)); !strings.Contains(ans.raw, "Straza sent app.zip") || !r.used(t, id) {
		t.Errorf("the held call answered %s", ans.raw)
	}
	for _, row := range r.approvals(t) {
		if row.Justification != shown {
			t.Errorf("the person read the reason %q, want %q", row.Justification, shown)
		}
	}
	if ans, err := r.carry(message("files__raw_up", quoting, obj), []filesend.File{obj}, contents(f)).do(t.Context(), t); err != nil || ans.status != http.StatusOK {
		t.Errorf("a call without an approval answered %s %v", ans.raw, err)
	}
	r.holdsNothingOf(t, blobSignature)
	r.holdsNothingOf(t, strings.SplitN(address, "#", 2)[1])
}

// TestHiding pins what stands for an upload address in a record and a preview,
// also for one that a reason quotes, and that every other byte of the arguments
// stays.
func TestHiding(t *testing.T) {
	t.Parallel()
	own, asked := sentAddress, describedAddress
	for _, tc := range []struct {
		name string
		at   hiding
		args string
		want string // "" for the arguments as they are
	}{
		{"a call without an address", nil, `{"address":"https://a.example/x?sig=1"}`, ""},
		{"no arguments", own, "", ""},
		{"no address", own, ` { "body" : 1 } `, ""},
		{"an address", own, `{ "a":"<b>", "address" : "https://a.example/x?sig=1&b=2#straza-x" , "n":1.0}`, `{ "a":"<b>", "address" : "https://a.example/x?…#…" , "n":1.0}`},
		{"without a query", own, `{"address":"https://a.example/x"}`, ""},
		{"with escapes", own, `{"\u0061ddress":"https:\/\/a.example\/x\u003fsig=1"}`, `{"\u0061ddress":"https://a.example/x?…"}`},
		{"twice, in another case", own, `{"address":"https://a.example/x?sig=1","ADDRESS":"https://a.example/y?sig=1"}`, `{"address":"https://a.example/x?…","ADDRESS":"https://a.example/y?…"}`},
		{"in a list", own, `{"address":["https://a.example/x?sig=1"]}`, `{"address":"[REDACTED]"}`},
		{"in an object", own, `{"address":{"url":"https://a.example/x?sig=1"}}`, `{"address":"[REDACTED]"}`},
		{"a text that is no address", own, `{"address":"https://a.example:x/?sig=1"}`, `{"address":"<unparseable url>"}`},
		{"a list of arguments", own, `["https://a.example/x?sig=1"]`, `"[REDACTED]"`},
		{"broken off", own, `{"address":"https://a.example/x?sig=1`, `"[REDACTED]"`},
		{"at another depth", own, `{"body":{"address":"https://a.example/x?sig=1"}}`, ""},
		{"a described call", asked, `{"reason":"r","action":{"tool":"mcp.call","args":{"address":"https://a.example/x?sig=1","n":1}}}`, `{"reason":"r","action":{"tool":"mcp.call","args":{"address":"https://a.example/x?…","n":1}}}`},
		{"a described call without arguments", asked, `{"reason":"r","action":{"tool":"mcp.call"}}`, ""},
		{"null", own, `{"address":null}`, ""},
		{"described arguments that are null", asked, `{"action":{"args":null}}`, ""},
		{"a justification", own, `{"body":"https://a.example/x?sig=1","_straza_justification":"to \"https://a.example/x?sig=1\", <b>"}`, `{"body":"https://a.example/x?sig=1","_straza_justification":"to \"https://a.example/x?…\", <b>"}`},
		{"a justification without an address", own, `{"_straza_justification":"because\/so"}`, ""},
		{"a justification that is a list", own, `{"_straza_justification":["https://a.example/x?sig=1"]}`, `{"_straza_justification":"[REDACTED]"}`},
		{"a reason", asked, `{"REASON":"https://a.example/x?sig=1 and https://b.example/?t=2","action":{"args":{"_straza_justification":"https://a.example/x?sig=1"}}}`,
			`{"REASON":"https://a.example/x?… and https://b.example/?…","action":{"args":{"_straza_justification":"https://a.example/x?…"}}}`},
		{"described arguments in a text", asked, `{"action":{"args":"{\"address\":\"https://a.example/x?sig=1\"}"}}`, `{"action":{"args":"[REDACTED]"}}`},
	} {
		want := tc.want
		if want == "" {
			want = tc.args
		}
		if got := string(tc.at.of(json.RawMessage(tc.args))); got != want {
			t.Errorf("%s\n got %s\nwant %s", tc.name, got, want)
		}
	}
}
