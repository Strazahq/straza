package server

import (
	"encoding/json"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// foldBase is the hour the fold tests count in.
var foldBase = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

// foldWindow is the match window the fold tests pair holds in.
const foldWindow = 10 * time.Minute

// foldRec is one record a fold test feeds, with its chain number.
type foldRec struct {
	seq int64
	ce  decisionCE
}

// foldCE decodes a record of ceType at at with data the way the decision
// walk decodes a chained record.
func foldCE(t *testing.T, ceType string, at time.Time, data map[string]any) decisionCE {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"specversion": "1.0", "type": ceType, "time": at.Format(time.RFC3339Nano), "data": data})
	if err != nil {
		t.Fatal(err)
	}
	var ce decisionCE
	if err := json.Unmarshal(raw, &ce); err != nil {
		t.Fatal(err)
	}
	return ce
}

// foldRecords numbers ces from 1 in the order given, as the chain would.
func foldRecords(ces ...decisionCE) []foldRec {
	out := make([]foldRec, len(ces))
	for i, ce := range ces {
		out[i] = foldRec{seq: int64(i + 1), ce: ce}
	}
	return out
}

// foldSum adds the changes of several takes as a store adds them: the
// counts add up and the newest record wins. A counter that adds up to none
// is left out, as a reader shows nothing for it.
func foldSum(takes ...map[foldKey]foldCount) map[foldKey]foldCount {
	out := map[foldKey]foldCount{}
	for _, take := range takes {
		for k, c := range take {
			sum := out[k]
			sum.N += c.N
			sum.LastSeq = max(sum.LastSeq, c.LastSeq)
			out[k] = sum
		}
	}
	maps.DeleteFunc(out, func(_ foldKey, c foldCount) bool { return c.N == 0 })
	return out
}

// foldOpen answers the approval ids of the holds f keeps open, in chain
// order, read from its state.
func foldOpen(t *testing.T, f *decisionFold) []string {
	t.Helper()
	raw, err := f.state()
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if strings.Contains(string(raw), `\u0000`) {
		t.Errorf("state %s holds a NUL byte, which a jsonb column refuses", raw)
	}
	var holds []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &holds); err != nil {
		t.Fatalf("state %s does not decode: %v", raw, err)
	}
	ids := []string{}
	for _, h := range holds {
		ids = append(ids, h.ID)
	}
	return ids
}

// foldBuilders are the record shapes the fold tests use: the approval
// request and resolution records strazad writes, a gateway call record and
// the outcome record of a call it ran, a hook-lane record, and a gateway
// list or view record.
type foldBuilders struct {
	t *testing.T
}

func (b foldBuilders) request(at time.Time, id string) decisionCE {
	return foldCE(b.t, "straza.audit.approval", at, map[string]any{"phase": "request", "approvalId": id, "state": "pending",
		"session": "s1", "user": "u1", "rule": "r1", "set": "baseline", "lane": "gateway", "summary": "mcp.call demo-tools:get-sum"})
}

func (b foldBuilders) ended(at time.Time, id, state string) decisionCE {
	return foldCE(b.t, "straza.audit.approval", at, map[string]any{"phase": "resolution", "approvalId": id, "state": state,
		"session": "s1", "user": "u1", "rule": "r1", "set": "baseline", "lane": "gateway"})
}

func (b foldBuilders) gateway(at time.Time, effect, rule string) decisionCE {
	return foldCE(b.t, "straza.audit.mcp", at, map[string]any{"session": "s1", "user": "u1", "event": "tool.pre", "tool": "mcp.call",
		"app": "demo-tools", "toolName": "get-sum", "effect": effect, "ruleId": rule, "reason": "Straza: " + effect})
}

func (b foldBuilders) hook(at time.Time, effect, rule string) decisionCE {
	return foldCE(b.t, "straza.audit.tool", at, map[string]any{"session": "s1", "user": "u1", "event": "tool.pre", "tool": "shell.exec",
		"effect": effect, "ruleId": rule, "reason": "Straza: " + effect})
}

func (b foldBuilders) outcome(ceType string, at time.Time, word string) decisionCE {
	data := map[string]any{"session": "s1", "user": "u1", "event": "tool.post", "tool": "mcp.call", "app": "demo-tools",
		"toolName": "get-sum", "ruleId": "r-allow", "call": "ce-allow-1", "durationMs": 12}
	if word != "" {
		data["outcome"] = word
	}
	return foldCE(b.t, ceType, at, data)
}

func (b foldBuilders) listed(ceType string, at time.Time, event, effect string) decisionCE {
	return foldCE(b.t, ceType, at, map[string]any{"session": "s1", "user": "u1", "event": event, "app": "demo-tools",
		"effect": effect, "ruleId": "r1", "reason": "catalog served"})
}

// TestDecisionFold pins the counting rule of the decision fold: the counter
// each kind of record counts in, and the counter a held call ends in by how
// its hold ended. Each case is fed in one batch, and again split across
// state and restore at every record boundary, and both ways must reach the
// same counters. open lists the holds the fold keeps after the last record.
func TestDecisionFold(t *testing.T) {
	t.Parallel()
	b := foldBuilders{t}
	at := func(seconds int) time.Time { return foldBase.Add(time.Minute + time.Duration(seconds)*time.Second) }
	key := func(kind, app, tool, outcome string) foldKey {
		return foldKey{At: foldBase, Kind: kind, App: app, Tool: tool, Outcome: outcome}
	}
	const sum = "mcp.call demo-tools:get-sum"
	for _, tc := range []struct {
		name string
		recs []foldRec
		want map[foldKey]foldCount
		open []string
	}{
		{
			name: "an allowed gateway call counts for its server alone",
			recs: foldRecords(b.gateway(at(0), "allow", "r-allow"), b.gateway(at(1), "allow", "r-allow")),
			want: map[foldKey]foldCount{key("call", "demo-tools", "", "allowed"): {2, 2}},
		},
		{
			name: "a denied gateway call keeps the tool it resolved",
			recs: foldRecords(b.gateway(at(0), "deny", "r-deny")),
			want: map[foldKey]foldCount{key("call", "demo-tools", "get-sum", "denied"): {1, 1}},
		},
		{
			name: "a hook-lane call names its tool and no server, and an allowed one no tool",
			recs: foldRecords(b.hook(at(0), "deny", "r-deny"), b.hook(at(1), "allow", "r-allow")),
			want: map[foldKey]foldCount{
				key("call", "", "shell.exec", "denied"): {1, 1},
				key("call", "", "", "allowed"):          {1, 2},
			},
		},
		{
			name: "a mode word counts as approval",
			recs: foldRecords(b.gateway(at(0), "approve", "r-hold"), b.gateway(at(1), "confirm", "r-hold")),
			want: map[foldKey]foldCount{key("call", "demo-tools", "get-sum", "approval"): {2, 2}},
		},
		{
			name: "an effect the server does not write counts nowhere",
			recs: foldRecords(b.gateway(at(0), "maybe", "r1"), b.gateway(at(1), "", "r1"), b.hook(at(2), "Allow", "r1")),
			want: map[foldKey]foldCount{},
		},
		{
			name: "an allowed catalog read counts as catalog for its server",
			recs: foldRecords(b.listed("straza.audit.mcp", at(0), "tools.list", "allow"), b.listed("straza.audit.mcp", at(1), "resources.list", "allow")),
			want: map[foldKey]foldCount{key("catalog", "demo-tools", "", "allowed"): {2, 2}},
		},
		{
			name: "a denied catalog read is a denied call",
			recs: foldRecords(b.listed("straza.audit.mcp", at(0), "tools.list", "deny")),
			want: map[foldKey]foldCount{key("call", "demo-tools", "", "denied"): {1, 1}},
		},
		{
			name: "a view read and a client record that names a catalog event are calls",
			recs: foldRecords(b.listed("straza.audit.mcp", at(0), "resources.read", "allow"), b.listed("straza.audit.tool", at(1), "tools.list", "allow")),
			want: map[foldKey]foldCount{key("call", "demo-tools", "", "allowed"): {2, 2}},
		},
		{
			name: "each outcome word the gateway writes counts as a result of its server",
			recs: foldRecords(
				b.outcome("straza.audit.mcp", at(0), "ok"), b.outcome("straza.audit.mcp", at(1), "tool_error"),
				b.outcome("straza.audit.mcp", at(2), "error"), b.outcome("straza.audit.mcp", at(3), "timeout"),
				b.outcome("straza.audit.mcp", at(4), "unknown"), b.outcome("straza.audit.mcp", at(5), "error")),
			want: map[foldKey]foldCount{
				key("result", "demo-tools", "", "ok"):         {1, 1},
				key("result", "demo-tools", "", "tool_error"): {1, 2},
				key("result", "demo-tools", "", "error"):      {2, 6},
				key("result", "demo-tools", "", "timeout"):    {1, 4},
				key("result", "demo-tools", "", "unknown"):    {1, 5},
			},
		},
		{
			name: "an outcome word the gateway does not write counts nowhere",
			recs: foldRecords(b.outcome("straza.audit.mcp", at(0), "maybe"), b.outcome("straza.audit.mcp", at(1), "OK"), b.outcome("straza.audit.mcp", at(2), "")),
			want: map[foldKey]foldCount{},
		},
		{
			// A client uploads straza.audit.tool records only, with any event
			// and outcome word, and the gateway alone writes outcome records.
			name: "a client record with an outcome word counts nowhere",
			recs: foldRecords(b.outcome("straza.audit.tool", at(0), "error"), b.outcome("straza.audit.tool", at(1), "exploded")),
			want: map[foldKey]foldCount{},
		},
		{
			name: "the deny record of a withheld reply is a denied call and no result",
			recs: foldRecords(foldCE(t, "straza.audit.mcp", at(0), map[string]any{"session": "s1", "event": "tool.post", "tool": "mcp.call",
				"app": "demo-tools", "toolName": "get-sum", "effect": "deny", "ruleId": "r-allow", "reason": "Straza: the reply was withheld"})),
			want: map[foldKey]foldCount{key("call", "demo-tools", "get-sum", "denied"): {1, 1}},
		},
		{
			name: "each ending of a hold counts as an approval",
			recs: foldRecords(b.ended(at(0), "a", "approved"), b.ended(at(1), "b", "denied"), b.ended(at(2), "c", "expired"), b.ended(at(3), "d", "approved")),
			want: map[foldKey]foldCount{
				key("approval", "", "", "approved"): {2, 4},
				key("approval", "", "", "denied"):   {1, 2},
				key("approval", "", "", "expired"):  {1, 3},
			},
		},
		{
			name: "an approval state strazad does not end a hold with counts nowhere",
			recs: foldRecords(b.ended(at(0), "a", "pending"), b.ended(at(1), "b", "Approved"), b.ended(at(2), "c", "granted"),
				foldCE(t, "straza.audit.approval", at(3), map[string]any{"phase": "consumed", "approvalId": "e", "state": "approved"})),
			want: map[foldKey]foldCount{},
		},
		{
			name: "a client record shaped as an approval counts nowhere",
			recs: foldRecords(foldCE(t, "straza.audit.tool", at(0), map[string]any{"phase": "resolution", "approvalId": "a", "state": "approved"}),
				foldCE(t, "straza.audit.tool", at(1), map[string]any{"phase": "request", "approvalId": "b", "session": "s1", "rule": "r1", "summary": "x"})),
			want: map[foldKey]foldCount{},
		},
		{
			name: "a record of another type counts nowhere",
			recs: foldRecords(foldCE(t, "straza.audit.admin", at(0), map[string]any{"effect": "allow", "app": "demo-tools", "outcome": "error"})),
			want: map[foldKey]foldCount{},
		},
		{
			name: "a gateway hold a person approved and that ran is an allowed call",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(60), "h", "approved"), b.gateway(at(61), "allow", "r1")),
			want: map[foldKey]foldCount{
				key("call", "demo-tools", "", "allowed"): {1, 3},
				key("approval", "", "", "approved"):      {1, 2},
			},
		},
		{
			name: "a gateway hold a person denied is a denied call",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(60), "h", "denied"), b.gateway(at(61), "deny", "r1")),
			want: map[foldKey]foldCount{
				key("call", "demo-tools", "get-sum", "denied"): {1, 3},
				key("approval", "", "", "denied"):              {1, 2},
			},
		},
		{
			name: "a gateway hold that expired is a denied call",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(90), "h", "expired"), b.gateway(at(91), "deny", "r1")),
			want: map[foldKey]foldCount{
				key("call", "demo-tools", "get-sum", "denied"): {1, 3},
				key("approval", "", "", "expired"):             {1, 2},
			},
		},
		{
			// The retry or the later call that runs on the approval writes its
			// own allow.
			name: "a gateway hold a person approved whose call did not run counts no call",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(60), "h", "approved"), b.gateway(at(61), "deny", "r1")),
			want: map[foldKey]foldCount{key("approval", "", "", "approved"): {1, 2}},
		},
		{
			name: "a hook hold a person approved adds nothing beside the retry's allow",
			recs: foldRecords(b.request(at(0), "h"), b.hook(at(1), "deny", "r1"), b.ended(at(60), "h", "approved"), b.hook(at(70), "allow", "r1")),
			want: map[foldKey]foldCount{
				key("call", "", "", "allowed"):      {1, 4},
				key("approval", "", "", "approved"): {1, 3},
			},
		},
		{
			name: "a hook hold a person denied is one denied call",
			recs: foldRecords(b.request(at(0), "h"), b.hook(at(1), "deny", "r1"), b.ended(at(60), "h", "denied")),
			want: map[foldKey]foldCount{
				key("call", "", "shell.exec", "denied"): {1, 2},
				key("approval", "", "", "denied"):       {1, 3},
			},
		},
		{
			name: "a hook hold that waits is an approval and stays open",
			recs: foldRecords(b.request(at(0), "h"), b.hook(at(1), "deny", "r1")),
			want: map[foldKey]foldCount{key("call", "", "shell.exec", "approval"): {1, 2}},
			open: []string{"h"},
		},
		{
			name: "a request no decision answered counts by its own time under its summary",
			recs: foldRecords(b.request(at(0), "h")),
			want: map[foldKey]foldCount{key("call", "", sum, "approval"): {1, 1}},
			open: []string{"h"},
		},
		{
			name: "a request no decision answered that a person denied is a denied call",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(60), "h", "denied")),
			want: map[foldKey]foldCount{
				key("call", "", sum, "denied"):    {1, 1},
				key("approval", "", "", "denied"): {1, 2},
			},
			open: []string{"h"},
		},
		{
			name: "a request no decision answered that a person approved counts no call",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(60), "h", "approved")),
			want: map[foldKey]foldCount{key("approval", "", "", "approved"): {1, 2}},
			open: []string{"h"},
		},
		{
			// The gateway writes its call record after the resolution, but the
			// rule does not depend on the order: the call is an approval with
			// its tool name until the hold ends, then an allowed call of its
			// server with none.
			name: "a held call whose resolution follows it moves from approval with its tool to allowed without",
			recs: foldRecords(b.request(at(0), "h"), b.gateway(at(1), "allow", "r1"), b.ended(at(60), "h", "approved")),
			want: map[foldKey]foldCount{
				key("call", "demo-tools", "", "allowed"): {1, 2},
				key("approval", "", "", "approved"):      {1, 3},
			},
		},
		{
			name: "a held catalog read that ran counts as catalog",
			recs: foldRecords(b.request(at(0), "h"), b.ended(at(60), "h", "approved"), b.listed("straza.audit.mcp", at(61), "tools.list", "allow")),
			want: map[foldKey]foldCount{
				key("catalog", "demo-tools", "", "allowed"): {1, 3},
				key("approval", "", "", "approved"):         {1, 2},
			},
		},
		{
			name: "a decision past the match window does not answer the request",
			recs: foldRecords(b.request(at(0), "h"), b.gateway(at(0).Add(foldWindow+time.Second), "allow", "r1")),
			want: map[foldKey]foldCount{
				key("call", "", sum, "approval"):         {1, 1},
				key("call", "demo-tools", "", "allowed"): {1, 2},
			},
			open: []string{"h"},
		},
		{
			name: "a decision dated before the request or under another rule does not answer it",
			recs: foldRecords(b.request(at(30), "h"), b.gateway(at(0), "deny", "r1"), b.gateway(at(31), "deny", "r2")),
			want: map[foldKey]foldCount{
				key("call", "", sum, "approval"):               {1, 1},
				key("call", "demo-tools", "get-sum", "denied"): {2, 3},
			},
			open: []string{"h"},
		},
		{
			name: "a hook retry while its hold waits is a denied call",
			recs: foldRecords(b.request(at(0), "h"), b.hook(at(1), "deny", "r1"), b.hook(at(30), "deny", "r1"),
				b.ended(at(60), "h", "approved"), b.hook(at(70), "allow", "r1")),
			want: map[foldKey]foldCount{
				key("call", "", "shell.exec", "denied"): {1, 3},
				key("call", "", "", "allowed"):          {1, 5},
				key("approval", "", "", "approved"):     {1, 4},
			},
		},
		{
			// A call pairs with the oldest request of its session and rule, so
			// when the later hold ends first the endings swap.
			name: "two holds of one session and rule that end out of request order",
			recs: foldRecords(b.request(at(0), "a"), b.request(at(5), "b"), b.ended(at(30), "b", "approved"),
				b.gateway(at(31), "allow", "r1"), b.ended(at(40), "a", "denied"), b.gateway(at(41), "deny", "r1")),
			want: map[foldKey]foldCount{
				key("call", "demo-tools", "get-sum", "denied"): {1, 4},
				key("approval", "", "", "approved"):            {1, 3},
				key("approval", "", "", "denied"):              {1, 5},
			},
		},
		{
			name: "a hold counts in the step of its call record, and its request in its own",
			recs: foldRecords(b.request(foldBase.Add(59*time.Minute), "h"), b.ended(foldBase.Add(61*time.Minute), "h", "denied"),
				b.gateway(foldBase.Add(62*time.Minute), "deny", "r1"), b.request(foldBase.Add(59*time.Minute+30*time.Second), "w")),
			want: map[foldKey]foldCount{
				{At: foldBase.Add(time.Hour), Kind: "call", App: "demo-tools", Tool: "get-sum", Outcome: "denied"}: {1, 3},
				{At: foldBase.Add(time.Hour), Kind: "approval", Outcome: "denied"}:                                 {1, 2},
				key("call", "", sum, "approval"): {1, 4},
			},
			open: []string{"w"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			whole := newDecisionFold(time.Hour, foldWindow)
			for _, r := range tc.recs {
				whole.add(r.seq, r.ce)
			}
			got := foldSum(whole.take())
			if !maps.Equal(got, tc.want) {
				t.Errorf("in one batch = %v, want %v", got, tc.want)
			}
			if again := whole.take(); len(again) != 0 {
				t.Errorf("a second take = %v, want no change", again)
			}
			open := tc.open
			if open == nil {
				open = []string{}
			}
			if ids := foldOpen(t, whole); !slices.Equal(ids, open) {
				t.Errorf("open holds = %v, want %v", ids, open)
			}
			for cut := 0; cut <= len(tc.recs); cut++ {
				first := newDecisionFold(time.Hour, foldWindow)
				for _, r := range tc.recs[:cut] {
					first.add(r.seq, r.ce)
				}
				before := first.take()
				state, err := first.state()
				if err != nil {
					t.Fatalf("state after %d records: %v", cut, err)
				}
				second := newDecisionFold(time.Hour, foldWindow)
				if err := second.restore(state); err != nil {
					t.Fatalf("restore after %d records: %v", cut, err)
				}
				for _, r := range tc.recs[cut:] {
					second.add(r.seq, r.ce)
				}
				if split := foldSum(before, second.take()); !maps.Equal(split, tc.want) {
					t.Errorf("split after %d records = %v, want %v", cut, split, tc.want)
				}
				if ids := foldOpen(t, second); !slices.Equal(ids, open) {
					t.Errorf("split after %d records: open holds = %v, want %v", cut, ids, open)
				}
			}
		})
	}
}

// TestDecisionFoldMovesAHold pins the changes a take answers while a hold
// moves: the request counts as approval under its summary, the call record
// that answers it takes that count to the call's tool, and the resolution
// takes it from there to the allowed calls of the server, each move a -1 on
// the old counter and a +1 on the new one.
func TestDecisionFoldMovesAHold(t *testing.T) {
	t.Parallel()
	b := foldBuilders{t}
	at := func(seconds int) time.Time { return foldBase.Add(time.Minute + time.Duration(seconds)*time.Second) }
	key := func(kind, app, tool, outcome string) foldKey {
		return foldKey{At: foldBase, Kind: kind, App: app, Tool: tool, Outcome: outcome}
	}
	f := newDecisionFold(time.Hour, foldWindow)
	steps := []struct {
		rec  foldRec
		want map[foldKey]foldCount
	}{
		{foldRec{1, b.request(at(0), "h")}, map[foldKey]foldCount{key("call", "", "mcp.call demo-tools:get-sum", "approval"): {1, 1}}},
		{foldRec{2, b.gateway(at(1), "allow", "r1")}, map[foldKey]foldCount{
			key("call", "", "mcp.call demo-tools:get-sum", "approval"): {-1, 0},
			key("call", "demo-tools", "get-sum", "approval"):           {1, 2},
		}},
		{foldRec{3, b.ended(at(60), "h", "approved")}, map[foldKey]foldCount{
			key("call", "demo-tools", "get-sum", "approval"): {-1, 0},
			key("call", "demo-tools", "", "allowed"):         {1, 2},
			key("approval", "", "", "approved"):              {1, 3},
		}},
	}
	for i, s := range steps {
		f.add(s.rec.seq, s.rec.ce)
		if got := f.take(); !maps.Equal(got, s.want) {
			t.Errorf("take after record %d = %v, want %v", i+1, got, s.want)
		}
	}
	if ids := foldOpen(t, f); len(ids) != 0 {
		t.Errorf("open holds = %v, want none once the hold is paired and ended", ids)
	}
}

// TestDecisionFoldCutsHoldNames pins that a hold keeps its app and tool cut
// to 256 bytes on a rune boundary: the summary it opens with, and the names
// of the decision record that answers it, which a client uploads. The holds
// the count stores then stay small, and the -1 and the +1 of a move name
// the same counter.
func TestDecisionFoldCutsHoldNames(t *testing.T) {
	t.Parallel()
	b := foldBuilders{t}
	long := strings.Repeat("x", 200<<10)
	x255 := strings.Repeat("x", 255)
	at := func(seconds int) time.Time { return foldBase.Add(time.Minute + time.Duration(seconds)*time.Second) }
	key := func(app, tool, outcome string) foldKey {
		return foldKey{At: foldBase, Kind: foldCall, App: app, Tool: tool, Outcome: outcome}
	}
	request := func(when time.Time, summary string) decisionCE {
		return foldCE(t, "straza.audit.approval", when, map[string]any{"phase": "request", "approvalId": "h", "state": "pending",
			"session": "s1", "user": "u1", "rule": "r1", "set": "baseline", "lane": "gateway", "summary": summary})
	}
	hook := func(when time.Time, tool string) decisionCE {
		return foldCE(t, "straza.audit.tool", when, map[string]any{"session": "s1", "user": "u1", "event": "tool.pre",
			"tool": tool, "effect": "deny", "ruleId": "r1", "reason": "Straza: approval requested"})
	}
	gateway := func(when time.Time, app, tool string) decisionCE {
		return foldCE(t, "straza.audit.mcp", when, map[string]any{"session": "s1", "user": "u1", "event": "tool.pre", "tool": "mcp.call",
			"app": app, "toolName": tool, "effect": "deny", "ruleId": "r1", "reason": "Straza: deny"})
	}
	tests := []struct {
		name string
		recs []foldRec
		want map[foldKey]foldCount
	}{
		{
			name: "a summary of 200 KB is cut when the hold opens",
			recs: foldRecords(request(at(0), long)),
			want: map[foldKey]foldCount{key("", long[:256], outcomeApproval): {1, 1}},
		},
		{
			name: "a summary whose last rune crosses the cut loses that rune",
			recs: foldRecords(request(at(0), x255+"é")),
			want: map[foldKey]foldCount{key("", x255, outcomeApproval): {1, 1}},
		},
		{
			name: "a client tool name of 200 KB is cut when it answers a hold",
			recs: foldRecords(b.request(at(0), "h"), hook(at(1), long)),
			want: map[foldKey]foldCount{key("", long[:256], outcomeApproval): {1, 2}},
		},
		{
			name: "a gateway app and tool of 200 KB are cut when they answer a hold",
			recs: foldRecords(b.request(at(0), "h"), gateway(at(1), long, long)),
			want: map[foldKey]foldCount{key(long[:256], long[:256], outcomeApproval): {1, 2}},
		},
		{
			name: "a hold of long names moves its count on one counter",
			recs: foldRecords(request(at(0), long), hook(at(1), long+"y"), b.ended(at(60), "h", "denied")),
			want: map[foldKey]foldCount{
				key("", long[:256], outcomeDenied):                    {1, 2},
				{At: foldBase, Kind: foldApproval, Outcome: "denied"}: {1, 3},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newDecisionFold(time.Hour, foldWindow)
			for _, r := range tt.recs {
				f.add(r.seq, r.ce)
			}
			state, err := f.state()
			if err != nil {
				t.Fatal(err)
			}
			if len(state) > 4096 {
				t.Errorf("the open holds store %d bytes of state, want at most a few hundred", len(state))
			}
			if got := foldSum(f.take()); !maps.Equal(got, tt.want) {
				t.Errorf("counters = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestDecisionFoldPrune pins which holds prune lets go: a request no
// decision answered that has ended, once the match window after its time
// has passed, any hold older than 62 days, and the oldest beyond 10,000. A
// prune moves no count.
func TestDecisionFoldPrune(t *testing.T) {
	t.Parallel()
	b := foldBuilders{t}
	day := 24 * time.Hour
	for _, tc := range []struct {
		name string
		recs []foldRec
		now  time.Time
		open []string
	}{
		{
			name: "an ended request with no decision stays inside the match window",
			recs: foldRecords(b.request(foldBase, "a"), b.ended(foldBase.Add(time.Minute), "a", "denied")),
			now:  foldBase.Add(foldWindow),
			open: []string{"a"},
		},
		{
			name: "an ended request with no decision leaves once the match window passed",
			recs: foldRecords(b.request(foldBase, "a"), b.ended(foldBase.Add(time.Minute), "a", "approved")),
			now:  foldBase.Add(foldWindow + time.Nanosecond),
			open: []string{},
		},
		{
			name: "a waiting request and a waiting paired hold stay past the match window",
			recs: foldRecords(b.request(foldBase, "a"), b.request(foldBase.Add(time.Second), "b"), b.hook(foldBase.Add(2*time.Second), "deny", "r1")),
			now:  foldBase.Add(61 * day),
			open: []string{"a", "b"},
		},
		{
			name: "any hold older than 62 days leaves",
			recs: foldRecords(b.request(foldBase, "a"), b.hook(foldBase.Add(time.Second), "deny", "r1"),
				b.request(foldBase.Add(time.Minute), "b"), b.request(foldBase.Add(2*time.Minute), "c")),
			now:  foldBase.Add(62*day + time.Minute + time.Nanosecond),
			open: []string{"c"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionFold(time.Hour, foldWindow)
			for _, r := range tc.recs {
				f.add(r.seq, r.ce)
			}
			f.take()
			f.prune(tc.now)
			if ids := foldOpen(t, f); !slices.Equal(ids, tc.open) {
				t.Errorf("open holds after prune = %v, want %v", ids, tc.open)
			}
			if got := f.take(); len(got) != 0 {
				t.Errorf("prune changed %v, want no count moved", got)
			}
		})
	}

	t.Run("the oldest holds beyond 10,000 leave", func(t *testing.T) {
		f := newDecisionFold(time.Hour, foldWindow)
		const extra = 3
		for i := 0; i < foldHoldMax+extra; i++ {
			// Chain order and time order differ, so the cut follows time.
			when := foldBase.Add(time.Duration(foldHoldMax+extra-i) * time.Second)
			f.add(int64(i+1), b.request(when, fmt.Sprintf("h%05d", i)))
		}
		f.take()
		f.prune(foldBase.Add(time.Hour))
		ids := foldOpen(t, f)
		if len(ids) != foldHoldMax {
			t.Fatalf("open holds after prune = %d, want %d", len(ids), foldHoldMax)
		}
		if ids[0] != "h00000" || ids[len(ids)-1] != fmt.Sprintf("h%05d", foldHoldMax-1) {
			t.Errorf("open holds run %s to %s, want h00000 to h%05d: the %d dated last in chain order are the oldest", ids[0], ids[len(ids)-1], foldHoldMax-1, extra)
		}
		if got := f.take(); len(got) != 0 {
			t.Errorf("prune changed %d counters, want none", len(got))
		}
	})
}

// TestDecisionFoldRestoreRefusesBadState pins that restore answers an error
// for a state that does not decode and leaves the fold as it was.
func TestDecisionFoldRestoreRefusesBadState(t *testing.T) {
	t.Parallel()
	b := foldBuilders{t}
	for _, bad := range []string{"", "{", `{"id":"h"}`, `[{"at":"yesterday"}]`} {
		f := newDecisionFold(time.Hour, foldWindow)
		f.add(1, b.request(foldBase, "h"))
		if err := f.restore([]byte(bad)); err == nil {
			t.Errorf("restore(%q) = nil, want an error", bad)
		}
		if ids := foldOpen(t, f); !slices.Equal(ids, []string{"h"}) {
			t.Errorf("open holds after restore(%q) = %v, want the hold it had", bad, ids)
		}
	}
}

// TestDecodeDecisionKeepsShortNames pins that a count holds 256 bytes of a
// name a caller chose and not the record's own text: a fold fed 200 records
// with distinct tool names of 200,000 bytes keeps a small heap.
func TestDecodeDecisionKeepsShortNames(t *testing.T) {
	long := strings.Repeat("n", 200000)
	rec := func(i int, tool string) string {
		raw, err := json.Marshal(map[string]any{"type": "straza.audit.tool", "time": foldBase.Format(time.RFC3339),
			"data": map[string]any{"tool": tool, "app": long, "toolName": fmt.Sprintf("%06d%s", i, long), "harness": long, "effect": "deny"}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	ce, ok := decodeDecision(rec(1, long))
	if !ok {
		t.Fatal("decodeDecision refused a record that decodes")
	}
	for word, got := range map[string]string{"app": ce.Data.App, "tool": ce.Data.Tool, "toolName": ce.Data.ToolName, "harness": ce.Data.Harness} {
		if len(got) != 256 {
			t.Errorf("%s is %d bytes long, want 256", word, len(got))
		}
	}
	if _, ok := decodeDecision("not JSON"); ok {
		t.Error("decodeDecision accepted text that is not JSON")
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fold := newDecisionFold(time.Hour, foldWindow)
	tally := denialTally{groups: map[string]*defaultDenial{}}
	for i := range 200 {
		// The tool word other makes each record a default denial, which the
		// tally keeps by its toolName.
		ce, _ := decodeDecision(rec(i, "other"))
		tally.tally(ce, int64(i+1))
		fold.add(int64(i+1), ce)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if grew := int64(after.HeapAlloc) - int64(before.HeapAlloc); grew > 4<<20 {
		t.Errorf("the fold and the tally keep %d bytes of 200 records, want at most 4 MiB", grew)
	}
	if n := len(fold.take()); n != 200 || len(tally.groups) != 200 {
		t.Errorf("the fold holds %d counters and the tally %d tools, want 200 of each", n, len(tally.groups))
	}
	runtime.KeepAlive(tally)
}

// TestDecisionFoldBoundsItsCounters pins that a fold holds foldCountersMax
// counters and counts a later name in the rest counter of its kind, time
// and outcome, so the buckets stay right, and that a hold counted there
// moves from there.
func TestDecisionFoldBoundsItsCounters(t *testing.T) {
	deny := func(tool string) decisionCE {
		var ce decisionCE
		ce.Type, ce.Time = "straza.audit.tool", foldBase
		ce.Data.Tool, ce.Data.Effect = tool, "deny"
		return ce
	}
	fold := newDecisionFold(time.Hour, foldWindow)
	seq := int64(0)
	for i := range foldCountersMax {
		seq++
		fold.add(seq, deny(fmt.Sprintf("tool-%d", i)))
	}
	// Past the bound: two new names, one name the fold holds, a call without
	// a name, and a hold that is denied later.
	later := []decisionCE{deny("late-1"), deny("late-2"), deny("tool-7")}
	var plain decisionCE
	plain.Type, plain.Time, plain.Data.Effect = "straza.audit.tool", foldBase, "allow"
	b := foldBuilders{t}
	later = append(later, plain, b.request(foldBase, "h1"), b.ended(foldBase.Add(time.Minute), "h1", "denied"))
	for _, ce := range later {
		seq++
		fold.add(seq, ce)
	}
	counts := fold.take()
	rest := foldKey{At: foldBase, Kind: foldCall + foldRest, Outcome: outcomeDenied}
	if got := counts[rest].N; got != 3 {
		t.Errorf("rest counter of denied calls = %d, want 3: two late names and the hold that was denied", got)
	}
	if got := counts[foldKey{At: foldBase, Kind: foldCall, Tool: "tool-7", Outcome: outcomeDenied}].N; got != 2 {
		t.Errorf("counter of a name the fold holds = %d, want 2", got)
	}
	if got := counts[foldKey{At: foldBase, Kind: foldCall + foldRest, Outcome: outcomeApproval}].N; got != 0 {
		t.Errorf("rest counter of waiting calls = %d, want 0 once the hold was denied", got)
	}
	// The counters past the bound are the rest counters, the call without a
	// name and the resolution.
	if len(counts) > foldCountersMax+4 {
		t.Errorf("the fold holds %d counters, want at most %d", len(counts), foldCountersMax+4)
	}
	buckets := foldBuckets(counts, foldBase, time.Hour, 1)
	if buckets[0].Denied != foldCountersMax+4 || buckets[0].Allowed != 1 || buckets[0].Approval != 0 {
		t.Errorf("bucket = %+v, want %d denied, 1 allowed and none waiting", buckets[0], foldCountersMax+4)
	}
}
