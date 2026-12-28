package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// retiredHashKeyPrefix is the settings key prefix of the hashes that an
// administrator retired while the answering strazad rendered them. A start
// registers what it renders, so without the key it would let the machines
// in that the retirement shut out. The value is the time of the retirement.
const retiredHashKeyPrefix = "attestation.retired."

// retiredHashLog is the Warn line of one remembered hash at a start. It takes
// the time of the retirement and the command that lifts it.
const retiredHashLog = "An administrator retired the hash of this hook configuration at %s, so strazad does not register it, " +
	"and machines with it get no managed session. To accept it again, run `%s`."

// retiredHashKey is the settings key of the registry row h. The platform is
// free text of whoever registered the row, so it stands last.
func retiredHashKey(h store.AttestationHash) string {
	return retiredHashKeyPrefix + strings.Join([]string{h.Artifact, h.Harness, h.Hash, h.Platform}, "|")
}

// retiredHash reads the row that key, made by retiredHashKey, stands for.
func retiredHash(key string) store.AttestationHash {
	var h store.AttestationHash
	h.Artifact, key, _ = strings.Cut(strings.TrimPrefix(key, retiredHashKeyPrefix), "|")
	h.Harness, key, _ = strings.Cut(key, "|")
	h.Hash, h.Platform, _ = strings.Cut(key, "|")
	return h
}

// rememberRetirement writes the key of the registry row id when its hash is
// current, so that no start registers it again. Any other row leaves none:
// operators retire the hashes of earlier releases after an upgrade, and a
// rollback to such a release must register its hash again.
func (a *App) rememberRetirement(ctx context.Context, id string) error {
	rows, err := a.store.AttestationHashes().List(ctx)
	if err != nil {
		return err
	}
	for _, h := range rows {
		if h.ID == id && a.toAttestationHashPayload(h).Current {
			return a.store.Settings().Set(ctx, retiredHashKey(h), time.Now().UTC().Format(time.RFC3339))
		}
	}
	return nil
}

// liftRetirement deletes the key of the registry row h and reports whether
// there was one.
func (a *App) liftRetirement(ctx context.Context, h store.AttestationHash) (bool, error) {
	err := a.store.Settings().Delete(ctx, retiredHashKey(h))
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// hashRegistry is the expected-hash registry as a start of strazad finds it,
// and the retired hashes with their times. Both are keyed by retiredHashKey.
type hashRegistry struct {
	rows    map[string]store.AttestationHash
	retired map[string]string
}

// readHashRegistry reads the registry and then the retired hashes. A
// retirement writes its key before it deletes the row, so in this order a
// hash that is in neither was not retired when the read ended.
func (a *App) readHashRegistry(ctx context.Context) (hashRegistry, error) {
	rows, err := a.store.AttestationHashes().List(ctx)
	if err != nil {
		return hashRegistry{}, err
	}
	reg := hashRegistry{rows: make(map[string]store.AttestationHash, len(rows))}
	for _, h := range rows {
		reg.rows[retiredHashKey(h)] = h
	}
	reg.retired, err = a.store.Settings().ListPrefix(ctx, retiredHashKeyPrefix)
	return reg, err
}

// accepts reports whether a row of the registry lets in a machine that
// reports h. For an h without a platform that is a row of any platform.
func (r hashRegistry) accepts(h store.AttestationHash) bool {
	for _, row := range r.rows {
		if row.Artifact == h.Artifact && row.Hash == h.Hash &&
			(row.Harness == "" || row.Harness == h.Harness) &&
			(row.Platform == "" || h.Platform == "" || row.Platform == h.Platform) {
			return true
		}
	}
	return false
}

// enforceRetirements removes the rows of reg whose hash is retired, which a
// replica that does not know the keys registered, and logs each retired hash
// that no other row accepts. Of several replicas that remove one row, the
// one whose delete found it records that.
func (a *App) enforceRetirements(ctx context.Context, reg hashRegistry) error {
	keys := slices.Sorted(maps.Keys(reg.retired))
	for _, key := range keys {
		row, ok := reg.rows[key]
		if !ok {
			continue
		}
		delete(reg.rows, key)
		err := a.store.AttestationHashes().Delete(ctx, row.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		a.emitEventCtx(ctx, "straza.identity.updated", map[string]any{
			"action": "attestation-hash.removed", "artifact": row.Artifact,
			"harness": row.Harness, "platform": row.Platform, "via": "harness-config render",
		})
	}
	for _, key := range keys {
		h := retiredHash(key)
		if reg.accepts(h) {
			continue
		}
		a.log.Warn(fmt.Sprintf(retiredHashLog, reg.retired[key], attestationAddCommand(h)),
			"artifact", h.Artifact, "platform", h.Platform, "hash", h.Hash)
	}
	return nil
}

// attestationAddCommand is the command that registers h.
func attestationAddCommand(h store.AttestationHash) string {
	cmd := "strazactl attestation add --artifact " + h.Artifact + " --harness " + h.Harness
	if h.Platform != "" {
		cmd += " --platform " + h.Platform
	}
	return cmd + " --hash " + h.Hash
}
