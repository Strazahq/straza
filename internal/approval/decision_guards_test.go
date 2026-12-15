package approval

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// TestValidateReasonEachInvisibleAlone feeds validateReason each refused
// invisible code point on its own. A code point missing from the switch fails
// here even when another one would still refuse a mixed sample. The table also
// covers the byte cap, DEL, a C0 control and the characters that stay legal.
func TestValidateReasonEachInvisibleAlone(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		want   error
	}{
		{"LRE", "a\u202ab", ErrBadReason},
		{"RLE", "a\u202bb", ErrBadReason},
		{"PDF", "a\u202cb", ErrBadReason},
		{"LRO", "a\u202db", ErrBadReason},
		{"RLO", "a\u202eb", ErrBadReason},
		{"LRI", "a\u2066b", ErrBadReason},
		{"RLI", "a\u2067b", ErrBadReason},
		{"FSI", "a\u2068b", ErrBadReason},
		{"PDI", "a\u2069b", ErrBadReason},
		{"LRM", "a\u200eb", ErrBadReason},
		{"RLM", "a\u200fb", ErrBadReason},
		{"ALM", "a\u061cb", ErrBadReason},
		{"ZWSP", "a\u200bb", ErrBadReason},
		{"ZWNBSP", "a\ufeffb", ErrBadReason},
		{"DEL", "a\x7fb", ErrBadReason},
		{"unit separator", "a\x1fb", ErrBadReason},
		{"newline and tab", "line one\n\tline two", nil},
		{"500 bytes", strings.Repeat("x", reasonMaxBytes), nil},
		{"501 bytes", strings.Repeat("x", reasonMaxBytes+1), ErrBadReason},
		{"ZWJ", "a\u200db", nil},
		{"ZWNJ", "a\u200cb", nil},
		{"tilde", "a~b", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateReason(tc.reason); !errors.Is(err, tc.want) {
				t.Errorf("validateReason(%q) = %v, want %v", tc.reason, err, tc.want)
			}
		})
	}
}

// rivalApprovals lets a rival decider win the one-time flip just before the
// call's own MarkDecided runs. It stages the race that Decide reconciles.
type rivalApprovals struct {
	store.ApprovalRepo
	rival func(id string)
}

func (r rivalApprovals) MarkDecided(ctx context.Context, id, state, decidedBy, decidedByName, channel string, at time.Time, grantExp *time.Time, reason, deviceID string) (bool, error) {
	r.rival(id)
	return r.ApprovalRepo.MarkDecided(ctx, id, state, decidedBy, decidedByName, channel, at, grantExp, reason, deviceID)
}

type rivalStore struct {
	store.Store
	rival func(id string)
}

func (s rivalStore) Approvals() store.ApprovalRepo {
	return rivalApprovals{s.Store.Approvals(), s.rival}
}

// TestDecideLostRaceAnswersTheWinner checks the answer to a decider who lost
// the one-time flip to a rival. A decider whose verdict differs from the
// rival's gets ErrConflict and never a success that names a verdict the record
// does not hold. A decider whose verdict matches the rival's gets the rival's
// record as the idempotent answer.
func TestDecideLostRaceAnswersTheWinner(t *testing.T) {
	tests := []struct {
		name        string
		rivalState  string
		ourVerdict  string
		wantErr     error
		wantDecided bool
	}{
		{"rival approved, we deny", "approved", "denied", ErrConflict, false},
		{"rival denied, we approve", "denied", "approved", ErrConflict, false},
		{"rival approved, we approve", "approved", "approved", nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			requester := h.seedUser(t, "nova")
			kim := h.seedUser(t, "kim", "sec-approvers")
			lee := h.seedUser(t, "lee", "sec-approvers")
			spec := policy.ApproveSpec{Roles: []string{"sec-approvers"}, TimeoutSeconds: 90, RetryTTLSeconds: 60}
			rec, err := h.svc.Request(ctx, req("s-1", requester.ID, "nova", spec))
			if err != nil {
				t.Fatalf("Request: %v", err)
			}
			rival := func(id string) {
				exp := time.Now().Add(time.Minute)
				if won, err := h.st.Approvals().MarkDecided(ctx, id, tc.rivalState, lee.ID, "lee", "console", time.Now(), &exp, "", ""); err != nil || !won {
					t.Fatalf("rival MarkDecided = %v, %v", won, err)
				}
			}
			svc := serviceOn(rivalStore{h.st, rival}, h.bus, h.resolver)

			out, err := svc.Decide(ctx, rec.ID, tc.ourVerdict, kim.ID, "console", "", "")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Decide after a lost race = %+v, %v, want %v", out, err, tc.wantErr)
			}
			if tc.wantDecided && (out.DecidedBy != lee.ID || string(out.State) != tc.rivalState) {
				t.Errorf("record = %+v, want the rival's decision", out)
			}
			if !tc.wantDecided && out.ID != "" {
				t.Errorf("conflict returned a record: %+v", out)
			}
			// The losing call writes no resolution record of its own.
			if n := countAuditPhase(t, h.st, "resolution"); n != 0 {
				t.Errorf("resolution records = %d, want 0 from the losing call", n)
			}
		})
	}
}

// TestSignedDecisionTimestampWindow checks both edges of the five minute
// window on either side of a signed decision's timestamp. The clock is fixed,
// so an edge is exact.
func TestSignedDecisionTimestampWindow(t *testing.T) {
	tests := []struct {
		name    string
		offset  time.Duration
		wantErr error
	}{
		{"five minutes ahead", decisionSkew, nil},
		{"one second past the future edge", decisionSkew + time.Second, ErrStaleTimestamp},
		{"ten minutes ahead", 10 * time.Minute, ErrStaleTimestamp},
		{"five minutes behind", -decisionSkew, nil},
		{"one second past the past edge", -decisionSkew - time.Second, ErrStaleTimestamp},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			now := time.Now()
			h.svc.now = func() time.Time { return now }
			requester := h.seedUser(t, "nova")
			approver := h.seedUser(t, "kim", "sec-approvers")
			priv, spki := genP256(t)
			deviceID := h.enroll(t, approver.ID, spki)
			rec, challenge := raiseForDecide(t, h, requester.ID, approver.ID, deviceID, "s-ts")
			ts := now.Add(tc.offset).Unix()
			sig := signDecision(t, priv, rec.ID, "approve", challenge, ts)
			_, err := h.svc.DecideSigned(ctx, SignedDecision{
				RequestID: rec.ID, Verdict: "approve", Challenge: challenge, SignatureB64: sig, TS: ts,
				DeviceID: deviceID, DeciderUserID: approver.ID,
			})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("DecideSigned at %s = %v, want %v", tc.offset, err, tc.wantErr)
			}
		})
	}
}

// TestSignedDecisionRefusesAnExpiredChallenge checks the challenge's own
// lifetime. A signature over a challenge older than ChallengeTTL is refused
// and the record stays pending, even when the record's window is still open
// and the timestamp is fresh.
func TestSignedDecisionRefusesAnExpiredChallenge(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	requester := h.seedUser(t, "nova")
	approver := h.seedUser(t, "kim", "sec-approvers")
	priv, spki := genP256(t)
	deviceID := h.enroll(t, approver.ID, spki)
	spec := policy.ApproveSpec{Roles: []string{"sec-approvers"}, TimeoutSeconds: 3600, RetryTTLSeconds: 60}
	rec, err := h.svc.Request(ctx, req("s-1", requester.ID, "nova", spec))
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	rows, err := h.svc.Decidable(ctx, approver.ID, deviceID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Decidable = %v, %v", rows, err)
	}
	later := time.Now().Add(ChallengeTTL + time.Minute)
	h.svc.now = func() time.Time { return later }
	ts := later.Unix()
	sig := signDecision(t, priv, rec.ID, "approve", rows[0].Challenge, ts)
	if _, err := h.svc.DecideSigned(ctx, SignedDecision{
		RequestID: rec.ID, Verdict: "approve", Challenge: rows[0].Challenge, SignatureB64: sig, TS: ts,
		DeviceID: deviceID, DeciderUserID: approver.ID,
	}); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("expired challenge = %v, want ErrChallengeInvalid", err)
	}
	if got, _ := h.svc.Get(ctx, rec.ID); got.State != StatePending {
		t.Errorf("state = %s, want pending", got.State)
	}
}

// frozenExpirable answers ListExpirable from a snapshot. It is the view of a
// pod whose list ran before another pod claimed the rows.
type frozenExpirable struct {
	store.ApprovalRepo
	rows []store.Approval
}

func (f frozenExpirable) ListExpirable(context.Context, time.Time, int) ([]store.Approval, error) {
	return f.rows, nil
}

type frozenStore struct {
	store.Store
	rows []store.Approval
}

func (s frozenStore) Approvals() store.ApprovalRepo {
	return frozenExpirable{s.Store.Approvals(), s.rows}
}

// TestSweepLosingTheClaimWritesNothing checks the exactly-once rule of the
// expiry sweep. A pod that listed a row which another pod then claimed writes
// no second resolution record for it.
func TestSweepLosingTheClaimWritesNothing(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	now := time.Now().UTC()
	a, err := h.st.Approvals().Insert(ctx, store.Approval{
		SessionID: "s-1", RuleID: "r-1", ArgvHash: "k", State: "pending",
		CreatedAt: now.Add(-10 * time.Minute), ExpiresAt: now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	snapshot, err := h.st.Approvals().ListExpirable(ctx, now, 256)
	if err != nil || len(snapshot) != 1 {
		t.Fatalf("ListExpirable = %v, %v", snapshot, err)
	}
	if won, err := h.st.Approvals().ClaimExpired(ctx, a.ID, now); err != nil || !won {
		t.Fatalf("other pod's claim = %v, %v", won, err)
	}
	serviceOn(frozenStore{h.st, snapshot}, h.bus, h.resolver).sweepExpired(ctx)
	if n := countAuditPhase(t, h.st, "resolution"); n != 0 {
		t.Errorf("resolution records = %d, want 0 from the pod that lost the claim", n)
	}
}

// TestDecidePoolAdmitsOnlyItsDeciders checks whom a record's pool admits, on
// the decide path and on the decidable list alike. straza-admin decides only a
// record whose pool is entirely empty. A sponsor pool admits its person and no
// admin. A named role admits its holders and nobody else.
func TestDecidePoolAdmitsOnlyItsDeciders(t *testing.T) {
	tests := []struct {
		name    string
		roles   []string
		users   []string
		decider string
		wantErr error
	}{
		{"role pool, holder decides", []string{"sec-approvers"}, nil, "kim", nil},
		{"role pool, admin without the role", []string{"sec-approvers"}, nil, "root", ErrNotApprover},
		{"role pool, sponsor without the role", []string{"sec-approvers"}, nil, "grace", ErrNotApprover},
		{"sponsor pool, sponsor decides", nil, []string{"grace"}, "grace", nil},
		{"sponsor pool, admin", nil, []string{"grace"}, "root", ErrNotApprover},
		{"sponsor pool, role holder", nil, []string{"grace"}, "kim", ErrNotApprover},
		{"sponsor and role pool, role holder", []string{"sec-approvers"}, []string{"grace"}, "kim", nil},
		{"sponsor and role pool, admin", []string{"sec-approvers"}, []string{"grace"}, "root", ErrNotApprover},
		{"empty pool, admin", nil, nil, "root", nil},
		{"empty pool, role holder", nil, nil, "kim", ErrNotApprover},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			requester := h.seedUser(t, "nova")
			users := map[string]store.User{
				"kim":   h.seedUser(t, "kim", "sec-approvers"),
				"root":  h.seedUser(t, "root", AdminFallbackRole),
				"grace": h.seedUser(t, "grace"),
			}
			row, err := h.st.Approvals().Insert(ctx, store.Approval{
				SessionID: "s-1", UserID: requester.ID, Username: "nova",
				RuleID: "r-1", SetName: "guardrails", ArgvHash: "sha256:pool", Lane: "hook",
				ApproverRoles: tc.roles, ApproverUsers: tc.users,
				Mode: policy.ModeApprove, State: string(StatePending),
				TimeoutSeconds: 90, RetryTTLSeconds: 60,
				CreatedAt: time.Now(), ExpiresAt: time.Now().Add(90 * time.Second),
			})
			if err != nil {
				t.Fatalf("Insert: %v", err)
			}
			d := users[tc.decider]
			rows, err := h.svc.DecidableRows(ctx, d.ID)
			if err != nil {
				t.Fatalf("DecidableRows: %v", err)
			}
			if listed := len(rows) == 1; listed != (tc.wantErr == nil) {
				t.Errorf("decidable list holds the record = %v, want %v", listed, tc.wantErr == nil)
			}
			if _, err := h.svc.Decide(ctx, row.ID, "approved", d.ID, "console", "", ""); !errors.Is(err, tc.wantErr) {
				t.Errorf("Decide by %s = %v, want %v", tc.decider, err, tc.wantErr)
			}
		})
	}
}

// TestEnrollRefusesAnInactiveBoundUser checks the person's standing at
// enroll. A token minted while its person was active enrolls no device once
// that person is disabled or on the lock denylist.
func TestEnrollRefusesAnInactiveBoundUser(t *testing.T) {
	tests := []struct {
		name    string
		disable bool
		lock    bool
		wantErr error
	}{
		{"active", false, false, nil},
		{"disabled after the mint", true, false, ErrEnrollTokenInvalid},
		{"locked after the mint", false, true, ErrEnrollTokenInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			kim := h.seedUser(t, "kim", "sec-approvers")
			grant, err := h.svc.MintEnrollToken(ctx, kim.ID, EnrollChannelMobile)
			if err != nil {
				t.Fatalf("MintEnrollToken: %v", err)
			}
			if tc.disable {
				u, _ := h.st.Users().GetByID(ctx, kim.ID)
				u.Status = store.UserDisabled
				if _, err := h.st.Users().Update(ctx, u); err != nil {
					t.Fatalf("Update: %v", err)
				}
			}
			if tc.lock {
				h.svc.UserBlocked = func(id string) bool { return id == kim.ID }
			}
			_, spki := genP256(t)
			_, err = h.svc.Enroll(ctx, EnrollInput{
				EnrollToken: grant.Token, Name: "phone", Platform: "android",
				KeyAlg: "ecdsa-p256", PublicKeyB64: spki,
			})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Enroll = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestDecidableListFollowsSelfApproval checks the requester's own row on the
// decidable list. The row is shown on a selfApproval record, whose only decide
// path for the requester is the signed lane. It is hidden on a four-eyes
// record, and a confirm record is shown to the requester alone.
func TestDecidableListFollowsSelfApproval(t *testing.T) {
	tests := []struct {
		name       string
		spec       policy.ApproveSpec
		confirm    bool
		viewer     string
		wantListed bool
	}{
		{"selfApproval, requester", policy.ApproveSpec{Roles: []string{"sec-approvers"}, SelfApproval: true}, false, "nova", true},
		{"selfApproval, other holder", policy.ApproveSpec{Roles: []string{"sec-approvers"}, SelfApproval: true}, false, "kim", true},
		{"four eyes, requester holding the role", policy.ApproveSpec{Roles: []string{"sec-approvers"}}, false, "nova", false},
		{"four eyes, other holder", policy.ApproveSpec{Roles: []string{"sec-approvers"}}, false, "kim", true},
		{"confirm, requester", policy.ApproveSpec{}, true, "nova", true},
		{"confirm, role holder", policy.ApproveSpec{Roles: []string{"sec-approvers"}}, true, "kim", false},
		{"confirm, admin", policy.ApproveSpec{}, true, "root", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			users := map[string]store.User{
				"nova": h.seedUser(t, "nova", "sec-approvers"),
				"kim":  h.seedUser(t, "kim", "sec-approvers"),
				"root": h.seedUser(t, "root", AdminFallbackRole),
			}
			tc.spec.TimeoutSeconds, tc.spec.RetryTTLSeconds = 90, 60
			in := req("s-1", users["nova"].ID, "nova", tc.spec)
			in.Confirm = tc.confirm
			rec, err := h.svc.Request(ctx, in)
			if err != nil {
				t.Fatalf("Request: %v", err)
			}
			_, spki := genP256(t)
			deviceID := h.enroll(t, users[tc.viewer].ID, spki)
			rows, err := h.svc.Decidable(ctx, users[tc.viewer].ID, deviceID)
			if err != nil {
				t.Fatalf("Decidable: %v", err)
			}
			listed := len(rows) == 1 && rows[0].ID == rec.ID && rows[0].Challenge != ""
			if listed != tc.wantListed || len(rows) > 1 {
				t.Errorf("decidable for %s = %+v, want listed %v", tc.viewer, rows, tc.wantListed)
			}
		})
	}
}

// TestRaisedRowsListsOnlyTheCallersPending checks the scope=mine read of the
// self-service page. It lists the pending requests the caller raised and no
// other person's request, whatever role the caller holds.
func TestRaisedRowsListsOnlyTheCallersPending(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	nova := h.seedUser(t, "nova")
	lee := h.seedUser(t, "lee")
	root := h.seedUser(t, "root", AdminFallbackRole, "sec-approvers")
	spec := policy.ApproveSpec{Roles: []string{"sec-approvers"}, TimeoutSeconds: 90, RetryTTLSeconds: 60}
	novaRec, err := h.svc.Request(ctx, req("s-n", nova.ID, "nova", spec))
	if err != nil {
		t.Fatalf("Request nova: %v", err)
	}
	if _, err := h.svc.Request(ctx, req("s-l", lee.ID, "lee", spec)); err != nil {
		t.Fatalf("Request lee: %v", err)
	}
	tests := []struct {
		name string
		user string
		want []string
	}{
		{"requester sees their own", nova.ID, []string{novaRec.ID}},
		{"admin who raised nothing sees nothing", root.ID, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := h.svc.RaisedRows(ctx, tc.user)
			if err != nil {
				t.Fatalf("RaisedRows: %v", err)
			}
			if len(rows) != len(tc.want) {
				t.Fatalf("RaisedRows = %+v, want ids %v", rows, tc.want)
			}
			for i, r := range rows {
				if r.ID != tc.want[i] || r.Challenge != "" {
					t.Errorf("row %d = %+v, want id %s and no challenge", i, r, tc.want[i])
				}
			}
		})
	}
}
