package agentguard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// Normalized is a canonical event plus the session/harness metadata a hook
// invocation carries (spec/hook-profile canonical-event.schema.json).
type Normalized struct {
	Event          policy.Event
	HarnessName    string
	HarnessVersion string
	SessionID      string
	// NativeEvent is the harness-native hook event name (e.g. "UserPromptSubmit").
	// The response must echo it back as hookEventName (Claude Code rejects a
	// mismatch), and the canonical Kind can't reconstruct it (Stop and
	// SessionEnd both map to session.end), so it is carried verbatim.
	NativeEvent string
	// Capture inputs. Empty when the
	// dialect has no verified key for them; capture degrades to a no-op.
	Prompt         string // prompt.submit: the submitted text
	TranscriptPath string // harness transcript file (reply capture reads it)
	Reply          string // session.end: payload-borne model reply (preferred over the transcript when present)
	// Delegation attribution + capture inputs. AgentTranscriptPath is the
	// DELEGATE's own transcript, carried by subagent.stop, never derived from TranscriptPath, which
	// names the parent's file there (and flips to the child's at
	// SubagentStart on codex only: the pinned polarity divergence).
	AgentTranscriptPath string // subagent.stop: the delegate's own transcript file
	AgentReply          string // subagent.stop: payload-borne final message (fallback lane)
	AgentTurnID         string // subagent.stop: the delegate's turn that ended, where its own part of a forked transcript begins
	AgentID             string // delegate instance id, when the harness attributes the payload
	AgentType           string // delegate class: the capture tag ("capture, tagged")
	// NativeTool is the harness's own name of a classified local tool, such
	// as Bash. It travels beside the event on the decide request, so a rule
	// that names a tool keeps it after a release classifies the tool, while
	// the canonical event stays identical across dialects.
	NativeTool string
	// ToolInput is the input of a classified local tool, shortened to
	// ArgumentsMax by CutArguments, and nil when the harness sent none. It
	// travels beside the event as NativeTool does, for the audit record and
	// for the server's approval key, which binds its digest.
	ToolInput *localapi.ToolInput
	// GatewayProxied marks a tool call of an MCP server that the harness knows
	// as straza (mcp__straza__*, or a gemini mcp_context naming it), the name
	// the Straza gateway is registered under. It is a claim and no proof,
	// because a person can register any program under that name in codex and
	// gemini. So the service defers such a call only when the gateway listed
	// its tool to the window, and denies it otherwise. The gateway then
	// evaluates current policy server-side with the TRUE app/tool names it
	// serves, and the hook lane leaves the WHOLE decision to it (single gate):
	// codex hook payloads carry sanitized names the hook must not decide on.
	GatewayProxied bool
}

// DetectHarness picks the dialect from an explicit override, then env, then
// payload heuristics. Returns "" if undetermined.
func DetectHarness(override string, env map[string]string, payload map[string]any, adapters map[string]*Adapter) string {
	if override != "" {
		return override
	}
	// STRAZA_HARNESS names the dialect outright. Nothing straza installs
	// writes it: the conformance runner sets it per case, and a launcher for
	// a harness that sets no marker of its own can set it.
	if v := env["STRAZA_HARNESS"]; v != "" {
		return v
	}
	switch {
	case env["CLAUDE_CODE"] != "" || env["CLAUDECODE"] != "":
		return "claude-code"
	case env["CODEX_HARNESS"] != "" || env["CODEX_SANDBOX"] != "":
		return "codex"
	case env["GEMINI_CLI"] != "" || env["GOOGLE_ANTIGRAVITY"] != "":
		return "gemini"
	}
	// Heuristic: every dialect speaks snake_case now: shipping gemini
	// (hooks GA, mappings/gemini/v0.50.yaml) renamed the EVENTS instead
	// (BeforeTool/AfterAgent/…), so the event VALUE is the tell; the
	// gemini-only base field `timestamp` breaks the SessionStart/SessionEnd
	// tie. Legacy gemini/Antigravity used camelCase keys (workspaceDir).
	if v, ok := payload["hook_event_name"].(string); ok {
		if g := adapters["gemini"]; g != nil {
			_, inGemini := g.Events[v]
			inClaude := false
			if c := adapters["claude-code"]; c != nil {
				_, inClaude = c.Events[v]
			}
			if inGemini && (!inClaude || payload["timestamp"] != nil) {
				return "gemini"
			}
		}
		return "claude-code"
	}
	if _, ok := payload["workspaceDir"]; ok {
		return "gemini"
	}
	return ""
}

// eventName extracts the harness-native event name from the payload. The
// Claude/Codex family AND shipping gemini put it in "hook_event_name";
// legacy gemini/Antigravity used "event".
func eventName(payload map[string]any) string {
	for _, key := range []string{"hook_event_name", "event", "eventName", "hookEventName"} {
		if v, ok := payload[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// Normalize converts a raw hook payload into a canonical event using the
// dialect adapter. Unknown events/tools degrade to "other"
// rather than failing: a hook must always produce a decision.
func Normalize(a *Adapter, payload map[string]any) (Normalized, error) {
	native := eventName(payload)
	kind, ok := a.Events[native]
	if !ok {
		return Normalized{}, fmt.Errorf("agentguard: unmapped %s event %q", a.Harness, native)
	}

	n := Normalized{
		HarnessName:    a.Harness,
		HarnessVersion: strField(payload, "harness_version", "version"),
		SessionID:      strField(payload, a.Fields.SessionID, "session_id", "sessionId"),
		NativeEvent:    native,
	}
	if a.Fields.Prompt != "" {
		n.Prompt = strField(payload, a.Fields.Prompt)
	}
	if a.Fields.TranscriptPath != "" {
		n.TranscriptPath = strField(payload, a.Fields.TranscriptPath)
	}
	if a.Fields.PromptResponse != "" {
		n.Reply = strField(payload, a.Fields.PromptResponse)
	}
	if a.Fields.AgentTranscriptPath != "" {
		n.AgentTranscriptPath = strField(payload, a.Fields.AgentTranscriptPath)
	}
	if a.Fields.AgentReply != "" {
		n.AgentReply = strField(payload, a.Fields.AgentReply)
	}
	if a.Fields.AgentTurnID != "" {
		n.AgentTurnID = strField(payload, a.Fields.AgentTurnID)
	}
	if a.Fields.AgentID != "" {
		n.AgentID = strField(payload, a.Fields.AgentID)
	}
	if a.Fields.AgentType != "" {
		n.AgentType = strField(payload, a.Fields.AgentType)
	}
	ev := &n.Event
	ev.Kind, ev.Workspace = kind, strField(payload, a.Fields.Workspace, "cwd", "workspaceDir")

	// The pinned key first, then the cross-family snake_case spelling and
	// the legacy gemini/Antigravity camelCase one; payloads never carry a
	// conflicting alternate spelling, so the fallbacks are safe (same
	// pattern as SessionID/Workspace above).
	rawToolName := strField(payload, a.Fields.ToolName, "tool_name", "toolName")
	if rawToolName != "" {
		ev.Tool, ev.App, ev.ToolName = a.classifyTool(rawToolName)
		// The prefix on the RAW name says that the harness sends this call to
		// the server it knows as straza, recorded before the re-split discards
		// the prefix. Covers namespaced tools AND the gateway's own natives.
		n.GatewayProxied = strings.HasPrefix(rawToolName, "mcp__"+mcpServerName+"__")
		toolInput := mapField(payload, a.Fields.ToolInput, "tool_input", "args")
		// encoding/json marshals maps with sorted keys and ParsePayload
		// preserved number literals, so the bytes are deterministic. text
		// stays nil when the harness sent no input.
		text, err := json.Marshal(toolInput)
		if toolInput == nil || err != nil {
			text = nil
		}
		// The harness's own name of a local tool. The kit sends a canonical
		// kind as tool_name, so its dialect names the key that carries the
		// framework's name.
		native := rawToolName
		if a.Fields.NativeTool != "" {
			native = strField(payload, a.Fields.NativeTool)
		}
		native = cleanToolName(native)
		if ev.Tool != policy.ToolMCPCall && ev.Tool != policy.ToolOther {
			n.readAs(ev.Tool, native, a.inputKeys(rawToolName, ev.Tool), toolInput, text)
		}
		// A harness-provided server/tool split beats name parsing: gemini
		// names MCP tools mcp_<server>_<tool> with single underscores
		// (unsplittable) and ships the authoritative pair in mcp_context.
		if mc := mapField(payload, a.Fields.McpContext); mc != nil {
			if app, tn := strField(mc, "server_name"), strField(mc, "tool_name"); app != "" && tn != "" {
				if app == mcpServerName {
					n.GatewayProxied = true
				}
				app, tn = splitGatewayTool(app, tn)
				ev.Tool, ev.App, ev.ToolName = policy.ToolMCPCall, app, tn
				ev.Interpreter, n.NativeTool, n.ToolInput = "", "", nil
			}
		}
		// An unclassified tool keeps the harness's own name on the event, where
		// no kind describes it. readAs keeps a classified tool's beside it.
		if ev.Tool == policy.ToolOther {
			ev.ToolName = native
		}
		// mcp.call and other: forward the harness tool_input verbatim as the
		// canonical `args` attribute (spec/hook-profile); the server's approval
		// fingerprint binds it (v2, binding: call), and the audit record
		// keeps it. Runs AFTER the mcp_context re-attribution so a
		// gemini-named tool is already mcp.call here. Absent tool_input stays
		// nil = "args not observed", which the server keys as tool scope for
		// mcp.call.
		if ev.Tool == policy.ToolMCPCall || ev.Tool == policy.ToolOther {
			ev.Args = text
		}
	}
	return n, nil
}

// classifyTool maps a harness-native tool name to the canonical taxonomy.
// mcp__<app>__<tool> → mcp.call with app/tool parsed.
func (a *Adapter) classifyTool(name string) (tool, app, toolName string) {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		parts := strings.SplitN(rest, "__", 2)
		app = parts[0]
		if len(parts) == 2 {
			toolName = parts[1]
		}
		app, toolName = splitGatewayTool(app, toolName)
		return policy.ToolMCPCall, app, toolName
	}
	// For a classified tool the canonical event does not carry the
	// harness-native name: it is dialect-specific (Bash vs Shell vs
	// run_shell_command), and keeping it out is what makes cross-dialect
	// events identical. Normalize adds it back for other only.
	if canon, ok := a.Tools[name]; ok {
		return canon, "", ""
	}
	return policy.ToolOther, "", ""
}

// splitGatewayTool re-attributes a gateway-proxied MCP call to its real app.
// The Straza gateway registers as ONE MCP server (mcpServerName, the
// key `straza install` writes) whose tool names are namespaced
// <app>__<tool> (internal/server/catalog.go), so name-based classification
// lands on app="straza" + an unsplit tool, a vocabulary no policy grant
// uses. When the server key is the gateway registration and the inner name
// is namespaced, the split is exact: app names cannot contain underscores
// (manifest nameRe: lowercase alnum + hyphens), so the first "__" always
// terminates the app, mirroring the server's own catalog identity. An
// un-namespaced or degenerate inner name keeps the gateway identity: the
// documented defer-to-gateway posture (server-side enforcement still
// resolves it precisely via its target map).
func splitGatewayTool(app, toolName string) (string, string) {
	if app != mcpServerName {
		return app, toolName
	}
	if inner := strings.SplitN(toolName, "__", 2); len(inner) == 2 && inner[0] != "" && inner[1] != "" {
		return inner[0], inner[1]
	}
	return app, toolName
}

// extractToolInput pulls command/paths out of the harness tool_input under
// the keys of the tool.
func extractToolInput(ev *policy.Event, keys policy.ToolInputKeys, input map[string]any) {
	for _, key := range keys.Command {
		if v, ok := input[key].(string); ok && v != "" {
			ev.Command = v
			break
		}
	}
	for _, key := range keys.Paths {
		switch v := input[key].(type) {
		case string:
			if v != "" {
				ev.Paths = append(ev.Paths, v)
			}
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok && s != "" {
					ev.Paths = append(ev.Paths, s)
				}
			}
		}
		if len(ev.Paths) > 0 {
			break
		}
	}
}

// maxToolNameLen caps the harness tool name an event carries, because the
// name lands in a deny reason the model reads and in the audit record.
const maxToolNameLen = 128

// cleanToolName answers name when it is valid UTF-8 of at most
// maxToolNameLen bytes with no control or format character, and "" when it
// is not. A dropped name leaves the tool nameless, so it stays denied.
func cleanToolName(name string) string {
	if len(name) > maxToolNameLen || !utf8.ValidString(name) ||
		strings.IndexFunc(name, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }) >= 0 {
		return ""
	}
	return name
}

func strField(payload map[string]any, keys ...string) string {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if v, ok := payload[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func mapField(payload map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if v, ok := payload[k].(map[string]any); ok {
			return v
		}
	}
	return nil
}

// ParsePayload decodes a raw hook stdin body into a generic map. Numbers
// decode as json.Number (literal-preserving), not float64: the tool_input of
// an mcp.call or an unclassified tool is re-marshaled into Event.Args for
// the server-side approval fingerprint, and a float64 round-trip would
// mangle large-integer literals into a different canonical form than the
// gateway lane's raw bytes.
func ParsePayload(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("agentguard: parse payload: %w", err)
	}
	return m, nil
}
