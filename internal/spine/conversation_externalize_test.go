package spine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/strazahq/straza/internal/bodystore"
	"github.com/strazahq/straza/internal/store"
)

// TestConversationExternalize pins the body store write path: body BEFORE row
// (the flag and the body's hash are only set after a successful Put), and one
// object per stored text, whatever content hash the turns carry.
func TestConversationExternalize(t *testing.T) {
	mem := bodystore.NewMemory()
	c := &ConversationConsumer{bodies: mem}
	turns := []store.ConversationTurn{
		{CEID: "e1", SessionID: "s", Kind: "prompt", Content: "same prompt", ContentHash: "sha256:dup"},
		{CEID: "e2", SessionID: "s", Kind: "prompt", Content: "same prompt", ContentHash: "sha256:dup"},
		{CEID: "e3", SessionID: "s", Kind: "reply", Content: "a reply", ContentHash: "sha256:uniq"},
		{CEID: "e4", SessionID: "s", Kind: "prompt", Content: "same [masked]", ContentHash: "sha256:dup"},
		{CEID: "e5", SessionID: "s", Kind: "reply", Content: "a reply", ContentHash: "sha256:another"},
	}
	if err := c.externalize(context.Background(), turns); err != nil {
		t.Fatal(err)
	}
	if mem.Len() != 3 {
		t.Fatalf("stored objects = %d, want 3, one per stored text", mem.Len())
	}
	for i, turn := range turns {
		sum := sha256.Sum256([]byte(turn.Content))
		if !turn.BodyExternal || turn.BodyHash != "sha256:"+hex.EncodeToString(sum[:]) {
			t.Fatalf("turn %d external=%v under %q, want the hash of its own text", i, turn.BodyExternal, turn.BodyHash)
		}
		if body, err := mem.Get(context.Background(), bodystore.BodyName(turn.BodyHash)); err != nil || string(body) != turn.Content {
			t.Fatalf("turn %d reads %q, %v; want %q", i, body, err, turn.Content)
		}
		if _, err := mem.Get(context.Background(), turn.ContentHash); !errors.Is(err, bodystore.ErrNotFound) {
			t.Fatalf("turn %d wrote an object under its content hash, where an older turn's may stand (%v)", i, err)
		}
	}

	// A failed Put flags nothing, so no row can name a body that is not there.
	refused := []store.ConversationTurn{{CEID: "e6", Content: "x", ContentHash: "sha256:x"}}
	if err := (&ConversationConsumer{bodies: refusingBodies{}}).externalize(context.Background(), refused); err == nil {
		t.Fatal("externalize took a failed Put for a stored body")
	}
	if refused[0].BodyExternal || refused[0].BodyHash != "" {
		t.Fatalf("a failed Put flagged the turn: %+v", refused[0])
	}

	// nil store: no-op, nothing flagged.
	inline := &ConversationConsumer{}
	plain := []store.ConversationTurn{{CEID: "e4", Content: "x", ContentHash: "sha256:x"}}
	if err := inline.externalize(context.Background(), plain); err != nil {
		t.Fatal(err)
	}
	if plain[0].BodyExternal || plain[0].BodyHash != "" {
		t.Fatal("inline consumer flagged a turn external")
	}
}

// refusingBodies is a body store that takes no body.
type refusingBodies struct{ bodystore.Store }

func (refusingBodies) Put(context.Context, string, []byte) error {
	return errors.New("the bucket refused the write")
}
