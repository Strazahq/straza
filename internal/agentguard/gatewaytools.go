package agentguard

import (
	"regexp"
	"strings"
)

// GatewayTools is a set of the tools that the Straza gateway listed, each in
// the one form in which a listed name and the name in a hook's event compare
// (gatewayToolKey).
type GatewayTools map[string]bool

// Add adds the tool that the gateway listed as name and reports whether it is
// new.
func (t GatewayTools) Add(name string) bool {
	key := gatewayToolKey(name)
	if t[key] {
		return false
	}
	t[key] = true
	return true
}

// Has reports whether t holds the tool of an event with app and toolName, as
// Normalize split them. A name that ends with a hash of Codex is held against
// the part in front of the hash: it is a listed name whole, or the start of a
// longer one where the called name is long enough to be a shortened one.
func (t GatewayTools) Has(app, toolName string) bool {
	called := gatewayToolKey(app + "__" + toolName)
	if t[called] {
		return true
	}
	at := codexHash.FindStringIndex(called)
	if at == nil {
		return false
	}
	start := called[:at[0]]
	if t[start] {
		return true
	}
	if len(called) < codexShortened {
		return false
	}
	for key := range t {
		if len(key) > len(called) && strings.HasPrefix(key, start) {
			return true
		}
	}
	return false
}

// codexHash matches the end that Codex gives a name it shortened, and a name
// that two tools of a server would share once Codex rewrote them: "_" and the
// first 12 hex digits of a SHA-1. What that SHA-1 covers differs between
// releases of Codex, so nothing here computes it.
var codexHash = regexp.MustCompile(`_[0-9a-f]{12}$`)

// codexShortened is the least length of a shortened name without its prefix.
// Codex 0.146 cuts the whole name at 64 bytes and 0.171 at 128.
const codexShortened = 64 - len("mcp__"+mcpServerName+"__")

// gatewayToolKey returns name, a tool of the gateway, as every harness's
// spelling of it compares: with "_" for each character that is no ASCII
// letter, digit or "_", as Codex shows it to its model, and without the
// "straza__" in front of the gateway's own tools. splitGatewayTool answers the
// app straza for those and for a name with no app, so an event does not say
// which of the two it was.
func gatewayToolKey(name string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r == '_', '0' <= r && r <= '9', 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z':
			return r
		}
		return '_'
	}, name)
	return strings.TrimPrefix(clean, mcpServerName+"__")
}
