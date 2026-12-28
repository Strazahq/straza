package service

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/agentguard/spool"
	"github.com/strazahq/straza/internal/policy"
)

// drainTimeout bounds one drain of a spool.
const drainTimeout = 20 * time.Second

// strazadForbids reports whether err is a 403 of strazad itself, whose
// sentences about a revoked session, user or device start with its name. A
// 403 without that comes from something in front of strazad and says nothing
// about the session.
func strazadForbids(err error) bool {
	var refuse *agentguard.StatusError
	return errors.As(err, &refuse) && refuse.Status == http.StatusForbidden && strings.HasPrefix(refuse.Msg, "Straza: ")
}

// forgetAfter is how long past its expiry a held session is kept. Until
// then a window's next call re-acquires it however long it sat unused, and
// a revoked window keeps its refusal until a start. A window nobody used
// for that long is forgotten, revoked or not.
const forgetAfter = 7 * 24 * time.Hour

// Record appends one audit record of type ceType to c's spool and starts a
// drain. A record the spool could not take is counted in memory, and the
// drain moves the count into the loss ledger once it can be written.
func (s *credStore) Record(c Caller, ceType string, data map[string]any) error {
	return s.record(c, ceType, data, false)
}

// RecordWithinCap is Record for a record that may not take c's spool past
// its cap. One that would is not written and is counted apart from the
// records the spool could not write, the service log gets one line for each
// fill, and no older record is dropped for it.
func (s *credStore) RecordWithinCap(c Caller, ceType string, data map[string]any) error {
	return s.record(c, ceType, data, true)
}

// record is Record, within the spool's cap when capped.
func (s *credStore) record(c Caller, ceType string, data map[string]any, capped bool) error {
	a := s.account(c.UID)
	err := os.MkdirAll(a.dir, 0o700)
	switch {
	case err != nil:
	case capped:
		err = a.spool.AppendCEWithinCap(ceType, data)
	default:
		err = a.spool.AppendCE(ceType, data)
	}
	switch {
	case err == nil:
		a.unwritten.atCap.Store(false)
		if a.unwritten.failing.Swap(false) {
			s.log.Info("spool: audit records are written again", "uid", a.uid)
		}
	case errors.Is(err, spool.ErrFull):
		a.unwritten.addFull(s.now())
		// Only a revoked window's denial is capped, so the line can say so.
		if !a.unwritten.atCap.Swap(true) {
			s.log.Warn("spool: full at its limit of 32 MiB while the session is revoked. The denials that follow are counted and reported to strazad as lost, and they are not recorded", "uid", a.uid)
		}
	default:
		a.unwritten.add(s.now())
		if !a.unwritten.failing.Swap(true) {
			s.log.Warn("spool: an audit record could not be written. The records that follow are counted and reported to strazad as lost until the spool can be written again", "uid", a.uid, "err", err)
		}
	}
	a.kickDrain()
	return err
}

// unwrittenCount is the count of records an account's spool could not take,
// with the times of the first and the last, and apart from it the count of
// those the spool refused at its cap, with theirs. It lives in memory because
// the loss ledger beside a spool that cannot be written cannot be written
// either, and the count at the cap goes the same way, so a restart of the
// service before a drain moved them loses them. mu also spans the move into
// the ledger and the status read, so neither sees a count twice or not at
// all. atCap, outside mu, is set by a refusal at the cap and cleared by a
// record the spool took, so each fill is logged once. failing does the same
// for a record that could not be written, and unstored for a policy
// snapshot that could not be stored on the same disk.
type unwrittenCount struct {
	mu                  sync.Mutex
	n                   int
	first, last         time.Time
	full                int
	fullFirst, fullLast time.Time
	atCap               atomic.Bool
	failing             atomic.Bool
	unstored            atomic.Bool
}

// add counts one record the spool could not take at at.
func (u *unwrittenCount) add(at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.n == 0 {
		u.first = at
	}
	u.n++
	u.last = at
}

// addFull counts one record the spool refused at its cap at at.
func (u *unwrittenCount) addFull(at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.full == 0 {
		u.fullFirst = at
	}
	u.full++
	u.fullLast = at
}

// moveUnwritten moves a's counts of unwritten records into its loss ledger,
// and clears each count only once the ledger holds it, so a drain that
// fails after the move reports it once from the ledger.
func (a *account) moveUnwritten() {
	u := &a.unwritten
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.n+u.full == 0 || os.MkdirAll(a.dir, 0o700) != nil {
		return
	}
	if u.n > 0 && a.spool.NoteUnwritten(u.n, u.first, u.last) == nil {
		u.n, u.first, u.last = 0, time.Time{}, time.Time{}
	}
	if u.full > 0 && a.spool.NoteFull(u.full, u.fullFirst, u.fullLast) == nil {
		u.full, u.fullFirst, u.fullLast = 0, time.Time{}, time.Time{}
	}
}

// The service's accounts keep the ledger the API half notes refusals in.
var _ refusedLedger = (*credStore)(nil)

// NoteRefused counts one call of c that the API half refused before it
// could be recorded in c's loss ledger, and starts a drain to report it.
func (s *credStore) NoteRefused(c Caller, call string) {
	a := s.account(c.UID)
	if os.MkdirAll(a.dir, 0o700) != nil {
		return
	}
	a.spool.NoteRefused(call)
	a.kickDrain()
}

// revokedCaptureLedger is the loss ledger the capture route counts a
// capture in that it refused because the caller's window was revoked, and
// the decide route a prompt, when HeldCapture says that it would have been
// recorded. credStore keeps one per account.
type revokedCaptureLedger interface {
	NoteRevokedCapture(c Caller)
	HeldCapture(ses Session) policy.CaptureDirective
}

var _ revokedCaptureLedger = (*credStore)(nil)

// HeldCapture returns the capture directive the policy snapshot that ses's
// account holds gives ses, and none when it holds no snapshot. It asks
// strazad for nothing.
func (s *credStore) HeldCapture(ses Session) policy.CaptureDirective {
	a := s.account(ses.UID)
	a.mu.Lock()
	snap := a.snap
	a.mu.Unlock()
	if snap == nil {
		return policy.CaptureDirective{}
	}
	return snap.eng.Capture(ses.Subject())
}

// NoteRevokedCapture counts in c's loss ledger one prompt or reply that
// the service refused because c's window was revoked, and starts a drain to
// report it.
func (s *credStore) NoteRevokedCapture(c Caller) {
	a := s.account(c.UID)
	if os.MkdirAll(a.dir, 0o700) != nil {
		return
	}
	a.spool.NoteRevokedCapture()
	a.kickDrain()
}

// kickDrain asks a's drain loop to drain now.
func (a *account) kickDrain() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// drainLoop drains a's spool every drainEvery, after a record and at a
// session start, until the service ends. Each tick also forgets a's
// sessions that lapsed long ago. The caller has added the loop to
// s.drains.
func (s *credStore) drainLoop(a *account) {
	defer s.drains.Done()
	t := time.NewTicker(s.drainEvery)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			s.forgetLapsed(a)
		case <-a.kick:
		}
		// The wait picks at random among ready cases, so a stop that came
		// with a tick or a kick wins here, before the drain writes.
		if s.ctx.Err() != nil {
			return
		}
		s.drainOnce(a)
	}
}

// forgetLapsed drops a's sessions whose expiry passed more than forgetAfter
// ago, revoked or not, on disk too, and ends any push stream they still
// hold. A forgotten window answers the no-session refusal, and its next
// session start checks in again. It drops the tool lists that belong to no
// window and were not used for as long.
func (s *credStore) forgetLapsed(a *account) {
	now := s.now()
	var gone []*heldSession
	a.mu.Lock()
	for k, hs := range a.sessions {
		if now.Sub(hs.s.ExpiresAt) > forgetAfter {
			delete(a.sessions, k)
			a.dropTools(hs.process)
			gone = append(gone, hs)
		}
	}
	if a.forgetTools(now) || len(gone) > 0 {
		s.saveSessions(a)
	}
	a.mu.Unlock()
	for _, hs := range gone {
		hs.stopPush()
	}
}

// drainOnce uploads a's spooled records with any live session of a. With no
// live session the records wait for the next one, and only the spool's cap
// applies. A failed drain keeps every record up to that cap, and the server
// dedupes a record sent twice. It first tries again to save a revoke that a
// restart would lose, and moves the count of unwritten records into the loss
// ledger, so every tick tries both again while there is any. An upload that
// strazad refuses as a revoked one renews the session it went out under at
// once. So a lock of the user or the device that a push stream missed reaches
// every window here, and a revoke of one session only while that session is
// the one that uploads.
func (s *credStore) drainOnce(a *account) {
	s.retryRevoke(a)
	a.moveUnwritten()
	if !spoolHasRecords(a.dir) {
		return
	}
	var hs *heldSession
	token := ""
	_, api, err := a.ready()
	if err == nil {
		hs, token = a.liveToken(s.now())
	}
	if token == "" {
		a.spool.EnforceCap()
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, drainTimeout)
	defer cancel()
	n, err := a.spool.Drain(ctx, api, token)
	msg := ""
	if err != nil {
		msg = err.Error()
		s.repeats.warn(s.log, repeatEvery, "drain "+a.uid+" "+msg, "the audit drain failed, so its records stay in the spool for the next drain",
			"uid", a.uid, "uploaded", n, "err", err)
	}
	a.mu.Lock()
	a.drainErr = msg
	if err == nil || n > 0 {
		// strazad took an upload of this session, so its next refusal is news.
		hs.vouched = ""
	}
	a.mu.Unlock()
	if !strazadForbids(err) {
		return
	}
	// The drain may have used up most of its own time, so the renewal gets
	// the time of any other.
	rctx, rcancel := context.WithTimeout(s.ctx, requestTimeout)
	defer rcancel()
	s.renewRefused(rctx, a, hs, token)
	if _, next := a.liveToken(s.now()); next != "" && a.revocation(hs) != "" {
		// The next drain uploads under another session, so every window of a
		// disabled user is refused within a few uploads. Each round has
		// revoked one session, so the rounds end.
		a.kickDrain()
	}
}

// liveToken returns a's session with the most time left and its token, nil
// and "" when none is live.
func (a *account) liveToken(now time.Time) (*heldSession, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var live *heldSession
	var token string
	var until time.Time
	for _, hs := range a.sessions {
		if hs.revoked == "" && hs.token != "" && now.Before(hs.s.ExpiresAt) && hs.s.ExpiresAt.After(until) {
			live, token, until = hs, hs.token, hs.s.ExpiresAt
		}
	}
	return live, token
}

// spoolHasRecords reports whether the spool in dir holds a live or parked
// file or a loss ledger to report, so an idle spool costs no drain.
func spoolHasRecords(dir string) bool {
	if fi, err := os.Stat(filepath.Join(dir, spoolFile)); err == nil && fi.Size() > 0 {
		return true
	}
	parked, _ := filepath.Glob(filepath.Join(dir, "audit-pending-*.jsonl"))
	return len(parked) > 0 || spool.Dropped(dir).Events > 0
}

// spoolStatus is a's spool as status shows it. Dropped counts the loss
// ledger and the unwritten records still only in memory.
func (a *account) spoolStatus(drainErr string) localapi.SpoolStatus {
	st := localapi.SpoolStatus{LastError: drainErr}
	st.Pending, _ = a.spool.Pending()
	a.unwritten.mu.Lock()
	st.Dropped = spool.Dropped(a.dir).Lost() + a.unwritten.n + a.unwritten.full
	a.unwritten.mu.Unlock()
	if fi, err := os.Stat(filepath.Join(a.dir, spool.LastDrainMarkerName)); err == nil {
		st.LastDrain = fi.ModTime()
	}
	return st
}
