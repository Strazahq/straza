package manager

import (
	"reflect"
	"strings"
	"testing"
)

// selfSigned answers a manifest of the rest server api whose credential is
// a self_signed service token with the members more, a flow mapping's inner
// text.
func selfSigned(more string) string { return grantDoc(grantSelfSigned, more) }

// grantDoc answers a manifest of the rest server api whose service token
// has the grant grant and the members more.
func grantDoc(grant, more string) string {
	if more != "" {
		more = ", " + more
	}
	return restCred("{kind: service_token, serviceToken: {grant: " + grant + more + "}}")
}

// tradedAt is the token address and the client of a grant that asks one.
const tradedAt = "tokenUrl: 'https://login.example.com/token', clientId: c1"

// TestServiceTokenIdentityRules pins the rules of the members that name the
// token of a service_token server: which grant takes each, what each may
// hold, and that a document with one broken rule gets the one sentence of
// that rule and no other, and the JSON Schema refuses it too. A row with no
// sentence is taken by both, and it reopens from its stored JSON as it was
// parsed.
func TestServiceTokenIdentityRules(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return strings.Repeat("a", n) }
	const (
		foreign  = "credential.serviceToken.%s does not go with grant self_signed, because Straza signs the token itself and asks no token address. Remove it"
		signOnly = "credential.serviceToken.%s goes with grant self_signed only. Remove it"
		noSecret = "credential.serviceToken.%s goes with the grants assertion and self_signed only. Remove it"
		nobody   = "credential.serviceToken names no issuer and no subject, so the API could not tell whose token it is. Write issuer, subject or both, as the API's documentation says"
		tooLong  = "credential.serviceToken.%s is 257 characters long, and the limit is 256. Write the value the API's documentation names"
		badName  = `, which is not a claim name. Write 1 to 128 printable ASCII characters without space, " and \`
		reserved = "credential.serviceToken.claims names %s, which Straza writes itself. Use issuer, subject or audience, or remove it"
		grants   = ". Write secret when the identity provider takes the client secret, assertion when it takes a JWT signed with a private key, or self_signed when the API takes a token that Straza signs itself"
	)
	of := func(sentence, member string) string { return strings.Replace(sentence, "%s", member, 1) }
	type row struct {
		name, doc, want string
	}
	rows := []row{
		{"Apple's individual key", selfSigned("keyId: ABC123DEFG, subject: user, audience: appstoreconnect-v1"), ""},
		{"Apple's team key", selfSigned("keyId: ABC123DEFG, issuer: 00000000-0000-0000-0000-000000000000, audience: appstoreconnect-v1"), ""},
		{"an issuer alone", selfSigned("issuer: a"), ""},
		{"a subject alone", selfSigned("subject: a"), ""},
		{"a claim beside them", selfSigned("issuer: a, audience: b, claims: {bid: com.example.app}"), ""},
		{"an assertion with a subject and an audience", grantDoc("assertion", tradedAt+", subject: kim@example.com, audience: account-d.docusign.com"), ""},

		{"neither issuer nor subject", selfSigned("keyId: ABC123DEFG, audience: appstoreconnect-v1"), nobody},
		{"an empty issuer and an empty subject", selfSigned("issuer: '', subject: ''"), nobody},
		{"a tokenUrl", selfSigned("issuer: a, tokenUrl: 'https://login.example.com/token'"), of(foreign, "tokenUrl")},
		{"a tokenUrl that is no address", selfSigned("issuer: a, tokenUrl: nowhere"), of(foreign, "tokenUrl")},
		{"a clientId", selfSigned("issuer: a, clientId: c1"), of(foreign, "clientId")},
		{"a clientId over the limit", selfSigned("issuer: a, clientId: " + long(257)), of(foreign, "clientId")},
		{"scopes", selfSigned("issuer: a, scopes: [read]"), of(foreign, "scopes")},
		{"scopes over the limit", selfSigned("issuer: a, scopes: [" + scopeList(33) + "]"), of(foreign, "scopes")},

		{"an unknown grant", grantDoc("signed", "issuer: a"), `credential.serviceToken.grant is "signed"` + grants},
		{"a grant in another case", grantDoc("Self_Signed", "issuer: a"), `credential.serviceToken.grant is "Self_Signed"` + grants},
		{"no grant", restCred("{kind: service_token, serviceToken: {issuer: a}}"), `credential.serviceToken.grant is ""` + grants},

		{"claims written empty", selfSigned("issuer: a, claims: {}"), ""},
		{"8 claims", selfSigned("issuer: a, claims: {a: x, b: x, c: x, d: x, e: x, f: x, g: x, h: x}"), ""},
		{"9 claims", selfSigned("issuer: a, claims: {a: x, b: x, c: x, d: x, e: x, f: x, g: x, h: x, i: x}"),
			"credential.serviceToken.claims holds 9 claims, and the limit is 8. Keep the ones the API needs"},
		{"9 claims with a bad name and an empty value", selfSigned("issuer: a, claims: {'a b': x, b: '', c: x, d: x, e: x, f: x, g: x, h: x, i: x}"),
			"credential.serviceToken.claims holds 9 claims, and the limit is 8. Keep the ones the API needs"},
		{"a claim name of 128 characters", selfSigned("issuer: a, claims: {" + long(128) + ": x}"), ""},
		{"a claim name of 129 characters", selfSigned("issuer: a, claims: {" + long(129) + ": x}"), `credential.serviceToken.claims names "` + long(61) + `"...` + badName},
		{"a claim name that is an address", selfSigned("issuer: a, claims: {'https://example.com/tenant': x}"), ""},
		{"a claim name with a space", selfSigned("issuer: a, claims: {'a b': x}"), `credential.serviceToken.claims names "a b"` + badName},
		{"a claim name with a quote", selfSigned(`issuer: a, claims: {'a"b': x}`), `credential.serviceToken.claims names "a\"b"` + badName},
		{"a claim name with a backslash", selfSigned(`issuer: a, claims: {'a\b': x}`), `credential.serviceToken.claims names "a\\b"` + badName},
		{"a claim name outside ASCII", selfSigned("issuer: a, claims: {'\u00e4': x}"), "credential.serviceToken.claims names \"\u00e4\"" + badName},
		{"an empty claim name", selfSigned("issuer: a, claims: {'': x}"), `credential.serviceToken.claims names ""` + badName},
		{"a claim name in another case than one Straza writes", selfSigned("issuer: a, claims: {ISS: x}"), ""},
		{"an empty claim value", selfSigned("issuer: a, claims: {bid: ''}"), "credential.serviceToken.claims.bid is empty. Write the value the API expects, or remove it"},
		{"a claim with no value", selfSigned("issuer: a, claims: {bid: }"), "credential.serviceToken.claims.bid is empty. Write the value the API expects, or remove it"},
		{"a claim value of 256 characters", selfSigned("issuer: a, claims: {bid: " + long(256) + "}"), ""},
		{"a claim value of 257 characters", selfSigned("issuer: a, claims: {bid: " + long(257) + "}"), of(tooLong, "claims.bid")},
		{"a claim value with a line break", selfSigned(`issuer: a, claims: {bid: "a\nb"}`),
			"credential.serviceToken.claims.bid holds a line break, which a value on one line cannot hold. Remove it"},
		{"a claim value with a mark nobody sees", selfSigned(`issuer: a, claims: {bid: "a\u200bb"}`),
			"credential.serviceToken.claims.bid holds the invisible character U+200B, which a reviewer cannot see. Remove it"},
	}
	// The parser reads a member that is written empty as absent, where the
	// schema asks for one character or for no member at all.
	empty := []row{{"an empty tokenUrl, clientId and scopes", selfSigned("issuer: a, tokenUrl: '', clientId: '', scopes: []"), ""}}
	for _, name := range []string{"iss", "sub", "aud", "iat", "exp", "nbf", "jti"} {
		rows = append(rows, row{"the claim " + name, selfSigned("issuer: a, claims: {" + name + ": x}"), of(reserved, name)})
	}
	for _, m := range []string{"keyId", "issuer", "subject", "audience"} {
		// Each document names an issuer, so its one fault is the member's.
		at := func(value string) string {
			if m == "issuer" {
				return selfSigned("issuer: " + value)
			}
			return selfSigned("issuer: a, " + m + ": " + value)
		}
		rows = append(rows,
			row{m + " of 1 character", at("x"), ""},
			row{m + " of 256 characters", at(long(256)), ""},
			row{m + " of 257 characters", at(long(257)), of(tooLong, m)},
			row{m + " of 256 characters of two bytes", at(strings.Repeat("\u00e4", 256)), ""},
			row{m + " with a line break", at(`"a\nb"`), "credential.serviceToken." + m + " holds a line break, which a value on one line cannot hold. Remove it"},
			row{m + " with a tab", at(`"a\tb"`), "credential.serviceToken." + m + " holds a tab, which a value on one line cannot hold. Remove it"},
			row{m + " with a mark nobody sees", at(`"a\u200bb"`), "credential.serviceToken." + m + " holds the invisible character U+200B, which a reviewer cannot see. Remove it"},
			row{m + " that turns the text around", at(`"a\u202eb"`), "credential.serviceToken." + m + " holds the invisible character U+202E, which a reviewer cannot see. Remove it"},
		)
	}
	for _, grant := range []string{"secret", "assertion"} {
		for m, value := range map[string]string{"keyId": "k", "issuer": "a", "claims": "{bid: x}"} {
			none := "''"
			if m == "claims" {
				none = "{}"
			}
			rows = append(rows, row{m + " with grant " + grant, grantDoc(grant, tradedAt+", "+m+": "+value), of(signOnly, m)})
			empty = append(empty, row{"an empty " + m + " with grant " + grant, grantDoc(grant, tradedAt+", "+m+": "+none), ""})
		}
		rows = append(rows, row{"9 claims with grant " + grant, grantDoc(grant, tradedAt+", claims: {a: x, b: x, c: x, d: x, e: x, f: x, g: x, h: x, i: x}"), of(signOnly, "claims")},
			row{"a keyId over the limit with grant " + grant, grantDoc(grant, tradedAt+", keyId: "+long(257)), of(signOnly, "keyId")})
	}
	for _, m := range []string{"subject", "audience"} {
		empty = append(empty, row{"an empty " + m + " with grant secret", grantDoc("secret", tradedAt+", "+m+": ''"), ""})
		rows = append(rows,
			row{m + " with grant secret", grantDoc("secret", tradedAt+", "+m+": a"), of(noSecret, m)},
			row{m + " over the limit with grant secret", grantDoc("secret", tradedAt+", "+m+": "+long(257)), of(noSecret, m)},
			row{m + " of 257 characters with grant assertion", grantDoc("assertion", tradedAt+", "+m+": "+long(257)), of(tooLong, m)},
			row{m + " with a line break and grant assertion", grantDoc("assertion", tradedAt+", "+m+`: "a\nb"`), "credential.serviceToken." + m + " holds a line break, which a value on one line cannot hold. Remove it"})
	}
	for i, tc := range append(rows, empty...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(tc.doc))
			if wantSchema := tc.want == "" && i < len(rows); schemaTakes(t, tc.doc) != wantSchema {
				t.Errorf("the schema takes the document: %v, want %v", !wantSchema, wantSchema)
			}
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Parse refused: %v", err)
				}
				reopens(t, tc.doc, "service_token")
				return
			}
			if want := `invalid App "api": ` + tc.want; err == nil || !strings.HasSuffix(err.Error(), want) || strings.Count(err.Error(), "credential.serviceToken") != 1 {
				t.Errorf("Parse err = %v\nwant the one sentence %q", err, tc.want)
			}
		})
	}
}

// TestServiceTokenGrantQuestions pins the two questions every caller asks of
// a serviceToken block, for each grant, for one that is not known, and for
// servers that have no such token.
func TestServiceTokenGrantQuestions(t *testing.T) {
	t.Parallel()
	for grant, want := range map[string][2]bool{
		"secret": {false, false}, "assertion": {true, false}, "self_signed": {true, true}, "": {false, false}, "other": {false, false},
	} {
		st := ServiceTokenSpec{Grant: grant}
		if got := [2]bool{st.TakesKey(), st.SignsItself()}; got != want {
			t.Errorf("the grant %q takes a key and signs itself: %v, want %v", grant, got, want)
		}
	}
	block := &ServiceTokenSpec{Grant: "assertion"}
	for _, tc := range []struct {
		name string
		cred *CredentialSpec
		want ServiceTokenSpec
	}{
		{"no credential", nil, ServiceTokenSpec{}},
		{"kind static", &CredentialSpec{Kind: CredentialStatic}, ServiceTokenSpec{}},
		{"kind static beside a block", &CredentialSpec{Kind: CredentialStatic, ServiceToken: block}, ServiceTokenSpec{}},
		{"kind service_token without its block", &CredentialSpec{Kind: CredentialServiceToken}, ServiceTokenSpec{}},
		{"kind service_token", &CredentialSpec{Kind: CredentialServiceToken, ServiceToken: block}, *block},
	} {
		if got := (Manifest{Straza: Extensions{Credential: tc.cred}}).ServiceToken(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s answers the block %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestServiceTokenStoredForm pins the bytes a serviceToken block is stored
// as. A manifest stored before the members of a signed token existed reads
// and writes back byte for byte, a self_signed block stores no member that
// belongs to a token address, and an assertion stores the two it may name.
func TestServiceTokenStoredForm(t *testing.T) {
	t.Parallel()
	const today = `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"api"},"server":{"name":"example/api","version":"1.0.0"},` +
		`"straza":{"runtime":{"kind":"rest","rest":{"baseUrl":"https://api.example.com","tools":[{"name":"items_get","access":"read","description":"Gets an item.",` +
		`"request":{"method":"GET","path":"/items/{id}"},"params":{"id":{"in":"path","type":"string","required":true}}}]}},` +
		`"credential":{"kind":"service_token","serviceToken":BLOCK},"exposure":{"tools":["*"]}}}`
	for _, block := range []string{
		`{"grant":"secret","tokenUrl":"https://login.example.com/token","clientId":"c1"}`,
		`{"grant":"secret","tokenUrl":"https://login.example.com/token","clientId":"c1","scopes":["a","b"]}`,
		`{"grant":"assertion","tokenUrl":"https://login.example.com/token","clientId":"c1","scopes":["a"]}`,
	} {
		stored := strings.Replace(today, "BLOCK", block, 1)
		m, err := FromJSON(stored)
		if err != nil {
			t.Fatal(err)
		}
		if again := storedJSON(t, m); again != stored {
			t.Errorf("a stored manifest writes back\n%s\nwant\n%s", again, stored)
		}
	}
	for _, tc := range []struct{ name, doc, want string }{
		{"a self_signed block", selfSigned("audience: d, subject: c, issuer: b, keyId: a, claims: {z: 1, bid: x}, tokenUrl: '', clientId: '', scopes: []"),
			`"serviceToken":{"grant":"self_signed","keyId":"a","issuer":"b","subject":"c","audience":"d","claims":{"bid":"x","z":"1"}}`},
		{"empty members", selfSigned("issuer: b, keyId: '', subject: '', audience: '', claims: {}"), `"serviceToken":{"grant":"self_signed","issuer":"b"}`},
		{"an assertion", grantDoc("assertion", tradedAt+", subject: s, audience: a"),
			`"serviceToken":{"grant":"assertion","tokenUrl":"https://login.example.com/token","clientId":"c1","subject":"s","audience":"a"}`},
	} {
		t.Run(tc.name, func(t *testing.T) { reopens(t, tc.doc, tc.want) })
	}
}
