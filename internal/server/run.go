// run.go holds the strazad supervisor: Run() starts every process-lifetime
// goroutine by name and owns the listen/shutdown ladder; each runXxx below is
// one goroutine body. The names double as the component vocabulary for logs.

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/version"
)

// Run serves HTTP until ctx is canceled, then shuts down gracefully.
func (a *App) Run(ctx context.Context) error {
	// Event-spine workers: audit spool → outbox, outbox → JetStream, and
	// JetStream → hash-chained audit_log. All use the app-lifecycle
	// context (not request-scoped), which is exactly what a process-lifetime
	// goroutine needs. The audit spool is the exception: its context ends
	// only after the listeners have shut down, so it keeps writing while
	// requests finish, and the store closes only after its drain returns.
	spoolCtx, stopSpool := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSpool()
	spoolDone := make(chan struct{})
	go func() { a.runAuditSpool(spoolCtx); close(spoolDone) }() // #nosec G118
	stopAudit := func() { stopSpool(); <-spoolDone }
	a.warnNameVariants(ctx)
	go a.runRelay(ctx) // #nosec G118
	// The manager ends with ctx, and Run ends it itself when a listener dies.
	// Both stop paths wait for it in awaitManager.
	mgrCtx, stopManager := context.WithCancel(ctx)
	defer stopManager()
	managerDone := make(chan struct{})
	go func() { a.runManager(mgrCtx); close(managerDone) }() // #nosec G118
	// The recorders end with ctx, and Run ends them itself when a listener
	// dies, so both stop paths wait for the pass a recorder is in.
	recCtx, stopRecorders := context.WithCancel(ctx)
	defer stopRecorders()
	a.goRecorder(recCtx, a.runSessionJanitor) // session janitor, control plane
	a.goRecorder(recCtx, a.runKeyRotation)    // signing key reload and rotation, control plane
	a.goRecorder(recCtx, a.runDraftsChecker)  // drafts checker, control plane
	a.goRecorder(recCtx, a.runObjects)        // object lists, control plane
	a.goRecorder(recCtx, a.runRefresher)      // OAuth grant rotation, control plane
	a.goRecorder(recCtx, a.runAuditGaps)      // records the event bus lost, control plane
	a.goRecorder(recCtx, a.runStreamPurge)    // recorded text in NATS, control plane
	if a.watcher != nil {
		go a.runAppsWatcher(ctx) // #nosec G118
	}
	if a.cfg.Identity.Entra.Enabled() {
		a.goRecorder(recCtx, a.runEntraSync) // role groups in Entra, control plane
	}
	if a.external != nil {
		go a.runIdentityProvider(ctx) // #nosec G118 (discovery and signing keys of the identity provider, control plane)
	}
	go a.runAuditConsumer(ctx)        // #nosec G118
	go a.runConversationConsumer(ctx) // #nosec G118 (conversation-turns read model, capture)
	go a.runRetentionJanitor(ctx)     // #nosec G118 (retention janitors, control plane)
	go a.runDecisionCount(ctx)        // #nosec G118 (hourly decision count, control plane)
	go a.runCallFollow(ctx)           // #nosec G118 (tool calls of recorded conversations, control plane)
	go a.runRevocationConsumer(ctx)   // #nosec G118
	go a.runConvergeConsumer(ctx)     // #nosec G118
	go a.runApprovalService(ctx)      // #nosec G118
	if a.sentinel != nil {
		go a.runSentinel(ctx) // #nosec G118
	}
	for _, runner := range a.sinks {
		go a.runSink(ctx, runner) // #nosec G118
	}

	if a.cfg.Profile == config.ProfileEnterprise && a.http.TLSConfig == nil {
		a.log.Warn("serving PLAINTEXT HTTP in the enterprise profile. Set server.tls.{certFile,keyFile} "+
			"or terminate TLS at your ingress/LB; session tokens and admin API tokens transit this listener. "+
			"The TLS and exposure guide walks both shapes",
			"docs", "https://docs.straza.ai/guides/operate/tls-and-exposure/")
	}
	// Read TLSConfig once, before the serve goroutine starts: net/http's
	// Serve mutates srv.TLSConfig lazily (HTTP/2 setup), so reading it
	// concurrently is a data race (caught by CI -race).
	useTLS := a.http.TLSConfig != nil
	errCh := make(chan error, 2)
	go a.runHTTP(errCh, useTLS)
	serving := 1
	if a.approverHTTP != nil {
		serving++
		go a.runApproverHTTP(errCh)
		// The three facts a phone enrollment stands on, named at boot: the URL
		// the QR advertises, the SPKI pin the app will trust, and the cert
		// behind them (auto-minted or operator-provided).
		a.log.Info("approver surface serving", "addr", a.approverLn.Addr().String(),
			"publicUrl", a.cfg.Server.ApproverTLS.PublicURL,
			"pin", a.tlsSPKIPin,
			"cert", a.cfg.Server.ApproverTLS.CertFile,
			"certExpires", a.approverCert.NotAfter.Format(time.RFC3339),
			"autoMinted", a.approverCert.AutoMinted)
	}
	// The ingress-terminated approver knob, named at boot like its sibling
	// tiers: this URL lands verbatim (slash-trimmed) in enroll payloads.
	if p := a.cfg.Server.ApproverPublicURL; p != "" {
		a.log.Info("approver surface fronted by ingress", "approverPublicUrl", p)
	}
	// publicUrl is announced with the serving line because it is the
	// deployment's identity, not just a link base: the session-token issuer,
	// the discovery base, and the default enroll target all stand on it.
	a.log.Info("strazad serving", "addr", a.Addr(), "profile", a.cfg.Profile,
		"publicUrl", a.cfg.Server.PublicURL, "tls", useTLS, "version", version.Version)
	a.showFirstStart()

	drain := func() error {
		var first error
		for i := 0; i < serving; i++ {
			if err := <-errCh; err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		recorded := a.drainRecorders()
		err := a.http.Shutdown(shutdownCtx)
		if a.approverHTTP != nil {
			if e := a.approverHTTP.Shutdown(shutdownCtx); e != nil && err == nil {
				err = e
			}
		}
		awaitManager(shutdownCtx, managerDone)
		<-recorded
		stopAudit()
		a.close()
		a.log.Info("strazad stopped")
		if serveErr := drain(); serveErr != nil {
			return serveErr
		}
		return err
	case err := <-errCh:
		// One listener died: bring the whole process down (fail closed).
		// Shut the sibling, then surface the original error.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopRecorders()
		stopManager()
		recorded := a.drainRecorders()
		_ = a.http.Shutdown(shutdownCtx)
		if a.approverHTTP != nil {
			_ = a.approverHTTP.Shutdown(shutdownCtx)
		}
		for i := 0; i < serving-1; i++ {
			<-errCh //nolint:errcheck // the sibling answers http.ErrServerClosed after the Shutdown above, and the first error is the one returned
		}
		awaitManager(shutdownCtx, managerDone)
		<-recorded
		stopAudit()
		a.close()
		return err
	}
}

func (a *App) close() {
	if a.bus != nil {
		a.bus.Close()
	}
	if a.sinksClose != nil {
		a.sinksClose()
	}
	if a.store != nil {
		if err := a.store.Close(); err != nil {
			a.log.Warn("store close", "err", err)
		}
	}
}

// managerStopGrace is how long a stop waits for the manager once the
// listeners are down. A server that answers takes far less, and one that hangs
// would only keep strazad from starting again.
const managerStopGrace = 2 * time.Second

// awaitManager waits until the manager has stopped, so that each remote MCP
// server hears that its sessions ended before the process does. It waits at
// most managerStopGrace, and never past the end of ctx, the time the
// listeners have to shut down. The calls that were running hold their session
// open until they end, and the listeners' shutdown has waited for those.
func awaitManager(ctx context.Context, stopped <-chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, managerStopGrace)
	defer cancel()
	select {
	case <-stopped:
	case <-ctx.Done():
	}
}

// recorderDrainTimeout bounds how long a stop waits for the recorders: the
// two bounded tries of one record insert, and a margin.
const recorderDrainTimeout = 2*auditInsertTimeout + 2*time.Second

// goRecorder starts a worker whose pass changes the store and then writes
// the chained record of that change. A stop waits for these workers in
// drainRecorders, so one that arrives between the two steps does not lose
// the record. The refresher counts as one, because a sign-in it renewed is
// lost when the renewed value is not written.
func (a *App) goRecorder(ctx context.Context, run func(context.Context)) {
	a.recorders.Add(1)
	go func() { // #nosec G118 -- a process-lifetime worker that Run waits for
		defer a.recorders.Done()
		run(ctx)
	}()
}

// drainRecorders waits until every recorder has returned, at most
// recorderDrainTimeout, and closes the returned channel then. It runs beside
// the listeners' shutdown, so it adds nothing to a stop while requests
// finish. A recorder's store calls end with its context and a record insert
// gives up after its own bound, so the wait is short unless the store hangs.
// A recorder still running at the bound leaves an Error line, because the
// record of its last change may never be written.
func (a *App) drainRecorders() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		returned := make(chan struct{})
		go func() { a.recorders.Wait(); close(returned) }()
		select {
		case <-returned:
		case <-time.After(recorderDrainTimeout):
			a.log.Error("strazad stops while a background worker is still writing, so the audit record of its last change may be missing. "+
				"Check that the database answers, then compare the newest session, signing key and draft changes with the audit log",
				"waited", recorderDrainTimeout.String())
		}
	}()
	return done
}

// runAuditSpool writes the audit spool to the outbox until ctx ends, then
// drains what it holds; Run ends ctx after the listeners have shut down.
func (a *App) runAuditSpool(ctx context.Context) {
	a.audit.run(ctx)
}

// runRelay publishes the outbox to JetStream.
func (a *App) runRelay(ctx context.Context) {
	a.relay.Run(ctx)
}

// runManager runs the app manager (health, lifecycle).
func (a *App) runManager(ctx context.Context) {
	a.manager.Run(ctx)
}

// runRefresher rotates per-user OAuth grants on the one replica that holds
// the refresh lease, because two replicas that redeem one refresh token end
// the grant at a provider that revokes a used token.
func (a *App) runRefresher(ctx context.Context) {
	interval := a.cfg.OAuth.RefreshInterval
	if interval <= 0 {
		interval = time.Minute
	}
	a.runLeased(ctx, leaseOAuthRefresh, interval, func(ctx context.Context) {
		if _, err := a.refresher.RefreshDue(ctx); err != nil && ctx.Err() == nil {
			a.log.Warn("oauth refresh pass failed", "err", err)
		}
	})
}

// runSessionJanitor closes idle sessions and sessions past the maximum
// lifetime once a minute (control plane).
func (a *App) runSessionJanitor(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		a.closeIdleSessions(ctx)
		a.closeLifetimeSessions(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// runKeyRotation runs the janitor's pass over the client assertion keys and
// over the session signing keys once per reload interval.
func (a *App) runKeyRotation(ctx context.Context) {
	t := time.NewTicker(authn.KeyReloadInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.clientAssertionKeyStep(ctx, time.Now())
		a.sessionKeyStep(ctx, time.Now())
	}
}

// runAppsWatcher runs the apps directory door: sweeps propose every file,
// a tick apart until one reads the directory, then every linked server no
// present file declares is proposed for removal, and then the watcher
// polls.
func (a *App) runAppsWatcher(ctx context.Context) {
	if a.watcher.SweepUntilRead(ctx) {
		a.proposeUnfiled(ctx)
	}
	a.watcher.Run(ctx)
}

// The Error lines of an audit or conversation consumer that stopped, and of
// one whose saved position NATS cannot read. The line of a sink takes its
// name, its stream twice and the folder of its position.
const (
	auditConsumerStopped = "The audit consumer stopped at an error and is started again. " +
		"Records in the stream STRAZA_AUDIT wait there. If this line repeats, check that NATS is reachable and that the stream exists. " +
		"strazad makes the stream only when it starts, so restart strazad when the stream is gone. " +
		"Records that were in a deleted stream and not yet chained are sent again once the stream is back. " +
		"Where NATS runs inside strazad, restart strazad too."
	conversationConsumerStopped = "The conversation consumer stopped at an error and is started again. " +
		"Prompts and replies in the stream STRAZA_AUDIT wait there. If this line repeats, check that NATS is reachable and that the stream exists. " +
		"strazad makes the stream only when it starts, so restart strazad when the stream is gone. " +
		"Prompts and replies that were in a deleted stream and not yet stored are lost to the transcripts. " +
		"Where NATS runs inside strazad, restart strazad too."
	auditConsumerUnreadable = "The audit consumer cannot start, because NATS cannot read the position it saved for it. " +
		"Records wait in the stream STRAZA_AUDIT and none is lost. " +
		"Make sure that the NATS volume has free space, then move the folder streams/STRAZA_AUDIT/obs/audit-chain away from it. " +
		"strazad then makes the consumer again by itself and skips the records that it has already."
	conversationConsumerUnreadable = "The conversation consumer cannot start, because NATS cannot read the position it saved for it. " +
		"Recorded prompts and replies wait in the stream STRAZA_AUDIT and none is lost. " +
		"Make sure that the NATS volume has free space, then move the folder streams/STRAZA_AUDIT/obs/conversation-turns away from it. " +
		"strazad then makes the consumer again by itself and skips the ones that it has already."
	sinkUnreadable = "The sink %s cannot start, because NATS cannot read the position it saved for it. " +
		"Its events wait in the stream %s. " +
		"Make sure that the NATS volume has free space, then move the folder streams/%s/obs/%s away from it. " +
		"strazad then makes the consumer again by itself, and the sink sends its receiver everything again that the stream still holds."
)

// runAuditConsumer consumes the audit stream into the hash-chained audit_log.
func (a *App) runAuditConsumer(ctx context.Context) {
	restartConsumer(ctx, a.log, consumerLine(auditConsumerStopped, auditConsumerUnreadable), time.Second, time.Now, a.auditCons.Run)
}

// consumerLine answers which Error line a consumer that stopped at an error
// gets: unreadable when NATS cannot read its saved position, else stopped.
func consumerLine(stopped, unreadable string) func(error) string {
	return func(err error) string {
		if events.ConsumerStateUnreadable(err) {
			return unreadable
		}
		return stopped
	}
}

// runConversationConsumer maintains the conversation-turns read model (capture).
func (a *App) runConversationConsumer(ctx context.Context) {
	restartConsumer(ctx, a.log, consumerLine(conversationConsumerStopped, conversationConsumerUnreadable), time.Second, time.Now, a.turnsCons.Run)
}

// restartConsumer runs run until ctx is done. When run returns before ctx
// is done, it logs what line answers for the error at Error, with the error
// and the backoff, and runs it again after the backoff. The backoff starts at
// pause and doubles while it is under thirty times pause, so a pause of one
// second grows to 32 seconds as the revocation consumer's does. A run that
// lasted one minute or longer by now sets the backoff back to pause. A second
// run is sound for both consumers: each binds its durable JetStream consumer
// again, and the stream keeps every unacked record.
func restartConsumer(ctx context.Context, log *slog.Logger, line func(error) string, pause time.Duration, now func() time.Time, run func(context.Context) error) {
	backoff := pause
	for {
		start := now()
		err := run(ctx)
		if ctx.Err() != nil {
			return
		}
		// A run of one minute or longer worked, so one failed fetch after
		// days of work waits the first pause and not the longest.
		if now().Sub(start) >= time.Minute {
			backoff = pause
		}
		log.Error(line(err), "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*pause {
			backoff *= 2
		}
	}
}

// runRetentionJanitor runs retentionPass at the start and then every hour.
func (a *App) runRetentionJanitor(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		a.retentionPass(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// outboxPruneFailedMsg is the line of a pass that could not delete the copy
// of the recorded text in events_outbox.
const outboxPruneFailedMsg = "The published audit events could not be deleted from events_outbox, where recorded text would outlive governance.captureRetention. " +
	"The next pass, one hour on, tries again. If this line repeats, check that the database answers."

// retentionPass runs the retention purges of the database as of now, the
// transcript storage watermark pass and the prune of the hourly decision
// count. The outbox holds copies of recorded text, so it keeps them no longer
// than the turns are kept. runStreamPurge deletes the copies in NATS.
func (a *App) retentionPass(ctx context.Context, now time.Time) {
	retention := a.cfg.EffectiveCaptureRetention()
	cutoff := now.Add(-retention)
	a.purgeTranscripts(ctx, cutoff)
	a.transcriptWatermarkPass(ctx)
	// Control rows stay, because the change feed reads them.
	kept := min(a.cfg.EffectiveOutboxBulkRetention(), retention)
	if n, err := a.pruneOutbox(ctx, now.Add(-kept)); err != nil {
		if ctx.Err() == nil {
			a.log.Warn(outboxPruneFailedMsg, "err", err)
		}
	} else if n > 0 {
		a.log.Info("outbox bulk prune", "rows", n)
	}
	a.pruneDecisionCount(ctx)
}

// runRevocationConsumer keeps the kill-switch consumer alive with backoff.
func (a *App) runRevocationConsumer(ctx context.Context) {
	// The kill-switch consumer must not die quietly while the pod keeps
	// serving with a frozen denylist: restart with backoff until
	// shutdown. Each (re)start is an ephemeral DeliverAll consumer, so a
	// restart replays history and re-converges.
	backoff := time.Second
	for {
		err := a.revCons.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		a.log.Error("revocation consumer stopped; restarting", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// runConvergeConsumer keeps the multi-pod convergence consumer alive with
// backoff and a full apply after every subscription.
func (a *App) runConvergeConsumer(ctx context.Context) {
	// Convergence restarts like the revocation consumer. DeliverNew means
	// events during the gap were missed, so each Run subscribes again and
	// then applies live state, and no event after that read is lost.
	backoff := time.Second
	for {
		err := a.convCons.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		a.log.Error("converge consumer stopped; restarting", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// runApprovalService keeps the human-approval service alive with backoff.
func (a *App) runApprovalService(ctx context.Context) {
	// The approval service is always on. It is fail-CLOSED at the point of
	// use (a dead service just means every approve resolution denies), so a
	// crash is loud but non-fatal: restart with backoff like the other
	// consumers. Each restart re-subscribes to the resolution fan-out.
	backoff := time.Second
	for {
		err := a.approval.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		a.log.Error("approval service stopped; restarting", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// runSentinel keeps the audit sentinel alive with backoff (fail open with
// alarm).
func (a *App) runSentinel(ctx context.Context) {
	// Detection fails open with an alarm, the deliberate opposite of the
	// classify lane's fail-closed: a dead sentinel blocks nothing and never
	// touches
	// the request path; it logs the gap loudly and retries. Backoff
	// caps at 1 minute so a recovered bus is re-consumed quickly;
	// the durable cursor means nothing is skipped, only judged late.
	backoff := time.Second
	for {
		err := a.sentinel.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		a.log.Error("sentinel down (detection gap)", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

// runSink keeps one SIEM sink runner alive with backoff.
func (a *App) runSink(ctx context.Context, runner *spine.SinkRunner) {
	// Sinks restart like the revocation consumer: the durable cursor
	// means a restart resumes exactly where it stopped (no loss).
	line := consumerLine("sink runner stopped; restarting",
		fmt.Sprintf(sinkUnreadable, runner.SinkName(), runner.Stream(), runner.Stream(), runner.Durable()))
	backoff := time.Second
	for {
		err := runner.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		a.log.Error(line(err), "sink", runner.Label(), "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// runHTTP serves the main listener and reports its exit on errCh.
func (a *App) runHTTP(errCh chan<- error, useTLS bool) {
	serve := func() error { return a.http.Serve(a.ln) }
	if useTLS {
		serve = func() error { return a.http.ServeTLS(a.ln, "", "") }
	}
	if err := serve(); !errors.Is(err, http.ErrServerClosed) {
		errCh <- err
		return
	}
	errCh <- nil
}

// runApproverHTTP serves the dedicated approver listener and reports its
// exit on errCh.
func (a *App) runApproverHTTP(errCh chan<- error) {
	if err := a.approverHTTP.ServeTLS(a.approverLn, "", ""); !errors.Is(err, http.ErrServerClosed) {
		errCh <- err
		return
	}
	errCh <- nil
}
