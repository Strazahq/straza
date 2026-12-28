package server

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/snapshot"
	"github.com/strazahq/straza/internal/store"
)

// actionToolNames is the action of the straza.audit.admin record strazad
// writes when it seals the active policy again with its own table of
// harness tool names.
const actionToolNames = "policies.tool-names"

// maxNamedTools is how many tool names that record holds over its three
// lists. The rest is counted.
const maxNamedTools = 50

// loadSnapshot makes the active policy snapshot live, and then gives it this
// strazad's table of harness tool names, so that an upgrade of strazad
// reaches the clients with the names a harness has now. A table that cannot
// be stored does not stop the boot: the snapshot that is active stays.
func (a *App) loadSnapshot(ctx context.Context, log *slog.Logger) error {
	names, err := agentguard.ServedToolNames()
	if err != nil {
		return fmt.Errorf("read the built-in harness tool mappings: %w", err)
	}
	a.snapshots.ServeToolNames(names)
	if err := a.snapshots.Load(ctx); err != nil {
		return err
	}
	id, err := a.snapshots.SealToolNames(ctx, a.toolNamesRecords(ctx))
	if err != nil {
		log.Warn("strazad could not store its table of harness tool names, so clients keep the table they have until the next publish or restart.", "err", err)
		return nil
	}
	if id != "" {
		a.pushPolicyNudge(map[string]any{"snapshot": id})
	}
	return nil
}

// toolNamesRecords answers the events of a re-seal: straza.policy.updated,
// from which the other replicas and the clients learn of the snapshot as
// they do after a publish, and one straza.audit.admin record with no actor,
// because strazad does it on its own.
func (a *App) toolNamesRecords(ctx context.Context) func(snapshot.ToolNamesChange) ([]store.OutboxEvent, error) {
	return func(c snapshot.ToolNamesChange) ([]store.OutboxEvent, error) {
		updated, err := a.cloudEvent(ctx, subjectPolicyUpdated, map[string]any{"snapshot": c.New, "sets": c.Sets})
		if err != nil {
			return nil, err
		}
		data := map[string]any{"action": actionToolNames, "snapshot": c.New, "previousSnapshot": c.Old}
		left := maxNamedTools
		for _, list := range []struct {
			key   string
			names []string
		}{{"added", c.Added}, {"changed", c.Changed}, {"removed", c.Removed}} {
			kept := list.names[:min(left, len(list.names))]
			if left -= len(kept); len(kept) > 0 {
				data[list.key] = kept
			}
		}
		if more := len(c.Added) + len(c.Changed) + len(c.Removed) - maxNamedTools; more > 0 {
			data["more"] = more
		}
		record, err := a.cloudEvent(noActor(ctx), "straza.audit.admin", data)
		if err != nil {
			return nil, err
		}
		return []store.OutboxEvent{updated, record}, nil
	}
}
