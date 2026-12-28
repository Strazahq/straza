package drafts

import (
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// tokenIssuerPath is the issuer of a token that Straza signs itself.
const tokenIssuerPath = "straza.credential.serviceToken.issuer" // #nosec G101 -- a field path, not a credential

// tokenAddressPaths are the fields of a service_token server that say where
// its token comes from, who issues it and whom it is for. Each is often an
// address with a generated id, such as one of Okta's, and that address
// authenticates nothing by itself: a provider asks for the client secret or
// for a signature of the private key.
var tokenAddressPaths = [...]string{
	"straza.credential.serviceToken.tokenUrl", // #nosec G101 -- a field path, not a credential
	tokenIssuerPath,
	"straza.credential.serviceToken.audience",
}

// tokenAddresses holds the addresses the walk of a document spared, by the
// field in tokenAddressPaths they fill, "" for a field with none.
type tokenAddresses [len(tokenAddressPaths)]string

// spares reports whether u, an address found in a text, is one of a. The
// brace that closes a mapping on one line, and a quote before it, stand
// inside u as redact.URLPattern finds it, and are no part of the address.
func (a tokenAddresses) spares(u string) bool {
	return slices.Contains(a[:], strings.TrimRight(u, "'}"))
}

// keyPrintRe matches the issuer Snowflake asks for: the account and the
// user, then the SHA-256 of the user's public key in base64. One print in
// 4096 starts with two slashes, and the text then reads as an address. The
// print of a public key is no secret, and any other print passes the scan
// without this form, so the form hides nothing that passed before.
var keyPrintRe = regexp.MustCompile(`^[^\s:/]+\.SHA256:[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$`)

// tokenAddress reads the string node n with secretPasswords, which keeps
// the credential shapes and the user information, when it fills one of
// tokenAddressPaths with one address, or the issuer with Snowflake's form,
// and reports whether it did. The scan keeps the address, so the raw
// reading and the draft view spare it as well. A value with a query, a
// fragment or more text is not spared: it can carry a secret, and this scan
// also reads text that no manifest check has seen.
func (s *secretScan) tokenAddress(n *yaml.Node) bool {
	field := slices.IndexFunc(tokenAddressPaths[:], s.at)
	if field < 0 || strings.ContainsAny(n.Value, "?#") {
		return false
	}
	u := secretURLRe.FindString(n.Value)
	keyPrint := tokenAddressPaths[field] == tokenIssuerPath && keyPrintRe.MatchString(n.Value)
	if u == "" || (u != n.Value && !keyPrint) {
		return false
	}
	s.spared[field] = u
	for _, r := range secretTextRules(n.Value, secretPasswords) {
		s.add(atPath, 0, n, r)
	}
	return true
}

// lineRules reads one line with the rules of set, as secretTextRules does,
// except that an address the walk spared is read with secretPasswords.
// Every other address and every other rule on the line read as
// secretTextRules reads them.
func (s *secretScan) lineRules(line string, set secretRuleSet) []secretRule {
	if set != secretAddresses || s.spared == (tokenAddresses{}) {
		return secretTextRules(line, set)
	}
	out := secretTextRules(line, secretShapesOnly)
	if len(secretFreeValues(line)) > 0 {
		out = append(out, secretAfterWord)
	}
	for _, u := range secretURLRe.FindAllString(line, -1) {
		read := set
		if s.spared.spares(u) {
			read = secretPasswords
		}
		rules, _ := secretAddress(u, read)
		out = append(out, rules...)
	}
	return out
}
