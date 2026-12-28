package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// A command or oci process reads its secret once, at its start. This file
// holds what brings a server whose secret changed onto the one stored now.

// waitingForSecret is the reason of a command or oci server that has no
// secret to start with.
const waitingForSecret = "waiting for a credential (strazactl apps secret set)"

// oldSecretKept is the log line of a running server whose secret changed
// and whose start on the new one could not read the store.
const oldSecretKept = "manager: the secret of a running server changed, but its row or the pause set could not be read, so it still runs on the old secret. " +
	"Straza tries again on its own"

// parkedWriteTimeout bounds the write of the pending status in
// SecretNotLoaded, which runs while the database does not answer.
const parkedWriteTimeout = 5 * time.Second

// SecretsLoaded records whether the last refresh of the credential cache
// worked. After one that failed the cache may lack a secret that is stored,
// so secretChanged judges no running server until a refresh works or a
// change of a secret is loaded.
func (m *Manager) SecretsLoaded(ok bool) { m.secretsStale.Store(!ok) }

// SecretUpdated brings one app onto its stored secrets as the broker loaded
// them for this call. A command or oci server starts again when
// secretChanged says that its process or its wait is out of date, or when
// it has no runtime: it runs on the secret a start uses now, or stops and
// waits for one when none is left. Every other server gets a fresh probe.
// It answers false when the row or the pause set could not be read, so that
// a server still stands as it was and the caller must have a reconcile run.
func (m *Manager) SecretUpdated(ctx context.Context, appID string) bool {
	ctx = asked(ctx)
	m.adminMu.Lock()
	defer m.adminMu.Unlock()
	m.SecretsLoaded(true)
	done := true
	for _, inst := range m.instances() {
		if inst.app.ID != appID {
			continue
		}
		supervised := inst.app.RuntimeKind == RuntimeCommand || inst.app.RuntimeKind == RuntimeOCI
		if !supervised || (inst.runtime != nil && !m.secretChanged(inst)) {
			m.probe(ctx, inst)
			continue
		}
		// The change is stored whatever becomes of the request that made it,
		// so the end of the request must not leave the process running on
		// the old secret.
		started, err := m.startAgain(context.WithoutCancel(ctx), inst)
		if started {
			m.fireChange()
		}
		done = done && err == nil
	}
	return done
}

// SecretNotLoaded ends the process of the command or oci server appID,
// whose stored secret changed and could not be loaded into memory: the
// process may run on the value that was replaced or removed. The server
// waits as one with no secret does, until a reconcile finds its secret
// loaded and starts it. No row is read, because the database is what does
// not answer. A server that holds no secret in a process stays as it is.
func (m *Manager) SecretNotLoaded(ctx context.Context, appID string) {
	m.adminMu.Lock()
	defer m.adminMu.Unlock()
	for _, inst := range m.instances() {
		if inst.app.ID != appID || inst.spawnRow == nil {
			continue
		}
		inst.mu.Lock()
		parked := &instance{app: inst.app, manifest: inst.manifest, objects: inst.objects, ring: NewRing(m.opts.RingSize), status: StatusStarting, deployed: true}
		inst.mu.Unlock()
		m.register(parked)
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), parkedWriteTimeout)
		m.setStatus(wctx, parked, StatusPending, waitingForSecret)
		cancel()
		m.fireChange()
	}
}

// secretChanged reports whether a start of a command or oci server would
// now use another secret than the start of inst did: another stored row,
// another value, the first secret of a server that parked for want of one,
// or none any more. The row counts beside the value, because the audit
// record of every call names it. A change of a row the process does not run
// on answers false, and so does a secret that is still missing, which keeps
// a parked server from starting at every reconcile. An instance whose start
// came to no secret, as that of a remote server, of a server that needs
// none or of one this host cannot run, answers false too, and so does a
// running server while SecretsLoaded says that the cache may lack a secret.
// It asks the broker, so it reads no store.
func (m *Manager) secretChanged(inst *instance) bool {
	inst.mu.Lock()
	parked := inst.status == StatusPending
	inst.mu.Unlock()
	if !parked && (inst.spawnRow == nil || m.secretsStale.Load()) {
		return false
	}
	_, _, now := m.commandEnvSecret(inst)
	if parked {
		return now != nil
	}
	return now == nil || now.ID != inst.spawnRow.ID || sha256.Sum256([]byte(now.Value)) != inst.spawnSum
}

// restartDue is the error of startAgain when it could not read the server's
// row or the pause set, so the server stands as it was.
type restartDue struct{ err error }

func (e *restartDue) Error() string { return e.err.Error() }
func (e *restartDue) Unwrap() error { return e.err }

// RestartDue reports whether err, an answer of StartMissing, says that a
// server whose secret changed still waits for its start, because its row or
// the pause set could not be read. The caller has the reconcile run again.
func RestartDue(err error) bool { return errors.As(err, new(*restartDue)) }

// startAgain starts the command or oci server of inst again on the secret a
// start uses now, and reports whether it did. The start ends the process of
// inst first, as a disable of the server does: a command process answers
// the calls it holds before it ends, and a container is killed with them.
// The server parks when no secret is left. It starts from the row as the
// store holds it now, read again with the pause set. A failed read keeps
// inst, is logged and answers a restartDue. A row that went, stopped,
// paused or carries another manifest than inst serves keeps inst for the
// apply that judges it, since this replica may not have applied that row's
// policy yet. The caller holds adminMu.
func (m *Manager) startAgain(ctx context.Context, inst *instance) (bool, error) {
	name := inst.app.Name
	due := func(err error) (bool, error) {
		line := rereadFailed
		if inst.runtime != nil {
			line = oldSecretKept
		}
		m.opts.Log.Error(line, "app", name, "err", err)
		return false, &restartDue{fmt.Errorf("%s: %w", line, err)}
	}
	paused, err := m.readPaused(ctx)
	if err != nil {
		return due(err)
	}
	row, err := m.opts.Store.Apps().GetByName(ctx, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return due(err)
	case row.ID != inst.app.ID || row.Status == StatusStopped || paused[row.Name] || !inst.serves(row.Manifest):
		return false, nil
	}
	mf, err := FromJSON(row.Manifest)
	if err != nil {
		m.opts.Log.Error(manifestUnreadable, "app", row.Name, "err", err)
		return false, nil
	}
	if err := m.startInstance(ctx, row, mf, true, inst); err != nil {
		m.opts.Log.Error("manager: restart after secret", "app", row.Name, "err", err)
	}
	return true, nil
}

// serves reports whether the stored manifest raw is the one inst serves:
// the manifest it started from, with the objects block it took since.
func (inst *instance) serves(raw string) bool {
	stored, same := sameButObjects(inst.app.Manifest, raw)
	if !same {
		return false
	}
	inst.mu.Lock()
	served := inst.objects
	inst.mu.Unlock()
	a, errA := json.Marshal(served)
	b, errB := json.Marshal(stored)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// keepInventory gives inst the tools, the views and the instructions that
// was served last, with their hashes, so that acceptInventory holds the
// first probe of inst against them and reports what changed as drift.
func (inst *instance) keepInventory(was *instance) {
	was.mu.Lock()
	defer was.mu.Unlock()
	inst.inventory, inst.views, inst.instructions = was.inventory, was.views, was.instructions
	inst.invHash, inst.servedHash, inst.invFilled = was.invHash, was.servedHash, was.invFilled
}

// SecretChangedError refuses a call of a command or oci server whose
// credential step resolved another stored row than the process that would
// run the call was started with: the server started again on a changed
// secret in between. Nothing was sent. It matches ErrNotReady, because the
// process the call was meant for ended.
type SecretChangedError struct{ Server string }

func (e *SecretChangedError) Error() string {
	return "the secret of " + e.Server + " changed while this call was on its way, so the call was not sent. Send it again"
}

// Is makes the error match ErrNotReady.
func (e *SecretChangedError) Is(target error) bool { return target == ErrNotReady }
