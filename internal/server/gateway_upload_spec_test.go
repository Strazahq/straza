package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/store"
)

// playDoc is the server of the examples of spec/file-send, whose tool
// bundle_upload takes an app bundle.
const playDoc = `apiVersion: straza.dev/v1beta1
kind: App
metadata: {name: play}
server: {name: straza.test/play, version: "1.0.0"}
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: %q
      tools:
        - name: bundle_upload
          access: write
          description: Uploads an app bundle to an open edit.
          request: {method: POST, path: '/{packageName}/{editId}', encoding: raw}
          params:
            packageName: {in: path, type: string, required: true, description: The package name of the app.}
            editId: {in: path, type: string, required: true, description: The id of the edit.}
          body: {type: string, x-straza-file: {types: [application/zip], maxBytes: 1000}}
`

// TestFileSpecSecondRequest sends the second request of the examples of
// spec/file-send to the gateway, over a tool that needs an approval, and pins
// what the page answers a client that is no straza mcp. The header
// Straza-File-Session is not read, so it can be missing or name any session.
// The approval's id is not sent back. The params may be spaced and ordered in
// another way, and with another value they are another call, which the
// approval does not fit.
func TestFileSpecSecondRequest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../spec/file-send/examples/second-request/valid-one-file.json")
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Headers map[string]string
		Body    string
	}
	if err := json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(example.Body, "\r\n\r\n")
	call, _, _ := strings.Cut(rest, "\r\n--")
	r := newFileRig(t, "", nil)
	mf, err := managerParse(t, fmt.Sprintf(playDoc, r.api.URL))
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.app.manager.Install(t.Context(), mf, store.AppSourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	catReach(t, r.app, "dev", row, `["*"]`)
	catWaitRunning(t, r.app, "play")
	r.tok, r.session = gatewaySession(t, r.base, "kim") // its roles are read at the check-in
	r.republish(t, swapped(t, "apps: [files]\n      toolNames: {allow: [hold_up]}", "apps: [files, play]\n      toolNames: {allow: [hold_up, bundle_upload]}"))

	// send sends the example with the call second in place of its own.
	send := func(second, session string) fileAnswer {
		t.Helper()
		body := strings.Replace(example.Body, call, second, 1)
		s := &carriedCall{url: r.base + "/mcp", client: fileClientHTTP, header: map[string][]string{}, body: strings.NewReader(body), length: int64(len(body))}
		for name, value := range example.Headers {
			s.header.Set(name, value)
		}
		s.ctype = example.Headers["Content-Type"]
		s.header.Set("Authorization", "Bearer "+r.tok)
		if s.header.Set(filesend.HeaderSession, session); session == "" {
			s.header.Del(filesend.HeaderSession)
		}
		ans, err := s.do(t.Context(), t)
		if err != nil {
			t.Fatal(err)
		}
		return ans
	}
	var msg struct {
		ID     int
		Params struct {
			Name      string
			Arguments map[string]any
		}
	}
	if err := json.Unmarshal([]byte(call), &msg); err != nil {
		t.Fatal(err)
	}
	args, _ := json.MarshalIndent(msg.Params.Arguments, "", "   ")
	turned := fmt.Sprintf("{ \"params\" : {\n\"arguments\": %s,\n\"name\": %q}, \"method\":\"tools/call\", \"id\": 9, \"jsonrpc\":\"2.0\" }", args, msg.Params.Name)
	for _, tc := range []struct{ name, second, session string }{
		{"without the header of the service", call, ""},
		{"with a session nobody knows", call, example.Headers[filesend.HeaderSession]},
		{"with the params spaced and ordered in another way", turned, ""},
	} {
		id := r.approved(t, call)
		if ans := send(strings.Replace(call, `"0815"`, `"0816"`, 1), ""); ans.text != unusedText || r.used(t, id) {
			t.Errorf("%s: a request with another edit answered %s", tc.name, ans.raw)
		}
		if ans := send(tc.second, tc.session); ans.text != "stored" || !r.used(t, id) {
			t.Errorf("%s: the second request answered %s", tc.name, ans.raw)
		}
		if n := r.api.wholes(t); n != 1 {
			t.Errorf("%s: the API got %d files, want 1", tc.name, n)
		}
	}
}
