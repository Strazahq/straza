package agentguard

import (
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// forkCall is the call that starts a Claude Code fork, and forkStart the
// record its own part begins with: the call's result beside the instruction,
// behind words of the harness.
func forkCall(id, prompt string) block {
	return block{"type": "tool_use", "id": id, "name": "Agent", "input": block{"subagent_type": "fork", "prompt": prompt}}
}

func forkStart(t *testing.T, prompt string, ids ...string) string {
	content := []block{}
	for _, id := range ids {
		content = append(content, block{"type": "tool_result", "tool_use_id": id, "content": []block{text("started")}})
	}
	return userRecord(t, append(content, text("You are a fork.\n\nYour directive: "+prompt)), nil)
}

// forkSays is an assistant record of a fork's own part.
func forkSays(t *testing.T, content ...block) string {
	return jsonText(t, block{"type": "assistant", "attributionAgent": "fork", "message": block{"content": content}})
}

// TestClaudeForkReply pins the task and the reply of a Claude Code fork. The
// shapes are those of 43 fork files that Claude Code 2.1.285 to 2.1.337
// wrote: the records of the agent that started the fork stand at the front,
// under the fork's own agent id, and one record answers the call that
// started it and ends in that call's prompt. Without that record the stop
// answers the last message of the payload and no task.
func TestClaudeForkReply(t *testing.T) {
	front := []string{userRecord(t, "PARENT TASK", nil), userRecord(t, "PARENT META", block{"isMeta": true}),
		claude(t, text("PARENT NOTE")), claude(t, bash()), userRecord(t, []block{{"type": "tool_result", "tool_use_id": "toolu_01", "content": "file.go"}}, nil)}
	mine := []string{forkSays(t, text("own note")), forkSays(t, bash()), forkSays(t, text("own answer"))}
	const task, reply, payload = "prompt: check b", "reply: own note|own answer", "reply: from the payload"
	call, start := claude(t, forkCall("f1", "check b")), forkStart(t, "check b", "f1")
	join := func(parts ...any) (lines []string) {
		for _, p := range parts {
			switch p := p.(type) {
			case string:
				lines = append(lines, p)
			case []string:
				lines = append(lines, p...)
			}
		}
		return lines
	}
	tests := []struct {
		name      string
		agent     string // the type of the payload, fork when empty
		noPayload bool
		lines     []string
		want      []string // the answer of a split reply stands behind the bar
	}{
		{name: "started by a subagent", lines: join(front, call, start, mine), want: []string{task, reply}},
		{name: "started by the main agent in a worktree", lines: join(jsonText(t, block{"type": "fork-context-ref"}), call, start,
			userRecord(t, "You work in a worktree.", nil), mine), want: []string{task, reply}},
		{name: "a payload with another type", agent: "researcher", lines: join(front, call, start, mine), want: []string{task, reply}},
		{name: "one text of its own", lines: join(front, call, start, forkSays(t, text("own answer"))), want: []string{task, "reply: own answer"}},
		{name: "no text of its own", lines: join(front, call, start, forkSays(t, bash())), want: []string{task, payload}},
		{name: "a report of its own", lines: join(front, call, start, forkSays(t, text("own note")), forkSays(t, handback("own report"))),
			want: []string{task, "reply: own note|own report"}},
		{name: "a report in front", lines: join(front, claude(t, handback("PARENT REPORT")), call, start, mine), want: []string{task, reply}},
		{name: "two calls that one record answers", lines: join(front, claude(t, forkCall("f0", "check a"), forkCall("f1", "check b")), forkStart(t, "check b", "f0", "f1"), mine),
			want: []string{task, reply}},
		{name: "two calls of which one prompt ends in the other", lines: join(front, claude(t, forkCall("f0", "b"), forkCall("f1", "check b")), forkStart(t, "check b", "f0", "f1"), mine),
			want: []string{task, reply}},
		{name: "a fork that a fork started", lines: join(front, claude(t, forkCall("f0", "check a")), forkStart(t, "check a", "f0"), forkSays(t, text("FIRST FORK")), call, start, mine),
			want: []string{task, reply}},
		{name: "a prompt that is not ASCII", lines: join(front, claude(t, forkCall("f1", "skontroluj ž")), forkStart(t, "skontroluj ž", "f1"), mine), want: []string{"prompt: skontroluj ž", reply}},

		{name: "no start, known by its own records", agent: "researcher", lines: join(front, mine), want: []string{payload}},
		{name: "no start, known by the reference to its context", agent: "researcher", lines: join(jsonText(t, block{"type": "fork-context-ref"}), front), want: []string{payload}},
		{name: "no start, known by its type alone", lines: join(front), want: []string{payload}},
		{name: "no start and no last message", noPayload: true, lines: join(front, mine)},
		{name: "a start without its call", lines: join(front, start, mine), want: []string{payload}},
		{name: "a start that does not end in the prompt", lines: join(front, call, forkStart(t, "check b, please", "f1"), mine), want: []string{payload}},
		{name: "a start of another call", lines: join(front, call, forkStart(t, "check b", "f9"), mine), want: []string{payload}},
		{name: "a call with an empty prompt", lines: join(front, claude(t, forkCall("f1", "")), forkStart(t, "", "f1"), mine), want: []string{payload}},

		{name: "an ordinary subagent that starts others", agent: "researcher", lines: join(userRecord(t, "find it", nil), claude(t, text("note"), forkCall("f1", "check b")),
			userRecord(t, []block{{"type": "tool_result", "tool_use_id": "f1", "content": []block{text("check b")}}}, nil), claude(t, text("answer"))),
			want: []string{"prompt: find it", "reply: note|answer"}},
		{name: "an ordinary subagent with words beside a result", agent: "researcher", lines: join(userRecord(t, "find it", nil), claude(t, text("note"), forkCall("f1", "check b")),
			userRecord(t, []block{{"type": "tool_result", "tool_use_id": "f1", "content": "ok"}, text("go on")}, nil), claude(t, text("answer"))),
			want: []string{"prompt: find it", "reply: note|answer"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newOffsetRig(t)
			r.capture(true)
			stop := Normalized{Event: policy.Event{Kind: policy.EventSubagentStop}, AgentType: "fork", AgentID: "f1",
				AgentTranscriptPath: r.transcript, AgentReply: "from the payload"}
			if tc.agent != "" {
				stop.AgentType = tc.agent
			}
			if tc.noPayload {
				stop.AgentReply = ""
			}
			said := func() (got []string) {
				for _, c := range r.svc.captured() {
					s := c.Text
					if c.AnswerAt > 0 {
						s = strings.TrimSuffix(s[:c.AnswerAt], "\n") + "|" + s[c.AnswerAt:]
					}
					got = append(got, c.Kind+": "+s)
				}
				return got
			}
			appendTranscript(t, r.transcript, strings.Join(tc.lines, "\n")+"\n")
			r.decide(stop)
			if got := said(); strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("captures = %q, want %q", got, tc.want)
			}
			// A stop sent again after a line without text records nothing.
			appendTranscript(t, r.transcript, jsonText(t, block{"type": "attachment"})+"\n")
			r.decide(stop)
			if got := said(); strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Fatalf("captures after the stop sent again = %q, want %q", got, tc.want)
			}
			// The next stop reads only what the fork wrote since, also when the
			// first one did not find the start.
			appendTranscript(t, r.transcript, forkSays(t, text("more"))+"\n")
			r.decide(stop)
			if got, want := said(), append(tc.want, "reply: more"); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("captures after the next stop = %q, want %q", got, want)
			}
		})
	}
}
