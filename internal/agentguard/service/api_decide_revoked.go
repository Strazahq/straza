package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/policy"
)

// revokedIdentityReason is strazad's revokedIdentityMsg, its reason for a
// decision of a revoked user or device. revokedUnknownReason names no
// remedy, because a revoked session and a revoked user or device have
// different ones.
const (
	revokedIdentityReason = "Straza: this device or user has been revoked. Contact your administrator"
	revokedUnknownReason  = "Straza: this session's access has been revoked"
)

// revokedDecisionReason is the reason of the record of a call refused in a
// revoked window, by what shown, the refusal the agent reads, says of the
// revocation. strazad picks its reason by the kind of revocation, so a
// refusal that names a revoked or disabled user or device gets strazad's
// words for that kind. Any other refusal, a push's included, does not say
// what was revoked and gets revokedUnknownReason.
func revokedDecisionReason(shown string) string {
	if strings.Contains(shown, "device or user has been revoked") || strings.Contains(shown, "user is disabled") {
		return revokedIdentityReason
	}
	return revokedUnknownReason
}

// recordRevoked spools the record of req, which the service refused with
// shown because the server revoked s, the session of req's window. It is
// the record decideFor spools for a deny, under the rule revoked, and like
// decideFor it records only a tool call or a permission request. The
// record uploads under another live session of the account. With none, no
// drain empties the spool, so a loop of calls stops at its cap: a record
// past it is counted in the loss ledger and drops no older one. A prompt is
// counted there too when s's conversations are recorded, because the hook
// hands its text to the capture route only after a decision.
func (a *api) recordRevoked(c Caller, s Session, req localapi.DecideRequest, shown string) {
	switch req.Event.Kind {
	case policy.EventToolPre, policy.EventPermissionRequest:
	case policy.EventPromptSubmit:
		if l, ok := a.creds.(revokedCaptureLedger); ok && l.HeldCapture(s).Conversations {
			l.NoteRevokedCapture(c)
		}
		return
	default:
		return
	}
	req.Event.NativeTool = req.NativeTool
	d := policy.Decision{Effect: policy.EffectDeny, RuleID: "revoked", Reason: revokedDecisionReason(shown)}
	_ = a.creds.RecordWithinCap(c, "straza.audit.tool", toolRecord(s, s.SnapshotID, req, d))
}

// recordRefusedCall records r, a request of a bridge to the gateway that the
// service refused with shown because the server revoked s, when an agent's call
// is behind it (refusedCall). The call never reaches strazad, so this is its
// only record, and it keeps the arguments unless they can hold a draft. server
// is the one whose endpoint r names, empty for the endpoint of all.
func (a *api) recordRefusedCall(c Caller, s Session, r *http.Request, server, shown string) {
	name, args, ok := refusedCall(r)
	if !ok {
		return
	}
	name = cutUTF8(name, maxToolName)
	if server == "" {
		app, tool, split := strings.Cut(name, "__")
		if !split || app == "" || tool == "" {
			app, tool = "straza", name // the gateway's own server
		}
		server, name = app, tool
	}
	a.recordRevoked(c, s, localapi.DecideRequest{
		Harness:        s.Harness,
		Event:          policy.Event{Kind: policy.EventToolPre, Tool: policy.ToolMCPCall, App: server, ToolName: name, Args: args},
		GatewayProxied: agentguard.HoldsDraft(server + "__" + name),
	}, shown)
}

// refusedCall returns the tool and the arguments of the agent's call behind r,
// and false when there is none. It is the tools/call that r is, or the one that
// a bridge opens a new gateway session for (localapi.HeaderCall), whose
// arguments it does not send. It reads at most callRequestMax of the body and
// leaves out arguments that go on past that. A request with the files of a
// call is none, because strazad had that call before it asked for them.
func refusedCall(r *http.Request) (name string, args json.RawMessage, ok bool) {
	if r.Method != http.MethodPost || r.Header.Get(filesend.HeaderSession) != "" {
		return "", nil, false
	}
	if dialed := r.Header.Get(localapi.HeaderCall); dialed != "" {
		name, err := url.QueryUnescape(dialed)
		return name, nil, err == nil
	}
	raw, _ := peekBody(r, callRequestMax)
	dec := json.NewDecoder(bytes.NewReader(raw))
	method := ""
	// The error of a body that was cut off leaves what came before the cut.
	_ = members(dec, func(key string) error {
		switch key {
		case "method":
			return dec.Decode(&method)
		case "params":
			return members(dec, func(key string) error {
				switch key {
				case "name":
					return dec.Decode(&name)
				case "arguments":
					return dec.Decode(&args)
				}
				return dec.Decode(new(json.RawMessage))
			})
		}
		return dec.Decode(new(json.RawMessage))
	})
	return name, args, method == "tools/call"
}

// members calls each with the name of every member of the object that dec
// reads next, and each reads the member's value from dec.
func members(dec *json.Decoder, each func(key string) error) error {
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return errors.Join(err, errors.New("the value is no object"))
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := key.(string)
		if err := each(name); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}
