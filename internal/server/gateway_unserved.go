package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// The answers to a caller who has an access row to an MCP server that
// serves no tools now. Each takes the server's name. notRunMsg ends the
// answer to a call.
const (
	serverNoSecretMsg = "Straza: the MCP server %s has no stored secret yet, so its tools cannot be used. " + // #nosec G101 -- a refusal sentence, not a credential
		"Ask an administrator to store it in the console under MCP servers, then try again."
	serverPausedMsg = "Straza: an administrator paused the MCP server %s, so its tools cannot be used now. " +
		"Ask an administrator before you try again."
	serverUnreadMsg = "Straza: strazad could not get the tools of the MCP server %s, so they cannot be used now. Try again in a few minutes. " +
		"If it stays like this, ask an administrator to look at it in the console under MCP servers."
	serverNotRunningMsg = "Straza: the MCP server %s is not running, so its tools cannot be used now. Try again in a few minutes. " +
		"If it stays like this, ask an administrator to look at it in the console under MCP servers."
	notRunMsg = " This call did not run."
)

// unservedMsg says why the MCP server name serves a caller of roles no
// tools (manager.Unserved), and ends with notRunMsg when call says that the
// caller called a tool. It answers "" for a server that serves some, and for
// one the caller has no access row to, known or not, so that every endpoint
// goes on to answer those two alike and reveals no server's name. It reads
// the access rows and the server's state in memory now and not when the
// caller's catalog was built, because a catalog holds no paused server and
// is not built again when a server goes from one such state to another.
func (a *App) unservedMsg(roles []string, name string, call bool) string {
	bindings, _ := a.gateway.bindings.Load().([]gwBinding)
	if !slices.ContainsFunc(bindings, func(b gwBinding) bool { return b.App == name && slices.Contains(roles, b.Role) }) {
		return ""
	}
	msg := serverNotRunningMsg
	switch a.manager.Unserved(name) {
	case "":
		return ""
	case manager.UnservedPaused:
		msg = serverPausedMsg
	case manager.UnservedNoSecret:
		msg = serverNoSecretMsg
	case manager.UnservedUnread:
		msg = serverUnreadMsg
	}
	if call {
		msg += notRunMsg
	}
	return fmt.Sprintf(msg, name)
}

// unservedGitMsg is unservedMsg for the first server whose git upstream
// followed by a slash prefixes the URL upstream, and "" when no server that
// the caller of roles has access to says why it serves no git.
func (a *App) unservedGitMsg(roles []string, upstream string) string {
	bindings, _ := a.gateway.bindings.Load().([]gwBinding)
	for _, b := range bindings {
		if b.Git != "" && strings.HasPrefix(upstream, b.Git+"/") {
			if msg := a.unservedMsg(roles, b.App, false); msg != "" {
				return msg
			}
		}
	}
	return ""
}

// serverOf is the server that the call c names, by its endpoint, by the
// route that sent it, or by the part of a catalog name before "__".
func (c gatewayCall) serverOf() string {
	if c.srv != nil {
		return c.srv.name
	}
	if app, _, named := c.named(); named {
		return app
	}
	app, _, _ := strings.Cut(c.name, "__")
	return app
}

// gitUpstreamsOf is the git upstream of each server in apps whose stored
// manifest names one, by the server's name. A stopped server has no manifest
// in memory, so its access rows carry this.
func gitUpstreamsOf(apps []store.App) map[string]string {
	out := map[string]string{}
	for _, app := range apps {
		if !strings.Contains(app.Manifest, `"git"`) {
			continue
		}
		var doc struct {
			Straza struct {
				Git manager.GitSpec `json:"git"`
			} `json:"straza"`
		}
		if json.Unmarshal([]byte(app.Manifest), &doc) == nil && doc.Straza.Git.Upstream != "" {
			out[app.Name] = doc.Straza.Git.Upstream
		}
	}
	return out
}
