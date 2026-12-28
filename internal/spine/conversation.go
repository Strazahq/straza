package spine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/store"
)

// ConversationMaxContent is the server-side ceiling on stored turn content.
// The CLIENT caps first (its knob, default 64 KiB); this is the defensive
// bound against a hostile or misconfigured client: content beyond it is cut
// and the turn is marked truncated (the CE keeps the original contentHash,
// so the chain still witnesses the full text).
const ConversationMaxContent = 64 << 10

// agentIDMax is the most bytes of a delegate's id that a stored turn keeps.
const agentIDMax = 256

// ConversationConsumer mirrors straza.audit.{prompt,reply} into the
// conversation_turns read model.
// The chain writer remains the tamper-evidence surface; this consumer builds
// the READABLE one. Duplicates (at-least-once) are dropped by CE id.
type ConversationConsumer struct {
	store store.Store
	bus   *events.Bus
	log   *slog.Logger
	// bodies, when non-nil, receives every turn's body BEFORE its row
	// lands. Rows then store metadata only and reads resolve transparently.
	bodies bodystore.Store
}

// NewConversationConsumer builds the consumer; bodies may be nil (inline).
func NewConversationConsumer(st store.Store, bus *events.Bus, log *slog.Logger, bodies bodystore.Store) *ConversationConsumer {
	return &ConversationConsumer{store: st, bus: bus, log: log, bodies: bodies}
}

// Run consumes capture events until ctx is done, in batches: fetch up
// to a chain-writer-sized batch, parse each turn, land the batch as ONE
// transaction (multi-row insert + summary upserts). A failed batch NAKs
// whole: nothing landed (atomic), and redelivery converges through the
// in-tx CE id filter.
func (c *ConversationConsumer) Run(ctx context.Context) error {
	cons, err := c.bus.ConversationConsumer(ctx)
	if err != nil {
		return fmt.Errorf("spine: conversation consumer: %w", err)
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		batch, err := cons.Fetch(chainBatch, jetstream.FetchMaxWait(2*time.Second))
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("spine: conversation fetch: %w", err)
		}
		var msgs []jetstream.Msg
		for m := range batch.Messages() {
			msgs = append(msgs, m)
		}
		if err := batch.Error(); err != nil {
			if len(msgs) == 0 {
				// A deleted stream or consumer answers every fetch at once
				// with an error and no message, so the loop would spin.
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("spine: conversation fetch: %w", err)
			}
			c.log.Warn("conversation: fetch", "err", err)
		}
		if len(msgs) == 0 {
			continue
		}
		var turns []store.ConversationTurn
		for _, m := range msgs {
			if turn, ok := c.turn(m); ok {
				turns = append(turns, turn)
			}
		}
		if err := c.externalize(ctx, turns); err != nil {
			c.log.Warn("conversation: body store put", "err", err)
			for _, m := range msgs {
				_ = m.Nak() // body-then-row: nothing landed, redeliver
			}
			continue
		}
		if _, err := c.store.Conversations().InsertBatch(ctx, turns); err != nil {
			if errors.Is(err, store.ErrInvalidData) || errors.Is(err, store.ErrConflict) {
				c.landEach(ctx, msgs)
				continue
			}
			c.log.Warn("conversation: insert batch", "err", err)
			for _, m := range msgs {
				_ = m.Nak()
			}
			continue
		}
		for _, m := range msgs {
			_ = m.Ack()
		}
	}
}

// landEach lands a batch one turn at a time after the database refused the
// batch on a row's values or on a duplicate key. A turn refused on its
// values, and a turn with an empty CE id that answers a duplicate key, is
// dropped from the read model and terminated so it cannot block every turn
// behind it: the read model holds one turn without an id, and the store
// does not dedupe the empty id, so every later one answers the same. The
// audit chain keeps its bytes (the chain writer consumed the same CE), so
// the evidence surface loses nothing. A turn with an id that answers a
// duplicate key lost a race to another pod and is NAKed, because its
// redelivery dedupes. Any other failure NAKs the turn as the batch path
// does.
func (c *ConversationConsumer) landEach(ctx context.Context, msgs []jetstream.Msg) {
	for _, m := range msgs {
		turn, ok := c.turn(m)
		if !ok {
			_ = m.Ack()
			continue
		}
		one := []store.ConversationTurn{turn}
		err := c.externalize(ctx, one)
		if err == nil {
			_, err = c.store.Conversations().InsertBatch(ctx, one)
		}
		switch {
		case err == nil:
			_ = m.Ack()
		case errors.Is(err, store.ErrInvalidData), errors.Is(err, store.ErrConflict) && turn.CEID == "":
			c.log.Warn("conversation: turn refused by the store and dropped from transcripts; the audit chain keeps it",
				"ce", logID(turn.CEID), "session", turn.SessionID, "err", err)
			_ = m.Term()
		default:
			_ = m.Nak()
		}
	}
}

// logIDMax is the most bytes of a record id that a log line holds.
const logIDMax = 64

// logID answers a record id as a log line names it: whole up to logIDMax
// bytes, and past that cut on a character boundary and ended with "…". The
// client chooses the id, so its length is bounded only by the record's.
func logID(id string) string {
	if len(id) <= logIDMax {
		return id
	}
	return strings.ToValidUTF8(id[:logIDMax], "") + "…"
}

// externalize persists bodies to the body store and names them on the turns:
// body BEFORE row (a row must only ever reference a durable body), with one
// Put per unique text in the batch. A body is named by the hash of its own
// bytes and never by ContentHash, the hash of the original text that the
// client sends: a masked and a word for word recording, or two cuts, of one
// original share that hash, and a client could send it with any text, so the
// later turn would replace the text of the earlier one. No-op without a
// configured store.
func (c *ConversationConsumer) externalize(ctx context.Context, turns []store.ConversationTurn) error {
	if c.bodies == nil {
		return nil
	}
	done := map[string]bool{}
	for i := range turns {
		t := &turns[i]
		hash := textHash(t.Content)
		if !done[hash] {
			if err := c.bodies.Put(ctx, bodystore.BodyName(hash), []byte(t.Content)); err != nil {
				return err
			}
			done[hash] = true
		}
		t.BodyExternal, t.BodyHash = true, hash
	}
	return nil
}

// turn is parse of a message, which the stream took at the time it names.
func (c *ConversationConsumer) turn(m jetstream.Msg) (store.ConversationTurn, bool) {
	took := time.Now()
	if meta, err := m.Metadata(); err == nil {
		took = meta.Timestamp
	}
	return c.parse(m.Data(), took)
}

// parse extracts one stored turn from a capture CE that strazad took at
// took; ok=false drops the message (malformed or not a prompt/reply; the
// chain writer already preserved the raw bytes).
func (c *ConversationConsumer) parse(data []byte, took time.Time) (store.ConversationTurn, bool) {
	var ce struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Time string `json:"time"`
		Data struct {
			Session     string `json:"session"`
			User        string `json:"user"`
			Content     string `json:"content"`
			Mode        string `json:"mode"`
			Truncated   bool   `json:"truncated"`
			ContentHash string `json:"contentHash"`
			AgentType   string `json:"agentType"` // delegate class (spec/events rev 13); "" = main lane
			// Raw, because a value of the wrong type is stored as none and
			// never costs the turn.
			AgentID  json.RawMessage `json:"agentId"`
			AnswerAt json.RawMessage `json:"answerAt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &ce); err != nil {
		// Malformed capture events are logged and dropped, not redelivered
		// forever: the chain writer already preserved the raw bytes.
		c.log.Warn("conversation: malformed CE, dropped", "err", err)
		return store.ConversationTurn{}, false
	}
	kind := strings.TrimPrefix(ce.Type, "straza.audit.")
	if kind != "prompt" && kind != "reply" {
		return store.ConversationTurn{}, false
	}
	turn := store.ConversationTurn{
		CEID:      ce.ID,
		SessionID: ce.Data.Session,
		UserID:    ce.Data.User,
		Kind:      kind,
		Mode:      ce.Data.Mode,
		Content:   ce.Data.Content,
		Truncated: ce.Data.Truncated,
		AgentType: ce.Data.AgentType,
		AgentID:   keptAgentID(ce.Data.AgentID),
	}
	if kind == "reply" {
		var at int
		_ = json.Unmarshal(ce.Data.AnswerAt, &at) // an error leaves 0, no place
		turn.AnswerAt = AnswerStart(turn.Content, at)
	}
	if turn.Mode == "" {
		turn.Mode = "verbatim"
	}
	if t, err := time.Parse(time.RFC3339Nano, ce.Time); err == nil {
		turn.At = events.ClientTime(t, took)
	}
	turn.ContentHash = ce.Data.ContentHash
	if !isContentHash(turn.ContentHash) {
		turn.ContentHash = textHash(turn.Content)
	}
	if len(turn.Content) > ConversationMaxContent {
		turn.Content, turn.AnswerAt = cutContent(turn.Content, turn.AnswerAt)
		turn.Truncated = true
	}
	return turn, true
}

// keptAgentID answers the delegate id that raw, a JSON value a client
// chose, holds, and "" when it is not a string, is over agentIDMax bytes or
// holds a control character.
func keptAgentID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) != nil || len(id) > agentIDMax || strings.ContainsFunc(id, unicode.IsControl) {
		return ""
	}
	return id
}

// AnswerStart answers at when the final answer of a reply can begin there in
// content: above 0, below its length and on a character boundary. Any other
// value answers 0, which means that content is not split.
func AnswerStart(content string, at int) int {
	if at <= 0 || at >= len(content) || !utf8.RuneStart(content[at]) {
		return 0
	}
	return at
}

// cutContent cuts content, which is longer than ConversationMaxContent, to
// at most that many bytes and answers it with the place of its answer.
// answerAt is that place in content, 0 when content is not split. A split
// content keeps its answer whole and loses the end of the notes before it.
// One whose answer fills the limit alone keeps the first part of the answer
// and no place, as a content that is not split keeps its first part.
func cutContent(content string, answerAt int) (string, int) {
	answer := content[answerAt:]
	if answerAt == 0 || len(answer) >= ConversationMaxContent {
		return headOf(answer, ConversationMaxContent), 0
	}
	notes := headOf(content[:answerAt], ConversationMaxContent-len(answer))
	return notes + answer, len(notes)
}

// headOf answers the first n bytes of text, which holds at least n. The cut
// may split a multibyte character, whose dangling lead bytes are dropped,
// because Postgres refuses invalid UTF-8.
func headOf(text string, n int) string {
	return strings.ToValidUTF8(text[:n], "")
}

// textHash answers "sha256:" and the lowercase hex SHA-256 of text.
func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// isContentHash says whether h is "sha256:" and a lowercase hex SHA-256, the
// only form a Straza client sends. A client chooses the value, and the read
// model indexes it, so any other text is replaced by the hash of the content
// the record carries. The audit chain keeps the record as it was sent.
func isContentHash(h string) bool {
	digits, ok := strings.CutPrefix(h, "sha256:")
	return ok && len(digits) == hex.EncodedLen(sha256.Size) &&
		strings.Trim(digits, "0123456789abcdef") == ""
}
