package agentguard

import (
	"encoding/json"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// ServedToolNames answers the table of harness tool names that strazad puts
// into every policy snapshot, made of the embedded dialects. A dialect
// whose tool name key carries a canonical kind, as the python kit's does,
// has no entry: its names are Straza's own and no release of a harness
// renames them.
func ServedToolNames() (policy.ToolNames, error) {
	all, err := LoadAdapters()
	if err != nil {
		return nil, err
	}
	out := policy.ToolNames{}
	for harness, a := range all {
		if a.Fields.NativeTool != "" {
			continue
		}
		table := policy.HarnessToolNames{Kinds: map[string]string{}}
		for name, kind := range a.Tools {
			table.Kinds[name] = kind
			if own, ok := a.ToolInputs[name]; ok {
				if table.Inputs == nil {
					table.Inputs = map[string]policy.ToolInputKeys{}
				}
				table.Inputs[name] = policy.ToolInputKeys{Command: own["command"], Paths: own["paths"]}
			}
		}
		out[harness] = table
	}
	return out, nil
}

// inputKeys answers the input keys of the tool name of kind: the entry
// under the tool's own name, and without one the entry of its kind.
func (a *Adapter) inputKeys(name, kind string) policy.ToolInputKeys {
	spec, ok := a.ToolInputs[name]
	if !ok {
		spec = a.ToolInputs[kind]
	}
	return policy.ToolInputKeys{Command: spec["command"], Paths: spec["paths"]}
}

// readAs makes n the call of a harness's own tool native read as kind: the
// command and the paths that keys name in input, the interpreter the
// command invokes, the tool's own name and its input cut for the record.
// text is the whole input as JSON, nil when the harness sent none, and
// input holds at least the members keys name. Normalize reads every tool of
// the compiled table with it and ReadServed every tool of a snapshot's, so
// a call gets one approval key whichever table knew its name.
func (n *Normalized) readAs(kind, native string, keys policy.ToolInputKeys, input map[string]any, text []byte) {
	n.Event.Tool, n.NativeTool = kind, native
	extractToolInput(&n.Event, keys, input)
	// The same detector strazad runs on an untagged event, so the tags of
	// the two sides cannot drift (spec/hook-profile interpreter).
	if kind == policy.ToolShellExec {
		n.Event.Interpreter = policy.DetectInterpreter(n.Event.Command, n.Event.Argv)
	}
	// A classified local tool's input travels beside the event, for the
	// record and for the approval key of a file, fetch or subagent call,
	// which binds the digest of the whole input. On the event the key of a
	// shell command would bind it, and the ticket that approval_request opens
	// for a described command, keyed on the command, would never match the
	// real call. It is shortened here, because a written file can be longer
	// than the decide request strazad reads.
	if text != nil {
		kept, hash := CutArguments(text)
		n.ToolInput = &localapi.ToolInput{Text: kept, Hash: hash}
	}
}

// ReadServed answers req, the decide request of a tool the client did not
// classify, read as the kind that table, the policy snapshot's table of
// this harness, gives the tool's name. It is the request a client with the
// name in its own table sends. ok is false, and req comes back as it was,
// for a name a knows itself, which is never read another way, for a name
// table does not hold, for a call the gateway decides, for a tool of the
// python kit, whose own name is not the name a table is keyed by, and for
// an input that is not a JSON object, because its command could not be told.
func (a *Adapter) ReadServed(table policy.HarnessToolNames, req localapi.DecideRequest) (localapi.DecideRequest, bool) {
	name := req.Event.ToolName
	kind, served := table.Kinds[name]
	if _, known := a.Tools[name]; known || !served || req.Event.Tool != policy.ToolOther || req.GatewayProxied || a.Fields.NativeTool != "" {
		return req, false
	}
	keys, own := table.Inputs[name]
	if !own {
		keys = a.inputKeys(name, kind)
	}
	input, ok := membersOf(req.Event.Args, keys)
	if !ok {
		return req, false
	}
	n := Normalized{Event: policy.Event{Kind: req.Event.Kind, Workspace: req.Event.Workspace}}
	n.readAs(kind, name, keys, input, req.Event.Args)
	n.Event.NativeTool = n.NativeTool
	req.Event, req.NativeTool, req.ToolInput = n.Event, n.NativeTool, n.ToolInput
	return req, true
}

// membersOf decodes the members of args that keys name. It leaves the rest
// as text, so an input of many small values costs the service no more
// memory than the request that carried it. It answers false for args that
// are not a JSON object, and nothing with true for no args.
func membersOf(args json.RawMessage, keys policy.ToolInputKeys) (map[string]any, bool) {
	if args == nil {
		return nil, true
	}
	var all map[string]json.RawMessage
	if json.Unmarshal(args, &all) != nil || all == nil {
		return nil, false
	}
	out := map[string]any{}
	for _, list := range [][]string{keys.Command, keys.Paths} {
		for _, key := range list {
			if raw, ok := all[key]; ok {
				var v any
				if json.Unmarshal(raw, &v) != nil {
					return nil, false
				}
				out[key] = v
			}
		}
	}
	return out, true
}
