package server

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// hookDeferredReason opens the reason the straza client writes when it hands
// a call to the gateway. The gateway writes the record that decides it.
const hookDeferredReason = "Straza: decision deferred to the gateway"

// lossRecordEvent is the event of the record a client writes when its spool
// lost records.
const lossRecordEvent = "audit.dropped"

// callRecord is what the call follower reads of one audit record that names
// a session and is a tool decision or a phase of an approval.
type callRecord struct {
	seq                                                         int64
	ceType, session, event, effect, reason, ruleID, rule, phase string
	// own is the record's own time to the millisecond, zero when it does not
	// parse, and at the time its call is stored under.
	own, at time.Time
}

// readCalls answers the records of recs that classifyCalls reads, in their
// order. It takes each field by its exact key, as the console's
// sessionActivity does, because a client uploads the hook lane's records and
// a decode into a struct would also take a key that differs by case. A field
// that is no text counts as empty. A record that is not JSON, names no
// session or is of another type is left out.
func readCalls(recs []store.AuditRecord) []callRecord {
	var out []callRecord
	for _, rec := range recs {
		var top, data map[string]json.RawMessage
		if json.Unmarshal([]byte(rec.CE), &top) != nil {
			continue
		}
		str := func(m map[string]json.RawMessage, key string) string {
			var s string
			_ = json.Unmarshal(m[key], &s)
			return s
		}
		r := callRecord{seq: rec.Seq, ceType: str(top, "type"), at: rec.CreatedAt.UTC()}
		switch r.ceType {
		case "straza.audit.tool", "straza.audit.mcp", "straza.audit.approval":
		default:
			continue
		}
		_ = json.Unmarshal(top["data"], &data)
		if r.session = str(data, "session"); r.session == "" {
			continue
		}
		r.event, r.effect, r.reason = str(data, "event"), str(data, "effect"), str(data, "reason")
		r.ruleID, r.rule, r.phase = str(data, "ruleId"), str(data, "rule"), str(data, "phase")
		if own, err := time.Parse(time.RFC3339Nano, str(top, "time")); err == nil {
			own = own.UTC()
			// The console reads a time to the millisecond, so the pairing does.
			r.own = own.Truncate(time.Millisecond)
			r.at = events.ClientTime(own, r.at)
		}
		out = append(out, r)
	}
	return out
}

// answers reports whether r can answer an approval request: it is a call
// that was allowed or denied, and its own time is known.
func (r callRecord) answers() bool {
	return r.ceType != "straza.audit.approval" && !r.notACall() && !r.own.IsZero() &&
		(r.effect == policy.EffectAllow || r.effect == policy.EffectDeny)
}

// notACall reports whether a decision record decided no call: a served
// catalog, the gateway's record of how a call ended, which carries no
// effect, a client's record of lost records, strazad's record of uploaded
// records that it refused, or the hook's hand-over of a call to the gateway,
// whose own record is the call.
func (r callRecord) notACall() bool {
	gateway := r.ceType == "straza.audit.mcp"
	return (gateway && (r.event == "tools.list" || r.event == eventResourcesList || r.effect == "")) ||
		r.event == lossRecordEvent || r.event == refusedUploadEvent || (!gateway && strings.HasPrefix(r.reason, hookDeferredReason))
}

// waitingSince answers the time from which an open approval request can be
// answered by a record of recs: callMatchWindow before the oldest call that
// can answer one. It answers false when recs hold no such call.
func waitingSince(recs []callRecord) (time.Time, bool) {
	var oldest time.Time
	for _, r := range recs {
		if r.answers() && (oldest.IsZero() || r.at.Before(oldest)) {
			oldest = r.at
		}
	}
	return oldest.Truncate(time.Millisecond).Add(-callMatchWindow), !oldest.IsZero()
}

// classifyCalls answers the session calls of recs, a page of the audit log
// in chain order, and the seqs of the requests in waiting that the page
// answered. waiting holds the approval requests of earlier pages that no
// decision answered yet, in chain order.
//
// It is the rule of sessionActivity in web/ui/src/lib/session-activity.ts,
// so the counts of a list and the calls of an opened conversation agree, and
// testdata/call-outcomes.json holds both to it. An approval request is a
// call that needed approval. The allow or deny of its session and rule that
// follows it within callMatchWindow is that same call, and the oldest such
// request is taken. Any other decision is a call of its own, denied unless it
// was allowed.
func classifyCalls(recs []callRecord, waiting []store.SessionCall) (calls []store.SessionCall, answered []int64) {
	open := map[string][]*foldHold{}
	wait := func(seq int64, session, rule string, at time.Time) {
		key := session + "\x00" + rule
		open[key] = append(open[key], &foldHold{Seq: seq, At: at.Truncate(time.Millisecond)})
	}
	for _, w := range waiting {
		wait(w.Seq, w.SessionID, w.Rule, w.At)
	}
	place := map[int64]int{} // where in calls each request of this page is
	for _, r := range recs {
		call := store.SessionCall{Seq: r.seq, SessionID: r.session, At: r.at}
		switch {
		case r.ceType == "straza.audit.approval" && r.phase == "request":
			call.Outcome, call.Rule = store.CallApproval, r.rule
			place[r.seq] = len(calls)
			wait(r.seq, r.session, r.rule, r.at)
		case r.ceType == "straza.audit.approval" && r.phase == "resolution":
			// It belongs to the call and is none itself.
		case r.ceType == "straza.audit.approval" || r.notACall():
			continue
		default:
			call.Outcome = store.CallDenied
			if r.effect == policy.EffectAllow {
				call.Outcome = store.CallAllowed
			}
			var req *foldHold
			if r.answers() {
				req = takePending(open, r.session+"\x00"+r.ruleID, r.own, callMatchWindow)
			}
			if req != nil {
				call.Outcome = store.CallApproval
				if i, here := place[req.Seq]; here {
					calls[i].Outcome, calls[i].Rule = "", ""
				} else {
					answered = append(answered, req.Seq)
				}
			}
		}
		calls = append(calls, call)
	}
	return calls, answered
}
