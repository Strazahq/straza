package server

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/objects"
	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/spine"
)

// The sinks admin surface (0.74.0): the operator door onto the dead-letter
// lane. The list says what each sink has behind it and what it refused,
// and the replay door re-feeds what parked once the receiver is healthy
// again. Config area: posture read,
// operational write (config:read / config:write), no request-path reads.

type sinkStreamPayload struct {
	Stream      string    `json:"stream"`
	Pending     uint64    `json:"pending"`
	Inflight    uint64    `json:"inflight"`
	Delivered   uint64    `json:"delivered"`
	Duplicates  uint64    `json:"duplicates"`
	Parked      uint64    `json:"parked"`
	LastError   string    `json:"last_error,omitempty"`
	LastErrorAt time.Time `json:"last_error_at,omitzero"`
}

type sinkPayload struct {
	Name     string              `json:"name"`
	Type     string              `json:"type"`
	Target   string              `json:"target"`
	Batch    int                 `json:"batch"`
	Subjects []string            `json:"subjects"`
	Parked   uint64              `json:"parked"`
	Streams  []sinkStreamPayload `json:"streams"`
}

// sinkTarget is the boot-announce redaction: scheme://host/path with the
// query masked (HEC-style receivers carry their token there); file sinks
// show their path.
func sinkTarget(sc config.Sink) string {
	if sc.Type == config.SinkFile {
		return sc.Path
	}
	return redact.URL(sc.URL)
}

// handleSinksList renders every configured sink with its per-stream runner
// state and the live parked count.
func (a *App) handleSinksList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := make([]sinkPayload, 0, len(a.cfg.Sinks))
	for _, sc := range a.cfg.Sinks {
		p := sinkPayload{Name: sc.Name, Type: sc.Type, Target: sinkTarget(sc), Batch: sc.Batch,
			Streams: []sinkStreamPayload{}}
		for _, runner := range a.sinks {
			if runner.SinkName() != sc.Name {
				continue
			}
			if p.Subjects == nil {
				p.Subjects = runner.Filters()
			} else {
				p.Subjects = append(p.Subjects, runner.Filters()...)
			}
			st := runner.Stats()
			row := sinkStreamPayload{Stream: runner.Stream(), Delivered: st.Delivered,
				Duplicates: st.Duplicates, Parked: st.Parked, LastError: st.LastError, LastErrorAt: st.LastErrorAt}
			// A runner that has not built its consumer yet reports zero
			// backlog rather than failing the whole list.
			if pending, inflight, err := runner.Backlog(ctx); err == nil {
				row.Pending, row.Inflight = pending, inflight
			}
			p.Streams = append(p.Streams, row)
		}
		if p.Subjects == nil {
			p.Subjects = []string{}
		}
		if n, err := a.bus.DeadLetterCount(ctx, spine.DeadLetterKey(sc.Name)); err == nil {
			p.Parked = n
		} else {
			a.log.Warn("sinks list: dead-letter count", "sink", sc.Name, "err", err)
		}
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

// replayBusSilent answers a replay that waited too long for the event bus,
// formatted with the wait and the events that went to the sink and left the
// list before.
const replayBusSilent = "The replay stopped, because the event bus did not answer for %s. %s went to the sink before that. Check that NATS runs, then replay again."

// handleSinkReplay re-delivers a sink's parked events (oldest first, up to
// limit per call, default and cap 1000) and reports what it moved and what
// remains. Stops at the first refusal and says so; nothing is re-parked.
func (a *App) handleSinkReplay(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var target spine.Sink
	for _, runner := range a.sinks {
		if runner.SinkName() == name {
			target = runner.Target()
			break
		}
	}
	if target == nil {
		apiError(w, http.StatusNotFound, "no such sink: sinks are named in strazad config (sinks[].name)")
		return
	}
	var req struct {
		Limit int `json:"limit"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		err := decodeAdmin(r.Body, &req)
		if refusedUnknownField(w, err) {
			return
		}
		if err != nil {
			apiError(w, http.StatusBadRequest, "body must be JSON: {\"limit\": N} (optional)")
			return
		}
	}
	res, err := spine.ReplaySink(r.Context(), a.bus, target, req.Limit, a.metrics)
	a.auditSinkReplay(r, name, res, err)
	if errors.Is(err, spine.ErrReplayBusSilent) {
		went := fmt.Sprintf("%d events", res.Replayed)
		if res.Replayed == 1 {
			went = "1 event"
		}
		a.fail(w, r, http.StatusServiceUnavailable, fmt.Sprintf(replayBusSilent, humanDuration(spine.ReplayBusWait), went), fmt.Errorf("sink %s: %w", name, err))
		return
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "replay failed; see strazad log", fmt.Errorf("sink %s: %w", name, err))
		return
	}
	// Rare and operator-driven: one Info line with the tallies, keyed by
	// the request's correlation id, like every state-transition line.
	a.reqlog(r.Context()).Info("sink replay", "component", "sink", "sink", name,
		"replayed", res.Replayed, "remaining", res.Remaining, "stopped", res.Stopped)
	writeJSON(w, http.StatusOK, map[string]any{"sink": name, "replayed": res.Replayed,
		"remaining": res.Remaining, "stopped": res.Stopped})
}

// replayReasonMax is the most bytes of an error's text that the record of a
// failed replay holds.
const replayReasonMax = 300

// auditSinkReplay writes the sink.replay record of a replay of sink that
// ended with res, or with res and err. A failed one did not read how many
// events remain, so its record gives none.
func (a *App) auditSinkReplay(r *http.Request, sink string, res spine.ReplayResult, err error) {
	data := map[string]any{"action": "sink.replay", "sink": sink, "replayed": res.Replayed}
	if err != nil {
		reason, _ := objects.Cut(err.Error(), replayReasonMax)
		data["outcome"], data["reason"] = "failed", reason
	} else {
		data["remaining"], data["stopped"] = res.Remaining, res.Stopped
	}
	a.emitEvent(r, "straza.audit.admin", data)
}
