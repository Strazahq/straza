package manager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// exampleBase is the base URL line of a real example, up to its host, and
// exampleToken its token address line.
var (
	exampleBase  = regexp.MustCompile(`(?m)^(\s+baseUrl: )https://[^/\s]+`)
	exampleToken = regexp.MustCompile(`(?m)^(\s+tokenUrl: )https://[^/\s]+`)
)

// exampleAt answers the real example file as the manager reads it from the
// store: parsed with its base URL moved to base and its token address, when
// tokens is set, moved to tokens, their paths kept.
func exampleAt(t *testing.T, file, base, tokens string) Manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(specExamples, file)) // #nosec G304 -- the test names the file
	if err != nil {
		t.Fatal(err)
	}
	doc := exampleBase.ReplaceAllString(string(raw), "${1}"+base)
	if doc == string(raw) {
		t.Fatalf("%s holds no base URL to move", file)
	}
	if tokens != "" {
		moved := exampleToken.ReplaceAllString(doc, "${1}"+tokens)
		if moved == doc {
			t.Fatalf("%s holds no token address to move", file)
		}
		doc = moved
	}
	mf, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	stored, err := mf.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if mf, err = FromJSON(stored); err != nil {
		t.Fatal(err)
	}
	return mf
}

// TestRestExamplesEndToEnd runs one tool of each real example of a REST
// API server through Manager.Call against an API on loopback, and compares
// what arrived on the wire: the request line, every header and the body,
// and the result the agent gets. Each tool shows what its file is there
// for: a JSON body with a passed-back Location for GitHub, a fixed version
// header for Notion, a form body with brackets for Stripe, a form body
// with a list and a passed-back header for Twilio, a place inside quotes
// for Microsoft Graph, a plain form for Slack, and a place followed by
// literal text in one segment for Google Play. Microsoft Graph and Google
// Play get the server's own token, with a client secret and with Google's
// key file, at a token address on loopback, and the test compares the
// token request too. Slack runs on the caller's own sign-in.
func TestRestExamplesEndToEnd(t *testing.T) {
	t.Parallel()
	const form = "application/x-www-form-urlencoded"
	rows := []struct {
		file string
		tool string
		args string
		// stored is the secret of a service_token server, and token the
		// request its token address must get.
		stored func(t *testing.T) string
		token  func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, now time.Time)
		auth   string            // the Authorization header that arrives
		extra  map[string]string // the document's fixed headers that arrive
		ctype  string            // the Content-Type of the body, "" for none
		line   string            // the method and the request URI that arrive
		body   string            // the body that arrives
		answer http.HandlerFunc
		texts  []string // the text blocks of the result
		status int
	}{
		{
			file: "valid-rest-github.yaml", tool: "git_create-ref",
			args: `{"owner":"octo-org","repo":"hello-world","body":{"sha":"aa218f56b14c9653891f9e74264a383fa43fefbd","ref":"refs/heads/feature/a b"}}`,
			auth: "Bearer the stored key", ctype: restJSONType,
			line:   "POST /repos/octo-org/hello-world/git/refs",
			body:   `{"ref":"refs/heads/feature/a b","sha":"aa218f56b14c9653891f9e74264a383fa43fefbd"}`,
			answer: answerWith(201, `{"ref":"refs/heads/feature/a b"}`, "Location", "https://api.github.com/repos/octo-org/hello-world/git/refs/heads/feature/a%20b"),
			texts: []string{`{"ref":"refs/heads/feature/a b"}`,
				"Response headers:\nLocation: https://api.github.com/repos/octo-org/hello-world/git/refs/heads/feature/a%20b"},
			status: 201,
		},
		{
			file: "valid-rest-notion.yaml", tool: "post-search",
			args: `{"body":{"query":"roadmap","filter":{"value":"page","property":"object"},"page_size":10}}`,
			auth: "Bearer the stored key", extra: map[string]string{"Notion-Version": "2025-09-03"}, ctype: restJSONType,
			line:   "POST /v1/search",
			body:   `{"filter":{"property":"object","value":"page"},"page_size":10,"query":"roadmap"}`,
			answer: answerWith(200, `{"object":"list","results":[]}`),
			texts:  []string{`{"object":"list","results":[]}`}, status: 200,
		},
		{
			file: "valid-rest-stripe.yaml", tool: "PostBillingMeters",
			args: `{"body":{"display_name":"API calls","event_name":"api_call","default_aggregation":{"formula":"sum"},` +
				`"customer_mapping":{"event_payload_key":"stripe_customer_id","type":"by_id"},"expand":["customer_mapping","value_settings"]}}`,
			auth: "Bearer the stored key", ctype: form,
			line: "POST /v1/billing/meters",
			body: "customer_mapping%5Bevent_payload_key%5D=stripe_customer_id&customer_mapping%5Btype%5D=by_id&default_aggregation%5Bformula%5D=sum" +
				"&display_name=API%20calls&event_name=api_call&expand%5B0%5D=customer_mapping&expand%5B1%5D=value_settings",
			answer: answerWith(200, `{"id":"mtr_123","object":"billing.meter"}`),
			texts:  []string{`{"id":"mtr_123","object":"billing.meter"}`}, status: 200,
		},
		{
			file: "valid-rest-twilio.yaml", tool: "CreateMessage",
			args: `{"AccountSid":"AC0123","body":{"To":"+15558675310","From":"+15017122661","Body":"Hi there & welcome",` +
				`"MediaUrl":["https://example.com/a.png","https://example.com/b.png"]}}`,
			auth: "Basic the stored key", ctype: form,
			line: "POST /2010-04-01/Accounts/AC0123/Messages.json",
			body: "Body=Hi%20there%20%26%20welcome&From=%2B15017122661&MediaUrl=https%3A%2F%2Fexample.com%2Fa.png" +
				"&MediaUrl=https%3A%2F%2Fexample.com%2Fb.png&To=%2B15558675310",
			answer: answerWith(201, `{"sid":"SM123","status":"queued"}`, "Access-Control-Allow-Origin", "*"),
			texts:  []string{`{"sid":"SM123","status":"queued"}`, "Response headers:\nAccess-Control-Allow-Origin: *"}, status: 201,
		},
		{
			file: "valid-rest-msgraph.yaml", tool: "reports.getEmailActivityCounts",
			args:   `{"period":"D7"}`,
			stored: func(*testing.T) string { return "the stored key" },
			token: func(t *testing.T, ask tokenAsk, _ ServiceTokenSpec, _ time.Time) {
				basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("11111111-2222-3333-4444-555555555555:the+stored+key"))
				if ask.path != "/contoso.onmicrosoft.com/oauth2/v2.0/token" || ask.auth != basic ||
					ask.body != "grant_type=client_credentials&scope=https%3A%2F%2Fgraph.microsoft.com%2F.default" {
					t.Errorf("the token request = %s %q %q, want the tenant's path, the Basic pair and the grant with the scope", ask.path, ask.auth, ask.body)
				}
			},
			auth:   "Bearer the token",
			line:   "GET /v1.0/reports/getEmailActivityCounts(period='D7')",
			answer: answerWith(200, "Report Refresh Date,Send\n2026-12-06,4"),
			texts:  []string{"Report Refresh Date,Send\n2026-12-06,4"}, status: 200,
		},
		{
			file: "valid-rest-slack.yaml", tool: "chat_postMessage",
			args: `{"body":{"channel":"C024BE91L","text":"Deploy done: 3 of 3","link_names":true}}`,
			auth: "Bearer the stored key", ctype: form,
			line:   "POST /api/chat.postMessage",
			body:   "channel=C024BE91L&link_names=true&text=Deploy%20done%3A%203%20of%203",
			answer: answerWith(200, `{"ok":true,"ts":"1503435956.000247"}`),
			texts:  []string{`{"ok":true,"ts":"1503435956.000247"}`}, status: 200,
		},
		{
			file: "valid-rest-google-play.yaml", tool: "androidpublisher.reviews.reply",
			args: `{"packageName":"com.example.app","reviewId":"gp:AOqpTOE","body":{"replyText":"Thanks, fixed in 2.1."}}`,
			stored: func(t *testing.T) string {
				return googleKeyFile(t, servicePEM(t), "publisher@example-project.iam.gserviceaccount.com")
			},
			token: func(t *testing.T, ask tokenAsk, st ServiceTokenSpec, now time.Time) {
				if ask.path != "/token" || ask.auth != "" || len(ask.form) != 2 || ask.form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
					t.Errorf("the token request = %s %q %v, want the grant and the assertion alone", ask.path, ask.auth, ask.form)
				}
				checkAssertion(t, ask.form.Get("assertion"), st, now)
			},
			auth: "Bearer the token", ctype: restJSONType,
			line:   "POST /androidpublisher/v3/applications/com.example.app/reviews/gp%3AAOqpTOE:reply",
			body:   `{"replyText":"Thanks, fixed in 2.1."}`,
			answer: answerWith(200, `{"result":{"replyText":"Thanks, fixed in 2.1."}}`),
			texts:  []string{`{"result":{"replyText":"Thanks, fixed in 2.1."}}`}, status: 200,
		},
	}
	for _, row := range rows {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var mu sync.Mutex
			var line, body string
			var header http.Header
			api := newRestAPI(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				line, header, body = r.Method+" "+r.RequestURI, r.Header.Clone(), string(b)
				mu.Unlock()
				row.answer(w, r)
			})
			addr := newTokenAddr(t, issueToken("the token"))
			tokens, stored := "", restSecret
			if row.stored != nil {
				tokens, stored = addr.URL, &Secret{ID: "cred-1", Value: row.stored(t)}
			}
			mf := exampleAt(t, row.file, api.URL, tokens)
			secrets := &fakeSecrets{byApp: map[string]*Secret{}}
			mgr := New(Options{Store: testStore(t), Secrets: secrets, HealthInterval: time.Hour, AllowLoopbackUpstreams: true})
			t.Cleanup(mgr.stopAll)
			app, err := mgr.Install(ctx, mf, store.AppSourceAPI)
			if err != nil {
				t.Fatal(err)
			}
			name := mf.Metadata.Name
			waitStatus(t, mgr, name, StatusRunning)
			secrets.set(app.ID, stored)
			clock := newFakeClock()
			if cache, ok := restRuntimeOf(t, mgr, name).tokens.(*restTokens); ok {
				cache.now = clock.now
			}
			cred, err := mgr.Credential(ctx, name, kim)
			if err != nil {
				t.Fatalf("Credential: %v", err)
			}
			res, err := mgr.Call(ctx, "ses-1", "", name, row.tool, json.RawMessage(row.args), cred.Secret, nil)
			if err != nil {
				t.Fatalf("Call: %v", err)
			}
			if row.token != nil {
				if addr.count() != 1 {
					t.Fatalf("the token address got %d requests, want 1", addr.count())
				}
				row.token(t, addr.ask(0), *mf.Straza.Credential.ServiceToken, clock.now())
			} else if addr.count() != 0 {
				t.Errorf("the token address of a static server got %d requests", addr.count())
			}
			if got := restTexts(res); !reflect.DeepEqual(got, row.texts) || res.IsError || AnswerStatus(res, err) != row.status {
				t.Errorf("result = %q, IsError %v, status %d\nwant %q with the status %d", got, res.IsError, AnswerStatus(res, err), row.texts, row.status)
			}
			want := http.Header{}
			want.Set("Accept", restJSONType)
			want.Set("Accept-Encoding", "gzip")
			want.Set("User-Agent", "straza")
			want.Set("Authorization", row.auth)
			for k, v := range row.extra {
				want.Set(k, v)
			}
			if row.ctype != "" {
				want.Set("Content-Type", row.ctype)
				want.Set("Content-Length", strconv.Itoa(len(row.body)))
			}
			mu.Lock()
			defer mu.Unlock()
			if line != row.line {
				t.Errorf("the request line = %q\nwant %q", line, row.line)
			}
			if !reflect.DeepEqual(header, want) {
				t.Errorf("the headers = %v\nwant %v", header, want)
			}
			if body != row.body {
				t.Errorf("the body = %q\nwant %q", body, row.body)
			}
			if n := api.hits.Load(); n != 1 {
				t.Errorf("the API got %d requests, want 1", n)
			}
		})
	}
}
