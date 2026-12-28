package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/strazahq/straza/internal/policy"
)

// Key format tags. The version and effective scope ride INSIDE the stored
// key string:
// every grant records its version by construction, lookups stay exact-match,
// and binding_scope for a stored row derives from the key with no migration.
const (
	keyPrefixV2Call  = "v2:call:sha256:"
	keyPrefixV2Tool  = "v2:tool:sha256:"
	keyPrefixV2Paths = "v2:paths:sha256:"
)

var errInputDigest = errors.New("approval: the input digest is not sha256: and 64 lowercase hex digits")

// EventKeyV2 computes the v2 fingerprint: a domain-separated digest whose
// scope is the concrete call (canonicalized mcp args / shell command), a tool
// and its paths, or the bare tool identity. binding is the rule's normalized
// approve.binding (call|tool), consulted for mcp.call events only. input is
// what the key binds of a classified tool's input, the zero Input when the
// client sent none, and only an event BindsInput reports reads it.
//
// Scope for mcp.call: binding tool gives tool; binding call with OBSERVED args
// ("{}" counts, it is the observed no-argument call) gives call; binding call
// with args never observed (nil: old client, argless dialect) degrades to
// tool, because the key must not pretend to bind what the server never saw.
// The degraded key equals the explicit binding:tool key for the same identity,
// and a tool-scoped grant authorizes any-args by explicit human decision, so
// the alias stays within what was approved. An error (ambiguous or malformed
// args, or a malformed input) means NO key exists, and callers deny fail-closed.
func EventKeyV2(ev policy.Event, binding string, input Input) (string, error) {
	return eventKey(ev, binding, Object{}, input)
}

// Input is what the key of a classified tool's call binds of the input its
// client sent beside the event. Shown is "sha256:" and the hex SHA-256 of
// the input text the server received, which its preview shows. Hash is the
// client's hash of the whole input when the client sent the text shortened,
// else "": the server cannot check it against a text it never received, so
// the key binds it beside Shown and never in its place.
type Input struct {
	Shown string
	Hash  string
}

// LocalCallKind reports whether tool is one of the five kinds whose key
// binds the call's paths or folder, its harness tool and its input:
// file.read, file.write, file.edit, net.fetch and task.spawn.
func LocalCallKind(tool string) bool {
	switch tool {
	case policy.ToolFileRead, policy.ToolFileWrite, policy.ToolFileEdit, policy.ToolNetFetch, policy.ToolTaskSpawn:
		return true
	}
	return false
}

// BindsInput reports whether an event's key binds the harness tool and the
// input digest: the five kinds of LocalCallKind, whose input the event does
// not carry, a shell event with no command and no argv, such as BashOutput
// or KillShell, and one of Codex's write_stdin. Its command is the text it
// types into a shell that already runs, and only the session_id of its input
// says which shell that is, so an approval of the text alone would also run
// it in another shell, or as a command of its own.
func BindsInput(ev policy.Event) bool {
	if ev.Tool == policy.ToolShellExec {
		return ev.Command == "" && len(ev.Argv) == 0 || ev.NativeTool == "write_stdin"
	}
	return LocalCallKind(ev.Tool)
}

// BoundPaths returns an event's paths as its key binds them, nil when it has
// none. A net.fetch path is an address and is kept as sent. A file path gets
// slashes for backslashes and a lowercase drive letter, is joined to the
// event's folder when it is relative and the folder is known, and has . and
// .. cleaned.
func BoundPaths(ev policy.Event) []string {
	if len(ev.Paths) == 0 {
		return nil
	}
	if ev.Tool == policy.ToolNetFetch {
		return slices.Clone(ev.Paths)
	}
	ws := slashed(ev.Workspace)
	out := make([]string, len(ev.Paths))
	for i, p := range ev.Paths {
		p = slashed(p)
		if !absPath(p) && ws != "" {
			p = strings.TrimSuffix(ws, "/") + "/" + p
		}
		out[i] = cleanPath(p)
	}
	return out
}

// ShownPaths returns an event's paths as an approval shows them. They are
// those of BoundPaths, except that a file path that holds a backslash or a
// .. shows as it was sent, behind its folder when it is relative, unless the
// call's folder is a Windows one. BoundPaths cleans both by text, but on a
// Mac or Linux client a backslash is part of a name and .. after a symlink
// leads somewhere else, so the cleaned path can name another file than the
// one the client writes.
func ShownPaths(ev policy.Event) []string {
	out := BoundPaths(ev)
	// The folder alone says that the client is a Windows one, because an
	// agent on a Linux client can start a path with // or C:.
	if ev.Tool == policy.ToolNetFetch || hasDrive(ev.Workspace) || strings.HasPrefix(ev.Workspace, `\\`) {
		return out
	}
	for i, p := range ev.Paths {
		if ev.Workspace != "" && !absPath(slashed(p)) {
			p = strings.TrimSuffix(ev.Workspace, "/") + "/" + p
		}
		if strings.Contains(p, `\`) || slices.Contains(strings.Split(p, "/"), "..") {
			out[i] = p
		}
	}
	return out
}

// slashed turns backslashes to slashes and lowercases a drive letter.
func slashed(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if hasDrive(p) {
		p = strings.ToLower(p[:1]) + p[1:]
	}
	return p
}

func hasDrive(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ('a' <= p[0] && p[0] <= 'z' || 'A' <= p[0] && p[0] <= 'Z')
}

// absPath reports whether a slashed path is absolute, from the root or from
// a drive's root.
func absPath(p string) bool {
	return strings.HasPrefix(p, "/") || hasDrive(p) && len(p) > 2 && p[2] == '/'
}

// cleanPath cleans . and .. of a slashed path. A UNC path keeps its two
// leading slashes, and .. stops at a drive's root as it does at /.
func cleanPath(p string) string {
	switch {
	case strings.HasPrefix(p, "//"):
		return "/" + path.Clean(p[1:])
	case hasDrive(p) && absPath(p):
		return p[:2] + path.Clean(p[2:])
	}
	return path.Clean(p)
}

// validDigest reports whether input is "sha256:" and 64 lowercase hex digits.
func validDigest(input string) bool {
	h, ok := strings.CutPrefix(input, "sha256:")
	return ok && len(h) == 64 && !strings.ContainsFunc(h, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	})
}

// Object is the object a call names, for the approval key: the server's
// pinned type and the value the call's argument carries.
type Object struct {
	Type  string `json:"type"`
	Value string `json:"value,omitempty"`
}

// EventKeyObject is EventKeyV2 with the object a call names, in both scopes,
// and with no input. A zero Object gives exactly EventKeyV2's key with no
// input, so stored grants keep matching.
func EventKeyObject(ev policy.Event, binding string, obj Object) (string, error) {
	return eventKey(ev, binding, obj, Input{})
}

// eventKey is the one key derivation. For an event BindsInput reports, the
// preimage also holds the harness tool, the input's digest and the client's
// hash when it sent one and, but for a shell event, the bound paths, plus
// the folder when no bound path names its target alone. Its tag is then call
// with an input, paths with paths or a folder and no input, and tool with
// neither. Those fields are omitempty, so every other event keeps, byte for
// byte, the key that earlier releases stored. An input with a hash and no
// digest has no key.
func eventKey(ev policy.Event, binding string, obj Object, in Input) (string, error) {
	scope := policy.ApproveBindingCall
	if ev.Tool == policy.ToolMCPCall && (binding == policy.ApproveBindingTool || (ev.Args == nil && ev.Command == "" && len(ev.Argv) == 0)) {
		scope = policy.ApproveBindingTool
	}

	pre := struct {
		V          int             `json:"v"`
		Binding    string          `json:"binding"`
		Tool       string          `json:"tool"`
		App        string          `json:"app"`
		ToolName   string          `json:"toolName"`
		Command    string          `json:"command"`
		Argv       []string        `json:"argv"`
		Args       json.RawMessage `json:"args"`
		Object     *Object         `json:"object,omitempty"`
		Paths      []string        `json:"paths,omitempty"`
		Workspace  string          `json:"workspace,omitempty"`
		NativeTool string          `json:"nativeTool,omitempty"`
		Input      string          `json:"input,omitempty"`
		InputHash  string          `json:"inputHash,omitempty"`
	}{V: 2, Binding: scope, Tool: ev.Tool, App: ev.App, ToolName: ev.ToolName}
	if obj != (Object{}) {
		pre.Object = &obj
	}

	if scope == policy.ApproveBindingCall {
		pre.Command, pre.Argv = ev.Command, ev.Argv
		canon, err := CanonicalArgs(ev.Args)
		if err != nil {
			return "", err
		}
		pre.Args = canon
	} else {
		pre.Args = json.RawMessage("{}")
	}

	if BindsInput(ev) {
		if in.Shown != "" && !validDigest(in.Shown) || in.Hash != "" && (in.Shown == "" || !validDigest(in.Hash)) {
			return "", errInputDigest
		}
		// The client's hash rides in its own field beside the digest of the
		// text the server received, so a shortened input never keys as a
		// whole one, and a hash cannot stand in for a text nobody saw.
		pre.NativeTool, pre.Input, pre.InputHash = ev.NativeTool, in.Shown, in.Hash
		if ev.Tool != policy.ToolShellExec {
			pre.Paths = BoundPaths(ev)
			folder := ev.Workspace != ""
			for _, p := range pre.Paths {
				if ev.Tool == policy.ToolNetFetch || absPath(p) {
					folder = false
				}
			}
			if folder {
				pre.Workspace = cleanPath(slashed(ev.Workspace))
			}
		}
		if in.Shown == "" {
			pre.Binding = policy.ApproveBindingTool
			if len(pre.Paths) > 0 || pre.Workspace != "" {
				pre.Binding = BindingPaths
			}
		}
	}

	prefix := keyPrefixV2Call
	switch pre.Binding {
	case policy.ApproveBindingTool:
		prefix = keyPrefixV2Tool
	case BindingPaths:
		prefix = keyPrefixV2Paths
	}

	b, err := json.Marshal(pre)
	if err != nil {
		return "", err // cannot happen (fixed fields, valid RawMessage); defensive
	}
	sum := sha256.Sum256(b)
	return prefix + hex.EncodeToString(sum[:]), nil
}
