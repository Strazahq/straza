package approval

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/policy"
)

// usableClass is one class of approval with the calls that look one up and
// use one.
type usableClass struct {
	spec    policy.ApproveSpec
	look    func(s *Service, userID string, spec policy.ApproveSpec, asOf time.Time) (Record, bool, error)
	consume func(s *Service, userID string, spec policy.ApproveSpec) (Record, bool, error)
}

// usableClasses are a hold and a ticket, each for the rule r-1 and the call
// sha256:k1 of the session s-1, whose approval can be used for a minute.
func usableClasses() map[string]usableClass {
	ctx := context.Background()
	ticket := ticketSpec()
	ticket.Roles, ticket.GrantTTLSeconds = []string{"sec-approvers"}, 60
	return map[string]usableClass{
		policy.ClassHold: {holdSpec(),
			func(s *Service, userID string, spec policy.ApproveSpec, asOf time.Time) (Record, bool, error) {
				return s.UsableHold(ctx, userID, "s-1", "guardrails", "r-1", "sha256:k1", spec, false, asOf)
			},
			func(s *Service, userID string, spec policy.ApproveSpec) (Record, bool, error) {
				return s.ConsumeHold(ctx, userID, "s-1", "guardrails", "r-1", "sha256:k1", spec, false)
			}},
		policy.ClassTicket: {ticket,
			func(s *Service, userID string, spec policy.ApproveSpec, asOf time.Time) (Record, bool, error) {
				return s.UsableGrant(ctx, userID, "guardrails", "r-1", "sha256:k1", spec, false, asOf)
			},
			func(s *Service, userID string, spec policy.ApproveSpec) (Record, bool, error) {
				return s.ConsumeGrant(ctx, userID, "guardrails", "r-1", "sha256:k1", "s-1", spec, false)
			}},
	}
}

// eachUsable runs f for a hold and for a ticket on both databases, with a
// fresh cluster and one approval of kim's for nova.
func eachUsable(t *testing.T, f func(t *testing.T, c *cluster, u usableClass, rec Record)) {
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		for class, u := range usableClasses() {
			t.Run(driver+"/"+class, func(t *testing.T) {
				c := newCluster(t, driver, newFakeBus())
				f(t, c, u, c.approved(t, u.spec))
			})
		}
	}
}

// approved raises a request of nova's under spec and has kim approve it.
func (c *cluster) approved(t *testing.T, spec policy.ApproveSpec) Record {
	t.Helper()
	ctx := context.Background()
	rec, err := c.a.Request(ctx, req("s-1", c.nova.ID, "nova", spec))
	if err != nil {
		t.Fatal(err)
	}
	if rec, err = c.a.Decide(ctx, rec.ID, "approved", c.kim.ID, "console", "", ""); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestUsableApprovalIsNotUsed pins that a look-up finds the approval of a
// call and uses nothing, on any replica and however often, and that the use
// after it is the one use.
func TestUsableApprovalIsNotUsed(t *testing.T) {
	ctx := context.Background()
	eachUsable(t, func(t *testing.T, c *cluster, u usableClass, rec Record) {
		start := time.Now()
		for _, s := range []*Service{c.a, c.b, c.a} {
			if got, ok, err := u.look(s, c.nova.ID, u.spec, start); err != nil || !ok || got.ID != rec.ID || got.ConsumedAt != nil {
				t.Fatalf("the look-up answered %+v, %v, %v, want %s unused", got, ok, err, rec.ID)
			}
		}
		if n := len(consumedRecords(t, c.st)); n != 0 {
			t.Fatalf("looking up wrote %d records of a use", n)
		}
		if _, ok, err := u.look(c.a, c.kim.ID, u.spec, start); err != nil || ok {
			t.Errorf("another person's look-up answered %v, %v", ok, err)
		}
		if ok, err := c.b.UseAsOf(ctx, rec, &u.spec, false, "s-1", start); err != nil || !ok {
			t.Fatalf("the use answered %v, %v", ok, err)
		}
		if ok, err := c.a.UseAsOf(ctx, rec, &u.spec, false, "s-1", start); err != nil || ok {
			t.Errorf("a second use answered %v, %v", ok, err)
		}
		if _, ok, err := u.look(c.a, c.nova.ID, u.spec, start); err != nil || ok {
			t.Errorf("a look-up after the use answered %v, %v", ok, err)
		}
		if used := consumedRecords(t, c.st); len(used) != 1 || used[0]["approvalId"] != rec.ID || used[0]["consumedBy"] != "s-1" {
			t.Errorf("the records of the use are %v", used)
		}
	})
}

// TestUseAsOfTheStart pins that the window of an approval is judged at the
// start the caller names and not at the time of the use, so a file that was
// long on its way still uses the approval it started with, and that one
// which starts after the window finds and uses nothing.
func TestUseAsOfTheStart(t *testing.T) {
	ctx := context.Background()
	eachUsable(t, func(t *testing.T, c *cluster, u usableClass, rec Record) {
		inside, outside := rec.GrantExpiresAt.Add(-time.Second), rec.GrantExpiresAt.Add(time.Second)
		c.a.now = func() time.Time { return rec.GrantExpiresAt.Add(3 * time.Hour) }
		if _, ok, err := u.look(c.a, c.nova.ID, u.spec, outside); err != nil || ok {
			t.Errorf("a look-up after the window answered %v, %v", ok, err)
		}
		if ok, err := c.a.UseAsOf(ctx, rec, &u.spec, false, "s-1", outside); err != nil || ok {
			t.Errorf("a use that starts after the window answered %v, %v", ok, err)
		}
		if got, ok, err := u.look(c.a, c.nova.ID, u.spec, inside); err != nil || !ok || got.ID != rec.ID {
			t.Errorf("a look-up inside the window answered %v, %v", ok, err)
		}
		if ok, err := c.a.UseAsOf(ctx, rec, &u.spec, false, "s-1", inside); err != nil || !ok {
			t.Errorf("a use that started inside the window answered %v, %v", ok, err)
		}
	})
}

// TestUseAsOfHoldsTheRule pins that the use holds the approval against the
// rule of the decision in hand, as every other use does: one the rule would
// not accept any more stays unused, one with more approvers and a rule that
// asks nobody any more accept it, and a denial of the same call after the
// approval ends it.
func TestUseAsOfHoldsTheRule(t *testing.T) {
	ctx := context.Background()
	eachUsable(t, func(t *testing.T, c *cluster, u usableClass, rec Record) {
		narrowed, wider := u.spec, u.spec
		narrowed.Roles, wider.Roles = []string{"others"}, []string{"others", "sec-approvers"}
		start := time.Now()
		if _, ok, err := u.look(c.a, c.nova.ID, narrowed, start); err != nil || ok {
			t.Errorf("a look-up under a narrowed rule answered %v, %v", ok, err)
		}
		if ok, err := c.a.UseAsOf(ctx, rec, &narrowed, false, "s-1", start); err != nil || ok {
			t.Errorf("a use under a narrowed rule answered %v, %v", ok, err)
		}
		if _, ok, err := u.look(c.a, c.nova.ID, wider, start); err != nil || !ok {
			t.Errorf("a look-up under a wider rule answered %v, %v", ok, err)
		}
		if ok, err := c.a.UseAsOf(ctx, rec, nil, false, "s-1", start); err != nil || !ok {
			t.Errorf("a use under a rule that asks nobody answered %v, %v", ok, err)
		}

		// A second approval, and a denial of the same call after it.
		second := c.approved(t, u.spec)
		c.a.now = func() time.Time { return time.Now().Add(2 * time.Second) }
		in := req("s-1", c.nova.ID, "nova", u.spec)
		denied, err := c.a.Request(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.a.Decide(ctx, denied.ID, "denied", c.kim.ID, "console", "", ""); err != nil {
			t.Fatal(err)
		}
		if ok, err := c.a.UseAsOf(ctx, second, &u.spec, false, "s-1", start); err != nil || ok {
			t.Errorf("a use after a denial of the same call answered %v, %v", ok, err)
		}
	})
}

// TestUseAsOfHasOneWinner pins that two files and a call on two replicas
// that found the same approval end with one use.
func TestUseAsOfHasOneWinner(t *testing.T) {
	ctx := context.Background()
	eachUsable(t, func(t *testing.T, c *cluster, u usableClass, rec Record) {
		start := time.Now()
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 9 {
			wg.Go(func() {
				s := []*Service{c.a, c.b}[i%2]
				var ok bool
				var err error
				if i == 8 {
					_, ok, err = u.consume(s, c.nova.ID, u.spec)
				} else {
					ok, err = s.UseAsOf(ctx, rec, &u.spec, false, "s-1", start)
				}
				if err != nil {
					t.Errorf("a use answered %v", err)
				}
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if n := len(consumedRecords(t, c.st)); wins.Load() != 1 || n != 1 {
			t.Errorf("%d callers used the approval and %d records say so, want 1 and 1", wins.Load(), n)
		}
	})
}

// TestUsableStoreFault pins that a store which does not answer is an error
// of the look-up and of the use, and leaves the approval unused.
func TestUsableStoreFault(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	rec, userID := h.approveHold(t)
	fs := &holdFaultStore{Store: h.st}
	h.svc.st = fs
	u, start := usableClasses()[policy.ClassHold], time.Now()
	fs.arm(pgDown, nil)
	if _, ok, err := u.look(h.svc, userID, u.spec, start); err == nil || ok {
		t.Errorf("a look-up on a store that is down answered %v, %v", ok, err)
	}
	if ok, err := h.svc.UseAsOf(ctx, rec, &u.spec, false, "s-1", start); err == nil || ok {
		t.Errorf("a use whose look-up failed answered %v, %v", ok, err)
	}
	fs.arm(nil, pgDown)
	if ok, err := h.svc.UseAsOf(ctx, rec, &u.spec, false, "s-1", start); err == nil || ok {
		t.Errorf("a use whose write failed answered %v, %v", ok, err)
	}
	fs.arm(nil, nil)
	if ok, err := h.svc.UseAsOf(ctx, rec, &u.spec, false, "s-1", start); err != nil || !ok {
		t.Errorf("the use after the store came back answered %v, %v", ok, err)
	}
}

// TestUseAsOfAnUndecidedApproval pins that a record which was never decided
// cannot be used.
func TestUseAsOfAnUndecidedApproval(t *testing.T) {
	h := newHarness(t)
	nova := h.seedUser(t, "nova")
	h.seedUser(t, "kim", "sec-approvers")
	rec, err := h.svc.Request(context.Background(), req("s-1", nova.ID, "nova", holdSpec()))
	if err != nil {
		t.Fatal(err)
	}
	for name, rec := range map[string]Record{"a pending request": rec, "an empty record": {}, "a record of another class": {ID: rec.ID, Class: "none"}} {
		if ok, err := h.svc.UseAsOf(context.Background(), rec, nil, false, "s-1", time.Now()); err != nil || ok {
			t.Errorf("%s: the use answered %v, %v", name, ok, err)
		}
	}
}
