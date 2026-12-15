package store

import (
	"crypto/sha256"
	"encoding/hex"
)

// ceIDMaxBytes is the longest record id, in bytes, that the store keeps as
// it is in the ce_id columns of audit_log and conversation_turns.
const ceIDMaxBytes = 256

// ceIDKey answers the dedupe key that the store writes and looks up in the
// ce_id columns for the record id id. An id of up to ceIDMaxBytes bytes is
// its own key, and the empty id stays empty. A longer id is keyed by
// "sha256:" and the lowercase hex SHA-256 of its bytes, because a client
// chooses the id and Postgres refuses an index entry over 2704 bytes. Such
// a row would fail its whole batch on every delivery and stop the chain.
func ceIDKey(id string) string {
	if len(id) <= ceIDMaxBytes {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "sha256:" + hex.EncodeToString(sum[:])
}
