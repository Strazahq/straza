package approval

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// insertHookStore is a store whose approval insert commits the row and then
// runs after with the insert's context, standing for a client that leaves
// while its approval request is being written, or for a connection that
// drops before the insert's answer. before, when set, fails the insert with
// nothing stored, and read fails every read of an approval by its id.
type insertHookStore struct {
	store.Store
	after        func(ctx context.Context) error
	before, read error
}

func (s insertHookStore) Approvals() store.ApprovalRepo {
	return insertHookApprovals{s.Store.Approvals(), s}
}

type insertHookApprovals struct {
	store.ApprovalRepo
	h insertHookStore
}

func (a insertHookApprovals) Insert(ctx context.Context, row store.Approval, events ...store.OutboxEvent) (store.Approval, error) {
	if a.h.before != nil {
		return store.Approval{}, a.h.before
	}
	created, err := a.ApprovalRepo.Insert(ctx, row, events...)
	if err != nil {
		return created, err
	}
	if err := a.h.after(ctx); err != nil {
		return store.Approval{}, err
	}
	return created, nil
}

func (a insertHookApprovals) GetByID(ctx context.Context, id string) (store.Approval, error) {
	if a.h.read != nil {
		return store.Approval{}, a.h.read
	}
	return a.ApprovalRepo.GetByID(ctx, id)
}

// TestRequestRecordSurvivesClientLeaving pins that a client that leaves
// once its approval row has committed cannot lose the request record. The
// request answers the pending record, exactly one request record names it
// with the requester, the session and the rule, and the approvers are
// notified once. The second case stands for a driver that reports the
// caller's cancellation although the row committed, and the third for a
// connection that dropped between the commit and its answer.
func TestRequestRecordSurvivesClientLeaving(t *testing.T) {
	cases := []struct {
		name  string
		after func(leave context.CancelFunc) func(ctx context.Context) error
	}{
		{"the client leaves after the insert commits", func(leave context.CancelFunc) func(context.Context) error {
			return func(context.Context) error { leave(); return nil }
		}},
		{"the client leaves while the insert answers", func(leave context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { leave(); return ctx.Err() }
		}},
		{"the connection drops before the insert answers", func(context.CancelFunc) func(context.Context) error {
			return func(context.Context) error { return errLost }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ch := attachFakes(h, 1)
			requester := h.seedUser(t, "nova")
			h.seedUser(t, "kim", "sec-approvers")
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			h.svc.st = insertHookStore{Store: h.st, after: tc.after(leave)}

			rec, err := h.svc.Request(ctx, req("s-1", requester.ID, "nova", holdSpec()))
			if err != nil {
				t.Fatalf("Request = %v, want the pending record although the client left", err)
			}
			if rec.State != StatePending || rec.ID == "" {
				t.Fatalf("Request answered %+v, want a pending record", rec)
			}
			if n := countAuditPhase(t, h.st, "request"); n != 1 {
				t.Fatalf("request records = %d, want exactly 1", n)
			}
			for field, want := range map[string]string{
				"approvalId": rec.ID, "user": requester.ID, "session": "s-1", "rule": "r-1", "state": "pending",
			} {
				assertAuditField(t, h.st, "request", field, want)
			}
			if got := countBy(waitEvents(t, ch, 1, 2*time.Second)); got["a/created"] != 1 {
				t.Errorf("notifications = %v, want one created", got)
			}
		})
	}
}

// TestRequestRecordStandsWithItsRow pins that a pending approval and its
// request record are stored together or not at all, whatever became of the
// insert's answer, and that a request made again writes no second record.
// The record names the requester, the approval, the rule that asked and the
// words the requester gave.
func TestRequestRecordStandsWithItsRow(t *testing.T) {
	lost := func(context.Context) error { return errLost }
	cases := []struct {
		name   string
		store  func(st store.Store) store.Store
		stored int // rows and records after the first request, which fails
	}{
		{"the insert commits, its answer is lost and the row cannot be read",
			func(st store.Store) store.Store { return insertHookStore{Store: st, after: lost, read: errLost} }, 1},
		{"the insert stores nothing",
			func(st store.Store) store.Store { return insertHookStore{Store: st, before: errLost} }, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ch := attachFakes(h, 1)
			ctx := context.Background()
			requester := h.seedUser(t, "nova")
			h.seedUser(t, "kim", "sec-approvers")
			in := req("s-1", requester.ID, "nova", holdSpec())
			in.Lane, in.Justification = "gateway", "the release is blocked"

			h.svc.st = tc.store(h.st)
			if rec, err := h.svc.Request(ctx, in); !errors.Is(err, errLost) {
				t.Fatalf("Request = %+v, %v, want the lost insert", rec, err)
			}
			rows, err := h.st.Approvals().List(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if n := countAuditPhase(t, h.st, "request"); len(rows) != tc.stored || n != tc.stored {
				t.Fatalf("after the failed request: %d rows and %d request records, want %d of each", len(rows), n, tc.stored)
			}

			// The call is made again once the store answers.
			h.svc.st = h.st
			rec, err := h.svc.Request(ctx, in)
			if err != nil || rec.State != StatePending {
				t.Fatalf("the request made again = %+v, %v, want a pending record", rec, err)
			}
			if tc.stored == 1 && rec.ID != rows[0].ID {
				t.Errorf("the request made again opened %s, want it to join %s", rec.ID, rows[0].ID)
			}
			if n := countAuditPhase(t, h.st, "request"); n != 1 {
				t.Fatalf("request records = %d, want exactly 1", n)
			}
			for field, want := range map[string]string{
				"approvalId": rec.ID, "user": requester.ID, "session": "s-1", "rule": "r-1", "state": "pending",
				"justification": "the release is blocked",
			} {
				assertAuditField(t, h.st, "request", field, want)
			}
			if tc.stored == 0 {
				if got := countBy(waitEvents(t, ch, 1, 2*time.Second)); got["a/created"] != 1 {
					t.Errorf("notifications = %v, want one created", got)
				}
			}
		})
	}
}
