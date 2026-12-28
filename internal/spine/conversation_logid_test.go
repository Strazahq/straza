package spine

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// ackedMsg is a delivered message that keeps how it was answered. Any other
// call panics on the nil jetstream.Msg inside.
type ackedMsg struct {
	jetstream.Msg
	data   []byte
	answer string
}

func (m *ackedMsg) Data() []byte { return m.data }
func (m *ackedMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Timestamp: time.Now()}, nil
}
func (m *ackedMsg) Ack() error  { m.answer = "ack"; return nil }
func (m *ackedMsg) Nak() error  { m.answer = "nak"; return nil }
func (m *ackedMsg) Term() error { m.answer = "term"; return nil }

// TestRefusedTurnLogsAShortID pins the record id in the Warn line of a turn
// the store refused: the client chooses the id, so the line holds at most 64
// bytes of it and the mark, and a shorter id is whole. The turn is
// terminated whatever its id.
func TestRefusedTurnLogsAShortID(t *testing.T) {
	cases := []struct{ name, id, want string }{
		{"a short id is whole", "cap-bad", "cap-bad"},
		{"64 bytes are whole", strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{"65 bytes are cut", strings.Repeat("a", 65), strings.Repeat("a", 64) + "…"},
		{"5,000 bytes are cut", strings.Repeat("a", 5000), strings.Repeat("a", 64) + "…"},
		{"a cut never splits a character", strings.Repeat("a", 63) + strings.Repeat("€", 10), strings.Repeat("a", 63) + "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			c := NewConversationConsumer(refusingStore{Store: newRelayStore(t), bad: tc.id}, nil,
				slog.New(slog.NewJSONHandler(&logs, nil)), nil)
			msg := &ackedMsg{data: captureCE(tc.id, "hello")}
			c.landEach(context.Background(), []jetstream.Msg{msg})
			if msg.answer != "term" {
				t.Errorf("the refused turn was answered %q, want term", msg.answer)
			}
			var line struct {
				Level string `json:"level"`
				CE    string `json:"ce"`
			}
			if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
				t.Fatalf("the log is not one JSON line: %v\n%.500s", err, logs.String())
			}
			if line.Level != "WARN" || line.CE != tc.want {
				t.Errorf("the %s line names %q, want a WARN line with %q", line.Level, line.CE, tc.want)
			}
		})
	}
}
