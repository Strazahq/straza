package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// refusedUploadEvent is the event of the straza.audit.tool record of
// uploaded records that strazad refused (spec/events revision 94).
const refusedUploadEvent = "audit.refused"

// refusedUploadIDPrefix opens the id of every such record. A client can work
// the rest of the id out, and the chain keeps the first record of an id, so
// normalizeClientCE takes an id with this prefix off an uploaded record.
const refusedUploadIDPrefix = refusedUploadEvent + ":"

// refusedUploadReason is the reason of the record, around the why of the
// refusal that its log line gives.
const refusedUploadReason = "strazad refused these records because the session they name %s. The client has deleted them, so this record is their only trace."

// refusedUploads are the records of one upload of c that was refused in
// part or whole, one for each session of refused. They are filed under the
// uploader, and the names the client chose are cut as in the log line.
func (a *App) refusedUploads(c authn.Claims, refused []*namedVerdict) ([]store.OutboxEvent, error) {
	out := make([]store.OutboxEvent, len(refused))
	for i, v := range refused {
		data := map[string]any{"event": refusedUploadEvent, "session": c.Session, "user": c.Subject, "harness": c.Harness,
			"namedSession": logCut(v.named), "refusedRecords": v.count, "reason": fmt.Sprintf(refusedUploadReason, v.why.why)}
		if v.first != "" {
			data["firstRecord"] = logCut(v.first)
		}
		var err error
		if out[i], err = cloudEventWithID(refusedUploadID(c.Session, v.named, v.first), a.instance, "straza.audit.tool", data); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// refusedUploadID is the id of the record of a refusal: one and the same for
// an upload that a client sends again, so the chain holds one record of it.
// A first record without an id gives a fresh one, because two uploads of
// such records cannot be told apart and the second must not go unseen.
func refusedUploadID(session, named, first string) string {
	if first == "" {
		return refusedUploadIDPrefix + uuid.NewString()
	}
	raw, _ := json.Marshal([]string{session, named, first})
	sum := sha256.Sum256(raw)
	return refusedUploadIDPrefix + hex.EncodeToString(sum[:])
}
