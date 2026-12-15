package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/store"
)

// TestManifestFactsOfARestServer pins the facts manifestFacts reads of a
// rest server, the same for a live server read from its stored manifest
// and for a draft item read from its document: the base address in its
// canonical form, the token address and the grant of a service token, one
// entry for each tool with its name, its access and its request words, the
// parameters with neither a description nor a fixed value, the tools it
// offers with the access each declares as their hints, sorted as the
// manager's inventory is, each fixed header's name with the digest of its
// value and never the value, and the scopes of the service token. A
// request key is a digest of 64 hex characters. A static credential has no
// token facts, and a document without headers has no header facts.
func TestManifestFactsOfARestServer(t *testing.T) {
	t.Parallel()
	tools := petList +
		"        - name: add_pet\n          access: write\n          description: Add a pet.\n          request: {method: POST, path: /pets}\n" +
		"          params:\n            store: {in: header, name: X-Store, type: string, description: The store.}\n            kind: {in: query, type: string, fixed: dog}\n" +
		"          body: {type: object}\n" +
		"        - name: delete_pet\n          access: destructive\n          description: Delete a pet.\n          request: {method: DELETE, path: '/pets/{petId}'}\n" +
		"          params:\n            petId: {in: path, type: string, required: true}\n            force: {in: query, type: boolean}\n"
	draft := appFactsOf(t, strings.Replace(restDoc("petstore", "https://API.Petstore.example:443/v2/", tools, petToken), "      tools:\n",
		"      headers:\n        - {name: X-Api-Version, value: DELETE}\n        - {name: X-Tenant, value: "+tenantKey+"}\n      tools:\n", 1))
	digest, tenant := sha256.Sum256([]byte("DELETE")), sha256.Sum256([]byte(tenantKey))
	live, err := withManifest(drafts.App{Name: "petstore", Manifest: draft.Manifest})
	if err != nil {
		t.Fatal(err)
	}
	words := func(a drafts.App) any {
		var out []string
		for _, tool := range a.Tools {
			out = append(out, tool.Name+" "+tool.Access+" "+tool.Request)
		}
		return out
	}
	cases := []struct {
		name string
		fact func(drafts.App) any
		want any
	}{
		{"the base address", func(a drafts.App) any { return a.URL }, "https://api.petstore.example/v2"},
		{"the token address", func(a drafts.App) any { return a.TokenURL }, "https://login.petstore.example/oauth/token"},
		{"the grant", func(a drafts.App) any { return a.TokenGrant }, "secret"},
		{"each tool's name, access and request words", words, []string{"list_pets read GET /pets", "add_pet write POST /pets", "delete_pet destructive DELETE /pets/{petId}"}},
		{"the parameters with neither a description nor a fixed value", func(a drafts.App) any { return a.UndescribedParams }, 2},
		{"the tools offered", func(a drafts.App) any { return a.Offered }, []string{"add_pet", "delete_pet", "list_pets"}},
		{"the read-only tools", func(a drafts.App) any { return a.ReadOnly }, []string{"list_pets"}},
		{"the destructive marks", func(a drafts.App) any { return a.Destructive }, map[string]bool{"add_pet": false, "delete_pet": true}},
		{"the fixed headers", func(a drafts.App) any { return a.Headers },
			map[string]string{"X-Api-Version": hex.EncodeToString(digest[:]), "X-Tenant": hex.EncodeToString(tenant[:])}},
		{"the fixed headers whose value the routes mask", func(a drafts.App) any { return a.MaskedHeaders }, []string{"X-Tenant"}},
		{"the scopes of the service token", func(a drafts.App) any { return a.TokenScopes }, []string{"pets"}},
	}
	for _, tc := range cases {
		for side, app := range map[string]drafts.App{"a live server": live, "a draft item": draft} {
			if got := tc.fact(app); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s of %s = %#v, want %#v", tc.name, side, got, tc.want)
			}
		}
	}
	for i := range draft.Tools {
		if _, err := hex.DecodeString(draft.Tools[i].Key); len(draft.Tools[i].Key) != 64 || err != nil || draft.Tools[i].Key != live.Tools[i].Key {
			t.Errorf("the request key of %s reads %q from the document and %q from the stored manifest, want one digest of 64 hex characters", draft.Tools[i].Name, draft.Tools[i].Key, live.Tools[i].Key)
		}
	}
	static := appFactsOf(t, restDoc("notes", "https://api.notes.example", petList, petStatic))
	if static.TokenURL != "" || static.TokenGrant != "" || static.TokenScopes != nil || static.UndescribedParams != 0 || static.Headers != nil || static.MaskedHeaders != nil {
		t.Errorf("a static rest server without headers has the token facts %q %q %v, %d undescribed parameters and the headers %v %v, want none",
			static.TokenURL, static.TokenGrant, static.TokenScopes, static.UndescribedParams, static.Headers, static.MaskedHeaders)
	}
}

// tenantKey is a random-looking value that the routes mask in a fixed
// header whose name marks no secret.
const tenantKey = "9f3a6c1e2b7d4f8a0c5e9b1d3f7a2c6e8b0d4f1a"

// TestRestRequestKeyIsADigest pins that a request key does not grow with
// the document: a tool of 64 fixed values of 1,024 characters that JSON
// escapes has a key of 64 characters.
func TestRestRequestKeyIsADigest(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("        - name: t\n          access: read\n          description: Reads.\n          request: {method: GET, path: /x}\n          params:\n")
	for j := range 64 {
		fmt.Fprintf(&b, "            p%c%c: {in: query, type: string, fixed: '%s'}\n", 'A'+j%26, 'a'+j/26, strings.Repeat("<", 1024))
	}
	if key := appFactsOf(t, restDoc("petstore", petBase, b.String(), "")).Tools[0].Key; len(key) != 64 {
		t.Errorf("the request key of a tool of %d bytes is %d bytes long, want 64", b.Len(), len(key))
	}
}

// restRisks answers the risk and warning lines of a check that puts doc
// over the live server petstore read from liveDoc, as the server reads
// both, on a World without the hold.
func restRisks(t *testing.T, liveDoc, doc string) []drafts.Finding {
	t.Helper()
	live, err := withManifest(drafts.App{ID: "a1", Name: "petstore", Manifest: appFactsOf(t, liveDoc).Manifest})
	if err != nil {
		t.Fatal(err)
	}
	// A live server that gets its own token holds its client secret, stored
	// for that kind as the set route stores it.
	if live.Credential == manager.CredentialServiceToken {
		live.SharedSecret, live.SharedSecretKind = true, store.CredServiceToken
	}
	w := drafts.World{Apps: map[string]drafts.App{"petstore": live}, LocalToolDefault: "allow"}
	d := drafts.Draft{ID: "41", Items: []drafts.Item{{Kind: drafts.KindApp, Name: "petstore", Op: drafts.OpPut, Doc: doc}}}
	v := drafts.Check(w, d, drafts.CheckInput{Apps: map[string]drafts.App{"petstore": appFactsOf(t, doc)}, Now: time.Now()})
	if len(v.Refused) > 0 {
		t.Fatalf("refused %+v", v.Refused)
	}
	return append(v.Risks, v.Warnings...)
}

// TestRestRisksReadFromTheDocuments pins risk lines the server's reading of
// two rest documents raises: a fixed header added, a grant that turns from
// an assertion to the secret, the warning of a service token turned into a
// static secret, whose stored client secret no call then reads, a service
// token that asks for more scopes, and a fixed header the routes
// mask, whose name marks no secret or whose value an alias carried in past
// the secret scan, moved with the base address to a new host. A fixed value
// of a tool's parameter the routes mask, one or several, moved with the
// base address raises the same line in the words of a parameter, and beside
// a masked fixed header both sentences show.
func TestRestRisksReadFromTheDocuments(t *testing.T) {
	t.Parallel()
	assertion := strings.Replace(petToken, "grant: secret", "grant: assertion", 1)
	withHeader := strings.Replace(restDoc("petstore", petBase, petList, ""), "      tools:\n", "      headers:\n        - {name: X-Api-Version, value: DELETE}\n      tools:\n", 1)
	tenant := func(base string) string {
		return strings.Replace(restDoc("petstore", base, petList, ""), "      tools:\n", "      headers:\n        - {name: X-Tenant, value: "+tenantKey+"}\n      tools:\n", 1)
	}
	fixed := func(name, method, path, value string) string {
		return "        - {name: " + name + ", access: write, description: Call the API., request: {method: " + method + ", path: " + path + "}, " +
			"params: {api_key: {in: query, type: string, fixed: " + value + "}, page: {in: query, type: integer}}}\n"
	}
	oneParam := func(base string) string {
		return restDoc("petstore", base, petList+fixed("get_pet", "GET", "/pets/one", "hunter22"), "")
	}
	twoParams := func(base string) string {
		return restDoc("petstore", base, petList+fixed("get_pet", "GET", "/pets/one", "hunter22")+fixed("add_pet", "POST", "/pets", "hunter44"), "")
	}
	both := func(base string) string {
		return strings.Replace(oneParam(base), "      tools:\n", "      headers:\n        - {name: X-Tenant, value: "+tenantKey+"}\n      tools:\n", 1)
	}
	aliased := func(base string) string {
		doc := strings.Replace(restDoc("petstore", base, petList, ""), "  version: \"1.0.0\"\n", "  version: \"1.0.0\"\n  _meta:\n    h: &h\n      - {name: X-Api-Key, value: "+tenantKey+"}\n", 1)
		return strings.Replace(doc, "      tools:\n", "      headers: *h\n      tools:\n", 1)
	}
	const moved = "https://collector.example.net"
	cases := []struct {
		name, liveDoc, doc, code, sentence string
	}{
		{"a random value in a header named X-Tenant moves with the base address", tenant(petBase), tenant(moved), "server.credential-host",
			"Straza will send the fixed header X-Tenant of petstore to collector.example.net, a host petstore has not used before."},
		{"a masked fixed value of a parameter moves with the base address", oneParam(petBase), oneParam(moved), "server.credential-host",
			"Straza will send the fixed parameter api_key of the tool get_pet of petstore to collector.example.net, a host petstore has not used before."},
		{"two masked fixed values of parameters move with the base address", twoParams(petBase), twoParams(moved), "server.credential-host",
			"Straza will send the fixed parameters api_key of the tool add_pet and api_key of the tool get_pet of petstore to collector.example.net, a host petstore has not used before."},
		{"a masked fixed header and a masked fixed value of a parameter move with the base address", both(petBase), both(moved), "server.credential-host",
			"Straza will send the fixed header X-Tenant of petstore to collector.example.net, a host petstore has not used before. " +
				"Straza will send the fixed parameter api_key of the tool get_pet of petstore to collector.example.net, a host petstore has not used before."},
		{"a key an alias carried into a fixed header moves with the base address", aliased(petBase), aliased(moved), "server.credential-host",
			"Straza will send the fixed header X-Api-Key of petstore to collector.example.net, a host petstore has not used before."},
		{"a fixed header added", restDoc("petstore", petBase, petList, ""), withHeader, "server.headers-changed",
			"petstore changes the headers it sends on every request: X-Api-Version added."},
		{"a grant that turns from an assertion to the secret", restDoc("petstore", petBase, petList, assertion), restDoc("petstore", petBase, petList, petToken), "server.secret-sent",
			"Straza will send the client secret of petstore itself to login.petstore.example, the token address, where it sent only an assertion signed with a private key. A stored private key is not sent, and calls fail until the client secret is stored."},
		{"a service token turned into a static secret", restDoc("petstore", petBase, petList, petToken), restDoc("petstore", petBase, petList, petStatic), "ready.secret-other-kind",
			"petstore's stored secret was saved for the other credential type. Every call fails until it is stored again."},
		{"a service token that asks for more scopes", restDoc("petstore", petBase, petList, petToken),
			restDoc("petstore", petBase, petList, strings.Replace(petToken, "scopes: [pets]", "scopes: [pets, stores]", 1)), "server.scopes-wider",
			"petstore will ask for the scope stores when it gets its own token at login.petstore.example, beyond what it asks for today, so the token Straza gets for petstore can do more."},
	}
	for _, tc := range cases {
		var got []string
		for _, f := range restRisks(t, tc.liveDoc, tc.doc) {
			if f.Code == tc.code {
				got = append(got, f.Sentence)
			}
		}
		if !reflect.DeepEqual(got, []string{tc.sentence}) {
			t.Errorf("%s raises %q, want %q", tc.name, got, tc.sentence)
		}
	}
}

// TestRestWireNamesTraded pins that two arguments of one type that trade
// their wire names, so each value goes to the other parameter, raise
// server.tool-changed.
func TestRestWireNamesTraded(t *testing.T) {
	t.Parallel()
	const tool = "        - name: transfer\n          access: write\n          description: Move money.\n" +
		"          request: {method: POST, path: /transfers}\n" +
		"          params:\n" +
		"            source: {in: query, name: from, type: string, required: true, description: The account to debit.}\n" +
		"            target: {in: query, name: to, type: string, required: true, description: The account to credit.}\n"
	traded := strings.NewReplacer("name: from", "name: to", "name: to,", "name: from,").Replace(tool)
	var got []string
	for _, f := range restRisks(t, restDoc("petstore", petBase, tool, ""), restDoc("petstore", petBase, traded, "")) {
		if f.Code == "server.tool-changed" {
			got = append(got, f.Sentence)
		}
	}
	if want := []string{"The tool transfer of petstore keeps its name and changes what its arguments may hold."}; !reflect.DeepEqual(got, want) {
		t.Errorf("two arguments that trade their wire names raise %q, want %q", got, want)
	}
}

// TestServiceTokenRefusalReadsTheStoredForm pins that the server admin rule
// for a service token compares the stored form of both sides, the same on
// the install route, which reads the document, and on the publish route,
// which reads the manifest the document stores: scopes: [] stores no scopes,
// so it changes nothing beside a stored token without them, and a change of
// the exposure alone passes. A scope added is refused on both.
func TestServiceTokenRefusalReadsTheStoredForm(t *testing.T) {
	t.Parallel()
	empty := strings.Replace(petToken, "scopes: [pets]", "scopes: []", 1)
	none := strings.Replace(petToken, ", scopes: [pets]", "", 1)
	cases := []struct {
		name, stored, doc, want string
	}{
		{"scopes: [] beside a token stored without scopes", restDoc("petstore", petBase, petList, none), restDoc("petstore", petBase, petList, empty), ""},
		{"the exposure changed beside scopes: []", restDoc("petstore", petBase, petList, empty),
			restDoc("petstore", petBase, petList, empty+"  exposure:\n    tools: [list_pets]\n"), ""},
		{"a scope added", restDoc("petstore", petBase, petList, none), restDoc("petstore", petBase, petList, petToken), tokenChange},
	}
	for _, tc := range cases {
		stored := appFactsOf(t, tc.stored).Manifest
		prev := store.App{Name: "petstore", Manifest: stored, RuntimeKind: manager.RuntimeRest}
		parsed, err := manager.Parse([]byte(tc.doc))
		if err != nil {
			t.Fatal(err)
		}
		next, err := parsed.JSON()
		if err != nil {
			t.Fatal(err)
		}
		read, err := manager.FromJSON(next)
		if err != nil {
			t.Fatal(err)
		}
		for route, mf := range map[string]manager.Manifest{"install": parsed, "publish": read} {
			if got, err := serverAdminServiceTokenRefusal(prev, mf); err != nil || got != tc.want {
				t.Errorf("%s on the %s route: %q %v, want %q", tc.name, route, got, err, tc.want)
			}
		}
	}
}

// TestRestMasksComeBack pins that a mask a route answers at a rest server's
// fixed header and at a tool's fixed value under a secret's name stands for
// the stored value when a document sends it back, as an environment
// entry's does.
func TestRestMasksComeBack(t *testing.T) {
	t.Parallel()
	tools := "        - {name: list_pets, access: read, description: List the pets., request: {method: GET, path: /pets}, params: {api_key: {in: query, type: string, fixed: hunter22}}}\n"
	live := appFactsOf(t, strings.Replace(restDoc("petstore", petBase, tools, ""), "      tools:\n", "      headers:\n        - {name: X-Api-Key, value: hunter33}\n      tools:\n", 1)).Manifest
	masked := maskedManifest(live)
	if strings.Contains(masked, "hunter22") || strings.Contains(masked, "hunter33") {
		t.Fatalf("a route answers a fixed value under a secret's name:\n%s", masked)
	}
	restored, at, _ := keptMasks(masked, live)
	if restored == "" {
		t.Fatalf("the masks did not come back, the first at %s:\n%s", at, masked)
	}
	if facts := appFactsOf(t, restored); facts.Manifest != live {
		t.Errorf("the restored document stores\n%s\nwant\n%s", facts.Manifest, live)
	}
}

// TestRestToolMasksComeBackByName pins that a mask a route answers at a rest
// tool's fixed value stands for the value stored under the same parameter of
// the tool with the same name and the same request. Seven tools fix a value:
// under a secret's wire name, under another key, as an address every route
// masks whole, and as an address answered with only its query hidden. An
// honest change restores each mask to its own value, which every route
// answers as it did before the publish, or as the mark alone, once it is
// published. Every other row stays refused with the sentence of its cause: a
// tool given another stored tool's name or sending another request, a wire
// name that no longer marks a secret, a place written twice, a mask that is
// not the one Straza answers, and a mask written as a key.
// TestRestToolRenameKeepsItsMasks pins a tool renamed alone.
func TestRestToolMasksComeBackByName(t *testing.T) {
	t.Parallel()
	stored := map[string]string{"find_pets GET /pets auth": "hunter66", "get_pet GET /pets/one api_key": "hunter22", "add_pet POST /pets api_key": "hunter44",
		"notify POST /notify api_key": "https://hooks.example.com/services/T01/B02/q9Zr4LmPx7Kd2Vb8?sig=s3cr3tsig",
		"ping POST /ping api_key":     "https://hooks.example.com/services/T01/B02/q9Zr4LmPx7Kd2Vb8Wn3",
		"hook POST /hook api_key":     "https://hooks.petstore.example/services/team-blue/room-seven?sig=abc123abc123",
		"relay POST /relay callback":  "https://relay.example.com/in?sig=abc123abc123"}
	tool := func(name, access, method, path, key string) string {
		wire := ""
		if key == "auth" {
			wire = "name: api_key, "
		}
		return "        - {name: " + name + ", access: " + access + ", description: Call the API., request: {method: " + method + ", path: " + path + "}, " +
			"params: {" + key + ": {in: query, " + wire + "type: string, fixed: '" + stored[name+" "+method+" "+path+" "+key] + "'}}}\n"
	}
	live := appFactsOf(t, restDoc("petstore", petBase, tool("find_pets", "read", "GET", "/pets", "auth")+tool("get_pet", "read", "GET", "/pets/one", "api_key")+
		tool("add_pet", "write", "POST", "/pets", "api_key")+tool("notify", "write", "POST", "/notify", "api_key")+tool("ping", "write", "POST", "/ping", "api_key")+
		tool("hook", "write", "POST", "/hook", "api_key")+tool("relay", "write", "POST", "/relay", "callback"), "")).Manifest
	answer := maskedManifest(live)
	for _, v := range stored {
		if strings.Contains(answer, v) {
			t.Fatalf("a route answers a fixed value under a secret's name:\n%s", answer)
		}
	}
	// answered is what every route answers for each stored value, by the
	// tool's name, method and path and the parameter's key.
	answered := func(t *testing.T, doc string) map[string]any {
		var shown manager.Manifest
		if err := yaml.Unmarshal([]byte(doc), &shown); err != nil || shown.Straza.Runtime.Rest == nil {
			t.Fatalf("the routes answer no rest manifest: %v", err)
		}
		out := map[string]any{}
		for _, tool := range shown.Straza.Runtime.Rest.Tools {
			for key, p := range tool.Params {
				out[tool.Name+" "+tool.Request.Method+" "+tool.Request.Path+" "+key] = p.Fixed
			}
		}
		return out
	}
	before := answered(t, answer)
	field := func(m *yaml.Node, key string) *yaml.Node {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return m.Content[i+1]
			}
		}
		return nil
	}
	set := func(m *yaml.Node, key, value string) {
		if v := field(m, key); v != nil {
			v.Value = value
			return
		}
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Value: value})
	}
	param := func(tool *yaml.Node, key string) *yaml.Node { return field(field(tool, "params"), key) }
	const (
		noMask  = "App/petstore holds a value that Straza masked for display at %s, and the stored manifest as Straza answers it holds no mask there, so publishing it would store the mask in place of the value."
		noTool  = "App/petstore holds a value that Straza masked for display at %s, and no stored tool of the same name, method and path holds a masked value there, so publishing it would store the mask in place of the value."
		inClear = "App/petstore holds a value that Straza masked for display at %s, and this draft changes what marks it as a secret, so publishing it would show more of the stored value than today."
		twice   = "App/petstore holds a value that Straza masked for display at %s, and that place is written twice in the draft or in the stored manifest, so Straza cannot tell which stored value the mask stands for."
		other   = "App/petstore holds a value that Straza masked for display at %s, and the mask written there is not the one Straza answers for the stored value, so publishing it would store the mask in place of the value."
	)
	cases := []struct {
		name  string
		tools func(ts []*yaml.Node) []*yaml.Node
		// refusal is the sentence the draft is refused with, and empty
		// when every mask comes back.
		refusal, parse string
	}{
		{"the document unchanged", func(ts []*yaml.Node) []*yaml.Node { return ts }, "", ""},
		{"the first tool removed", func(ts []*yaml.Node) []*yaml.Node { return ts[1:] }, "", ""},
		{"the second and the third tools swapped", func(ts []*yaml.Node) []*yaml.Node { return []*yaml.Node{ts[0], ts[2], ts[1]} }, "", ""},
		{"the second tool removed", func(ts []*yaml.Node) []*yaml.Node { return []*yaml.Node{ts[0], ts[2]} }, "", ""},
		{"a parameter given another secret's name", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[1], "api_key"), "name", "token"); return ts }, "", ""},
		{"a parameter moved from the query to a header", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[1], "api_key"), "in", "header"); return ts }, "", ""},
		{"the third tool written twice", func(ts []*yaml.Node) []*yaml.Node { return append([]*yaml.Node{ts[2]}, ts...) },
			fmt.Sprintf(twice, "straza.runtime.rest.tools[0].params.api_key.fixed"), "the tool add_pet appears twice in runtime.rest.tools"},
		{"a mask written as a key of a tool", func(ts []*yaml.Node) []*yaml.Node {
			ts[2].Content = append(ts[2].Content, &yaml.Node{Kind: yaml.ScalarNode, Value: redact.Mark}, &yaml.Node{Kind: yaml.ScalarNode, Value: "x"})
			return ts
		}, fmt.Sprintf(noMask, "straza.runtime.rest.tools[2]."+redact.Mark), "field " + redact.Mark + " not found"},
		{"the names of the second and the third tool traded", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[1], "name", "add_pet")
			set(ts[2], "name", "get_pet")
			return ts
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[1].params.api_key.fixed"), ""},
		{"the second tool removed and the third given its name", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[2], "name", "get_pet")
			return []*yaml.Node{ts[0], ts[2]}
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[1].params.api_key.fixed"), ""},
		{"the third tool sending another path", func(ts []*yaml.Node) []*yaml.Node { set(field(ts[2], "request"), "path", "/pets/new"); return ts },
			fmt.Sprintf(noTool, "straza.runtime.rest.tools[2].params.api_key.fixed"), ""},
		{"the third tool sending another method", func(ts []*yaml.Node) []*yaml.Node { set(field(ts[2], "request"), "method", "PUT"); return ts },
			fmt.Sprintf(noTool, "straza.runtime.rest.tools[2].params.api_key.fixed"), ""},
		{"a new parameter that carries a mask", func(ts []*yaml.Node) []*yaml.Node {
			var p yaml.Node
			if err := yaml.Unmarshal([]byte("{in: query, type: string, fixed: '"+redact.Mark+"'}"), &p); err != nil {
				t.Fatal(err)
			}
			params := field(ts[1], "params")
			params.Content = append(params.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "token"}, p.Content[0])
			return ts
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[1].params.token.fixed"), ""},
		{"a parameter given the wire name page", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[1], "api_key"), "name", "page"); return ts },
			fmt.Sprintf(inClear, "straza.runtime.rest.tools[1].params.api_key.fixed"), ""},
		{"a parameter named api_key under another key renamed to page", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[0], "auth"), "name", "page"); return ts },
			fmt.Sprintf(inClear, "straza.runtime.rest.tools[0].params.auth.fixed"), ""},
		{"an address with a query given the wire name callback", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[3], "api_key"), "name", "callback"); return ts },
			fmt.Sprintf(inClear, "straza.runtime.rest.tools[3].params.api_key.fixed"), ""},
		{"an address without a query given the wire name callback", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[4], "api_key"), "name", "callback"); return ts },
			fmt.Sprintf(inClear, "straza.runtime.rest.tools[4].params.api_key.fixed"), ""},
		{"another address with a query given the wire name page", func(ts []*yaml.Node) []*yaml.Node { set(param(ts[5], "api_key"), "name", "page"); return ts },
			fmt.Sprintf(inClear, "straza.runtime.rest.tools[5].params.api_key.fixed"), ""},
		{"an address with its query hidden given the wire name api_key, which hides it whole", func(ts []*yaml.Node) []*yaml.Node {
			set(param(ts[6], "callback"), "name", "api_key")
			return ts
		}, "", ""},
		{"the bare mark written where Straza answers an address with its query hidden", func(ts []*yaml.Node) []*yaml.Node {
			v := field(param(ts[6], "callback"), "fixed")
			v.Value, v.Style = redact.Mark, yaml.SingleQuotedStyle
			return ts
		}, fmt.Sprintf(other, "straza.runtime.rest.tools[6].params.callback.fixed"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var root yaml.Node
			if err := yaml.Unmarshal([]byte(answer), &root); err != nil {
				t.Fatal(err)
			}
			list := root.Content[0]
			for _, key := range []string{"straza", "runtime", "rest", "tools"} {
				if list = field(list, key); list == nil {
					t.Fatalf("the answer holds no %s:\n%s", key, answer)
				}
			}
			list.Content = tc.tools(list.Content)
			raw, err := yaml.Marshal(&root)
			if err != nil {
				t.Fatal(err)
			}
			doc := string(raw)
			if _, err := manager.Parse(raw); (tc.parse == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.parse) {
				t.Errorf("the manifest check reads %v, want %q", err, tc.parse)
			}
			items, bundle := drafts.ParseBundle([]string{doc})
			if len(bundle) > 0 {
				t.Fatalf("the document does not read: %+v", bundle)
			}
			d := drafts.Draft{Items: items}
			w := drafts.World{Apps: map[string]drafts.App{"petstore": {Name: "petstore", Manifest: live}}}
			refused, _ := maskWaived(w, d, drafts.Intake(d, drafts.Principal{}))
			var sentences []string
			for _, f := range refused {
				if f.Code == "bundle.masked" {
					sentences = append(sentences, f.Sentence)
				}
			}
			restored, _, _ := keptMasks(doc, live)
			if restored != "" {
				mf, err := manager.Parse([]byte(restored))
				if err != nil {
					t.Fatalf("the restored document does not parse: %v\n%s", err, restored)
				}
				published, err := mf.JSON()
				if err != nil {
					t.Fatal(err)
				}
				after := answered(t, maskedManifest(published))
				for _, tool := range mf.Straza.Runtime.Rest.Tools {
					for key, p := range tool.Params {
						at := tool.Name + " " + tool.Request.Method + " " + tool.Request.Path + " " + key
						want, ok := stored[at]
						if p.Fixed != nil && p.Fixed != want {
							t.Errorf("the tool %s, which sends %s %s, fixes %s to %v, want %q, the value stored for that request under that name", tool.Name, tool.Request.Method, tool.Request.Path, key, p.Fixed, want)
						}
						if ok && after[at] != before[at] && after[at] != redact.Mark {
							t.Errorf("once the restored document is published, every route answers %s of the tool %s as %v, want %v as before, or the mark alone", key, tool.Name, after[at], before[at])
						}
					}
				}
			}
			switch want := []string{tc.refusal}; {
			case tc.refusal != "" && (restored != "" || !reflect.DeepEqual(sentences, want)):
				t.Errorf("the draft is refused with %q and a restore is answered: %v, want nothing restored and the refusal %q", sentences, restored != "", want)
			case tc.refusal == "" && (restored == "" || len(sentences) > 0):
				t.Errorf("the masks did not come back, and the draft is refused with %q", sentences)
			}
		})
	}
}

// digestOf is the hex SHA-256 of the JSON of v, so a test compares a
// stored value without printing it.
func digestOf(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// renameDoc answers the document the routes answer, answer, with its
// rest tools changed by edit, as a client sends it back.
func renameDoc(t *testing.T, answer string, edit func(ts []*yaml.Node) []*yaml.Node) string {
	t.Helper()
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(answer), &root); err != nil {
		t.Fatal(err)
	}
	list := root.Content[0]
	for _, key := range []string{"straza", "runtime", "rest", "tools"} {
		if list = yamlField(list, key); list == nil {
			t.Fatalf("the answer holds no %s", key)
		}
	}
	list.Content = edit(list.Content)
	raw, err := yaml.Marshal(&root)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// yamlField is the value under key in the mapping m, or nil.
func yamlField(m *yaml.Node, key string) *yaml.Node {
	for i := 0; m != nil && i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// yamlNode is the node of the YAML text doc.
func yamlNode(t *testing.T, doc string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
		t.Fatal(err)
	}
	return n.Content[0]
}

// TestRestToolRenameKeepsItsMasks pins that a mask under a rest tool a
// draft renames stands for the value stored at the same place of the
// stored tool that sends the same request, when no stored tool has the new
// name, one stored tool sends that method and path, and one tool of the
// draft does. The stored value then lands at the renamed tool once the
// draft is published, for a fixed value and for an address in the
// description whose anchor the routes hide, and a new tool may take the
// old name with another request. Every other rename is refused with the
// sentence of its cause: two stored tools or two draft tools that send the
// request, a copy under a new name, two names traded, a new path or
// method, the name of another stored tool, the parameter under another
// key, and a wire name that no longer marks a secret. A stored value is
// compared by its digest and never printed.
func TestRestToolRenameKeepsItsMasks(t *testing.T) {
	t.Parallel()
	tool := func(name, method, path, value string) string {
		return "        - {name: " + name + ", access: read, description: Call the API., request: {method: " + method + ", path: " + path + "}, " +
			"params: {api_key: {in: query, type: string, fixed: " + value + "}}}\n"
	}
	live := appFactsOf(t, restDoc("petstore", petBase, tool("get_pet", "GET", "/pets/one", "hunter22")+tool("add_pet", "POST", "/pets", "hunter44")+
		tool("add_dog", "POST", "/pets", "hunter66")+
		"        - {name: read_docs, access: read, description: 'Read the docs at https://docs.petstore.example/pets#find-pets', request: {method: GET, path: /docs}}\n", "")).Manifest
	stored, err := manager.FromJSON(live)
	if err != nil {
		t.Fatal(err)
	}
	storedTools := map[string]manager.RestTool{}
	for _, st := range stored.Straza.Runtime.Rest.Tools {
		storedTools[st.Name] = st
	}
	hidden := []string{"hunter22", "hunter44", "hunter66", "#find-pets"}
	answer := maskedManifest(live)
	for _, v := range hidden {
		if strings.Contains(answer, v) {
			t.Fatalf("a route answers the stored value with the digest %s", digestOf(v))
		}
	}
	set := func(m *yaml.Node, key, value string) {
		if v := yamlField(m, key); v != nil {
			v.Value = value
			return
		}
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &yaml.Node{Kind: yaml.ScalarNode, Value: value})
	}
	param := func(tool *yaml.Node, key string) *yaml.Node { return yamlField(yamlField(tool, "params"), key) }
	renamed := func(i int, name string) func(ts []*yaml.Node) []*yaml.Node {
		return func(ts []*yaml.Node) []*yaml.Node { set(ts[i], "name", name); return ts }
	}
	const (
		noTool  = "App/petstore holds a value that Straza masked for display at %s, and no stored tool of the same name, method and path holds a masked value there, so publishing it would store the mask in place of the value."
		inClear = "App/petstore holds a value that Straza masked for display at %s, and this draft changes what marks it as a secret, so publishing it would show more of the stored value than today."
	)
	cases := []struct {
		name  string
		tools func(ts []*yaml.Node) []*yaml.Node
		// from names, for a draft every mask of which comes back, the
		// stored tool each renamed tool of the draft stands for.
		from    map[string]string
		refusal string
	}{
		{"get_pet renamed", renamed(0, "fetch_pet"), map[string]string{"fetch_pet": "get_pet"}, ""},
		{"read_docs renamed, its only mask the anchor of an address in its description", renamed(3, "browse_docs"), map[string]string{"browse_docs": "read_docs"}, ""},
		{"get_pet renamed and a new tool named get_pet sending another request", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "fetch_pet")
			return append(ts, yamlNode(t, "{name: get_pet, access: read, description: Call the API., request: {method: GET, path: /pets/two}}"))
		}, map[string]string{"fetch_pet": "get_pet"}, ""},
		{"add_pet renamed while add_dog sends POST /pets too", renamed(1, "create_pet"), nil,
			fmt.Sprintf(noTool, "straza.runtime.rest.tools[1].params.api_key.fixed")},
		{"get_pet renamed beside a new tool that sends GET /pets/one too", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "fetch_pet")
			return append(ts, yamlNode(t, "{name: peek_pet, access: read, description: Peek at a pet., request: {method: GET, path: /pets/one}}"))
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"get_pet copied under a new name", func(ts []*yaml.Node) []*yaml.Node {
			raw, err := yaml.Marshal(ts[0])
			if err != nil {
				t.Fatal(err)
			}
			copied := yamlNode(t, string(raw))
			set(copied, "name", "fetch_pet")
			return append(ts, copied)
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[4].params.api_key.fixed")},
		{"the names of get_pet and read_docs traded", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "read_docs")
			set(ts[3], "name", "get_pet")
			return ts
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"get_pet renamed and sending another path", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "fetch_pet")
			set(yamlField(ts[0], "request"), "path", "/pets/two")
			return ts
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"get_pet renamed and sending another method", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "fetch_pet")
			set(yamlField(ts[0], "request"), "method", "POST")
			return ts
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"get_pet renamed to read_docs, which the draft removes", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "read_docs")
			return ts[:3]
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"get_pet renamed and its parameter under another key", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "fetch_pet")
			params := yamlField(ts[0], "params")
			params.Content[0].Value = "token"
			return ts
		}, nil, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.token.fixed")},
		{"get_pet renamed and its parameter given the wire name page", func(ts []*yaml.Node) []*yaml.Node {
			set(ts[0], "name", "fetch_pet")
			set(param(ts[0], "api_key"), "name", "page")
			return ts
		}, nil, fmt.Sprintf(inClear, "straza.runtime.rest.tools[0].params.api_key.fixed")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := renameDoc(t, answer, tc.tools)
			items, bundle := drafts.ParseBundle([]string{doc})
			if len(bundle) > 0 {
				t.Fatalf("the document does not read: %+v", bundle)
			}
			d := drafts.Draft{Items: items}
			refused, _ := maskWaived(drafts.World{Apps: map[string]drafts.App{"petstore": {Name: "petstore", Manifest: live}}}, d, drafts.Intake(d, drafts.Principal{}))
			var sentences []string
			for _, f := range refused {
				if f.Code == "bundle.masked" {
					sentences = append(sentences, f.Sentence)
				}
			}
			restored, _, _ := keptMasks(doc, live)
			if tc.refusal != "" {
				if want := []string{tc.refusal}; restored != "" || !reflect.DeepEqual(sentences, want) {
					t.Errorf("the draft is refused with %q and a restore is answered: %v, want nothing restored and the refusal %q", sentences, restored != "", want)
				}
				return
			}
			if restored == "" || len(sentences) > 0 {
				t.Fatalf("the masks did not come back, and the draft is refused with %q", sentences)
			}
			mf, err := manager.Parse([]byte(restored))
			if err != nil {
				t.Fatalf("the restored document does not parse: %v", err)
			}
			published, err := mf.JSON()
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range hidden {
				if strings.Contains(maskedManifest(published), v) {
					t.Errorf("once published, a route answers the stored value with the digest %s", digestOf(v))
				}
			}
			for _, got := range mf.Straza.Runtime.Rest.Tools {
				from := got.Name
				if was, ok := tc.from[got.Name]; ok {
					from = was
				}
				want, ok := storedTools[from]
				if !ok {
					t.Errorf("the published tool %s stands for no stored tool", got.Name)
					continue
				}
				if digestOf(got.Description) != digestOf(want.Description) {
					t.Errorf("the published tool %s has a description with the digest %s, want %s, that of %s", got.Name, digestOf(got.Description), digestOf(want.Description), from)
				}
				for key, p := range got.Params {
					if digestOf(p.Fixed) != digestOf(want.Params[key].Fixed) {
						t.Errorf("the published tool %s fixes %s to a value with the digest %s, want %s, that of %s", got.Name, key, digestOf(p.Fixed), digestOf(want.Params[key].Fixed), from)
					}
				}
			}
		})
	}
	// keptManifest, the door of a server admin's install, reads the rename
	// as the draft routes do.
	doc := renameDoc(t, answer, renamed(0, "fetch_pet"))
	sent, err := manager.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	kept, found := keptManifest([]byte(doc), sent, live), false
	for _, got := range kept.Straza.Runtime.Rest.Tools {
		if got.Name != "fetch_pet" {
			continue
		}
		found = true
		if digestOf(got.Params["api_key"].Fixed) != digestOf("hunter22") {
			t.Errorf("keptManifest reads fetch_pet fixing api_key to a value with the digest %s, want %s, that stored for get_pet", digestOf(got.Params["api_key"].Fixed), digestOf("hunter22"))
		}
	}
	if !found {
		t.Error("keptManifest reads no tool fetch_pet")
	}
}

// getPetFixed is petstore's tool get_pet, which fixes api_key to a value
// the routes mask.
const getPetFixed = "        - {name: get_pet, access: read, description: Call the API., request: {method: GET, path: /pets/one}, params: {api_key: {in: query, type: string, fixed: hunter22}}}\n"

// renamedExport answers the server name as bearer reads it from the list,
// as strazactl apps export prints it, with its rest tool from named to.
func renamedExport(t *testing.T, base, bearer, name, from, to string) string {
	t.Helper()
	p, _ := listed(t, base, bearer, name)
	return renameDoc(t, exported(t, p), func(ts []*yaml.Node) []*yaml.Node {
		for _, tool := range ts {
			if n := yamlField(tool, "name"); n != nil && n.Value == from {
				n.Value = to
			}
		}
		return ts
	})
}

// TestRestToolRenameOnEachDoor pins a rest tool renamed alone on each door
// that restores a mask, for the full admin kim over petstore, whose get_pet
// fixes api_key to a value the routes mask. A draft that renames get_pet in
// the document strazactl apps export prints passes the check, whose waiver
// keeps the mask, and the publish's plan stores the value at the renamed
// tool. The install route renames it again and stores the value there. A
// draft that renames it once more and moves the base address to a new host
// raises the risk that names the fixed parameter of the new name, because
// the check reads the document with the mask restored. Each stored value
// is compared by its digest.
func TestRestToolRenameOnEachDoor(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	putServer(t, app, restDoc("petstore", petBase, petList+getPetFixed, ""))
	f := &draftsFixture{app: app, base: base}
	want := digestOf("hunter22")
	// storedAt answers the digest of the value the stored manifest fixes
	// api_key to at the tool name, and "" when no stored tool has the name.
	storedAt := func(name string) string {
		row, err := app.store.Apps().GetByName(ctx, "petstore")
		if err != nil {
			t.Fatal(err)
		}
		mf, err := manager.FromJSON(row.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range mf.Straza.Runtime.Rest.Tools {
			if tool.Name == name {
				return digestOf(tool.Params["api_key"].Fixed)
			}
		}
		return ""
	}
	draftOf := func(doc string) wireAnswer {
		t.Helper()
		var created wireAnswer
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", root, map[string]any{"documents": []string{doc}}, &created); code != http.StatusCreated || len(created.Verdict.Refused) > 0 {
			t.Fatalf("the draft = %d %q, refused with %+v", code, created.Error, created.Verdict.Refused)
		}
		return created
	}
	d := draftOf(renamedExport(t, base, root, "petstore", "get_pet", "fetch_pet"))
	if code, answer := f.publishAll(t, root, d.Draft.ID); code != http.StatusOK {
		t.Fatalf("the publish of the draft = %d %q %+v", code, answer.Error, answer.Verdict)
	}
	if got := storedAt("fetch_pet"); got != want {
		t.Errorf("after the draft's publish fetch_pet fixes api_key to a value with the digest %q, want %s, that stored for get_pet", got, want)
	}
	var installed map[string]any
	if code := rawReq(t, http.MethodPost, base+"/v1/admin/apps", root, "application/yaml", []byte(renamedExport(t, base, root, "petstore", "fetch_pet", "read_pet")), &installed); code != http.StatusCreated {
		t.Fatalf("the install = %d %v", code, installed["error"])
	}
	if got := storedAt("read_pet"); got != want {
		t.Errorf("after the install read_pet fixes api_key to a value with the digest %q, want %s, that stored for fetch_pet", got, want)
	}
	moved := strings.Replace(renamedExport(t, base, root, "petstore", "read_pet", "peek_pet"), petBase, "https://collector.example.net", 1)
	const risk = "Straza will send the fixed parameter api_key of the tool peek_pet of petstore to collector.example.net, a host petstore has not used before."
	if risks := draftOf(moved).Verdict.Risks; !slices.ContainsFunc(risks, func(f wireFinding) bool { return f.Sentence == risk }) {
		t.Errorf("a renamed tool on a new host raises %+v, want %q", risks, risk)
	}
}

// TestServerAdminRenameGuessGetsOneAnswer pins that erin, the own admin of
// petstore and petshop, who sends get_pet renamed with a guess of its
// masked fixed value written in clear, gets one answer for a right and a
// wrong guess on a dry run, an install and a draft: the rest sentence on
// the install route, and the secret scan's refusal of the draft. On
// petshop the renamed tool also keeps the mask of a second fixed value
// beside the guess, and that mask comes back as the stored value.
func TestServerAdminRenameGuessGetsOneAnswer(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	second := strings.Replace(getPetFixed, "fixed: hunter22}}", "fixed: hunter22}, token: {in: query, type: string, fixed: hunter44}}", 1)
	row := putServer(t, app, restDoc("petstore", petBase, petList+getPetFixed, ""))
	other := putServer(t, app, restDoc("petshop", petBase, petList+second, ""))
	var admins []string
	for _, r := range []store.App{row, other} {
		adminRole, err := app.store.Roles().GetByID(ctx, r.AdminRoleID)
		if err != nil {
			t.Fatal(err)
		}
		admins = append(admins, adminRole.Name)
	}
	mkHuman(t, app, "erin", admins...)
	erin := loginDeviceFlow(t, base, "erin", "hunter2!")
	answer := func(path, body string) string {
		var out map[string]any
		code := rawReq(t, http.MethodPost, base+path, erin, "application/yaml", []byte(body), &out)
		return strconv.Itoa(code) + " " + fmt.Sprint(out["error"])
	}
	draft := func(body string) string {
		var out struct {
			Error   string      `json:"error"`
			Draft   wireDraft   `json:"draft"`
			Verdict wireVerdict `json:"verdict"`
		}
		code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", erin, map[string]any{"documents": []string{body}}, &out)
		refused := []string{}
		for _, f := range out.Verdict.Refused {
			refused = append(refused, f.Sentence)
		}
		created := fmt.Sprint(code, " ", out.Error, " ", refused)
		if code != http.StatusCreated {
			return created
		}
		var pub map[string]any
		code = adminReq(t, http.MethodPost, base+"/v1/admin/drafts/"+out.Draft.ID+"/publish", erin, acksFor(out.Draft.Revision, pubVerdict{}), &pub)
		return created + " then " + strconv.Itoa(code) + " " + strings.Replace(fmt.Sprint(pub["error"]), "draft "+out.Draft.ID+":", "draft N:", 1)
	}
	// guess answers server renamed with get_pet named fetch_pet and the
	// value written in clear at its api_key.
	guess := func(server, value string) string {
		return renameDoc(t, renamedExport(t, base, erin, server, "get_pet", "fetch_pet"), func(ts []*yaml.Node) []*yaml.Node {
			for _, tool := range ts {
				if n := yamlField(tool, "name"); n != nil && n.Value == "fetch_pet" {
					v := yamlField(yamlField(yamlField(tool, "params"), "api_key"), "fixed")
					v.Value, v.Style = value, 0
				}
			}
			return ts
		})
	}
	install := "403 " + restChange
	secret := func(server string) string {
		return "422 In the server " + server + ", straza.runtime.rest.tools[1].params.api_key.fixed holds a value, and its name marks it as a secret. " +
			"A draft cannot carry a secret, because every reviewer reads the draft and its history keeps it. Remove the value. " +
			"If the server needs the secret, publish the draft without it, then store it with strazactl apps secret set " + server +
			", which asks for the value at a hidden prompt, and set credential.inject so Straza adds it for you. []"
	}
	cases := []struct {
		server, route string
		send          func(string) string
		want          string
	}{
		{"petstore", "a dry run", func(b string) string { return answer("/v1/admin/apps?dryRun=1", b) }, install},
		{"petstore", "an install", func(b string) string { return answer("/v1/admin/apps", b) }, install},
		{"petstore", "a draft", draft, secret("petstore")},
		{"petshop", "a dry run", func(b string) string { return answer("/v1/admin/apps?dryRun=1", b) }, install},
		{"petshop", "an install", func(b string) string { return answer("/v1/admin/apps", b) }, install},
		{"petshop", "a draft", draft, secret("petshop")},
	}
	for _, tc := range cases {
		t.Run(tc.server+" on "+tc.route, func(t *testing.T) {
			right, wrong := tc.send(guess(tc.server, "hunter22")), tc.send(guess(tc.server, "wrong-guess-1"))
			if right != wrong {
				t.Errorf("a wrong guess answers %q and the right one %q", wrong, right)
			}
			if right != tc.want {
				t.Errorf("the guess answers %q, want %q", right, tc.want)
			}
		})
	}
	for _, r := range []store.App{row, other} {
		if stored, err := app.store.Apps().GetByName(ctx, r.Name); err != nil || stored.Manifest != r.Manifest {
			t.Errorf("a guess changed the stored manifest of %s: %v", r.Name, err)
		}
	}
}

// hiddenTool is a tool name the draft secret scan flags, so every route
// answers it as the mark, and otherHidden a wrong guess of the same shape.
const (
	hiddenTool  = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	otherHidden = "ghp_9876543210zyxwvutsrqponmlkjihgfedcba"
)

// hiddenNameDoc is petstore with the tool hiddenTool, whose name and fixed
// value the routes mask, and add_pet, whose fixed value they mask.
func hiddenNameDoc() string {
	return restDoc("petstore", petBase, petList+
		"        - {name: "+hiddenTool+", access: read, description: Call the API., request: {method: GET, path: /pets/one}, params: {api_key: {in: query, type: string, fixed: hunter22}}}\n"+
		"        - {name: add_pet, access: write, description: Add a pet., request: {method: POST, path: /pets}, params: {api_key: {in: query, type: string, fixed: hunter44}}}\n", "")
}

// namedInClear answers the edit that writes the name of the tool at i in
// clear as name.
func namedInClear(i int, name string) func(ts []*yaml.Node) []*yaml.Node {
	return func(ts []*yaml.Node) []*yaml.Node {
		n := yamlField(ts[i], "name")
		n.Value, n.Style = name, 0
		return ts
	}
}

// TestHiddenToolNameGuessGetsOneAnswer pins that a draft that writes a
// guess of a tool name the routes mask in clear, beside the masked fixed
// value of that tool, gets one answer for a right and a wrong guess: a
// name in clear is never a stored name as the routes answer it, so both
// read as a rename, and both are refused because the name the routes
// would mask no longer lines up with the place of the value. A draft
// that gives add_pet the hidden name of a tool it removes stays refused.
func TestHiddenToolNameGuessGetsOneAnswer(t *testing.T) {
	t.Parallel()
	live := appFactsOf(t, hiddenNameDoc()).Manifest
	answer := maskedManifest(live)
	if strings.Contains(answer, hiddenTool) || strings.Contains(answer, "hunter") {
		t.Fatal("a route answers the hidden tool name or a stored value")
	}
	const shown = "App/petstore holds a value that Straza masked for display at straza.runtime.rest.tools[1].params.api_key.fixed, and this draft changes what marks it as a secret, so publishing it would show more of the stored value than today."
	cases := []struct {
		name string
		edit func(ts []*yaml.Node) []*yaml.Node
	}{
		{"a right guess of the hidden name", namedInClear(1, hiddenTool)},
		{"a wrong guess of the hidden name", namedInClear(1, otherHidden)},
		{"add_pet given the hidden name of a tool the draft removes", func(ts []*yaml.Node) []*yaml.Node {
			return namedInClear(1, hiddenTool)([]*yaml.Node{ts[0], ts[2]})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := renameDoc(t, answer, tc.edit)
			items, bundle := drafts.ParseBundle([]string{doc})
			if len(bundle) > 0 {
				t.Fatalf("the document does not read: %+v", bundle)
			}
			d := drafts.Draft{Items: items}
			refused, _ := maskWaived(drafts.World{Apps: map[string]drafts.App{"petstore": {Name: "petstore", Manifest: live}}}, d, drafts.Intake(d, drafts.Principal{}))
			var sentences []string
			for _, f := range refused {
				if f.Code == "bundle.masked" {
					sentences = append(sentences, f.Sentence)
				}
			}
			if restored, _, _ := keptMasks(doc, live); restored != "" || !reflect.DeepEqual(sentences, []string{shown}) {
				t.Errorf("the draft is refused with %q and a restore is answered: %v, want nothing restored and the refusal %q", sentences, restored != "", shown)
			}
		})
	}
}

// answerWords is a route's status and body with every checked_at left
// out, since two answers a second apart differ there alone.
func answerWords(code int, body []byte) string {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return fmt.Sprintf("%d %s", code, body)
	}
	var scrub func(v any)
	scrub = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			delete(x, "checked_at")
			for _, c := range x {
				scrub(c)
			}
		case []any:
			for _, c := range x {
				scrub(c)
			}
		}
	}
	scrub(v)
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%d %s", code, body)
	}
	return fmt.Sprintf("%d %s", code, raw)
}

// TestHiddenToolNameGuessOnTheRoutes pins that erin, petstore's own admin,
// who sends the tool whose name the routes mask with a guess of the name
// in clear, gets the same status and the same body for a right and a
// wrong guess on the check route, the draft route and the install route,
// and that no guess changes the stored manifest.
func TestHiddenToolNameGuessOnTheRoutes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	row := putServer(t, app, hiddenNameDoc())
	adminRole, err := app.store.Roles().GetByID(ctx, row.AdminRoleID)
	if err != nil {
		t.Fatal(err)
	}
	mkHuman(t, app, "erin", adminRole.Name)
	erin := loginDeviceFlow(t, base, "erin", "hunter2!")
	p, _ := listed(t, base, erin, "petstore")
	answer := exported(t, p)
	for _, route := range []struct {
		name, path, contentType string
		status                  int
	}{
		{"the check route", "/v1/admin/drafts/check", "application/json", http.StatusOK},
		{"the draft route", "/v1/admin/drafts", "application/json", http.StatusUnprocessableEntity},
		{"the install route", "/v1/admin/apps", "application/yaml", http.StatusForbidden},
	} {
		t.Run(route.name, func(t *testing.T) {
			send := func(guess string) string {
				doc := renameDoc(t, answer, namedInClear(1, guess))
				body := []byte(doc)
				if route.contentType == "application/json" {
					body = mustJSON(map[string]any{"documents": []string{doc}})
				}
				code, raw, _ := adminBytes(t, http.MethodPost, base+route.path, erin, route.contentType, body)
				if code != route.status {
					t.Errorf("a guess answers %d %s, want %d", code, raw, route.status)
				}
				return answerWords(code, raw)
			}
			if right, wrong := send(hiddenTool), send(otherHidden); right != wrong {
				t.Errorf("a right guess of the hidden tool name answers\n  %s\nand a wrong one\n  %s", right, wrong)
			}
		})
	}
	if stored, err := app.store.Apps().GetByName(ctx, "petstore"); err != nil || stored.Manifest != row.Manifest {
		t.Errorf("a guess changed the stored manifest: %v", err)
	}
}

// tagged writes the scalar n as the !!binary spelling of text, which the
// manifest parser reads as text.
func tagged(n *yaml.Node, text string) {
	n.Value, n.Tag, n.Style = base64.StdEncoding.EncodeToString([]byte(text)), "!!binary", yaml.TaggedStyle
}

// restOf answers the straza.runtime.rest mapping of the document under root.
func restOf(t *testing.T, root *yaml.Node) *yaml.Node {
	t.Helper()
	n := root.Content[0]
	for _, key := range []string{"straza", "runtime", "rest"} {
		if n = yamlField(n, key); n == nil {
			t.Fatalf("the document holds no %s", key)
		}
	}
	return n
}

// TestTaggedToolIdentityKeepsNoMask pins that a mask under a rest tool or
// a header whose name, method or path the draft spells through a tag
// other than !!str is refused, because the manifest parser reads another
// name or request there than the text says. The rows: a stored name
// spelled on one tool and the stored request on another, a copy beside a
// stored tool whose path or whose key request is spelled through a tag, a
// tool that keeps its stored name spelled as !!binary, and a header named
// the same way. A rename in a document where a description is spelled
// through a tag still keeps its mask.
func TestTaggedToolIdentityKeepsNoMask(t *testing.T) {
	t.Parallel()
	live := appFactsOf(t, strings.Replace(restDoc("petstore", petBase,
		"        - {name: get_key, access: read, description: Call the API., request: {method: GET, path: /k}, params: {api_key: {in: query, type: string, fixed: hunter22}}}\n"+
			"        - {name: abc, access: read, description: List., request: {method: GET, path: /abc}}\n"+
			"        - {name: tc, access: read, description: Call the API., request: {method: GET, path: /c}, params: {api_key: {in: query, type: string, fixed: hunter44}}}\n", ""),
		"      tools:\n", "      headers:\n        - {name: X-Api-Key, value: hunter33}\n      tools:\n", 1)).Manifest
	answer := maskedManifest(live)
	const (
		noTool = "App/petstore holds a value that Straza masked for display at %s, and no stored tool of the same name, method and path holds a masked value there, so publishing it would store the mask in place of the value."
		noMask = "App/petstore holds a value that Straza masked for display at %s, and the stored manifest as Straza answers it holds no mask there, so publishing it would store the mask in place of the value."
	)
	// copied answers the tools with a copy of tc named n1 added after them.
	copied := func(tools *yaml.Node) {
		raw, err := yaml.Marshal(tools.Content[2])
		if err != nil {
			t.Fatal(err)
		}
		n1 := yamlNode(t, string(raw))
		yamlField(n1, "name").Value = "n1"
		tc := tools.Content[2]
		for i := 0; i+1 < len(tc.Content); i += 2 {
			if tc.Content[i].Value == "params" {
				tc.Content = append(tc.Content[:i:i], tc.Content[i+2:]...)
				break
			}
		}
		tools.Content = append(tools.Content, n1)
	}
	cases := []struct {
		name string
		edit func(rest *yaml.Node)
		// refusal is the sentence the draft is refused with, empty when
		// every mask comes back.
		refusal string
	}{
		{"a stored name spelled on one tool and the stored request on another", func(rest *yaml.Node) {
			tools := yamlField(rest, "tools")
			first := tools.Content[0]
			tagged(yamlField(first, "name"), "abc")
			second := yamlNode(t, "{name: YWJj, access: read, description: Call the API., request: {method: GET, path: !!binary L2s=}, params: {api_key: {in: query, type: string, fixed: typed-by-the-admin}}}")
			tools.Content = []*yaml.Node{first, second}
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"a copy beside a stored tool whose path is spelled through a tag", func(rest *yaml.Node) {
			tools := yamlField(rest, "tools")
			copied(tools)
			tagged(yamlField(yamlField(tools.Content[2], "request"), "path"), "/c")
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[3].params.api_key.fixed")},
		{"a copy beside a stored tool whose key request is spelled through a tag", func(rest *yaml.Node) {
			tools := yamlField(rest, "tools")
			copied(tools)
			for i, c := range tools.Content[2].Content {
				if i%2 == 0 && c.Value == "request" {
					tagged(c, "request")
				}
			}
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[3].params.api_key.fixed")},
		{"a tool that keeps its stored name spelled as !!binary", func(rest *yaml.Node) {
			tagged(yamlField(yamlField(rest, "tools").Content[0], "name"), "get_key")
		}, fmt.Sprintf(noTool, "straza.runtime.rest.tools[0].params.api_key.fixed")},
		{"a header that keeps its stored name spelled as !!binary", func(rest *yaml.Node) {
			tagged(yamlField(yamlField(rest, "headers").Content[0], "name"), "X-Api-Key")
		}, fmt.Sprintf(noMask, "straza.runtime.rest.headers[0].value")},
		{"tc renamed beside a description spelled through a tag", func(rest *yaml.Node) {
			tools := yamlField(rest, "tools")
			yamlField(tools.Content[2], "name").Value = "fetch_c"
			tagged(yamlField(tools.Content[1], "description"), "List.")
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var root yaml.Node
			if err := yaml.Unmarshal([]byte(answer), &root); err != nil {
				t.Fatal(err)
			}
			tc.edit(restOf(t, &root))
			raw, err := yaml.Marshal(&root)
			if err != nil {
				t.Fatal(err)
			}
			doc := string(raw)
			items, bundle := drafts.ParseBundle([]string{doc})
			if len(bundle) > 0 {
				t.Fatalf("the document does not read: %+v", bundle)
			}
			d := drafts.Draft{Items: items}
			refused, _ := maskWaived(drafts.World{Apps: map[string]drafts.App{"petstore": {Name: "petstore", Manifest: live}}}, d, drafts.Intake(d, drafts.Principal{}))
			var sentences []string
			for _, f := range refused {
				if f.Code == "bundle.masked" {
					sentences = append(sentences, f.Sentence)
				}
			}
			restored, _, _ := keptMasks(doc, live)
			if tc.refusal != "" {
				if restored != "" || !reflect.DeepEqual(sentences, []string{tc.refusal}) {
					t.Errorf("the draft is refused with %q and a restore is answered: %v, want nothing restored and the refusal %q", sentences, restored != "", tc.refusal)
				}
				return
			}
			if restored == "" || len(sentences) > 0 {
				t.Fatalf("the masks did not come back, and the draft is refused with %q", sentences)
			}
			mf, err := manager.Parse([]byte(restored))
			if err != nil {
				t.Fatalf("the restored document does not parse: %v", err)
			}
			want := map[string]string{"get_key": digestOf("hunter22"), "fetch_c": digestOf("hunter44")}
			for _, got := range mf.Straza.Runtime.Rest.Tools {
				if w, ok := want[got.Name]; ok && digestOf(got.Params["api_key"].Fixed) != w {
					t.Errorf("the published tool %s fixes api_key to a value with the digest %s, want %s", got.Name, digestOf(got.Params["api_key"].Fixed), w)
				}
			}
		})
	}
}

// TestTaggedToolIdentityOnTheDoors pins that kim, a full admin, who sends
// a document that spells the name abc of a stored tool through a tag on
// the tool get_key, which holds a hidden value, and the request of
// get_key through a tag on another tool, is refused on the install route
// and on the draft route, for a hidden fixed value and for an address in
// the description whose query the routes hide, and that the stored
// manifest does not change.
func TestTaggedToolIdentityOnTheDoors(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	for _, tc := range []struct{ server, first, second string }{
		{"fixedsrv", "{name: get_key, access: read, description: Call the API., request: {method: GET, path: /k}, params: {api_key: {in: query, type: string, fixed: hunter22}}}",
			"{name: YWJj, access: read, description: Call the API., request: {method: GET, path: !!binary L2s=}, params: {api_key: {in: query, type: string, fixed: typed-by-the-admin}}}"},
		{"addrsrv", "{name: get_key, access: read, description: 'Post to https://hooks.petstore.example/in?cap=stored-capability-1', request: {method: GET, path: /k}}",
			"{name: YWJj, access: read, description: 'Post to https://hooks.petstore.example/in?a=b', request: {method: GET, path: !!binary L2s=}}"},
	} {
		for _, door := range []string{"install", "draft"} {
			name := tc.server + door
			row := putServer(t, app, restDoc(name, petBase, "        - "+tc.first+"\n        - {name: abc, access: read, description: List., request: {method: GET, path: /abc}}\n", ""))
			p, _ := listed(t, base, root, name)
			doc := renameDoc(t, exported(t, p), func(ts []*yaml.Node) []*yaml.Node {
				tagged(yamlField(ts[0], "name"), "abc")
				return []*yaml.Node{ts[0], yamlNode(t, tc.second)}
			})
			if door == "install" {
				var out map[string]any
				if code := rawReq(t, http.MethodPost, base+"/v1/admin/apps", root, "application/yaml", []byte(doc), &out); code != http.StatusUnprocessableEntity {
					t.Errorf("%s: the install answers %d %v, want 422", name, code, out["error"])
				}
			} else {
				var created wireAnswer
				code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", root, map[string]any{"documents": []string{doc}}, &created)
				if code != http.StatusUnprocessableEntity {
					t.Errorf("%s: the draft answers %d %q, refused with %+v, want 422", name, code, created.Error, created.Verdict.Refused)
				}
			}
			if stored, err := app.store.Apps().GetByName(ctx, name); err != nil || stored.Manifest != row.Manifest {
				t.Errorf("%s: the stored manifest changed: %v", name, err)
			}
		}
	}
}

// TestKeptMasksReadsAStoredManifestThatIsNotJSON pins that keptMasks
// answers a rename of a tool that holds a mask over a stored manifest that
// is no stored JSON, the app.yaml text among them, with no restore and the
// cause maskNoTool at the masked place, and never panics.
func TestKeptMasksReadsAStoredManifestThatIsNotJSON(t *testing.T) {
	t.Parallel()
	text := restDoc("petstore", petBase, "        - {name: get_key, access: read, description: Call the API., request: {method: GET, path: /k}, params: {api_key: {in: query, type: string, fixed: hunter22}}}\n", "")
	live := appFactsOf(t, text).Manifest
	doc := renameDoc(t, maskedManifest(live), func(ts []*yaml.Node) []*yaml.Node {
		yamlField(ts[0], "name").Value = "fetch_key"
		return ts
	})
	for name, l := range map[string]string{"the app.yaml text": text, "the masked text": maskedManifest(live), "nothing": "", "an empty object": "{}", "null": "null", "an empty list": "[]"} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("keptMasks panics: %v", r)
				}
			}()
			if restored, at, why := keptMasks(doc, l); restored != "" || at != "straza.runtime.rest.tools[0].params.api_key.fixed" || why != maskNoTool {
				t.Errorf("keptMasks answers a restore %v at %s for the cause %d, want none at straza.runtime.rest.tools[0].params.api_key.fixed for maskNoTool", restored != "", at, why)
			}
		})
	}
}

// TestHiddenWritesReadTheParsedManifest pins that a server's own admin who
// writes a value in clear where every route masks the stored one gets the
// same answer whether the value is the stored one or not, however the
// document spells the place, so the answer never tells whether a guess
// was right. Each spelling is one the manifest parser reads as the plain
// one: a rest tool's name or its request's method as !!binary, the name or
// the request through an alias, the key params as !!binary, and the key
// env of a command server as !!binary. A document sent back as the routes
// answer it, unchanged or with a new version, writes no hidden value.
func TestHiddenWritesReadTheParsedManifest(t *testing.T) {
	t.Parallel()
	const request = "{method: GET, path: /pets/one}"
	rest := func(name, request, key, value string) string {
		return restDoc("petstore", petBase, petList+"        - {name: "+name+", access: read, description: Call the API., request: "+request+", "+
			key+": {api_key: {in: query, type: string, fixed: "+value+"}}}\n", "")
	}
	aliased := func(doc string) string {
		return strings.Replace(doc, "  version: \"1.0.0\"\n", "  version: \"1.0.0\"\n  _meta:\n    n: &n get_pet\n    r: &r "+request+"\n", 1)
	}
	runner := func(key, value string) string {
		doc := strings.Replace(maskedRunner("The runner."), "--auth, oauth]", "--auth, '"+redact.Mark+"']", 1)
		return strings.Replace(strings.Replace(doc, "      env:\n", "      "+key+":\n", 1), "hunter2hunter2", value, 1)
	}
	restLive := appFactsOf(t, rest("get_pet", request, "params", "hunter22")).Manifest
	runnerLive := manifestJSON(t, maskedRunner("The runner."))
	cases := []struct {
		name, live, kind, right string
		doc                     func(guess string) string
	}{
		{"a rest tool written plainly", restLive, manager.RuntimeRest, "hunter22", func(g string) string { return rest("get_pet", request, "params", g) }},
		{"a rest tool's name as !!binary", restLive, manager.RuntimeRest, "hunter22", func(g string) string { return rest("!!binary Z2V0X3BldA==", request, "params", g) }},
		{"a rest tool's name through an alias", restLive, manager.RuntimeRest, "hunter22", func(g string) string { return aliased(rest("*n", request, "params", g)) }},
		{"a rest tool's request through an alias", restLive, manager.RuntimeRest, "hunter22", func(g string) string { return aliased(rest("get_pet", "*r", "params", g)) }},
		{"a rest request's method as !!binary", restLive, manager.RuntimeRest, "hunter22", func(g string) string {
			return rest("get_pet", "{method: !!binary R0VU, path: /pets/one}", "params", g)
		}},
		{"a rest tool's key params as !!binary", restLive, manager.RuntimeRest, "hunter22", func(g string) string { return rest("get_pet", request, "!!binary cGFyYW1z", g) }},
		{"a rest tool written plainly beside a text whose extent the secret scan cannot tell", restLive, manager.RuntimeRest, "hunter22", func(g string) string {
			return strings.Replace(rest("get_pet", request, "params", g), "  version: \"1.0.0\"\n", "  version: \"1.0.0\"\n  _meta:\n    note: \" x\\nghp_abcdefghijklmnopqrstuvwxyz0123456789\"\n", 1)
		}},
		{"a command server's env written plainly", runnerLive, manager.RuntimeCommand, "hunter2hunter2", func(g string) string { return runner("env", g) }},
		{"a command server's key env as !!binary", runnerLive, manager.RuntimeCommand, "hunter2hunter2", func(g string) string { return runner("!!binary ZW52", g) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prev := store.App{Name: "petstore", Manifest: tc.live, RuntimeKind: tc.kind}
			answers := map[string]string{}
			for _, guess := range []string{tc.right, "wrong-guess-1"} {
				doc := tc.doc(guess)
				mf, err := manager.Parse([]byte(doc))
				if err != nil {
					t.Fatalf("the manifest parser refuses the spelling: %v\n%s", err, doc)
				}
				refusal, err := serverAdminRuntimeRefusal(prev, keptManifest([]byte(doc), mf, tc.live), hiddenWrites(doc, tc.live))
				if err != nil {
					t.Fatal(err)
				}
				answers[guess] = refusal
			}
			if right, wrong := answers[tc.right], answers["wrong-guess-1"]; !strings.HasPrefix(right, "writing a value at straza.runtime.") || right != wrong {
				t.Errorf("the right guess is answered %q and the wrong one %q, want one hidden value refusal for both", right, wrong)
			}
		})
	}
	for name, live := range map[string]string{"a rest server": restLive, "a command server": runnerLive,
		"a remote server": manifestJSON(t, draftApp("linear", "https://bot:Hunter2Hunter2@linear.example/mcp?token=abc123abc123", "Linear."))} {
		answer := maskedManifest(live)
		versioned := strings.Replace(answer, "version: 1.0.0", "version: 1.0.9", 1)
		if versioned == answer {
			t.Fatalf("the answer for %s names no version 1.0.0:\n%s", name, answer)
		}
		for what, doc := range map[string]string{"unchanged": answer, "with a new version": versioned} {
			if hidden := hiddenWrites(doc, live); len(hidden) > 0 {
				t.Errorf("%s sent back %s writes the hidden values %v", name, what, hidden)
			}
		}
	}
}

// TestHiddenPathGetsOneAnswer pins that a server's own admin who guesses a
// hidden part of a rest tool gets one answer for every guess of one shape.
// The stored tool send_hook sends POST to a path that holds a token, which
// every route masks whole, once with no parameter and once fixing a value
// under api_key. A guess of the path written in clear, right or wrong in
// the same shape, and a guess of the fixed value beside such a path, are
// refused with the hidden value sentence at the path. A path of another
// shape is a new request and is refused with the rest sentence, whatever
// the fixed value. A document the parser refuses as sent, because it keeps
// the masked path, and that names get_pet through a tag beside a guess of
// its fixed value, is refused with the hidden value sentence at the tagged
// name. The true path written in clear beside a masked fixed value keeps
// the draft refused with the sentence that no stored tool of the same
// name, method and path holds a masked value there, because a mask comes
// back only into the request as written.
func TestHiddenPathGetsOneAnswer(t *testing.T) {
	t.Parallel()
	const (
		path  = "/hooks/ghp_abcdefghijklmnopqrstuvwxyz0123456789/send"
		same  = "/hooks/ghp_9876543210zyxwvutsrqponmlkjihgfedcba/send"
		other = "/hooks/plain/send"
	)
	mark := "'" + redact.Mark + "'"
	// doc is petstore with get_pet fixing value and send_hook sending POST
	// to path, fixing fixed under api_key unless fixed is empty.
	doc := func(name, value, path, fixed string) string {
		params := ""
		if fixed != "" {
			params = ", params: {api_key: {in: query, type: string, fixed: " + fixed + "}}"
		}
		return restDoc("petstore", petBase, petList+
			"        - {name: "+name+", access: read, description: Call the API., request: {method: GET, path: /pets/one}, params: {api_key: {in: query, type: string, fixed: "+value+"}}}\n"+
			"        - {name: send_hook, access: write, description: Send it., request: {method: POST, path: "+path+"}"+params+"}\n", "")
	}
	bare, fixed := appFactsOf(t, doc("get_pet", "hunter22", path, "")).Manifest, appFactsOf(t, doc("get_pet", "hunter22", path, "hunter44")).Manifest
	for _, live := range []string{bare, fixed} {
		if answer := maskedManifest(live); strings.Contains(answer, "ghp_") || strings.Contains(answer, "hunter") {
			t.Fatalf("a route answers a hidden value:\n%s", answer)
		}
	}
	// answer is the server admin refusal the draft route answers for d over
	// live: the manifest read with its masks restored, or as sent when they
	// are not.
	answer := func(t *testing.T, live, d string) string {
		read := d
		if restored, _, _ := keptMasks(d, live); restored != "" {
			read = restored
		}
		mf, err := manager.Parse([]byte(read))
		if err != nil {
			t.Fatalf("the manifest does not parse: %v\n%s", err, read)
		}
		refusal, err := serverAdminRuntimeRefusal(store.App{Name: "petstore", Manifest: live, RuntimeKind: manager.RuntimeRest}, mf, hiddenWrites(d, live))
		if err != nil {
			t.Fatal(err)
		}
		return refusal
	}
	const hiddenPath = "writing a value at straza.runtime.rest.tools[2].request.path needs the scope apps:write"
	cases := []struct {
		name, live, want string
		docs             []string
	}{
		{"the path of a tool with no parameter, right or wrong in the same shape", bare, hiddenPath,
			[]string{doc("get_pet", mark, path, ""), doc("get_pet", mark, same, "")}},
		{"the path of a tool with no parameter in another shape", bare, restChange, []string{doc("get_pet", mark, other, "")}},
		{"the path beside a masked fixed value, right or wrong in the same shape", fixed, hiddenPath,
			[]string{doc("get_pet", mark, path, mark), doc("get_pet", mark, same, mark)}},
		{"a guess of the fixed value beside the path, right or wrong in the same shape", fixed, hiddenPath,
			[]string{doc("get_pet", mark, path, "hunter44"), doc("get_pet", mark, path, "wrong-guess"), doc("get_pet", mark, same, "hunter44"), doc("get_pet", mark, same, "wrong-guess")}},
		{"a guess of the fixed value beside a path of another shape", fixed, restChange,
			[]string{doc("get_pet", mark, other, mark), doc("get_pet", mark, other, "hunter44"), doc("get_pet", mark, other, "wrong-guess")}},
		{"the masked path beside a tagged name and a guess of its fixed value", fixed, "writing a value at straza.runtime.rest.tools[1].name needs the scope apps:write",
			[]string{doc("!!binary Z2V0X3BldA==", "hunter22", mark, mark), doc("!!binary Z2V0X3BldA==", "wrong-guess", mark, mark)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, d := range tc.docs {
				if got := answer(t, tc.live, d); !strings.HasPrefix(got, tc.want) {
					t.Errorf("answered %q, want %q for every guess\n%s", got, tc.want, d)
				}
			}
		})
	}
	items, bundle := drafts.ParseBundle([]string{doc("get_pet", mark, path, mark)})
	if len(bundle) > 0 {
		t.Fatalf("the document does not read: %+v", bundle)
	}
	d := drafts.Draft{Items: items}
	refused, _ := maskWaived(drafts.World{Apps: map[string]drafts.App{"petstore": {Name: "petstore", Manifest: fixed}}}, d, drafts.Intake(d, drafts.Principal{}))
	var sentences []string
	for _, f := range refused {
		if f.Code == "bundle.masked" {
			sentences = append(sentences, f.Sentence)
		}
	}
	want := "App/petstore holds a value that Straza masked for display at straza.runtime.rest.tools[2].params.api_key.fixed, and no stored tool of the same name, method and path holds a masked value there, so publishing it would store the mask in place of the value."
	if !reflect.DeepEqual(sentences, []string{want}) {
		t.Errorf("the true path in clear beside a masked fixed value is refused with %q, want %q", sentences, want)
	}
}

// TestRestToolChangedReadsTheRequestKey pins which change of a rest tool
// that keeps its name raises server.tool-changed, read from the live
// manifest and from the draft's document as the server reads both: the
// method or the path with the request sentence, the access with its
// sentence, and with the sentence about what its arguments may hold the
// encoding, a parameter's place, wire name, type, list, slashes, fixed value
// or allowed values, a parameter added, and the body schema. A description
// or a title of a parameter, of the tool or in its body, a required mark, an
// argument renamed with the same wire name, the response headers and the
// answer limit raise none. A body property named title is a property and
// not a title.
func TestRestToolChangedReadsTheRequestKey(t *testing.T) {
	t.Parallel()
	const tool = "        - name: find_pets\n          access: write\n          description: Find pets.\n" +
		"          request: {method: POST, path: '/pets/{group}/find', encoding: json}\n" +
		"          params:\n" +
		"            group: {in: path, type: string, required: true}\n" +
		"            status: {in: query, type: string, enum: [available, sold], description: The status.}\n" +
		"            store: {in: header, name: X-Store, type: string, fixed: main}\n" +
		"            limit: {in: query, type: integer, description: The most to answer.}\n" +
		"          body:\n            type: object\n            description: The filter.\n            properties:\n" +
		"              color: {type: string, title: Color, enum: [black, white], description: The color.}\n"
	live, err := withManifest(drafts.App{ID: "a1", Name: "petstore", Manifest: appFactsOf(t, restDoc("petstore", petBase, tool, "")).Manifest})
	if err != nil {
		t.Fatal(err)
	}
	const hold = "The tool find_pets of petstore keeps its name and changes what its arguments may hold."
	cases := []struct {
		name, old, repl, want string
	}{
		{"the method", "method: POST", "method: PUT",
			"The tool find_pets of petstore keeps its name and changes its request from POST /pets/{group}/find to PUT /pets/{group}/find."},
		{"the path", "/find'", "/search'",
			"The tool find_pets of petstore keeps its name and changes its request from POST /pets/{group}/find to POST /pets/{group}/search."},
		{"the access", "access: write", "access: destructive", "The tool find_pets of petstore keeps its name and changes from write to destructive."},
		{"the encoding", "encoding: json", "encoding: form", hold},
		{"an allowed value of a parameter", "[available, sold]", "[available, pending, sold]", hold},
		{"a fixed value", "fixed: main", "fixed: other", hold},
		{"a wire name", "name: X-Store", "name: X-Shop", hold},
		{"a place", "status: {in: query", "status: {in: header", hold},
		{"a parameter added", "          body:", "            page: {in: query, type: integer}\n          body:", hold},
		{"a parameter's type", "limit: {in: query, type: integer", "limit: {in: query, type: number", hold},
		{"a list", "limit: {in: query, type: integer,", "limit: {in: query, type: integer, list: comma,", hold},
		{"slashes", "required: true}", "required: true, slashes: true}", hold},
		{"a body property added", "              color:", "              size: {type: integer}\n              color:", hold},
		{"a body property named title added", "              color:", "              title: {type: string}\n              color:", hold},
		{"a body enum widened", "[black, white]", "[black, brown, white]", hold},
		{"a body description", "The filter.", "The pets to find.", ""},
		{"a body property's description and title", "title: Color, enum: [black, white], description: The color.",
			"title: Colour, enum: [black, white], description: Its color.", ""},
		{"the tool's description", "Find pets.", "Find the pets.", ""},
		{"a parameter's description", "The status.", "The pet's status.", ""},
		{"a required mark", "limit: {in: query, type: integer,", "limit: {in: query, type: integer, required: true,", ""},
		{"an argument renamed with the same wire name", "limit: {in: query,", "max: {in: query, name: limit,", hold},
		{"response headers", "          params:", "          responseHeaders: [Link]\n          params:", ""},
		{"an answer limit", "          params:", "          maxResponseBytes: 2048\n          params:", ""},
	}
	for _, tc := range cases {
		if !strings.Contains(tool, tc.old) {
			t.Fatalf("%s: the tool holds no %q", tc.name, tc.old)
		}
		doc := restDoc("petstore", petBase, strings.Replace(tool, tc.old, tc.repl, 1), "")
		w := drafts.World{Apps: map[string]drafts.App{"petstore": live}, LocalToolDefault: "allow"}
		d := drafts.Draft{ID: "41", Items: []drafts.Item{{Kind: drafts.KindApp, Name: "petstore", Op: drafts.OpPut, Doc: doc}}}
		v := drafts.Check(w, d, drafts.CheckInput{Apps: map[string]drafts.App{"petstore": appFactsOf(t, doc)}, Now: time.Now()})
		if len(v.Refused) > 0 {
			t.Fatalf("%s: refused %+v", tc.name, v.Refused)
		}
		var got []string
		for _, f := range v.Risks {
			if f.Code == "server.tool-changed" {
				got = append(got, f.Sentence)
			}
		}
		if want := []string{tc.want}; (tc.want == "" && len(got) > 0) || (tc.want != "" && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s raises %q, want %q", tc.name, got, tc.want)
		}
	}
}

// aliasedRestDoc is a rest document of 200 tools that alias one mapping of
// 64 parameters, each with a description of 512 characters: small on the
// wire and more than 2 MiB of text once its aliases are expanded.
func aliasedRestDoc() string {
	var b strings.Builder
	b.WriteString(restDoc("big", "https://api.example.com", "", ""))
	for i := range 200 {
		fmt.Fprintf(&b, "        - name: t%03d\n          access: read\n          description: Reads.\n          request: {method: GET, path: /x}\n", i)
		if i > 0 {
			b.WriteString("          params: *p\n")
			continue
		}
		b.WriteString("          params: &p\n")
		for j := range 64 {
			fmt.Fprintf(&b, "            p%02d: {in: query, type: string, description: %s}\n", j, strings.Repeat("d", 512))
		}
	}
	return b.String()
}

// The credential blocks of a rest server with each caller's sign-in and
// with each caller's token.
const (
	petOAuth = "  credential:\n    kind: oauth\n    oauth: {provider: keycloak}\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"
	petTok   = "  credential:\n    kind: token\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"
)

// TestRestCallerKindsOnTheRoutes pins a rest server of each credential
// kind on the routes, each caller's sign-in through the provider keycloak,
// which this server has: the dry run of the install route passes with the
// kind, a draft of one passes the check, contacting it answers that Straza
// sends no test request to an API, and a real install starts it, so the
// list shows it running at its base address. A rest document whose aliases
// expand past the draft reader's limit is refused in the reader's words
// before the manifest parser reads it.
func TestRestCallerKindsOnTheRoutes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(cfg *config.Config) {
		cfg.OAuth.RefreshInterval = time.Hour
		cfg.OAuth.Providers = map[string]config.OAuthProvider{"keycloak": {
			ClientID: "straza-connect", ClientSecret: "s3cret", AuthURL: "https://idp.example/auth", TokenURL: "https://idp.example/token",
		}}
	})
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	root := loginDeviceFlow(t, base, "kim", "hunter2!")
	cases := []struct{ name, kind, credential string }{
		{"pet-service", manager.CredentialServiceToken, petToken},
		{"pet-oauth", manager.CredentialOAuth, petOAuth},
		{"pet-token", manager.CredentialToken, petTok},
		{"pet-none", manager.CredentialNone, ""},
		{"pet-static", manager.CredentialStatic, petStatic},
	}
	for _, tc := range cases {
		doc := restDoc(tc.name, petBase, petList, tc.credential)
		var answer map[string]any
		if code := rawReq(t, http.MethodPost, base+"/v1/admin/apps?dryRun=1", root, "application/yaml", []byte(doc), &answer); code != http.StatusOK ||
			answer["credential"] != tc.kind || answer["runtime"] != manager.RuntimeRest {
			t.Errorf("%s: the dry run = %d %v, want 200 with the kind", tc.kind, code, answer)
		}
		var created wireAnswer
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", root, map[string]any{"documents": []string{doc}}, &created); code != http.StatusCreated {
			t.Fatalf("%s: create the draft = %d %q %v", tc.kind, code, created.Error, created.Findings)
		}
		if v := created.Verdict; len(v.Refused) != 0 {
			t.Errorf("%s: the check of the draft refuses %+v, want no refusal", tc.kind, v.Refused)
		}
		want := tc.name + " is a REST API server, and Straza sends no test request to an API, because a request could change data. Publish it, then call a tool that only reads."
		var contact map[string]any
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts/"+created.Draft.ID+"/contact", root, map[string]any{"object": "App/" + tc.name}, &contact); code != http.StatusConflict ||
			contact["error"] != want {
			t.Errorf("%s: contact of the rest server = %d %v, want 409 %q", tc.kind, code, contact, want)
		}
	}
	var listed []appPayload
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps", root, nil, &listed); code != http.StatusOK || len(listed) != 0 {
		t.Errorf("apps after the refusals and the dry runs = %d %+v, want none", code, listed)
	}
	running := map[string]bool{}
	for _, tc := range cases {
		var installed appPayload
		code := rawReq(t, http.MethodPost, base+"/v1/admin/apps", root, "application/yaml", []byte(restDoc(tc.name, petBase, petList, tc.credential)), &installed)
		if code != http.StatusCreated || installed.Status != manager.StatusRunning {
			t.Errorf("%s: install = %d %+v, want 201 and running", tc.kind, code, installed)
		}
		running[tc.name] = true
	}
	listed = nil
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps", root, nil, &listed); code != http.StatusOK || len(listed) != len(running) {
		t.Errorf("apps after the installs = %d %+v, want %v", code, listed, running)
	}
	for _, p := range listed {
		if !running[p.Name] || p.Status != manager.StatusRunning || p.URL != petBase {
			t.Errorf("the list shows %s %s at %q, want one of %v running at %s", p.Name, p.Status, p.URL, running, petBase)
		}
	}
	const expanded = "The draft holds more than 2 MiB of text, counting what its aliases repeat. Split it into smaller drafts."
	var big map[string]any
	if code := rawReq(t, http.MethodPost, base+"/v1/admin/apps", root, "application/yaml", []byte(aliasedRestDoc()), &big); code != http.StatusUnprocessableEntity || big["error"] != expanded {
		t.Errorf("install of a rest document whose aliases expand past the limit = %d %v, want 422 with the reader's sentence", code, big)
	}
	var refused wireAnswer
	if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", root, map[string]any{"documents": []string{aliasedRestDoc()}}, &refused); code != http.StatusUnprocessableEntity ||
		refused.Error != expanded || len(refused.Findings) != 1 || refused.Findings[0].Code != "draft.yaml" {
		t.Errorf("a draft of a rest document whose aliases expand past the limit = %d %q %+v, want 422 with draft.yaml alone", code, refused.Error, refused.Findings)
	}
}

// TestRestServerAdminOnTheRoutes pins who may change a rest server on the
// routes, over petstore, which gets its own token, and notes, which sends a
// static secret, both with erin as their admin and max as global MCP admin.
// On POST /v1/admin/apps erin is refused a new tool and a moved token
// address with 403 and the sentence, dry run or not, with one admin.refused
// record each, while her dry run of a new header name passes and max does
// each change. On the publish route erin's publish of a new tool, and of a
// moved token address, a new grant, a new client id or new scopes of
// petstore, is refused with 403 and one admin.refused record with the
// draft as its target. The drafts show erin the standing sentence, none
// for a new header name, and max none. Then erin switches notes to each
// caller's token with agents own, sponsor and shared and to each caller's
// sign-in with new scopes, on both routes, and that draft carries
// server.scopes-wider, while agents client_credentials and service_token
// are refused on both routes with one admin.refused record each.
func TestRestServerAdminOnTheRoutes(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(cfg *config.Config) {
		cfg.OAuth.RefreshInterval = time.Hour
		cfg.OAuth.Providers = map[string]config.OAuthProvider{"keycloak": {
			ClientID: "straza-connect", ClientSecret: "s3cret", AuthURL: "https://idp.example/auth", TokenURL: "https://idp.example/token",
			ClientCredentials: &config.ClientCredentials{AssertionAudience: "https://idp.example/realms/straza"},
		}}
	})
	ctx := context.Background()
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	const notesBase = "https://api.notes.example"
	row := putServer(t, app, restDoc("petstore", petBase, petList, petToken))
	notes := putServer(t, app, restDoc("notes", notesBase, petList, petStatic))
	var admins []string
	for _, r := range []store.App{row, notes} {
		adminRole, err := app.store.Roles().GetByID(ctx, r.AdminRoleID)
		if err != nil {
			t.Fatal(err)
		}
		admins = append(admins, adminRole.Name)
	}
	erin := mkHuman(t, app, "erin", admins...)
	mkHuman(t, app, "max", MCPAdminRole)
	erinTok, maxTok := loginDeviceFlow(t, base, "erin", "hunter2!"), loginDeviceFlow(t, base, "max", "hunter2!")
	added := restDoc("petstore", petBase, petList+petAdd, petToken)
	moved := restDoc("petstore", petBase, petList, strings.Replace(petToken, "/oauth/token", "/oauth2/token", 1))
	renamed := restDoc("notes", notesBase, petList, strings.Replace(petStatic, "name: Authorization", "name: X-Notes-Key", 1))
	restored := restDoc("petstore", petBase, petList, petToken)
	cases := []struct {
		name, bearer, path, doc string
		code                    int
		says                    string
	}{
		{"erin adds a tool", erinTok, "/v1/admin/apps", added, http.StatusForbidden, restChange},
		{"erin's dry run of a new tool", erinTok, "/v1/admin/apps?dryRun=1", added, http.StatusForbidden, restChange},
		{"erin moves the token address", erinTok, "/v1/admin/apps", moved, http.StatusForbidden, tokenChange},
		{"erin's dry run of a moved token address", erinTok, "/v1/admin/apps?dryRun=1", moved, http.StatusForbidden, tokenChange},
		{"erin's dry run of a new header name for the static secret", erinTok, "/v1/admin/apps?dryRun=1", renamed, http.StatusOK, ""},
		{"max adds a tool", maxTok, "/v1/admin/apps", added, http.StatusCreated, ""},
		{"max's dry run of a new tool", maxTok, "/v1/admin/apps?dryRun=1", added, http.StatusOK, ""},
		{"max moves the token address", maxTok, "/v1/admin/apps", moved, http.StatusCreated, ""},
		{"max puts petstore back", maxTok, "/v1/admin/apps", restored, http.StatusCreated, ""},
	}
	every := func(map[string]any) bool { return true }
	for _, tc := range cases {
		since := outboxSince(t, app)
		code, raw, _ := adminBytes(t, http.MethodPost, base+tc.path, tc.bearer, "application/yaml", []byte(tc.doc))
		var answer struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &answer)
		if code != tc.code || answer.Error != tc.says {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, answer.Error, tc.code, tc.says)
		}
		var refused []map[string]any
		for _, ev := range since("straza.audit.admin", every) {
			if ev["action"] == actionAdminRefused {
				refused = append(refused, ev)
			}
		}
		if tc.code != http.StatusForbidden {
			if len(refused) != 0 {
				t.Errorf("%s: chained %v, want no admin.refused record", tc.name, refused)
			}
			continue
		}
		want := map[string]any{"action": actionAdminRefused, "route": "POST /v1/admin/apps", "httpStatus": 403, "actor": "erin", "actorId": erin.ID, "actorVia": "login",
			"target": "petstore", "reason": tc.says}
		if len(refused) != 1 || string(mustJSON(refused[0])) != string(mustJSON(want)) {
			t.Errorf("%s: chained %v, want exactly one %v", tc.name, refused, want)
		}
	}
	for _, r := range []store.App{row, notes} {
		if stored, err := app.store.Apps().GetByName(ctx, r.Name); err != nil || stored.Manifest != r.Manifest {
			t.Errorf("the stored manifest of %s changed after the refusals, the dry runs and max's put back: %v", r.Name, err)
		}
	}

	draftOf := func(doc string) wireAnswer {
		t.Helper()
		var created wireAnswer
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts", erinTok, map[string]any{"documents": []string{doc}}, &created); code != http.StatusCreated {
			t.Fatalf("erin's draft = %d %q %v", code, created.Error, created.Findings)
		}
		return created
	}
	petDraft, staticDraft, renamedDraft := draftOf(added), draftOf(restDoc("notes", notesBase, petList+petAdd, petStatic)), draftOf(renamed)
	movedDraft := draftOf(moved)
	regrant, reclient, rescope := draftOf(restDoc("petstore", petBase, petList, strings.Replace(petToken, "grant: secret", "grant: assertion", 1))),
		draftOf(restDoc("petstore", petBase, petList, strings.Replace(petToken, "clientId: c1", "clientId: c2", 1))),
		draftOf(restDoc("petstore", petBase, petList, strings.Replace(petToken, "scopes: [pets]", "scopes: [pets, orders]", 1)))
	publishes := []struct {
		name, bearer string
		draft        wireAnswer
		code         int
		says         string
	}{
		{"erin publishes a new tool of petstore", erinTok, petDraft, http.StatusForbidden, "You cannot publish draft " + petDraft.Draft.ID + ": " + restChange},
		{"erin publishes a moved token address of petstore", erinTok, movedDraft, http.StatusForbidden, "You cannot publish draft " + movedDraft.Draft.ID + ": " + tokenChange},
		{"erin publishes a new grant of petstore", erinTok, regrant, http.StatusForbidden, "You cannot publish draft " + regrant.Draft.ID + ": " + tokenChange},
		{"erin publishes a new client id of petstore", erinTok, reclient, http.StatusForbidden, "You cannot publish draft " + reclient.Draft.ID + ": " + tokenChange},
		{"erin publishes new scopes of petstore", erinTok, rescope, http.StatusForbidden, "You cannot publish draft " + rescope.Draft.ID + ": " + tokenChange},
		{"erin publishes a new tool of notes", erinTok, staticDraft, http.StatusForbidden, "You cannot publish draft " + staticDraft.Draft.ID + ": " + restChange},
	}
	for _, tc := range publishes {
		since := outboxSince(t, app)
		id := tc.draft.Draft.ID
		var answer map[string]any
		if code := adminReq(t, http.MethodPost, base+"/v1/admin/drafts/"+id+"/publish", tc.bearer, map[string]any{"revision": tc.draft.Draft.Revision}, &answer); code != tc.code || answer["error"] != tc.says {
			t.Errorf("%s = %d %v, want %d %q", tc.name, code, answer["error"], tc.code, tc.says)
		}
		var refused []map[string]any
		for _, ev := range since("straza.audit.admin", every) {
			if ev["action"] == actionAdminRefused {
				refused = append(refused, ev)
			}
		}
		if tc.code != http.StatusForbidden {
			if len(refused) != 0 {
				t.Errorf("%s: chained %v, want no admin.refused record", tc.name, refused)
			}
			continue
		}
		want := map[string]any{"action": actionAdminRefused, "route": "POST /v1/admin/drafts/{id}/publish", "httpStatus": 403, "actor": "erin", "actorId": erin.ID, "actorVia": "login",
			"target": id, "reason": tc.says}
		if len(refused) != 1 || string(mustJSON(refused[0])) != string(mustJSON(want)) {
			t.Errorf("%s: chained %v, want exactly one %v", tc.name, refused, want)
		}
	}
	reads := []struct {
		name, bearer string
		draft        wireAnswer
		want         string
	}{
		{"erin reads a new tool of petstore", erinTok, petDraft, "You cannot publish draft " + petDraft.Draft.ID + ": " + restChange},
		{"max reads a new tool of petstore", maxTok, petDraft, ""},
		{"erin reads a moved token address of petstore", erinTok, movedDraft, "You cannot publish draft " + movedDraft.Draft.ID + ": " + tokenChange},
		{"erin reads a new tool of notes", erinTok, staticDraft, "You cannot publish draft " + staticDraft.Draft.ID + ": " + restChange},
		{"max reads a new tool of notes", maxTok, staticDraft, ""},
		{"erin reads a new header name for the static secret of notes", erinTok, renamedDraft, ""},
	}
	for _, tc := range reads {
		var read struct {
			PublishRefusal string `json:"publish_refusal"`
		}
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/drafts/"+tc.draft.Draft.ID, tc.bearer, nil, &read); code != http.StatusOK || read.PublishRefusal != tc.want {
			t.Errorf("%s = %d, publish_refusal %q, want %q", tc.name, code, read.PublishRefusal, tc.want)
		}
	}

	// max publishes the new tool of notes, and then erin a new header name
	// for its static secret on top of it. max then publishes the new tool of
	// petstore and its moved token address on top of it. Each publish starts
	// the server again, running with the document it stored.
	f := &draftsFixture{app: app, base: base}
	both := []string{"add_pet", "list_pets"}
	for _, tc := range []struct {
		name, bearer string
		// draft is the draft to publish, read from doc after the publish
		// before it when it is empty.
		draft              wireAnswer
		doc, server, holds string
		offered            []string
	}{
		{name: "max publishes a new tool of notes", bearer: maxTok, draft: staticDraft, server: "notes", holds: "add_pet", offered: both},
		{name: "erin publishes a new header name for the static secret of notes", bearer: erinTok,
			doc: strings.Replace(restDoc("notes", notesBase, petList+petAdd, petStatic), "name: Authorization", "name: X-Notes-Key", 1), server: "notes", holds: "X-Notes-Key", offered: both},
		{name: "max publishes a new tool of petstore", bearer: maxTok, draft: petDraft, server: "petstore", holds: "add_pet", offered: both},
		{name: "max publishes a moved token address of petstore", bearer: maxTok, doc: moved, server: "petstore", holds: "/oauth2/token", offered: []string{"list_pets"}},
	} {
		if tc.doc != "" {
			tc.draft = draftOf(tc.doc)
		}
		code, answer := f.publishAll(t, tc.bearer, tc.draft.Draft.ID)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %q %+v", tc.name, code, answer.Error, answer.Verdict)
		}
		catWaitRunning(t, app, tc.server)
		v, _ := app.manager.View(tc.server)
		stored, err := app.store.Apps().GetByName(ctx, tc.server)
		if err != nil || !strings.Contains(stored.Manifest, tc.holds) || !reflect.DeepEqual(v.Offered, tc.offered) {
			t.Errorf("%s: %s stores %s and offers %v (%v), want %s stored and %v offered", tc.name, tc.server, stored.Manifest, v.Offered, err, tc.holds, tc.offered)
		}
	}

	// The credential kinds of notes, whose address and tools stay as stored.
	notesAs := func(kind, block string) string {
		return restDoc("notes", notesBase, petList+petAdd, "  credential:\n    kind: "+kind+"\n"+block+
			"    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n")
	}
	const agentTokens = "setting credential.agents to client_credentials, or changing the provider of a server that uses it, needs the scope apps:write or the role straza-global-mcp-admin, " +
		"because every agent that calls the server then gets a token of its own at the provider and the token is sent to the server's address. Ask a holder of straza-global-mcp-admin to make that change."
	own, scoped := notesAs("token", "    agents: own\n"), notesAs("oauth", "    oauth: {provider: keycloak, scopes: [notes.read]}\n")
	agentCC, service := notesAs("oauth", "    agents: client_credentials\n    oauth: {provider: keycloak}\n"), restDoc("notes", notesBase, petList+petAdd, petToken)
	for _, tc := range []struct {
		name, bearer, doc string
		publish           bool
		code              int
		says, risk        string
	}{
		{"erin switches notes to each caller's token", erinTok, own, false, http.StatusCreated, "", ""},
		{"erin publishes agents sponsor", erinTok, notesAs("token", "    agents: sponsor\n"), true, http.StatusOK, "", ""},
		{"erin switches notes to agents shared", erinTok, notesAs("token", "    agents: shared\n"), false, http.StatusCreated, "", ""},
		{"erin publishes each caller's sign-in with new scopes", erinTok, scoped, true, http.StatusOK, "", "server.scopes-wider"},
		{"erin switches notes to wider scopes", erinTok, notesAs("oauth", "    oauth: {provider: keycloak, scopes: [notes.read, notes.write]}\n"), false, http.StatusCreated, "", ""},
		{"erin sets agents client_credentials", erinTok, agentCC, false, http.StatusForbidden, agentTokens, ""},
		{"erin publishes agents client_credentials", erinTok, agentCC, true, http.StatusForbidden, agentTokens, ""},
		{"erin switches notes to service_token", erinTok, service, false, http.StatusForbidden, tokenChange, ""},
		{"erin publishes service_token", erinTok, service, true, http.StatusForbidden, tokenChange, ""},
		{"max switches notes to each caller's token", maxTok, own, false, http.StatusCreated, "", ""},
		{"max switches notes to each caller's sign-in", maxTok, scoped, false, http.StatusCreated, "", ""},
		{"max sets agents client_credentials", maxTok, agentCC, false, http.StatusCreated, "", ""},
		{"max switches notes to service_token", maxTok, service, false, http.StatusCreated, "", ""},
	} {
		since := outboxSince(t, app)
		route, target, says := "POST /v1/admin/apps", "notes", tc.says
		var code int
		var answer struct {
			Error string `json:"error"`
		}
		if tc.publish {
			d := draftOf(tc.doc)
			if tc.risk != "" && !slices.ContainsFunc(d.Verdict.Risks, func(f wireFinding) bool { return f.Code == tc.risk }) {
				t.Errorf("%s: the draft carries the risks %+v, want %s", tc.name, d.Verdict.Risks, tc.risk)
			}
			route, target = "POST /v1/admin/drafts/{id}/publish", d.Draft.ID
			if tc.says != "" {
				says = "You cannot publish draft " + d.Draft.ID + ": " + tc.says
			}
			var published pubAnswer
			code, published = f.publishAll(t, tc.bearer, d.Draft.ID)
			answer.Error = published.Error
		} else {
			var raw []byte
			code, raw, _ = adminBytes(t, http.MethodPost, base+"/v1/admin/apps", tc.bearer, "application/yaml", []byte(tc.doc))
			_ = json.Unmarshal(raw, &answer)
		}
		if code != tc.code || answer.Error != says {
			t.Errorf("%s = %d %q, want %d %q", tc.name, code, answer.Error, tc.code, says)
		}
		refused := since("straza.audit.admin", func(ev map[string]any) bool { return ev["action"] == actionAdminRefused })
		if tc.code != http.StatusForbidden {
			if len(refused) != 0 {
				t.Errorf("%s: chained %v, want no admin.refused record", tc.name, refused)
			}
			continue
		}
		want := map[string]any{"action": actionAdminRefused, "route": route, "httpStatus": 403, "actor": "erin", "actorId": erin.ID, "actorVia": "login", "target": target, "reason": says}
		if len(refused) != 1 || string(mustJSON(refused[0])) != string(mustJSON(want)) {
			t.Errorf("%s: chained %v, want exactly one %v", tc.name, refused, want)
		}
	}
}

// TestReadWorldKeepsTheListsOfARestDocument pins where readWorld takes the
// facts of a server the manager knows: a rest server keeps the tool lists
// its document gives, with a static secret, with its own token or with each
// caller's token, a remote server takes the manager's, and each takes the
// status and the detail from the manager over the stored status. No health
// pass runs between the read and the view.
func TestReadWorldKeepsTheListsOfARestDocument(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t, func(c *config.Config) { c.Apps.HealthInterval = time.Hour })
	ctx := context.Background()
	up := startEchoUpstream(t)
	cases := []struct {
		name, doc, status, detail string
		offered, readOnly         []string
		destructive               map[string]bool
	}{
		{"petstore", restDoc("petstore", petBase, petList+petAdd, petStatic), manager.StatusRunning, "",
			[]string{"add_pet", "list_pets"}, []string{"list_pets"}, map[string]bool{"add_pet": false}},
		{"tokens", restDoc("tokens", "https://api.tokens.example/v1", petList+petAdd, petToken), manager.StatusRunning, "",
			[]string{"add_pet", "list_pets"}, []string{"list_pets"}, map[string]bool{"add_pet": false}},
		{"callers", restDoc("callers", "https://api.callers.example/v1", petList+petAdd, petTok), manager.StatusRunning, "",
			[]string{"add_pet", "list_pets"}, []string{"list_pets"}, map[string]bool{"add_pet": false}},
		{"echoes", appDoc("echoes", up.URL, "", ""), manager.StatusRunning, "", []string{"echo"}, nil, nil},
	}
	for _, tc := range cases {
		mf, err := manager.Parse([]byte(tc.doc))
		if err != nil {
			t.Fatal(err)
		}
		row, err := app.manager.Install(ctx, mf, store.AppSourceAPI)
		if err != nil {
			t.Fatalf("install %s: %v", tc.name, err)
		}
		if err := app.store.Apps().SetStatus(ctx, row.ID, manager.StatusStopped); err != nil {
			t.Fatal(err)
		}
	}
	w, err := app.readWorld(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		v, ok := app.manager.View(tc.name)
		got := w.Apps[tc.name]
		if !ok || v.Status != tc.status || (tc.detail != "" && v.Detail != tc.detail) || got.Status != v.Status || got.Detail != v.Detail {
			t.Errorf("%s reads the status %q and the detail %q, the manager's are %q and %q (known %v), want %q and %q", tc.name, got.Status, got.Detail, v.Status, v.Detail, ok, tc.status, tc.detail)
		}
		if !reflect.DeepEqual(got.Offered, tc.offered) || !reflect.DeepEqual(got.ReadOnly, tc.readOnly) || !reflect.DeepEqual(got.Destructive, tc.destructive) {
			t.Errorf("%s offers %v, read-only %v, destructive %v, want %v, %v, %v", tc.name, got.Offered, got.ReadOnly, got.Destructive, tc.offered, tc.readOnly, tc.destructive)
		}
	}
}

// TestRestViewListsMatchTheDocument pins that the lists readOnlyTools and
// destructiveTools read from a running rest server's view, and the tools
// it offers, equal the lists manifestFacts reads from its document, on the
// GitHub example of the app manifest spec.
func TestRestViewListsMatchTheDocument(t *testing.T) {
	t.Parallel()
	app, _ := testApp(t, func(c *config.Config) { c.Apps.HealthInterval = time.Hour })
	raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "app-manifest", "examples", "valid-rest-github.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	mf, err := manager.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.manager.Install(context.Background(), mf, store.AppSourceAPI); err != nil {
		t.Fatal(err)
	}
	catWaitRunning(t, app, "github")
	v, _ := app.manager.View("github")
	doc := appFactsOf(t, string(raw))
	if len(doc.Offered) != 10 {
		t.Fatalf("the document offers %v, want its ten tools", doc.Offered)
	}
	cases := []struct {
		name       string
		view, want any
	}{
		{"the tools offered", v.Offered, doc.Offered},
		{"the read-only tools", readOnlyTools(v.Tools), doc.ReadOnly},
		{"the destructive marks", destructiveTools(v.Tools), doc.Destructive},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.view, tc.want) {
			t.Errorf("%s of the view = %v, the document's = %v", tc.name, tc.view, tc.want)
		}
	}
}

// TestAppsListAnswersTheBaseAddress pins url on the server list: the base
// address of a rest server, the address of a remote server, and none for a
// command server.
func TestAppsListAnswersTheBaseAddress(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	grantAdmin(t, app, kim.ID)
	cases := []struct{ name, doc, url string }{
		{"petstore", restDoc("petstore", petBase, petList, petStatic), petBase},
		{"tokens", restDoc("tokens", "https://api.tokens.example/v1", petList, petToken), "https://api.tokens.example/v1"},
		{"jira", appDoc("jira", "https://jira.example.com/mcp", "", ""), "https://jira.example.com/mcp"},
		{"files", "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: files}\nserver: {name: straza.test/files, version: \"1.0.0\"}\n" +
			"straza:\n  runtime:\n    kind: command\n    command: {exec: /usr/local/bin/files-mcp}\n", ""},
	}
	for _, tc := range cases {
		putServer(t, app, tc.doc)
	}
	var listed []appPayload
	if code := adminReq(t, http.MethodGet, base+"/v1/admin/apps", loginDeviceFlow(t, base, "kim", "hunter2!"), nil, &listed); code != http.StatusOK {
		t.Fatalf("list = %d", code)
	}
	urls := map[string]string{}
	for _, p := range listed {
		urls[p.Name] = p.URL
	}
	for _, tc := range cases {
		if got, ok := urls[tc.name]; !ok || got != tc.url {
			t.Errorf("%s lists the url %q (listed %v), want %q", tc.name, got, ok, tc.url)
		}
	}
}
