package agentguard

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// codexEvent is one event_msg record of a Codex rollout.
func codexEvent(t *testing.T, kind string, more block) string {
	payload := block{"type": kind}
	for k, v := range more {
		payload[k] = v
	}
	return jsonText(t, block{"type": "event_msg", "payload": payload})
}

// TestCodexChildReply pins what the stop of a Codex child records. The
// records are cut from the rollouts of Codex 0.147.0 and 0.179.0, in their
// order, with made-up ids: a child that forks its parent's history has that
// history at the front of its own rollout, and its own part begins at the
// task_started record of the turn that its SubagentStop names. The stop
// answers only what stands after that record. When it cannot tell the two
// apart, it answers the payload's last message, or nothing without one.
func TestCodexChildReply(t *testing.T) {
	adapters, err := LoadAdapters()
	if err != nil {
		t.Fatal(err)
	}
	const (
		commentary = "CHILD COMMENTARY: I run it."
		final      = "CHILD FINAL: done."
		own        = commentary + "\n" + final
		first      = "FIRST TURN FINAL: hello."
		parent     = "PARENT COMMENTARY: I start a helper."
	)
	started := func(turn string) string {
		return codexEvent(t, "task_started", block{"turn_id": turn, "turn_attribution": block{"turn_id": turn}})
	}
	// said is an assistant message after its event_msg twin.
	said := func(phase, s string) []string {
		return []string{codexEvent(t, "agent_message", block{"message": s, "phase": phase}), codex(t, phase, s)}
	}
	// turn is one turn of the child, from its start to its end.
	turn := func(id string, messages ...[]string) []string {
		lines := []string{started(id), jsonText(t, block{"type": "turn_context", "payload": block{"turn_id": id}}),
			jsonText(t, block{"type": "response_item", "payload": block{"type": "agent_message", "author": "/root", "recipient": "/root/alpha",
				"content": []block{{"type": "input_text", "text": "Message Type: NEW_TASK"}}}})}
		for _, m := range messages {
			lines = append(lines, m...)
		}
		return append(lines, codexEvent(t, "task_complete", block{"turn_id": id, "last_agent_message": final}))
	}
	meta := func(id string) string {
		return jsonText(t, block{"type": "session_meta", "payload": block{"id": id}})
	}
	history := slices.Concat([]string{meta("child"), meta("parent"), started("parent-1")}, said("final_answer", first),
		[]string{codexEvent(t, "task_complete", block{"turn_id": "parent-1", "last_agent_message": first}), started("parent-2")},
		said("commentary", parent), []string{codexCall(t), codexEvent(t, "turn_aborted", block{"turn_id": "parent-2"})})
	// The older tool set leaves the parent's messages out and keeps their twins.
	twins := []string{meta("child"), meta("parent"), started("parent-1"),
		codexEvent(t, "agent_message", block{"message": parent, "phase": "commentary"})}
	mine := turn("child-1", said("commentary", commentary), []string{codexCall(t)}, said("final_answer", final))

	// noText are lines that a turn writes without a message.
	noText := []string{codexCall(t), codexEvent(t, "token_count", nil)}

	// A step is what a hook of the child sees: the lines written since the
	// step before, then the event.
	type step struct {
		lines []string
		event block
	}
	stop := func(more block) block {
		ev := block{"hook_event_name": "SubagentStop", "turn_id": "child-1", "last_assistant_message": final}
		for k, v := range more {
			if ev[k] = v; v == nil {
				delete(ev, k)
			}
		}
		return ev
	}
	split := localapi.CaptureRequest{Kind: localapi.CaptureReply, Text: own, AnswerAt: len(commentary) + 1}
	whole := func(s string) localapi.CaptureRequest {
		return localapi.CaptureRequest{Kind: localapi.CaptureReply, Text: s}
	}
	tests := []struct {
		name  string
		steps []step
		want  []localapi.CaptureRequest
	}{
		{name: "a forked child", steps: []step{{slices.Concat(history, mine), stop(nil)}}, want: []localapi.CaptureRequest{split}},
		{name: "a forked child of the older tool set", steps: []step{{slices.Concat(twins, mine), stop(nil)}}, want: []localapi.CaptureRequest{split}},
		{name: "a child that is not forked", steps: []step{{slices.Concat([]string{meta("child")}, mine), stop(nil)}}, want: []localapi.CaptureRequest{split}},
		{name: "a forked child with an answer and no commentary", steps: []step{{slices.Concat(history, turn("child-1", said("final_answer", final))), stop(nil)}},
			want: []localapi.CaptureRequest{whole(final)}},
		{name: "a forked child that wrote nothing", steps: []step{{slices.Concat(history, turn("child-1")), stop(block{"last_assistant_message": nil})}}},
		{name: "a second turn of the same child", steps: []step{
			{slices.Concat(history, mine), stop(nil)},
			{turn("child-2", said("commentary", "MORE"), said("final_answer", "SECOND FINAL")), stop(block{"turn_id": "child-2", "last_assistant_message": "SECOND FINAL"})},
		}, want: []localapi.CaptureRequest{split, {Kind: localapi.CaptureReply, Text: "MORE\nSECOND FINAL", AnswerAt: 5}}},
		{name: "a child whose own prompt came after the start of its turn", steps: []step{
			{slices.Concat(history, mine[:2]), block{"hook_event_name": "UserPromptSubmit", "turn_id": "child-1", "prompt": "TASK"}},
			{mine[2:], stop(nil)},
		}, want: []localapi.CaptureRequest{{Kind: localapi.CapturePrompt, Text: "TASK"}, split}},
		{name: "more of the same turn after a stop", steps: []step{
			{slices.Concat(history, mine), stop(nil)},
			{slices.Concat(said("commentary", "MORE"), said("final_answer", "LAST")), stop(block{"last_assistant_message": "LAST"})},
		}, want: []localapi.CaptureRequest{split, {Kind: localapi.CaptureReply, Text: "MORE\nLAST", AnswerAt: 5}}},
		{name: "a stop sent twice", steps: []step{{slices.Concat(history, mine), stop(nil)}, {nil, stop(nil)}}, want: []localapi.CaptureRequest{split}},
		{name: "a stop sent twice after the child's own prompt", steps: []step{
			{slices.Concat(history, mine[:2]), block{"hook_event_name": "UserPromptSubmit", "turn_id": "child-1", "prompt": "TASK"}},
			{mine[2:], stop(nil)}, {nil, stop(nil)},
		}, want: []localapi.CaptureRequest{{Kind: localapi.CapturePrompt, Text: "TASK"}, split}},
		{name: "a stop sent twice with lines without text between", steps: []step{
			{slices.Concat(history, mine), stop(nil)}, {noText, stop(nil)},
		}, want: []localapi.CaptureRequest{split}},
		{name: "a second turn without a text the client reads", steps: []step{
			{slices.Concat(history, mine), stop(nil)},
			{slices.Concat(turn("child-2"), noText), stop(block{"turn_id": "child-2", "last_assistant_message": "SECOND FINAL"})},
		}, want: []localapi.CaptureRequest{split, whole("SECOND FINAL")}},
		{name: "a second turn without a text the client reads, sent twice", steps: []step{
			{slices.Concat(history, mine), stop(nil)},
			{turn("child-2"), stop(block{"turn_id": "child-2", "last_assistant_message": "SECOND FINAL"})},
			{noText, stop(block{"turn_id": "child-2", "last_assistant_message": "SECOND FINAL"})},
		}, want: []localapi.CaptureRequest{split, whole("SECOND FINAL")}},
		{name: "a second turn without text and without a last message", steps: []step{
			{slices.Concat(history, mine), stop(nil)}, {turn("child-2"), stop(block{"turn_id": "child-2", "last_assistant_message": nil})},
		}, want: []localapi.CaptureRequest{split}},
		{name: "a second turn whose start the client does not find and without text", steps: []step{
			{slices.Concat(history, mine), stop(nil)}, {noText, stop(block{"turn_id": "child-9", "last_assistant_message": "SECOND FINAL"})},
		}, want: []localapi.CaptureRequest{split, whole("SECOND FINAL")}},
		{name: "a first stop without text after the child's own prompt, sent twice", steps: []step{
			{slices.Concat(history, mine[:2]), block{"hook_event_name": "UserPromptSubmit", "turn_id": "child-1", "prompt": "TASK"}},
			{slices.Concat([]string{jsonText(t, block{"type": "response_item", "payload": block{"type": "message", "role": "user",
				"content": []block{{"type": "input_text", "text": "TASK"}}}})}, noText), stop(nil)},
			{noText, stop(nil)},
		}, want: []localapi.CaptureRequest{{Kind: localapi.CapturePrompt, Text: "TASK"}, whole(final)}},
		{name: "a stop sent twice whose turn_id is not in the file", steps: []step{
			{slices.Concat(history, mine), stop(block{"turn_id": "child-9"})}, {nil, stop(block{"turn_id": "child-9"})},
		}, want: []localapi.CaptureRequest{whole(final)}},
		{name: "a turn_id that is not in the file", steps: []step{{slices.Concat(history, mine), stop(block{"turn_id": "child-9"})}},
			want: []localapi.CaptureRequest{whole(final)}},
		{name: "a turn_id that is not in the file at a second stop", steps: []step{
			{slices.Concat(history, mine), stop(nil)},
			{said("commentary", "MORE"), stop(block{"turn_id": "child-9", "last_assistant_message": "LAST"})},
		}, want: []localapi.CaptureRequest{split, whole("LAST")}},
		{name: "a turn_id that is not in the file and no last message", steps: []step{{slices.Concat(history, mine),
			stop(block{"turn_id": "child-9", "last_assistant_message": nil})}}},
		{name: "no turn_id", steps: []step{{slices.Concat(history, mine), stop(block{"turn_id": nil})}}, want: []localapi.CaptureRequest{whole(final)}},
		{name: "a turn_id that is no string", steps: []step{{slices.Concat(history, mine), stop(block{"turn_id": 7})}}, want: []localapi.CaptureRequest{whole(final)}},
		{name: "no turn_id and no last message", steps: []step{{slices.Concat(history, mine), stop(block{"turn_id": nil, "last_assistant_message": nil})}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := newFakeService(t)
			svc.capture = policy.CaptureDirective{Conversations: true}
			d := serviceDecider{store: svc.store(t), svc: NewServiceClient()}
			rollout := filepath.Join(t.TempDir(), "rollout-child.jsonl")
			for _, s := range tc.steps {
				if len(s.lines) > 0 {
					appendTranscript(t, rollout, strings.Join(s.lines, "\n")+"\n")
				}
				payload := block{"session_id": "parent", "agent_id": "child", "agent_type": "default"}
				if s.event["hook_event_name"] == "SubagentStop" {
					payload["transcript_path"], payload["agent_transcript_path"] = "/nonexistent/rollout-parent.jsonl", rollout
				} else {
					payload["transcript_path"] = rollout
				}
				for k, v := range s.event {
					payload[k] = v
				}
				n, err := Normalize(adapters["codex"], payload)
				if err != nil {
					t.Fatal(err)
				}
				d.Decide(n)
			}
			for i := range tc.want {
				tc.want[i].Harness = localapi.Harness{Name: "codex", Session: "parent"}
				tc.want[i].AgentType, tc.want[i].AgentID = "default", "child"
			}
			if got := svc.captured(); !slices.Equal(got, tc.want) {
				t.Fatalf("captures = %+v\nwant %+v", got, tc.want)
			}
		})
	}
}
