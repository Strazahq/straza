package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// callOutcomeCase is one case of testdata/call-outcomes.json, which the
// console's suite reads too: the records of a trail, and what the session
// ses-1 made in them.
type callOutcomeCase struct {
	Name    string `json:"name"`
	Records []struct {
		Seq int64           `json:"seq"`
		CE  json.RawMessage `json:"ce"`
	} `json:"records"`
	Want callSums `json:"want"`
}

// callSums are the three counts of a conversation.
type callSums struct {
	Calls     int `json:"calls"`
	Denied    int `json:"denied"`
	Approvals int `json:"approvals"`
}

// records answers the case's records as the audit log holds them, each
// chained one second after its own time.
func (c callOutcomeCase) records(t *testing.T) []store.AuditRecord {
	t.Helper()
	out := make([]store.AuditRecord, len(c.Records))
	for i, r := range c.Records {
		var ce struct {
			Time time.Time `json:"time"`
		}
		if err := json.Unmarshal(r.CE, &ce); err != nil {
			t.Fatal(err)
		}
		out[i] = store.AuditRecord{Seq: r.Seq, CE: string(r.CE), CreatedAt: ce.Time.Add(time.Second)}
	}
	return out
}

func callOutcomeCases(t *testing.T) []callOutcomeCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "call-outcomes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []callOutcomeCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

// callTable keeps classified calls as session_calls does.
type callTable map[int64]store.SessionCall

func (ct callTable) apply(calls []store.SessionCall, answered []int64) {
	for _, c := range calls {
		ct[c.Seq] = c
	}
	for _, seq := range answered {
		c := ct[seq]
		c.Outcome, c.Rule = "", ""
		ct[seq] = c
	}
}

// waiting answers the open requests made at or after since, in chain order.
func (ct callTable) waiting(since time.Time) []store.SessionCall {
	var out []store.SessionCall
	for _, c := range ct {
		if c.Rule != "" && !c.At.Before(since) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(x, y store.SessionCall) int { return int(x.Seq - y.Seq) })
	return out
}

func (ct callTable) sums(session string) callSums {
	var out callSums
	for _, c := range ct {
		if c.SessionID != session || c.Outcome == "" {
			continue
		}
		out.Calls++
		switch c.Outcome {
		case store.CallDenied:
			out.Denied++
		case store.CallApproval:
			out.Approvals++
		}
	}
	return out
}

// TestCallOutcomes pins the rule of a call's outcome on the cases the
// console's sessionActivity is held to as well, and that it does not depend
// on where a page of the audit log ends: every case is read as one page and
// as pages of one and of two records.
func TestCallOutcomes(t *testing.T) {
	t.Parallel()
	cases := callOutcomeCases(t)
	if len(cases) < 14 {
		t.Fatalf("call-outcomes.json holds %d cases, want at least 14", len(cases))
	}
	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			recs := tt.records(t)
			for _, page := range []int{len(recs), 1, 2} {
				table := callTable{}
				for part := range slices.Chunk(recs, page) {
					calls := readCalls(part)
					var waiting []store.SessionCall
					if since, ok := waitingSince(calls); ok {
						waiting = table.waiting(since)
					}
					table.apply(classifyCalls(calls, waiting))
				}
				if got := table.sums("ses-1"); got != tt.Want {
					t.Errorf("in pages of %d records: %+v, want %+v", page, got, tt.Want)
				}
			}
		})
	}
}

// TestCallOutcomeRows pins what the calls of a page look like: a request
// answered on its own page stops being a call and waits on no rule, one of
// an earlier page is named by its seq, and the record of an approval's end
// belongs to the session without being a call.
func TestCallOutcomeRows(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	rec := func(seq int64, ce string) store.AuditRecord {
		return store.AuditRecord{Seq: seq, CE: ce, CreatedAt: at.Add(time.Minute)}
	}
	call := func(ceType string, after time.Duration, effect, rule string) string {
		return `{"type":"` + ceType + `","time":"` + stamp(at.Add(after)) + `","data":{"session":"s1","event":"tool.pre","effect":"` + effect + `","ruleId":"` + rule + `"}}`
	}
	phase := func(after time.Duration, phase, rule string) string {
		return `{"type":"straza.audit.approval","time":"` + stamp(at.Add(after)) + `","data":{"session":"s1","phase":"` + phase + `","rule":"` + rule + `"}}`
	}
	earlier := store.SessionCall{Seq: 3, SessionID: "s1", At: at.Add(-time.Minute), Outcome: store.CallApproval, Rule: "r2"}
	calls, answered := classifyCalls(readCalls([]store.AuditRecord{
		rec(11, phase(0, "request", "r1")),
		rec(12, phase(time.Second, "resolution", "r1")),
		rec(13, call("straza.audit.mcp", 2*time.Second, "allow", "r1")),
		rec(14, call("straza.audit.tool", 3*time.Second, "deny", "r2")),
		rec(15, phase(4*time.Second, "request", "r3")),
	}), []store.SessionCall{earlier})
	want := []store.SessionCall{
		{Seq: 11, SessionID: "s1", At: at},
		{Seq: 12, SessionID: "s1", At: at.Add(time.Second)},
		{Seq: 13, SessionID: "s1", At: at.Add(2 * time.Second), Outcome: store.CallApproval},
		{Seq: 14, SessionID: "s1", At: at.Add(3 * time.Second), Outcome: store.CallApproval},
		{Seq: 15, SessionID: "s1", At: at.Add(4 * time.Second), Outcome: store.CallApproval, Rule: "r3"},
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %+v\nwant    %+v", calls, want)
	}
	if !slices.Equal(answered, []int64{3}) {
		t.Errorf("answered = %v, want [3]", answered)
	}
}

// TestReadCalls pins which records are read and the time each is stored
// under. A client uploads the hook lane's records, so a field may hold any
// JSON value and a time any text.
func TestReadCalls(t *testing.T) {
	t.Parallel()
	chained := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	hook := func(at, data string) string {
		return `{"type":"straza.audit.tool","time":"` + at + `","data":` + data + `}`
	}
	const allow = `{"session":"s1","effect":"allow"}`
	const day = 24 * time.Hour
	tests := []struct {
		name string
		ce   string
		// outcome is empty when the record gives no call.
		outcome string
		at      time.Time
	}{
		{"its own time", hook(stamp(chained.Add(-time.Minute)), allow), store.CallAllowed, chained.Add(-time.Minute)},
		{"a time 70 days before it was chained", hook(stamp(chained.Add(-70*day)), allow), store.CallAllowed, chained.Add(-70 * day)},
		{"a time before 1970", hook("1969-12-31T23:59:59Z", allow), store.CallAllowed, chained},
		{"a time one hour after it was chained", hook(stamp(chained.Add(time.Hour)), allow), store.CallAllowed, chained.Add(time.Hour)},
		{"a time more than one hour after it was chained", hook(stamp(chained.Add(time.Hour+time.Second)), allow), store.CallAllowed, chained},
		{"a time that is no time", hook("yesterday", allow), store.CallAllowed, chained},
		{"no time", `{"type":"straza.audit.tool","data":` + allow + `}`, store.CallAllowed, chained},
		{"an effect in another case is no effect", hook(stamp(chained), `{"session":"s1","effect":"ALLOW"}`), store.CallDenied, chained},
		{"a key in another case is another key", hook(stamp(chained), `{"session":"s1","Effect":"allow"}`), store.CallDenied, chained},
		{"an effect that is not a text", hook(stamp(chained), `{"session":"s1","effect":true}`), store.CallDenied, chained},
		{"the last of two effects counts", hook(stamp(chained), `{"session":"s1","effect":"allow","effect":"deny"}`), store.CallDenied, chained},
		{"a rule id that is not a text", hook(stamp(chained), `{"session":"s1","effect":"allow","ruleId":{"a":[1]}}`), store.CallAllowed, chained},
		{"a session that is not a text", hook(stamp(chained), `{"session":7,"effect":"allow"}`), "", time.Time{}},
		{"an empty session", hook(stamp(chained), `{"session":"","effect":"allow"}`), "", time.Time{}},
		{"data that is a list", hook(stamp(chained), `["s1"]`), "", time.Time{}},
		{"no data", `{"type":"straza.audit.tool","time":"` + stamp(chained) + `"}`, "", time.Time{}},
		{"a text that is not JSON", `{"type":"straza.audit.tool"`, "", time.Time{}},
		{"an empty text", "", "", time.Time{}},
		{"another type", `{"type":"straza.audit.admin","data":` + allow + `}`, "", time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls, answered := classifyCalls(readCalls([]store.AuditRecord{{Seq: 5, CE: tt.ce, CreatedAt: chained}}), nil)
			if len(answered) != 0 {
				t.Errorf("answered = %v, want none", answered)
			}
			if tt.outcome == "" {
				if len(calls) != 0 {
					t.Errorf("calls = %+v, want none", calls)
				}
				return
			}
			want := []store.SessionCall{{Seq: 5, SessionID: "s1", At: tt.at, Outcome: tt.outcome}}
			if !slices.Equal(calls, want) {
				t.Errorf("calls = %+v, want %+v", calls, want)
			}
		})
	}
}

// TestCallWithoutATimeAnswersNoRequest pins that a decision whose own time
// does not parse never takes a request, although it is stored under the time
// it was chained.
func TestCallWithoutATimeAnswersNoRequest(t *testing.T) {
	t.Parallel()
	chained := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	open := store.SessionCall{Seq: 1, SessionID: "s1", At: chained.Add(-time.Minute), Outcome: store.CallApproval, Rule: "r1"}
	calls, answered := classifyCalls(readCalls([]store.AuditRecord{{Seq: 2, CreatedAt: chained,
		CE: `{"type":"straza.audit.tool","time":"now","data":{"session":"s1","effect":"allow","ruleId":"r1"}}`}}), []store.SessionCall{open})
	if len(answered) != 0 || len(calls) != 1 || calls[0].Outcome != store.CallAllowed {
		t.Errorf("calls = %+v and answered = %v, want one allowed call and none answered", calls, answered)
	}
}
