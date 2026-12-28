package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/fxamacker/cbor/v2"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// ToolNamesChange says what SealToolNames changes: the id of the snapshot it
// replaces and of the one it made, the number of sets that one carries, and
// the harness tool names whose entry is new, differs or is gone, each as
// harness/name and in order.
type ToolNamesChange struct {
	Old, New                string
	Sets                    int
	Added, Changed, Removed []string
}

// ServeToolNames sets the table of harness tool names that every snapshot
// the service seals from now on carries. The caller sets it before Load.
func (s *Service) ServeToolNames(names policy.ToolNames) { s.names = names }

// SealToolNames gives the active snapshot the service's table of harness
// tool names, for a strazad that starts on a snapshot another release or
// configuration sealed. When the live snapshot carries another table, it
// seals the same documents, profile default and offline grace again with the
// service's own, stores and activates that snapshot in one transaction with
// the events that records makes of the change, and makes it live. It
// answers the new snapshot's id, and "" when the tables were equal or when
// another snapshot became active first, which it then makes live. On an
// error the live snapshot stays, and the active one too. The caller has run
// Load, and no request is served yet.
func (s *Service) SealToolNames(ctx context.Context, records func(ToolNamesChange) ([]store.OutboxEvent, error)) (string, error) {
	cur := s.Current()
	snap, err := payloadOf(cur.Signed)
	if err != nil {
		return "", fmt.Errorf("snapshot: decode %s: %w", cur.ID, err)
	}
	equal, err := sameNames(snap.ToolNames, s.names)
	if err != nil || equal {
		return "", err
	}
	b, err := s.sealInput(ctx, policy.CompileInput{
		Documents:    snap.Documents,
		LocalDefault: snap.LocalDefault,
		MaxAge:       snap.MaxAgeSecs,
		// A client never adopts a snapshot compiled before the one it holds,
		// so a clock that is behind must not make this one look older.
		CreatedUnix: max(time.Now().Unix(), snap.CreatedUnix),
		ToolNames:   s.names,
	})
	if err != nil {
		return "", err
	}
	change := ToolNamesChange{Old: cur.ID, New: b.ID, Sets: b.Sets}
	change.Added, change.Changed, change.Removed = diffNames(snap.ToolNames, s.names)
	events, err := records(change)
	if err != nil {
		return "", fmt.Errorf("snapshot: the records of the new table could not be made: %w", err)
	}
	err = s.store.Snapshots().ReplaceActive(ctx, store.Snapshot{ID: b.ID, SignerKeyID: b.SignerKeyID, Blob: b.Blob}, cur.ID, events)
	if errors.Is(err, store.ErrConflict) {
		return "", s.Load(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("snapshot: store the snapshot with the new table: %w", err)
	}
	s.swap(&Current{Engine: b.Engine, ID: b.ID, Signed: b.Blob, MaxAge: b.MaxAge}, "tool-names")
	return b.ID, nil
}

// sameNames reports whether a and b are the same table on the wire.
func sameNames(a, b policy.ToolNames) (bool, error) {
	if len(a) == 0 && len(b) == 0 {
		return true, nil
	}
	rawA, err := cbor.Marshal(a)
	if err != nil {
		return false, err
	}
	rawB, err := cbor.Marshal(b)
	return bytes.Equal(rawA, rawB), err
}

// entry is what a table says of one tool name.
type entry struct {
	kind string
	keys policy.ToolInputKeys
	own  bool
}

// entries answers what names says of every tool, by harness/name.
func entries(names policy.ToolNames) map[string]entry {
	out := map[string]entry{}
	for harness, table := range names {
		for name, kind := range table.Kinds {
			keys, own := table.Inputs[name]
			out[harness+"/"+name] = entry{kind: kind, keys: keys, own: own}
		}
	}
	return out
}

// diffNames answers the tool names that only next has, that both have with
// different entries, and that only old has, each in order.
func diffNames(old, next policy.ToolNames) (added, changed, removed []string) {
	was, is := entries(old), entries(next)
	for name, e := range is {
		switch before, ok := was[name]; {
		case !ok:
			added = append(added, name)
		case !reflect.DeepEqual(before, e):
			changed = append(changed, name)
		}
	}
	for name := range was {
		if _, ok := is[name]; !ok {
			removed = append(removed, name)
		}
	}
	slices.Sort(added)
	slices.Sort(changed)
	slices.Sort(removed)
	return added, changed, removed
}
