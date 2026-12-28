package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/wire"
)

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleReadyz pings each component and answers ok or unavailable for it,
// never the ping error, because /readyz answers without a token on both
// listeners. The cause goes to the log once per change: the first failed
// ping after ok writes one Warn line with the error, and the first good ping
// after that writes one Info line, however many probes run in between. Each
// component starts as ok, so a failure at the first probe is logged too. The
// relay and the chain are not pinged: the relay's check reads how long its
// passes have failed, and the chain's how long the audit consumer has failed,
// so each has lines of its own, with no error, which point at its own lines.
func handleReadyz(log *slog.Logger, components map[string]Pinger) http.HandlerFunc {
	var mu sync.Mutex
	down := map[string]bool{}
	return func(w http.ResponseWriter, r *http.Request) {
		// Each ping has its own 3 second deadline, detached from the caller,
		// so a caller that hangs up is no outage and a component that hangs
		// does not spend the time of the other. The pings run at once, so
		// the answer still comes within about 3 seconds.
		base := context.WithoutCancel(r.Context())
		errs := make(map[string]error, len(components))
		var errsMu sync.Mutex
		var wg sync.WaitGroup
		for name, p := range components {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(base, 3*time.Second)
				defer cancel()
				var err error
				// A panic here is outside the request's recovery and would
				// end the process, so it counts as this component's error.
				defer func() {
					if v := recover(); v != nil {
						err = fmt.Errorf("ping panicked: %v", v)
					}
					errsMu.Lock()
					errs[name] = err
					errsMu.Unlock()
				}()
				err = p.Ping(ctx)
			})
		}
		wg.Wait()

		out := wire.ReadyStatus{Status: "ok", Components: map[string]string{}}
		code := http.StatusOK
		for name, err := range errs {
			// The flag flips and its line is written under one lock, so
			// parallel probes log a change once and in the order it happened.
			mu.Lock()
			switch {
			case err != nil && !down[name] && name == "relay":
				log.Warn(`readiness: the audit relay has failed for 30 seconds and got no record through, so /readyz answers 503 until it does. `+
					`No new audit record reaches the chain until then. The lines that start with "relay: drain" name the cause and the record that waits. `+
					`When /readyz shows bus as ok and every such line names the same record, NATS works and refuses that record, `+
					`so restart strazad, which makes its streams again when it starts`, "component", name)
			case err == nil && down[name] && name == "relay":
				log.Info("readiness: the audit relay works again", "component", name)
			case err != nil && !down[name] && name == "chain":
				log.Warn(`readiness: the audit consumer has failed for 30 seconds and wrote no record to the chain, so /readyz answers 503 until it does. `+
					`No new audit record reaches the chain until then. The lines that start with "audit: append batch", "The audit consumer stopped" or "The audit consumer cannot start" name the cause`, "component", name)
			case err == nil && down[name] && name == "chain":
				log.Info("readiness: the audit consumer works again", "component", name)
			case err != nil && !down[name]:
				log.Warn("readiness: "+name+" did not answer its ping, so /readyz answers 503 until it does", "component", name, "err", err)
			case err == nil && down[name]:
				log.Info("readiness: "+name+" answers its ping again", "component", name)
			}
			down[name] = err != nil
			mu.Unlock()
			if err != nil {
				out.Components[name] = "unavailable"
				out.Status = "degraded"
				code = http.StatusServiceUnavailable
			} else {
				out.Components[name] = "ok"
			}
		}
		writeJSON(w, code, out)
	}
}
