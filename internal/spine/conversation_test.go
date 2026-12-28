package spine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/strazahq/straza/internal/store"
)

func captureCE(id, content string) []byte {
	ce := map[string]any{
		"id": id, "type": "straza.audit.prompt", "time": time.Now().UTC().Format(time.RFC3339Nano),
		"data": map[string]any{"session": "sess-1", "user": "u1", "content": content},
	}
	b, _ := json.Marshal(ce)
	return b
}

// TestConversationParseCutKeepsValidUTF8 pins the server-side content cap:
// an ASCII cut is byte-exact, and a cut that splits a multibyte character
// drops the dangling lead bytes so the row stays valid UTF-8.
func TestConversationParseCutKeepsValidUTF8(t *testing.T) {
	c := &ConversationConsumer{log: slog.New(slog.NewTextHandler(bytes.NewBuffer(nil), nil))}
	cases := []struct {
		name    string
		content string
		wantLen int
	}{
		{"ascii cut", strings.Repeat("a", ConversationMaxContent+10), ConversationMaxContent},
		{"cut splits a three-byte character", strings.Repeat("a", ConversationMaxContent-1) + "€tail", ConversationMaxContent - 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn, ok := c.parse(captureCE("ce-"+tc.name, tc.content), time.Now())
			if !ok || !turn.Truncated {
				t.Fatalf("parse ok=%v truncated=%v, want a truncated turn", ok, turn.Truncated)
			}
			if len(turn.Content) != tc.wantLen || !utf8.ValidString(turn.Content) || !strings.HasPrefix(tc.content, turn.Content) {
				t.Fatalf("content len=%d valid=%v prefix=%v, want len %d of valid prefix",
					len(turn.Content), utf8.ValidString(turn.Content), strings.HasPrefix(tc.content, turn.Content), tc.wantLen)
			}
		})
	}
}

// TestConversationParseContentHash pins which content hash of a record the
// read model keeps. The client chooses the value, and Postgres refuses an
// index entry over 2704 bytes, so anything but a SHA-256 is replaced by the
// hash of the content and one record cannot hold up everyone's transcripts.
func TestConversationParseContentHash(t *testing.T) {
	sum := sha256.Sum256([]byte("hello"))
	own := "sha256:" + hex.EncodeToString(sum[:])
	full := "sha256:" + strings.Repeat("a", 64)
	cases := []struct{ name, sent, want string }{
		{"none", "", own},
		{"a SHA-256 is kept", full, full},
		{"over the index limit", "sha256:" + strings.Repeat("a", 4000), own},
		{"one digit short", full[:len(full)-1], own},
		{"one digit long", full + "a", own},
		{"uppercase digits", "sha256:" + strings.Repeat("A", 64), own},
		{"another object path", "sha256:" + strings.Repeat("../", 21) + "x", own},
		{"no algorithm", strings.Repeat("a", 64), own},
	}
	c := &ConversationConsumer{log: slog.New(slog.DiscardHandler)}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ce, err := json.Marshal(map[string]any{
				"id": "ce-1", "type": "straza.audit.prompt",
				"data": map[string]any{"session": "sess-1", "content": "hello", "contentHash": tc.sent},
			})
			if err != nil {
				t.Fatal(err)
			}
			turn, ok := c.parse(ce, time.Now())
			if !ok || turn.ContentHash != tc.want {
				t.Fatalf("parse ok=%v hash=%.80q, want %q", ok, turn.ContentHash, tc.want)
			}
		})
	}
}

// TestConversationParseTime pins the time of a turn: the client's own, unless
// no clock near strazad's can show it. A year that JSON or sqlite cannot hold
// would stop everyone's transcripts, and a turn in the future would outlive
// its retention.
func TestConversationParseTime(t *testing.T) {
	took := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, sent string
		want       time.Time
	}{
		{"now", "2026-12-22T12:00:00Z", took},
		{"another zone", "2026-12-22T13:59:00+02:00", took.Add(-time.Minute)},
		{"a clock half an hour ahead", "2026-12-22T12:30:00Z", took.Add(30 * time.Minute)},
		{"an hour ahead", "2026-12-22T13:00:00Z", took.Add(time.Hour)},
		{"over an hour ahead", "2026-12-22T13:00:01Z", took},
		{"the next century", "2126-12-22T12:00:00Z", took},
		{"the year 10000 in UTC", "9999-12-31T23:59:59-01:00", took},
		{"a month offline", "2026-11-22T12:00:00Z", took.Add(-30 * 24 * time.Hour)},
		{"seventy days offline", "2026-10-13T12:00:00Z", took.Add(-70 * 24 * time.Hour)},
		{"a clock that was never set", "1970-01-01T00:00:00Z", time.Unix(0, 0)},
		{"before 1970", "1969-12-31T23:59:59Z", took},
		{"before the year 0 in UTC", "0000-01-01T00:00:00+14:00", took},
		{"no time", "", time.Time{}},
		{"no RFC3339 time", "yesterday", time.Time{}},
	}
	c := &ConversationConsumer{log: slog.New(slog.DiscardHandler)}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ce, err := json.Marshal(map[string]any{"id": "ce-1", "type": "straza.audit.reply", "time": tc.sent, "data": map[string]any{"session": "sess-1", "content": "hello"}})
			if err != nil {
				t.Fatal(err)
			}
			turn, ok := c.parse(ce, took)
			if !ok || !turn.At.Equal(tc.want) || turn.At.Location() != time.UTC {
				t.Fatalf("parse ok=%v at=%v, want %v", ok, turn.At, tc.want)
			}
		})
	}
}

// refusingStore stands in for a database that refuses one turn on its values
// (Postgres SQLSTATE class 22) while taking every other row, independent of
// the dialect the test runs on.
type refusingStore struct {
	store.Store
	bad string
}

func (r refusingStore) Conversations() store.ConversationRepo {
	return refusingRepo{ConversationRepo: r.Store.Conversations(), bad: r.bad}
}

type refusingRepo struct {
	store.ConversationRepo
	bad string
}

func (r refusingRepo) InsertBatch(ctx context.Context, turns []store.ConversationTurn) (int, error) {
	for _, t := range turns {
		if t.CEID == r.bad {
			return 0, fmt.Errorf("%w: SQLSTATE 22021", store.ErrInvalidData)
		}
	}
	return r.ConversationRepo.InsertBatch(ctx, turns)
}

// TestConversationConsumerDropsRefusedTurn is the poison-batch contract: one
// turn the database will never take is dropped from the read model and
// terminated (one warning, no redelivery), and every turn around it lands.
func TestConversationConsumerDropsRefusedTurn(t *testing.T) {
	bus, ctx := startSpineBus(t)
	st := refusingStore{Store: newRelayStore(t), bad: "cap-bad"}
	for _, id := range []string{"cap-1", "cap-bad", "cap-2"} {
		if err := bus.Publish(ctx, "straza.audit.prompt", captureCE(id, "turn "+id)); err != nil {
			t.Fatalf("publish %s: %v", id, err)
		}
	}

	var logs bytes.Buffer
	cons := NewConversationConsumer(st, bus, slog.New(slog.NewTextHandler(&logs, nil)), nil)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- cons.Run(runCtx) }()

	jsCons, err := bus.ConversationConsumer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		turns, err := st.Store.Conversations().ListBySession(ctx, "sess-1", 0)
		if err != nil {
			t.Fatal(err)
		}
		info, err := jsCons.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) == 2 && info.NumAckPending == 0 && info.NumPending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("turns=%d ackPending=%d pending=%d, want the two good turns landed and the refused one terminated",
				len(turns), info.NumAckPending, info.NumPending)
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := strings.Count(logs.String(), "dropped from transcripts"); n != 1 {
		t.Fatalf("refused-turn warning logged %d times, want exactly once:\n%s", n, logs.String())
	}
	if !strings.Contains(logs.String(), "ce=cap-bad") {
		t.Fatalf("warning does not name the refused CE:\n%s", logs.String())
	}
}
