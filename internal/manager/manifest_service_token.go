package manager

import (
	"maps"
	"regexp"
	"slices"
	"unicode/utf8"
)

// The grants of credential.serviceToken: the client secret sent to the
// token address, a request signed with a private key and traded there, and
// a token that Straza signs itself and that no address issues.
const (
	grantSecret     = "secret" // #nosec G101 -- a grant's name, not a credential
	grantAssertion  = "assertion"
	grantSelfSigned = "self_signed"
)

// The limits of the members that name the token of a service_token server.
const (
	maxTokenText   = 256
	maxTokenClaims = 8
)

var (
	// claimNameRe is the form of a claim's name under serviceToken.claims.
	claimNameRe = regexp.MustCompile(`^[\x21\x23-\x5B\x5D-\x7E]{1,128}$`)
	// writtenClaims are the claims Straza writes itself, or never.
	writtenClaims = []string{"iss", "sub", "aud", "iat", "exp", "nbf", "jti"}
)

// ServiceTokenSpec is the credential.serviceToken block: the grant with
// which Straza gets the server's own token at the token address, or signs
// it. KeyID, Issuer and Claims belong to a token that Straza signs itself,
// and Subject and Audience to that and to a signed request for a token.
type ServiceTokenSpec struct {
	Grant    string            `yaml:"grant" json:"grant"`
	TokenURL string            `yaml:"tokenUrl,omitempty" json:"tokenUrl,omitempty"`
	ClientID string            `yaml:"clientId,omitempty" json:"clientId,omitempty"`
	Scopes   []string          `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	KeyID    string            `yaml:"keyId,omitempty" json:"keyId,omitempty"`
	Issuer   string            `yaml:"issuer,omitempty" json:"issuer,omitempty"`
	Subject  string            `yaml:"subject,omitempty" json:"subject,omitempty"`
	Audience string            `yaml:"audience,omitempty" json:"audience,omitempty"`
	Claims   map[string]string `yaml:"claims,omitempty" json:"claims,omitempty"`
}

// TakesKey reports whether the stored secret is a private key, which Straza
// only signs with and never sends.
func (s ServiceTokenSpec) TakesKey() bool {
	return s.Grant == grantAssertion || s.Grant == grantSelfSigned
}

// SignsItself reports whether Straza signs the token itself and asks no
// token address for it.
func (s ServiceTokenSpec) SignsItself() bool { return s.Grant == grantSelfSigned }

// ServiceToken answers the serviceToken block of a server whose credential
// kind is service_token, and the zero block, which takes no key, for every
// other server.
func (m Manifest) ServiceToken() ServiceTokenSpec {
	if c := m.Straza.Credential; c != nil && c.Kind == CredentialServiceToken && c.ServiceToken != nil {
		return *c.ServiceToken
	}
	return ServiceTokenSpec{}
}

// tokenRole answers the role whose stored row a call reads that role let
// through: role, and none on a server that signs its own token, because its
// document names one key id and so takes one key for the whole server.
func (m Manifest) tokenRole(role string) string {
	if m.ServiceToken().SignsItself() {
		return ""
	}
	return role
}

// validateServiceToken checks a credential of kind service_token against
// SPEC.md section 3 and stores the token address in canonical form.
func validateServiceToken(m *Manifest, fail func(string, ...any)) {
	c := m.Straza.Credential
	switch rk := m.Straza.Runtime.Kind; rk {
	case RuntimeCommand, RuntimeRemote, RuntimeOCI:
		fail("credential.kind service_token works on a rest runtime only, because Straza itself must make the call that carries the token. Use kind static on a %s runtime", rk)
	}
	if c.Inject != nil {
		fail("credential.kind service_token takes no inject block, because the token always travels as Authorization: Bearer. Remove credential.inject")
	}
	if c.OAuth != nil {
		fail("credential.oauth does not go with kind service_token, because Straza gets or signs the token itself, as credential.serviceToken says. Remove credential.oauth")
	}
	if c.Agents != "" {
		fail("credential.agents is only valid with kind oauth or token")
	}
	s := c.ServiceToken
	if s == nil {
		fail("credential.kind service_token needs credential.serviceToken, because Straza must know how to get the token. Add serviceToken with its grant: secret or assertion with tokenUrl and clientId, or self_signed with issuer or subject")
		return
	}
	if s.Grant != grantSecret && !s.TakesKey() {
		// The grant decides what the other members may hold, so nothing is
		// said about them before it is one Straza knows.
		fail("credential.serviceToken.grant is %s. Write secret when the identity provider takes the client secret, assertion when it takes a JWT signed with a private key, or self_signed when the API takes a token that Straza signs itself", quoteCut(s.Grant))
		return
	}
	validateTokenIdentity(s, fail)
	if s.SignsItself() {
		for _, m := range []struct {
			name string
			set  bool
		}{{"tokenUrl", s.TokenURL != ""}, {"clientId", s.ClientID != ""}, {"scopes", len(s.Scopes) > 0}} {
			if m.set {
				fail("credential.serviceToken.%s does not go with grant self_signed, because Straza signs the token itself and asks no token address. Remove it", m.name)
			}
		}
		s.Scopes = nil // stored as absent, so it reopens as absent
		return
	}
	if u, err := restURL(tokenURLWords, s.TokenURL, true); err != nil {
		fail("%v", err)
	} else {
		s.TokenURL = u
	}
	switch n := utf8.RuneCountInString(s.ClientID); {
	case n == 0:
		fail("credential.serviceToken.clientId is empty, so the identity provider would not know which client asks. Write the client id the provider issued")
	case n > 256:
		fail("credential.serviceToken.clientId is %d characters long, and the limit is 256. Write the client id the provider issued", n)
	default:
		if f := textFault(s.ClientID, true); f != "" {
			fail("credential.serviceToken.clientId %s. Remove it", f)
		}
	}
	switch n := len(s.Scopes); {
	case n == 0:
		s.Scopes = nil // stored as absent, so it reopens as absent
	case n > maxRestScopes:
		fail("credential.serviceToken.scopes lists %d scopes, and the limit is 32. Keep the scopes the tools need", n)
		return
	}
	// Only the first bad and the first repeated scope are reported.
	seen, bad, twice := map[string]bool{}, false, false
	for _, sc := range s.Scopes {
		switch {
		case !scopeRe.MatchString(sc):
			if !bad {
				fail("credential.serviceToken.scopes lists %s, which is not a scope. Write 1 to 256 printable ASCII characters without space, \" and \\", quoteCut(sc))
			}
			bad = true
		case seen[sc] && !twice:
			twice = true
			fail("credential.serviceToken.scopes lists %s twice. Keep one entry for it", sc)
		}
		seen[sc] = true
	}
}

// validateTokenIdentity checks the members of s that say whose token it is:
// which of them the grant takes, and what each may hold. A member that is
// written empty reads as absent, and one that the grant does not take gets
// that refusal alone.
func validateTokenIdentity(s *ServiceTokenSpec, fail func(string, ...any)) {
	if len(s.Claims) == 0 {
		s.Claims = nil // stored as absent, so it reopens as absent
	}
	for _, m := range []struct {
		name, value string
		traded      bool // the grant assertion takes it as well
	}{{"keyId", s.KeyID, false}, {"issuer", s.Issuer, false}, {"subject", s.Subject, true}, {"audience", s.Audience, true}} {
		switch {
		case m.value == "":
		case m.traded && !s.TakesKey():
			fail("credential.serviceToken.%s goes with the grants assertion and self_signed only. Remove it", m.name)
		case !m.traded && !s.SignsItself():
			fail("credential.serviceToken.%s goes with grant self_signed only. Remove it", m.name)
		default:
			validateTokenText(m.name, m.value, fail)
		}
	}
	switch {
	case !s.SignsItself():
		if s.Claims != nil {
			fail("credential.serviceToken.claims goes with grant self_signed only. Remove it")
		}
		return
	case s.Issuer == "" && s.Subject == "":
		fail("credential.serviceToken names no issuer and no subject, so the API could not tell whose token it is. Write issuer, subject or both, as the API's documentation says")
	}
	if n := len(s.Claims); n > maxTokenClaims {
		fail("credential.serviceToken.claims holds %d claims, and the limit is 8. Keep the ones the API needs", n)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(s.Claims)) {
		switch value := s.Claims[name]; {
		case !claimNameRe.MatchString(name):
			fail("credential.serviceToken.claims names %s, which is not a claim name. Write 1 to 128 printable ASCII characters without space, \" and \\", quoteCut(name))
		case slices.Contains(writtenClaims, name):
			fail("credential.serviceToken.claims names %s, which Straza writes itself. Use issuer, subject or audience, or remove it", name)
		case value == "":
			fail("credential.serviceToken.claims.%s is empty. Write the value the API expects, or remove it", name)
		default:
			validateTokenText("claims."+name, value, fail)
		}
	}
}

// validateTokenText checks value, the text of the member name of
// credential.serviceToken: 1 to maxTokenText characters on one line that a
// reviewer can see.
func validateTokenText(name, value string, fail func(string, ...any)) {
	if n := utf8.RuneCountInString(value); n > maxTokenText {
		fail("credential.serviceToken.%s is %d characters long, and the limit is 256. Write the value the API's documentation names", name, n)
	} else if f := textFault(value, true); f != "" {
		fail("credential.serviceToken.%s %s. Remove it", name, f)
	}
}
