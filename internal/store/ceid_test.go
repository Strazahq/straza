package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/audit"
)

// TestCEIDKey pins the key the store writes and looks up for a record id: an
// id of up to 256 bytes is its own key, a longer one is "sha256:" and the
// lowercase hex SHA-256 of its bytes, the bound counts bytes and not
// characters, and the empty id stays empty.
func TestCEIDKey(t *testing.T) {
	hashed := func(id string) string {
		sum := sha256.Sum256([]byte(id))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	uuid := "0b8e4f2a-5c1d-4e7b-9a3f-6d2c8b1e0f47"
	at := strings.Repeat("a", 256)
	over := strings.Repeat("a", 257)
	big := strings.Repeat("f", 4096)
	wide := strings.Repeat("é", 200) // 200 characters, 400 bytes
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"the empty id", "", ""},
		{"a 36 character id", uuid, uuid},
		{"exactly 256 bytes", at, at},
		{"257 bytes", over, hashed(over)},
		{"4096 bytes", big, hashed(big)},
		{"200 two-byte characters, 400 bytes", wide, hashed(wide)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ceIDKey(tt.id)
			if got != tt.want {
				t.Fatalf("ceIDKey(%d bytes) = %q, want %q", len(tt.id), got, tt.want)
			}
			if again := ceIDKey(tt.id); again != got {
				t.Fatalf("the same id gave %q and then %q", got, again)
			}
			if len(got) > 256 {
				t.Fatalf("the key holds %d bytes, want at most 256", len(got))
			}
		})
	}
}

// longHexID answers a record id of 4096 random hex characters.
func longHexID(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 2048)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

// storedKeys answers the ce_id column of table, sorted.
func storedKeys(t *testing.T, s Store, table string) []string {
	t.Helper()
	rows, err := s.(*sqlStore).query(context.Background(), `SELECT ce_id FROM `+table)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// shortKeys prints keys with each one cut to 80 bytes and its length.
func shortKeys(keys []string) string {
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%.80q (%d bytes)", k, len(k)))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// TestAuditLongCEID pins that a record whose id does not fit an index entry
// reaches the chain beside an ordinary one, keyed by its hash, that the same
// batch appended again adds no row, and that the chain keeps the record as
// it was sent. The single Append and ExistsCE use the same key.
func TestAuditLongCEID(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		long := longHexID(t)
		ce := func(id string) string { return `{"id":"` + id + `","type":"straza.audit.tool"}` }
		batch := []ChainEvent{{CEID: long, CE: ce(long)}, {CEID: "ce-ordinary", CE: ce("ce-ordinary")}}
		for i, want := range []int{2, 0} {
			n, err := s.Audit().AppendChained(ctx, batch, audit.Genesis, audit.Link)
			if err != nil || n != want {
				t.Fatalf("append %d: %d rows with %v, want %d", i+1, n, err, want)
			}
		}
		recs, err := s.Audit().List(ctx, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(recs) != 2 || recs[0].CE != ce(long) || recs[1].CE != ce("ce-ordinary") {
			t.Fatalf("the chain holds %d records, want the two as they were sent", len(recs))
		}
		if got, want := storedKeys(t, s, "audit_log"), []string{"ce-ordinary", ceIDKey(long)}; !slices.Equal(got, want) {
			t.Fatalf("ce_id holds %s, want %s", shortKeys(got), shortKeys(want))
		}

		other := longHexID(t)
		if _, err := s.Audit().Append(ctx, other, ce(other), recs[1].Hash, "h-other"); err != nil {
			t.Fatalf("Append: %v", err)
		}
		for _, id := range []string{long, other} {
			if ok, err := s.Audit().ExistsCE(ctx, id); err != nil || !ok {
				t.Fatalf("ExistsCE = %v, %v, want true", ok, err)
			}
		}
	})
}

// TestConversationLongCEID pins the same for a captured turn: a turn whose
// id does not fit an index entry lands beside an ordinary one, keyed by its
// hash, and the same batch inserted again adds no turn.
func TestConversationLongCEID(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		long := longHexID(t)
		turn := func(id, content string) ConversationTurn {
			return ConversationTurn{CEID: id, SessionID: "s-long", UserID: "u1", Kind: "prompt",
				Mode: "verbatim", Content: content, ContentHash: "sha256:" + id[:8]}
		}
		batch := []ConversationTurn{turn(long, "the long one"), turn("ce-ordinary", "the ordinary one")}
		for i, want := range []int{2, 0} {
			n, err := s.Conversations().InsertBatch(ctx, batch)
			if err != nil || n != want {
				t.Fatalf("insert %d: %d turns with %v, want %d", i+1, n, err, want)
			}
		}
		if _, err := s.Conversations().Insert(ctx, turn(long, "the long one")); !errors.Is(err, ErrConflict) {
			t.Fatalf("Insert of the stored turn again answered %v, want ErrConflict", err)
		}
		turns, err := s.Conversations().ListBySession(ctx, "s-long", 0)
		if err != nil || len(turns) != 2 {
			t.Fatalf("the session holds %d turns with %v, want 2", len(turns), err)
		}
		if got, want := storedKeys(t, s, "conversation_turns"), []string{"ce-ordinary", ceIDKey(long)}; !slices.Equal(got, want) {
			t.Fatalf("ce_id holds %s, want %s", shortKeys(got), shortKeys(want))
		}
	})
}
