package drafts

import (
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
)

// takesKey reports whether the stored secret of app is a private key, which
// Straza only signs with and never sends.
func (app App) takesKey() bool {
	return app.Credential == credentialServiceToken && (app.TokenGrant == grantAssertion || app.TokenGrant == grantSelfSigned)
}

// signsItself reports whether Straza signs the token of app itself and asks
// no token address for it.
func (app App) signsItself() bool {
	return app.Credential == credentialServiceToken && app.TokenGrant == grantSelfSigned
}

// tokenSignedRisk answers server.token-signed when Straza comes to sign the
// tokens of the server name itself: a new server, or one that had another
// credential kind or another grant. A key stored for an assertion signs at
// once, so the words after say whose token it is, and the words before say
// the same of a token traded for an assertion, with its scopes.
func tokenSignedRisk(name string, live App, had bool, next App) []Finding {
	if !next.signsItself() || (had && live.signsItself()) {
		return nil
	}
	host, before := normHost(next.URL), ""
	switch {
	case had && live.Credential == credentialServiceToken:
		before = live.TokenGrant + " " + normHost(live.TokenURL)
		if live.takesKey() {
			var scopes []string
			for _, s := range sortedCopy(live.TokenScopes) {
				scopes = append(scopes, tokenWords(s))
			}
			before += partWords(append([]tokenPart{{"scopes", strings.Join(scopes, ", ")}}, live.tokenParts()...))
		}
	case had:
		before = live.Credential
	}
	return []Finding{risk(codeTokenSigned, "App/"+name, "",
		fmt.Sprintf("Straza will sign its own tokens for %s with the stored private key and send them to %s, which it does not do today.", name, host),
		before, grantSelfSigned+" "+host+partWords(next.tokenParts()))}
}

// tokenPart is one part of a token's identity as a line shows it: its word
// and its value, "" for none.
type tokenPart struct{ word, value string }

// tokenParts answers the parts that say whose token the token of app is, in
// the order a line shows them.
func (app App) tokenParts() []tokenPart {
	return []tokenPart{
		{"key ID", tokenWords(app.TokenKeyID)},
		{"issuer", tokenWords(app.TokenIssuer)},
		{"subject", tokenWords(app.TokenSubject)},
		{"audience", tokenWords(app.TokenAudience)},
		{tokenClaimsWord, claimWords(app.TokenClaims)},
	}
}

// tokenClaimsWord is the word of the part that holds a token's claims.
const tokenClaimsWord = "claims"

// partWords spells the parts that have a value, each behind a comma.
func partWords(parts []tokenPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.value != "" {
			b.WriteString(", " + p.word + " " + p.value)
		}
	}
	return b.String()
}

// tokenIdentityRisk answers server.token-identity when a live server whose
// token a private key signs keeps its grant and changes whose token it is:
// the key ID, the issuer, the subject, the audience or the claims. The words
// before and after hold the values of what changes. It answers it as well
// when a new server, whose live is empty, or one with another credential
// comes to a token traded for an assertion that names a subject, because that
// token acts for the subject and not for the server's own client.
func tokenIdentityRisk(name string, live, next App) []Finding {
	if !next.takesKey() {
		return nil
	}
	if !live.takesKey() || live.TokenGrant != next.TokenGrant {
		if next.signsItself() || next.TokenSubject == "" {
			return nil
		}
		subject := tokenWords(next.TokenSubject)
		return []Finding{risk(codeTokenIdentity, "App/"+name, "", fmt.Sprintf("The token of %s will act for %s.", name, subject), "", "subject "+subject)}
	}
	var changed []string
	var was, is []tokenPart
	after := next.tokenParts()
	for i, p := range live.tokenParts() {
		if p == after[i] && (p.word != tokenClaimsWord || maps.Equal(live.TokenClaims, next.TokenClaims)) {
			continue
		}
		word := p.word
		if word == tokenClaimsWord {
			word = "other " + word // the last part, and the one that is many
		} else if len(changed) == 0 {
			word = "another " + word
		}
		changed, was, is = append(changed, word), append(was, p), append(is, after[i])
	}
	if len(changed) == 0 {
		return nil
	}
	sentence := "Straza will ask for the token of %s with %s."
	if next.signsItself() {
		sentence = "Straza will sign the tokens of %s with %s."
	}
	return []Finding{risk(codeTokenIdentity, "App/"+name, "", fmt.Sprintf(sentence, name, listWords(changed, "and")),
		strings.TrimPrefix(partWords(was), ", "), strings.TrimPrefix(partWords(is), ", "))}
}

// plainTokenRe matches a value that stands in a line as it is, because it
// holds nothing that parts one value from the next there.
var plainTokenRe = regexp.MustCompile(`^[\x21\x23-\x2B\x2D-\x3A\x3C-\x7E]*$`)

// tokenWords is the value v of a token's identity as a line shows it: as it
// is, or in quotes when it could pass for more than one value.
func tokenWords(v string) string {
	if plainTokenRe.MatchString(v) {
		return v
	}
	return strconv.Quote(v)
}

// claimWords spells the fixed claims of a token by name, each as
// name=value, or "" for none. A name that holds an equals sign stands in
// quotes, as one that could pass for more than one value does.
func claimWords(claims map[string]string) string {
	words := make([]string, 0, len(claims))
	for _, name := range sortedKeys(claims) {
		word := tokenWords(name)
		if strings.Contains(name, "=") {
			word = strconv.Quote(name)
		}
		words = append(words, word+"="+tokenWords(claims[name]))
	}
	return strings.Join(words, ", ")
}
