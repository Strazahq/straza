package drafts

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// signedApp is restApp at base with a token that Straza signs itself as
// Apple's individual key does, after change.
func signedApp(base string, change func(*App)) App {
	a := restApp(base, "", "", restTool("list_apps", "read", "GET /v1/apps", ""))
	a.Credential, a.TokenGrant = credentialServiceToken, grantSelfSigned
	a.TokenKeyID, a.TokenSubject, a.TokenAudience = "ABC123DEFG", "user", "appstoreconnect-v1"
	if change != nil {
		change(&a)
	}
	return a
}

// TestSignedTokenRisks pins the two risks of a server whose token a private
// key signs: that Straza will sign its own tokens where it does not today,
// and that the token comes to name another key ID, issuer, subject,
// audience or claims, with the values before and after. The first shows
// whose token it is as well, and a traded token's before. A server that comes
// to a token traded for an assertion raises the second when that token acts
// for a person. Both are a tick. It pins as well what a change away from
// such a token raises.
func TestSignedTokenRisks(t *testing.T) {
	t.Parallel()
	const base, host = "https://api.appstore.example/v1", "api.appstore.example"
	const signs = "server.token-signed App/appstore (tick) Straza will sign its own tokens for appstore with the stored private key and send them to " + host + ", which it does not do today. | "
	const apple = ", key ID ABC123DEFG, subject user, audience appstoreconnect-v1"
	const another = "server.token-identity App/appstore (tick) Straza will sign the tokens of appstore with another "
	const others = "server.token-identity App/appstore (tick) Straza will sign the tokens of appstore with other claims. "
	const asked = "server.token-identity App/appstore (tick) Straza will ask for the token of appstore with another "
	const acts = "server.token-identity App/appstore (tick) The token of appstore will act for ceo@example.com. | - | subject ceo@example.com"
	const login = "https://login.appstore.example/token"
	const newHost = "server.token-new-host App/appstore (tick) The token address of appstore is at login.appstore.example, a host no server uses today. | - | login.appstore.example/token"
	const assertionHost = "server.token-credential-host App/appstore (typed login.appstore.example) Straza will send an assertion signed with appstore's secret to login.appstore.example, the token address, a host appstore has not used before. | - | assertion login.appstore.example"
	traded := func(grant string, change func(*App)) App {
		a := restApp(base, grant, login, restTool("list_apps", "read", "GET /v1/apps", ""))
		if change != nil {
			change(&a)
		}
		return a
	}
	signed := func(change func(*App)) App { return signedApp(base, change) }
	of := func(a App) *App { return &a }
	static := traded("", func(a *App) { a.Credential, a.TokenURL, a.InjectAs = credentialStatic, "", "header" })
	ceo := func(a *App) { a.TokenSubject = "ceo@example.com" }
	claims := func(c map[string]string) func(*App) { return func(a *App) { a.TokenClaims = c } }
	cases := []struct {
		name string
		live *App // nil for a new server
		next App
		want []string // the lines about the token and the stored secret
	}{
		{"a new server", nil, signed(nil), []string{signs + "- | self_signed " + host + apple}},
		{"no credential before", of(restApp(base, "", "")), signed(nil), []string{signs + "none | self_signed " + host + apple}},
		{"a static secret before", &static, signed(nil), []string{signs + "static | self_signed " + host + apple}},
		{"an assertion before", of(traded("assertion", nil)), signed(nil), []string{signs + "assertion login.appstore.example | self_signed " + host + apple}},
		{"a client secret before", of(traded("secret", nil)), signed(nil), []string{signs + "secret login.appstore.example | self_signed " + host + apple}},
		{"an assertion whose key comes to sign a claim with wider scopes", of(traded("assertion", func(a *App) {
			a.TokenScopes, a.TokenSubject, a.TokenAudience = []string{"files.write", "files.read"}, "kim@example.com", "https://login.appstore.example"
		})), signed(func(a *App) {
			a.TokenKeyID, a.TokenIssuer, a.TokenSubject, a.TokenAudience, a.TokenClaims = "k1", "robot@example.com", "ceo@example.com", "a1", map[string]string{"scope": "files.admin", "env": "x"}
		}), []string{signs + "assertion login.appstore.example, scopes files.read, files.write, subject kim@example.com, audience https://login.appstore.example | " +
			"self_signed " + host + ", key ID k1, issuer robot@example.com, subject ceo@example.com, audience a1, claims env=x, scope=files.admin"}},
		{"an assertion whose key comes to sign for an issuer alone", of(traded("assertion", func(a *App) { a.TokenScopes = []string{"a,b"} })),
			signed(func(a *App) {
				a.TokenKeyID, a.TokenIssuer, a.TokenSubject, a.TokenAudience = "", "i, claims a=b", "", ""
			}),
			[]string{signs + `assertion login.appstore.example, scopes "a,b" | self_signed ` + host + `, issuer "i, claims a=b"`}},
		{"a client secret with scopes before", of(traded("secret", func(a *App) { a.TokenScopes = []string{"files.read"} })), signed(nil), []string{signs + "secret login.appstore.example | self_signed " + host + apple}},
		{"nothing changes", of(signed(nil)), signed(nil), nil},
		{"nothing changes beside claims", of(signed(claims(map[string]string{"bid": "x"}))), signed(claims(map[string]string{"bid": "x"})), nil},
		{"another address alone", of(signed(nil)), signedApp("https://api2.appstore.example/v1", nil), nil},

		{"another key ID", of(signed(nil)), signed(func(a *App) { a.TokenKeyID = "XYZ123DEFG" }),
			[]string{another + "key ID. | key ID ABC123DEFG | key ID XYZ123DEFG"}},
		{"another audience", of(signed(nil)), signed(func(a *App) { a.TokenAudience = "b" }),
			[]string{another + "audience. | audience appstoreconnect-v1 | audience b"}},
		{"an issuer in place of a subject", of(signed(nil)), signed(func(a *App) { a.TokenIssuer, a.TokenSubject = "team-1", "" }),
			[]string{another + "issuer and subject. | subject user | issuer team-1"}},
		{"a claim added", of(signed(nil)), signed(claims(map[string]string{"bid": "com.example.app"})),
			[]string{others + "| - | claims bid=com.example.app"}},
		{"a claim of two changes", of(signed(claims(map[string]string{"bid": "a", "env": "x"}))), signed(claims(map[string]string{"bid": "b", "env": "x"})),
			[]string{others + "| claims bid=a, env=x | claims bid=b, env=x"}},
		{"everything changes", of(signed(func(a *App) { a.TokenIssuer, a.TokenClaims = "i1", map[string]string{"bid": "a"} })),
			signed(func(a *App) {
				a.TokenKeyID, a.TokenIssuer, a.TokenSubject, a.TokenAudience, a.TokenClaims = "k2", "i2", "s2", "a2", map[string]string{"bid": "b"}
			}),
			[]string{another + "key ID, issuer, subject, audience and other claims. | " +
				"key ID ABC123DEFG, issuer i1, subject user, audience appstoreconnect-v1, claims bid=a | key ID k2, issuer i2, subject s2, audience a2, claims bid=b"}},
		{"values that could pass for more of the line", of(signed(nil)), signed(func(a *App) { a.TokenAudience, a.TokenClaims = "b, issuer c", map[string]string{"bid": `x"y`} }),
			[]string{another + `audience and other claims. | audience appstoreconnect-v1 | audience "b, issuer c", claims bid="x\"y"`}},
		{"a claim whose name and value part at another place", of(signed(claims(map[string]string{"scope": "read=all"}))), signed(claims(map[string]string{"scope=read": "all"})),
			[]string{others + `| claims scope=read=all | claims "scope=read"=all`}},
		{"a claim whose name holds a comma", of(signed(claims(map[string]string{"a": "1", "b": "2"}))), signed(claims(map[string]string{"a=1,b": "2"})),
			[]string{others + `| claims a=1, b=2 | claims "a=1,b"=2`}},
		{"no claims written in two ways", of(signed(claims(map[string]string{}))), signed(claims(nil)), nil},

		{"an assertion that names a person", of(traded("assertion", nil)), traded("assertion", func(a *App) { a.TokenSubject = "kim@example.com" }),
			[]string{asked + "subject. | - | subject kim@example.com"}},
		{"an assertion for another person and audience", of(traded("assertion", func(a *App) { a.TokenSubject, a.TokenAudience = "kim@example.com", "a" })),
			traded("assertion", func(a *App) { a.TokenSubject, a.TokenAudience = "ada@example.com", "b" }),
			[]string{asked + "subject and audience. | subject kim@example.com, audience a | subject ada@example.com, audience b"}},
		{"an assertion that stays", of(traded("assertion", func(a *App) { a.TokenSubject = "kim@example.com" })),
			traded("assertion", func(a *App) { a.TokenSubject = "kim@example.com" }), nil},

		{"a new server that acts for a person", nil, traded("assertion", ceo), []string{assertionHost, acts, newHost}},
		{"a new server that acts for its own client", nil, traded("assertion", nil), []string{assertionHost, newHost}},
		{"a client secret turned into an assertion for a person", of(traded("secret", nil)), traded("assertion", ceo), []string{acts}},
		{"a client secret turned into an assertion for its own client", of(traded("secret", nil)), traded("assertion", nil), nil},
		{"a static secret turned into an assertion for a person", &static, traded("assertion", ceo), []string{assertionHost, acts, newHost}},
		{"no credential turned into an assertion for a person", of(restApp(base, "", "")), traded("assertion", ceo), []string{assertionHost, acts, newHost}},
		{"a signed token turned into an assertion for a person", of(signed(nil)), traded("assertion", ceo), []string{assertionHost, acts, newHost}},
		{"a signed token of a person turned into an assertion for the same", of(signed(ceo)), traded("assertion", ceo), []string{assertionHost, acts, newHost}},
		{"a client secret turned into an assertion for a name that could pass for more", of(traded("secret", nil)), traded("assertion", func(a *App) { a.TokenSubject = "ceo, audience b" }),
			[]string{`server.token-identity App/appstore (tick) The token of appstore will act for "ceo, audience b". | - | subject "ceo, audience b"`}},

		{"a signed token turned into a client secret", of(signed(nil)), traded("secret", nil), []string{
			"server.secret-sent App/appstore (typed login.appstore.example) Straza will send the client secret of appstore itself to login.appstore.example, the token address, where it only signed tokens with a private key. A stored private key is not sent, and calls fail until the client secret is stored. | self_signed " + host + " | secret login.appstore.example",
			"server.token-credential-host App/appstore (typed login.appstore.example) Straza will send appstore's secret to login.appstore.example, the token address, a host appstore has not used before. | - | secret login.appstore.example",
			"server.token-new-host App/appstore (tick) The token address of appstore is at login.appstore.example, a host no server uses today. | - | login.appstore.example/token"}},
		{"a signed token turned into an assertion", of(signed(nil)), traded("assertion", nil), []string{
			"server.token-credential-host App/appstore (typed login.appstore.example) Straza will send an assertion signed with appstore's secret to login.appstore.example, the token address, a host appstore has not used before. | - | assertion login.appstore.example",
			"server.token-new-host App/appstore (tick) The token address of appstore is at login.appstore.example, a host no server uses today. | - | login.appstore.example/token"}},
		{"a signed token turned static, its key saved to sign with", of(signed(func(a *App) { a.SharedSecret, a.SharedSecretKind = true, credentialServiceToken })), static, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := gainWorld()
			if tc.live != nil {
				live := *tc.live
				live.ID, live.Name, live.Status, live.AdminRole, live.RolePrefix = "a9", "appstore", "running", "mcp-admin-appstore", "appstore-"
				live.TokenClaims = maps.Clone(live.TokenClaims)
				w.Apps["appstore"], w.Fingerprints["App/appstore"] = live, "fp-App/appstore"
			}
			v := Check(w, stamped(w, appItem("appstore")), CheckInput{Apps: map[string]App{"appstore": tc.next}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			got := append(only(riskLines(v.Risks), "server.secret-sent"), only(riskLines(v.Risks), "server.token-")...)
			if !sameLines(got, tc.want) {
				t.Errorf("Risks\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestSignedTokenReadsOneRow pins what a draft check says of stored rows on
// a server that signs its own token: the server's own row of the other
// credential type is worth a warning, and a role's row, of either type, is
// not, because no call there reads one.
func TestSignedTokenReadsOneRow(t *testing.T) {
	t.Parallel()
	const own = "ready.secret-other-kind App/appstore appstore's stored secret was saved for the other credential type. Every call fails until it is stored again. | After publishing, run strazactl apps secret set appstore."
	const missing = "ready.secret-missing App/appstore appstore has no secret yet. Every call fails until one is stored. | After publishing, run strazactl apps secret set appstore."
	for _, tc := range []struct {
		name, kind string // the kind of the server's own row, "" for none
		want       []string
	}{
		{"its own key", credentialServiceToken, nil},
		{"its own row saved to be sent", credentialStatic, []string{own}},
		{"no row of its own", "", []string{missing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := gainWorld()
			app := signedApp("https://api.appstore.example/v1", func(a *App) {
				a.ID, a.Name, a.Status, a.AdminRole, a.RolePrefix = "a9", "appstore", "running", "mcp-admin-appstore", "appstore-"
				a.SharedSecret, a.SharedSecretKind = tc.kind != "", tc.kind
				a.RoleSecrets, a.RoleSecretKinds = []string{"appstore-ops", "appstore-readers"}, map[string]string{"appstore-ops": credentialStatic, "appstore-readers": credentialServiceToken}
			})
			w.Apps["appstore"], w.Fingerprints["App/appstore"] = app, "fp-App/appstore"
			w.Access["appstore-ops"], w.Access["appstore-readers"] = Access{Server: "appstore"}, Access{Server: "appstore"}
			v := Check(w, stamped(w, appItem("appstore")), CheckInput{Apps: map[string]App{"appstore": app}, Now: checkNow})
			if len(v.Refused) > 0 {
				t.Fatalf("refused: %q", findingLines(v.Refused))
			}
			if got := only(warningLines(v.Warnings), "ready.secret-"); !sameLines(got, tc.want) {
				t.Errorf("Warnings\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// tokenDoc is a rest server whose serviceToken block holds the lines of
// block, each written without its indentation.
func tokenDoc(block ...string) string {
	return "apiVersion: straza.dev/v1beta1\nkind: App\nmetadata: {name: appstore}\nserver: {name: example/appstore, version: \"1.0.0\"}\n" +
		"straza:\n  runtime:\n    kind: rest\n    rest:\n      baseUrl: https://api.appstore.example\n      tools:\n        - {name: list_apps, access: read, description: Lists., request: {method: GET, path: /v1/apps}}\n" +
		"  credential:\n    kind: service_token\n    serviceToken:\n      " + strings.Join(block, "\n      ") + "\n"
}

// oktaAudience is the address of an Okta authorization server with a
// generated id, as a token's audience names it.
const oktaAudience = "https://example.okta.com/oauth2/" + testOktaID + "/v1/token"

// snowflakeIssuer is the issuer Snowflake asks for, with the fingerprint sum
// of the account's public key.
func snowflakeIssuer(sum string) string { return "MYORG-ACCT.SVC_STRAZA.SHA256:" + sum }

const (
	plainPrint = "xTqGmS0lXq3s6kHnTn2eM5r0rVx1mVd9Yc0wQk7ZB2s=" // a SHA-256 in base64
	slashPrint = "//bWheoapSjee9f5Js/salhYP8lG485xpkEfbMCaepY=" // one that starts as the host of an address does
)

// TestSignedTokenDocumentsHoldNoSecret pins that every step that looks for a
// secret in a draft takes the documents that name the identity of a token: a
// key ID, a team's or an application's UUID, the address of an authorization
// server, an account's fingerprint and a claim are no secrets.
func TestSignedTokenDocumentsHoldNoSecret(t *testing.T) {
	t.Parallel()
	const uuid = "57246542-96fe-1a63-e053-0824d011072a"
	signs := "grant: self_signed"
	trades := []string{"grant: assertion", "tokenUrl: https://login.petstore.example/oauth/token", "clientId: straza-svc"}
	for name, doc := range map[string]string{
		"Apple's individual key":                       tokenDoc(signs, "keyId: 2X9R4HXF34", "subject: user", "audience: appstoreconnect-v1"),
		"Apple's team key":                             tokenDoc(signs, "keyId: 2X9R4HXF34", "issuer: "+uuid, "audience: appstoreconnect-v1"),
		"Apple's store server":                         tokenDoc(signs, "keyId: 2X9R4HXF34", "issuer: "+uuid, "audience: appstoreconnect-v1", "claims:", "  bid: com.example.app"),
		"Snowflake":                                    tokenDoc(signs, "issuer: "+snowflakeIssuer(plainPrint), "subject: MYORG-ACCT.SVC_STRAZA"),
		"Snowflake, a print that starts with //":       tokenDoc(signs, "issuer: "+snowflakeIssuer(slashPrint), "subject: MYORG-ACCT.SVC_STRAZA"),
		"Snowflake, that print in double quotes":       tokenDoc(signs, `issuer: "`+snowflakeIssuer(slashPrint)+`"`),
		"Snowflake, that print closes a mapping":       strings.Replace(tokenDoc("BLOCK"), "\n      BLOCK", " {grant: self_signed, issuer: "+snowflakeIssuer(slashPrint)+"}", 1),
		"Okta's address as the audience":               tokenDoc(append(trades, "audience: "+oktaAudience)...),
		"Okta's address closes a mapping":              strings.Replace(tokenDoc("BLOCK"), "\n      BLOCK", " {grant: self_signed, issuer: a, audience: "+oktaAudience+"}", 1),
		"Okta's address in quotes closes it":           strings.Replace(tokenDoc("BLOCK"), "\n      BLOCK", " {grant: self_signed, issuer: a, audience: '"+oktaAudience+"'}", 1),
		"Okta's address as the issuer":                 tokenDoc(signs, "issuer: https://example.okta.com/oauth2/"+testOktaID),
		"Okta's address as token address and audience": tokenDoc("grant: assertion", "tokenUrl: "+oktaAudience, "clientId: straza-svc", "audience: https://example.okta.com/oauth2/"+testOktaID),
		"a UUID as key ID, issuer and subject":         tokenDoc(signs, "keyId: "+uuid, "issuer: "+uuid, "subject: "+uuid, "audience: api.enablebanking.com"),
		"DocuSign":                                     tokenDoc("grant: assertion", "tokenUrl: https://account-d.docusign.com/oauth/token", "clientId: "+uuid, "subject: "+uuid, "audience: account-d.docusign.com"),
		"a GitHub App's number":                        tokenDoc(signs, "issuer: 1234567"),
		"Google with a subject":                        tokenDoc("grant: assertion", "tokenUrl: https://oauth2.googleapis.com/token", "clientId: sa@p.iam.gserviceaccount.com", "subject: kim@example.com"),
		"a Google account as issuer and subject":       tokenDoc(signs, "issuer: sa@p.iam.gserviceaccount.com", "subject: sa@p.iam.gserviceaccount.com", "audience: https://storage.googleapis.com/"),
		"a claim that holds a UUID":                    tokenDoc(signs, "issuer: a", "claims: {tid: "+uuid+", azp: "+uuid+"}"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			it := Item{Kind: KindApp, Name: "appstore", Op: OpPut, Doc: doc}
			if fs := ScanSecrets(it); len(fs) != 0 {
				t.Errorf("the scan finds %q", findingLines(fs))
			}
			if masked, changed := WithoutSecrets(doc); changed {
				t.Errorf("the document is masked as\n%s", masked)
			}
			w := gainWorld()
			d := stamped(w, it)
			for _, by := range []Principal{person, {UserID: "u-bot", Username: "bot", Agent: true}} {
				for _, f := range Intake(d, by) {
					if strings.HasPrefix(f.Code, "secret.") {
						t.Errorf("intake refuses it to %s: %s", by.Username, f.Sentence)
					}
				}
			}
			v := Check(w, d, CheckInput{Now: checkNow})
			for _, f := range slices.Concat(v.Refused, v.Warnings) {
				if strings.HasPrefix(f.Code, "secret.") {
					t.Errorf("the check finds %s %s", f.Code, f.Sentence)
				}
			}
		})
	}
}

// TestSignedTokenFieldsStillRefuseASecret pins what the scan refuses in the
// fields that name the identity of a token: a private key, a GitHub token
// and an AWS key in each of them, and the address of a capability in every
// one but issuer and audience. There only a value that is one address with
// no password, query or fragment passes, and in issuer Snowflake's form,
// whose print is a whole SHA-256.
func TestSignedTokenFieldsStillRefuseASecret(t *testing.T) {
	t.Parallel()
	const at = "straza.credential.serviceToken."
	field := func(name, value string) string {
		if claim, ok := strings.CutPrefix(name, "claims."); ok {
			return tokenDoc("grant: self_signed", "claims:", "  "+claim+": "+value)
		}
		return tokenDoc("grant: self_signed", name+": "+value)
	}
	type row struct{ name, field, value, code, secret string }
	var rows []row
	for _, f := range []string{"keyId", "issuer", "subject", "audience", "claims.tid"} {
		rows = append(rows,
			row{"a private key", f, `"` + fakeKey + ` MIIEabc"`, codeSecretShape, fakeKey},
			row{"a GitHub token", f, fakeGitHub, codeSecretShape, fakeGitHub},
			row{"an AWS key", f, fakeAWS, codeSecretShape, fakeAWS},
			row{"a GitHub token in an address", f, "https://example.okta.com/" + fakeGitHub, codeSecretShape, fakeGitHub},
			row{"a password in an address", f, "https://svc:" + fakePass + "@example.okta.com/oauth2/x", codeSecretUserinfo, fakePass},
			row{"a secret in an address's query", f, oktaAudience + "?client_secret=" + fakeHex, codeSecretQuery, fakeHex},
			row{"an address with a fragment", f, oktaAudience + "#a", codeSecretPath, testOktaID},
			row{"an address and more text", f, "see " + oktaAudience, codeSecretPath, testOktaID},
			row{"a secret after a word", f, "password " + fakeHex, codeSecretValue, fakeHex})
		if f != "issuer" && f != "audience" {
			rows = append(rows, row{"an address with a generated id", f, oktaAudience, codeSecretPath, testOktaID})
		}
		if f != "issuer" {
			rows = append(rows, row{"Snowflake's print that starts with //", f, snowflakeIssuer(slashPrint), codeSecretPath, slashPrint[:20]})
		}
	}
	rows = append(rows,
		row{"an AWS key in Snowflake's print", "issuer", snowflakeIssuer("//" + fakeAWS + plainPrint[:21] + "="), codeSecretShape, fakeAWS},
		row{"a print that is no SHA-256", "issuer", snowflakeIssuer(slashPrint[:len(slashPrint)-2] + "Z="), codeSecretPath, slashPrint[:20]},
		row{"a print that is too long", "issuer", snowflakeIssuer("//b" + slashPrint[2:]), codeSecretPath, slashPrint[2:20]},
		row{"a print and more text", "issuer", snowflakeIssuer(slashPrint) + "/x", codeSecretPath, slashPrint[:20]},
	)
	for _, tc := range rows {
		t.Run(tc.name+" in "+tc.field, func(t *testing.T) {
			t.Parallel()
			doc := field(tc.field, tc.value)
			fs := ScanSecrets(Item{Kind: KindApp, Name: "appstore", Op: OpPut, Doc: doc})
			if !slices.ContainsFunc(fs, func(f Finding) bool {
				return f.Code == tc.code && f.Class == ClassRefused && strings.Contains(f.Sentence, at+tc.field+" ")
			}) {
				t.Errorf("the scan answers %q, want %s at %s", findingLines(fs), tc.code, tc.field)
			}
			if masked, _ := WithoutSecrets(doc); strings.Contains(masked, tc.secret) {
				t.Errorf("the draft view shows the secret:\n%s", masked)
			}
		})
	}
	// A name that is spared is spared in its own field alone.
	doc := strings.Replace(tokenDoc("grant: self_signed", "issuer: "+oktaAudience, "audience: "+oktaAudience), "description: Lists.", "description: 'Lists "+oktaAudience+"'", 1)
	fs := ScanSecrets(Item{Kind: KindApp, Name: "appstore", Op: OpPut, Doc: doc})
	if len(fs) != 1 || fs[0].Code != codeSecretPath || !strings.Contains(fs[0].Sentence, "tools[0].description ") {
		t.Errorf("the address in a description gives %q, want one %s", findingLines(fs), codeSecretPath)
	}
}
