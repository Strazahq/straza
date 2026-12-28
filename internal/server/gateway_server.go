package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
)

// serverCatalog is one proxied server's part of a tier-1 catalog: its
// catalog entries in catalog order, with their upstream _meta, whether the
// server's views are on, the views the manager serves for it, and the
// instructions text the manager serves for it, empty for none.
type serverCatalog struct {
	tools        []gwTool
	viewsOn      bool
	views        []manager.View
	instructions string
}

// serverScope is the reach of one request on a server's own endpoint,
// /mcp/{server}: the caller's tier-1 catalog and overlay, the server's part of
// that catalog, and the server's tools the caller can see, under the server's
// own names.
type serverScope struct {
	name    string
	tier1   *sessionCatalog
	overlay *catalogOverlay
	cat     *serverCatalog
	tools   []gwTool
}

// serverScopeFor resolves the endpoint of the server name for one caller.
// It returns nil when the caller's catalog, after the session's overlay hides
// the tools its policy denies, holds no tool of that server: an unknown
// server, a stopped one or one the caller's roles do not reach. It reads the
// same in-memory catalog and overlay as /mcp, never the database.
func (a *App) serverScopeFor(session string, sub policy.Subject, name string) *serverScope {
	tier1 := a.catalogFor(sub.Roles)
	sc := tier1.servers[name]
	if sc == nil {
		return nil
	}
	ov := a.overlayFor(session, sub, tier1)
	tools := serverTools(name, sc, ov)
	if len(tools) == 0 {
		return nil
	}
	return &serverScope{name: name, tier1: tier1, overlay: ov, cat: sc, tools: tools}
}

// serverTools lists one server's catalog entries for its own endpoint: the
// tools the overlay hides left out, the justification schemas swapped in,
// each entry renamed to the server's own tool name, and _meta kept verbatim.
// It builds fresh copies and never mutates the tier-1 entries.
func serverTools(name string, sc *serverCatalog, ov *catalogOverlay) []gwTool {
	out := make([]gwTool, 0, len(sc.tools))
	for _, t := range sc.tools {
		if ov.hidden[t.Name] {
			continue
		}
		if s, ok := ov.schemas[t.Name]; ok {
			t.InputSchema = s
		}
		t.Name = strings.TrimPrefix(t.Name, name+"__")
		out = append(out, t)
	}
	return out
}

// instructionsHead opens one server's block in the instructions of /mcp. It
// takes the server's name twice, the second time as the prefix buildCatalog
// gives the server's tools.
const instructionsHead = "The MCP server %s sends the instructions quoted below for its tools, whose names start with %s__:"

// gatewayInstructions answers the instructions of an initialize answer, empty
// for none. A server's own endpoint answers the server's text as it is. /mcp
// answers, in name order, one block for each server of the caller's catalog
// that has a text and of which the session's overlay leaves a tool, as
// serverScopeFor decides it: instructionsHead, then the text as
// quoteInstructions quotes it, with one empty line between blocks. Only the
// head lines stand unquoted, so a text cannot pass as another server's block
// or as Straza's own words. It reads the same in-memory catalog and overlay
// as tools/list, never the database.
func (a *App) gatewayInstructions(session string, sub policy.Subject, srv *serverScope) string {
	if srv != nil {
		return srv.cat.instructions
	}
	tier1 := a.catalogFor(sub.Roles)
	var names []string
	for name, sc := range tier1.servers {
		if sc.instructions != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	ov := a.overlayFor(session, sub, tier1)
	var blocks []string
	for _, name := range names {
		sc := tier1.servers[name]
		if quoted := quoteInstructions(sc.instructions); quoted != "" && len(serverTools(name, sc, ov)) > 0 {
			blocks = append(blocks, fmt.Sprintf(instructionsHead, name, name)+"\n"+quoted)
		}
	}
	return strings.Join(blocks, "\n\n")
}

// lineBreaks reads each line break Unicode makes mandatory as "\n", so no
// form of one starts a line that quoteInstructions leaves unquoted.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

// quoteInstructions answers text with its trailing line breaks dropped and
// each line after "> ", an empty line as ">". It answers "" for a text of
// line breaks alone.
func quoteInstructions(text string) string {
	text = strings.TrimRight(lineBreaks.Replace(text), "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

// catalogName is the catalog's namespaced name of the server's tool.
func (s *serverScope) catalogName(tool string) string {
	return s.name + "__" + tool
}

// target resolves a tool by the server's own name. A prefixed name, a
// built-in straza tool and a tool of another server are not found, because
// the target must name this server and this exact tool.
func (s *serverScope) target(tool string) (gwTarget, bool) {
	t, ok := s.tier1.targets[s.catalogName(tool)]
	return t, ok && t.app == s.name && t.tool == tool
}

// viewsOn reports whether the endpoint serves the server's views: a server
// endpoint of a server whose views are on. It is false on /mcp (nil scope).
func (s *serverScope) viewsOn() bool {
	return s != nil && s.cat.viewsOn
}

// notInCatalogMsg is the refusal of a server endpoint for a server the
// caller has no access row to, the same sentence for an unknown server and
// for one that exists, served or not, so the endpoint does not reveal which
// servers exist.
func notInCatalogMsg(name string) string {
	return fmt.Sprintf("Straza: no MCP server named %q is in your catalog. Check the name, or ask an administrator for access to it.", name)
}

// refuseServer answers any request on the endpoint of a server the caller's
// catalog does not hold with JSON-RPC error -32602 and notInCatalogMsg, the
// same for every name, or with unservedMsg when the caller has an access row
// to a server that is not ready. The error then carries the data notReady, by
// which a client knows that the same request can succeed later without a change
// on its side. A message without an id never reaches it,
// since handleMCPPost answers one before the server scope. A tools/call and
// a resources/read still leave one deny record whose reason is that
// sentence, as a probe of an unbound tool does on /mcp, so a sweep of server
// names reaches the SIEM. The server name and the tool name are the
// caller's, so the answer and the record quote both cut by cutUnresolved.
func (a *App) refuseServer(w http.ResponseWriter, r *http.Request, req rpcRequest, claims authn.Claims, sub policy.Subject, name string) {
	refusal := rpcError{Code: -32602, Message: a.unservedMsg(sub.Roles, name, req.Method == "tools/call")}
	name = cutUnresolved(name)
	if refusal.Message == "" {
		refusal.Message = notInCatalogMsg(name)
	} else {
		refusal.Data = map[string]bool{"notReady": true}
	}
	msg := refusal.Message
	switch req.Method {
	case "tools/call":
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &p)
		a.auditRefused(r.Context(), claims, policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolMCPCall, App: name, ToolName: cutUnresolved(p.Name)}, gwTarget{}, msg)
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &p)
		a.auditViewDenied(r.Context(), claims, name, p.URI, msg)
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": refusal})
}
