package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/server/ratelimit"
	"github.com/strazahq/straza/internal/store"
)

// ask is the request of nova's call key under the rule now, in the class.
func (now ruleShape) ask(novaID, class, key string) RequestInput {
	spec := now.spec
	spec.Class = class
	in := req("s-1", novaID, "nova", spec)
	in.ArgvHash, in.Confirm = key, now.confirm
	return in
}

// phases answers how many approval records the outbox of st holds for each
// approval id, phase and state, joined by a slash, with the reason behind
// the state when the record carries one.
func phases(t *testing.T, st store.Store) map[string]int {
	t.Helper()
	evs, err := st.Outbox().ListUnpublished(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, ev := range evs {
		var ce struct {
			Data struct{ Phase, ApprovalID, State, DecidedBy, Reason string }
		}
		if ev.Subject != auditSubject {
			continue
		}
		if err := json.Unmarshal([]byte(ev.CE), &ce); err != nil {
			t.Fatal(err)
		}
		if ce.Data.State == string(StateExpired) && ce.Data.DecidedBy != "" {
			t.Errorf("the expired request %s names the decider %s", ce.Data.ApprovalID, ce.Data.DecidedBy)
		}
		key := ce.Data.ApprovalID + "/" + ce.Data.Phase + "/" + ce.Data.State
		if ce.Data.Reason != "" {
			key += ", " + ce.Data.Reason
		}
		out[key]++
	}
	return out
}

// closedEarly is the state a closed request's resolution record has in the
// keys of phases.
const closedEarly = "expired, the rule or its deciders changed"

// TestRequestJoinsWhatItsRuleWouldAccept opens a request under every shape
// of a rule and sends the same call again under every other. The call joins
// the open request, j, while the rule asks everyone who can decide it, and
// otherwise closes it as expired and opens a new one, a dash. A rule that
// asks the requester alone joins no request of other people. Under a rule
// that nobody can decide the call is refused and the request stays open, x.
// The letters follow ruleShapes, and "" is a shape no request opens under.
func TestRequestJoinsWhatItsRuleWouldAccept(t *testing.T) {
	ctx := context.Background()
	// nobody holds for each sponsor who cannot decide.
	nobody := []string{
		"jxx----j-----", // confirm
		"",              // nothing named, which asks the sponsor
		"",              // the sponsor
		"-xxj-----j---", // the sponsor or the requester, which leaves the admin role
		"-xx-jj-j-----", // leads
		"-xx--j-------", // leads and security
		"-xx--jj-j-j-j", // security
		"-xx----j-----", // leads or the requester
		"-xx-----j---j", // security or the requester
		"-xxj-----j---", // the requester alone, which leaves the admin role
		"-xx--jj-j-j-j", // security or the sponsor
		"-xxj-----j-j-", // the admin role
		"-xx-----j---j", // security, the sponsor or the requester
	}
	for _, world := range []struct {
		name, sponsor string
		want          []string // by the shape the request was opened under
	}{
		{"the sponsor is anna", "anna", []string{
			"j------j-----", // confirm
			"-jjj------j-j", // nothing named, which asks the sponsor
			"-jjj------j-j", // the sponsor
			"---j--------j", // the sponsor or the requester
			"----jj-j-----", // leads
			"-----j-------", // leads and security
			"-----jj-j-j-j", // security
			"-------j-----", // leads or the requester
			"--------j---j", // security or the requester
			"---------j---", // the requester alone, which leaves the admin role
			"----------j-j", // security or the sponsor
			"---------j-j-", // the admin role
			"------------j", // security, the sponsor or the requester
		}},
		{"there is no sponsor", "", []string{
			"jjjj---j-----", // confirm
			"jjjj---j-----", // nothing named, which asks the requester
			"jjjj---j-----", // the sponsor
			"jjjj---j-----", // the sponsor or the requester
			"----jj-j-----", // leads
			"-----j-------", // leads and security
			"-----jj-j-j-j", // security
			"-------j-----", // leads or the requester
			"--------j---j", // security or the requester
			"---------j---", // the requester alone, which leaves the admin role
			"-----jj-j-j-j", // security or the sponsor
			"---------j-j-", // the admin role
			"--------j---j", // security, the sponsor or the requester
		}},
		{"Straza does not know the sponsor", "ghost", nobody},
		{"the sponsor is not active", "idle", nobody},
		{"the sponsor is an agent", "bot", nobody},
	} {
		t.Run(world.name, func(t *testing.T) {
			var un *UnroutableError
			h := newHarness(t)
			nova := ruleWorld(t, h, world.sponsor)["nova"]
			for i, was := range ruleShapes() {
				for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
					got := ""
					for j, now := range ruleShapes() {
						h.svc.rate = ratelimit.New()
						key := fmt.Sprintf("sha256:%s-%d-%d", class, i, j)
						old, err := h.svc.Request(ctx, was.ask(nova, class, key))
						if errors.As(err, &un) && world.want[i] == "" {
							continue
						}
						if err != nil {
							t.Fatalf("open under %s: %v", was.name, err)
						}
						next, err := h.svc.Request(ctx, now.ask(nova, class, key))
						if err != nil && !errors.As(err, &un) {
							t.Fatalf("%s, then %s: %v", was.name, now.name, err)
						}
						after, getErr := h.svc.Get(ctx, old.ID)
						if getErr != nil {
							t.Fatal(getErr)
						}
						switch {
						case err != nil && after.State == StatePending:
							got += "x"
						case next.ID == old.ID && after.State == StatePending:
							got += "j"
						case next.ID != old.ID && next.State == StatePending && after.State == StateExpired:
							got += "-"
						default:
							t.Fatalf("%s, then %s: the first request is %s and the second call got %s, %s", was.name, now.name, after.State, next.ID, next.State)
						}
					}
					if got != world.want[i] {
						t.Errorf("a %s opened under %s\n got %s\nwant %s", class, was.name, got, world.want[i])
					}
				}
			}
		})
	}
}

// TestAnOutdatedRequestIsClosed pins what closes with an open request whose
// rule moved on to other approvers, on two replicas and both databases: the
// call that waits on it on the other replica answers expired at once, its
// one resolution record and its one notification say so, the old approver
// can decide it no more, and the new request asks the new approver, whose
// approval runs the call.
func TestAnOutdatedRequestIsClosed(t *testing.T) {
	ctx := context.Background()
	leads, security := policy.ApproveSpec{Roles: []string{"leads"}}, policy.ApproveSpec{Roles: []string{"sec-approvers"}}
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(driver+"/"+class, func(t *testing.T) {
				c := newCluster(t, driver, newFakeBus())
				lee, err := c.st.Users().Create(ctx, store.User{Username: "lee", Email: "lee@x.io"})
				if err != nil {
					t.Fatal(err)
				}
				c.a.resolver.(*fakeResolver).roles[lee.ID] = []store.Role{{ID: "role-leads", Name: "leads"}}
				old, err := c.a.Request(ctx, ruleShape{spec: leads}.ask(c.nova.ID, class, "sha256:k1"))
				if err != nil {
					t.Fatal(err)
				}
				events := make(chan notifierEvent, 64)
				c.b.register(&fakeNotifier{id: "b", ch: events})
				woke := make(chan Record, 1)
				go func() {
					r, err := c.a.Await(ctx, old.ID)
					if err != nil {
						t.Errorf("Await: %v", err)
					}
					woke <- r
				}()
				waitForWaiters(t, c.a, old.ID, 1)

				next, err := c.b.Request(ctx, ruleShape{spec: security}.ask(c.nova.ID, class, "sha256:k1"))
				if err != nil || next.ID == old.ID {
					t.Fatalf("the call under the new rule got %s, %v, want a request of its own", next.ID, err)
				}
				select {
				case r := <-woke:
					if r.ID != old.ID || !r.ClosedEarly() {
						t.Errorf("the waiting call got %+v, want %s closed before its time", r, old.ID)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("the call that waits on the closed request did not wake")
				}
				got := map[string]int{}
				for _, e := range waitEvents(t, events, 3, 5*time.Second) {
					got[e.method+" "+e.id]++
				}
				if got["resolved "+old.ID] != 1 || got["created "+next.ID] != 1 || got["reconcile "+old.ID] != 1 {
					t.Errorf("notifications = %v, want %s resolved and %s created", got, old.ID, next.ID)
				}
				if _, err := c.a.Decide(ctx, old.ID, "approved", lee.ID, "console", "", ""); !errors.Is(err, ErrExpired) {
					t.Errorf("the old approver's decision = %v, want ErrExpired", err)
				}
				if _, err := c.a.Decide(ctx, next.ID, "approved", c.kim.ID, "console", "", ""); err != nil {
					t.Fatalf("the new approver's decision: %v", err)
				}
				var used Record
				var ok bool
				if class == policy.ClassTicket {
					used, ok, err = c.b.ConsumeGrant(ctx, c.nova.ID, "guardrails", "r-1", "sha256:k1", "s-1", security, false)
				} else {
					used, ok, err = c.b.ConsumeHold(ctx, c.nova.ID, "s-1", "guardrails", "r-1", "sha256:k1", security, false)
				}
				if err != nil || !ok || used.ID != next.ID {
					t.Errorf("use = %s, %v, %v, want the new approval %s", used.ID, ok, err, next.ID)
				}
				want := map[string]int{
					old.ID + "/request/pending": 1, old.ID + "/resolution/" + closedEarly: 1,
					next.ID + "/request/pending": 1, next.ID + "/resolution/approved": 1, next.ID + "/consumed/approved": 1,
				}
				recs := phases(t, c.st)
				for k, n := range want {
					if recs[k] != n {
						t.Errorf("%d records %s, want %d", recs[k], k, n)
					}
				}
				if len(recs) != len(want) {
					t.Errorf("records = %v, want %v", recs, want)
				}
			})
		}
	}
}

// TestCallsThatRaceOnAnOutdatedRequest pins that calls which meet an
// outdated request at once, on two replicas and both databases, end with
// one open request that they all share: the old one is closed once, with
// one record, and the new one is asked once.
func TestCallsThatRaceOnAnOutdatedRequest(t *testing.T) {
	ctx := context.Background()
	was, now := ruleShape{spec: policy.ApproveSpec{Roles: []string{"leads"}}}, ruleShape{spec: policy.ApproveSpec{Roles: []string{"sec-approvers"}}}
	const rounds, callers = 8, 4
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(driver+"/"+class, func(t *testing.T) {
				c := newCluster(t, driver, newFakeBus())
				for round := range rounds {
					key := fmt.Sprintf("sha256:race-%d", round)
					c.a.rate, c.b.rate = ratelimit.New(), ratelimit.New()
					old, err := c.a.Request(ctx, was.ask(c.nova.ID, class, key))
					if err != nil {
						t.Fatal(err)
					}
					c.a.rate = ratelimit.New()
					var wg sync.WaitGroup
					start, ids := make(chan struct{}), make(chan string, 2*callers)
					for i := range 2 * callers {
						s, in := []*Service{c.a, c.b}[i%2], now.ask(c.nova.ID, class, key)
						if class == policy.ClassTicket {
							in.SessionID = fmt.Sprintf("s-%d", i)
						}
						wg.Go(func() {
							<-start
							rec, err := s.Request(ctx, in)
							if err != nil {
								t.Errorf("Request: %v", err)
							}
							ids <- rec.ID
						})
					}
					close(start)
					wg.Wait()
					close(ids)
					next := ""
					for id := range ids {
						if next == "" {
							next = id
						}
						if id == old.ID || id != next {
							t.Errorf("a call got the request %s, want all of them on one new request, not %s", id, old.ID)
						}
					}
					recs := phases(t, c.st)
					if recs[old.ID+"/resolution/"+closedEarly] != 1 || recs[next+"/request/pending"] != 1 {
						t.Errorf("records = %v, want the old request closed once and the new one asked once", recs)
					}
					open := 0
					rows, err := c.st.Approvals().List(ctx, string(StatePending))
					if err != nil {
						t.Fatal(err)
					}
					for _, row := range rows {
						if row.ArgvHash == key {
							open++
						}
					}
					if open != 1 {
						t.Errorf("%d requests are open for the call, want one", open)
					}
				}
			})
		}
	}
}

// hookedStore runs one hook before the first close of an open request or
// before the first insert, standing for another caller that comes first,
// and fails the close while closeErr is set and the insert while insertErr
// is.
type hookedStore struct {
	store.Store
	onClose, onInsert   func()
	closeErr, insertErr error
}

type hookedApprovals struct {
	store.ApprovalRepo
	h *hookedStore
}

func (h *hookedStore) Approvals() store.ApprovalRepo {
	return hookedApprovals{h.Store.Approvals(), h}
}

func (a hookedApprovals) ClosePending(ctx context.Context, id string, at time.Time) (bool, error) {
	if a.h.closeErr != nil {
		return false, a.h.closeErr
	}
	if f := a.h.onClose; f != nil {
		a.h.onClose = nil
		f()
	}
	return a.ApprovalRepo.ClosePending(ctx, id, at)
}

func (a hookedApprovals) Insert(ctx context.Context, row store.Approval, events ...store.OutboxEvent) (store.Approval, error) {
	if a.h.insertErr != nil {
		return store.Approval{}, a.h.insertErr
	}
	if f := a.h.onInsert; f != nil {
		a.h.onInsert = nil
		f()
	}
	return a.ApprovalRepo.Insert(ctx, row, events...)
}

// TestOutdatedRequestMeetsAnotherCaller pins the close of an open request
// when somebody else is first. A denial that lands in between is the answer
// of the call, because a denial blocks the call whoever the approvers are
// now, and so is an approval that the rule accepts, so nobody is asked
// twice. An approval of the old approvers alone, or one that is used
// already, stays as it is and the call asks again. A request that a replica
// with the old policy opens in between is closed too.
func TestOutdatedRequestMeetsAnotherCaller(t *testing.T) {
	ctx := context.Background()
	was, now := ruleShape{spec: policy.ApproveSpec{Roles: []string{"leads", "security"}}}, ruleShape{spec: policy.ApproveSpec{Roles: []string{"security"}}}
	for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
		for _, tc := range []struct {
			name, by, verdict string
			used, joins       bool
		}{
			{"denied by one the rule asks no more", "kim", "denied", false, true},
			{"denied by one the rule still asks", "sam", "denied", false, true},
			{"approved by one the rule asks no more", "kim", "approved", false, false},
			{"approved by one the rule still asks", "sam", "approved", false, true},
			{"approved by one the rule still asks, and used", "sam", "approved", true, false},
		} {
			verdict := tc.verdict
			t.Run(class+" "+tc.name, func(t *testing.T) {
				h := newHarness(t)
				ids := ruleWorld(t, h, "")
				old, err := h.svc.Request(ctx, was.ask(ids["nova"], class, "sha256:k1"))
				if err != nil {
					t.Fatal(err)
				}
				other := serviceOn(h.st, h.bus, h.resolver)
				h.svc.st = &hookedStore{Store: h.st, onClose: func() {
					if _, err := other.Decide(ctx, old.ID, verdict, ids[tc.by], "console", "", ""); err != nil {
						t.Errorf("Decide: %v", err)
					}
					if tc.used {
						if won, err := h.st.Approvals().MarkConsumed(ctx, old.ID, "s-1", time.Now(), time.Now()); err != nil || !won {
							t.Errorf("MarkConsumed = %v, %v", won, err)
						}
					}
				}}
				got, err := h.svc.Request(ctx, now.ask(ids["nova"], class, "sha256:k1"))
				if err != nil {
					t.Fatal(err)
				}
				if joined := got.ID == old.ID; joined != tc.joins || (joined && string(got.State) != verdict) {
					t.Errorf("the call got %s %s, want the first request %s = %v", got.ID, got.State, old.ID, tc.joins)
				}
				recs := phases(t, h.st)
				if recs[old.ID+"/resolution/"+verdict] != 1 || recs[old.ID+"/resolution/"+closedEarly] != 0 || recs[old.ID+"/consumed/approved"] != 0 {
					t.Errorf("records = %v, want the one resolution of the person", recs)
				}
			})
		}
		t.Run(class+" opened under the old rule at the insert", func(t *testing.T) {
			h := newHarness(t)
			nova := ruleWorld(t, h, "")["nova"]
			other := serviceOn(h.st, h.bus, h.resolver)
			var old Record
			h.svc.st = &hookedStore{Store: h.st, onInsert: func() {
				var err error
				if old, err = other.Request(ctx, was.ask(nova, class, "sha256:k1")); err != nil {
					t.Errorf("Request: %v", err)
				}
			}}
			got, err := h.svc.Request(ctx, now.ask(nova, class, "sha256:k1"))
			if err != nil || got.ID == old.ID || got.ApproverRoles[0] != "security" {
				t.Fatalf("the call got %s for %v, %v, want a request of its own", got.ID, got.ApproverRoles, err)
			}
			if after, err := h.svc.Get(ctx, old.ID); err != nil || after.State != StateExpired {
				t.Errorf("the request of the old rule is %s, %v, want expired", after.State, err)
			}
		})
	}
}

// TestOutdatedRequestStaysWhenNothingReplacesIt pins that an open request is
// closed only when the call can open another: a rule nobody can decide, a
// spent request rate and a store that fails leave it open, and write no
// record. Routable answers the same without a request.
func TestOutdatedRequestStaysWhenNothingReplacesIt(t *testing.T) {
	ctx := context.Background()
	leads := ruleShape{spec: policy.ApproveSpec{Roles: []string{"leads"}}}
	security := ruleShape{spec: policy.ApproveSpec{Roles: []string{"security"}}}
	bare, confirm := ruleShape{}, ruleShape{confirm: true}
	for _, tc := range []struct {
		name     string
		was, now ruleShape
		breaks   func(h *harness, ids map[string]string)
		is       error // nil for an *UnroutableError
		routable bool
	}{
		{"nobody can decide under the new rule", leads, bare, func(*harness, map[string]string) {}, nil, false},
		{"the request rate is spent", leads, security, func(h *harness, ids map[string]string) {
			for h.svc.allowRequest(RequestInput{SessionID: "s-1", UserID: ids["nova"]}) {
				continue
			}
		}, ErrTooManyRequests, false},
		{"the close fails", leads, security, func(h *harness, _ map[string]string) {
			h.svc.st = &hookedStore{Store: h.st, closeErr: pgDown}
		}, pgDown, true},
		{"the requester cannot be read", confirm, bare, func(h *harness, ids map[string]string) {
			h.svc.st = userFaults{h.st, ids["nova"], ""}
		}, ErrDeciderUnreadable, false},
	} {
		for _, class := range []string{policy.ClassHold, policy.ClassTicket} {
			t.Run(tc.name+"/"+class, func(t *testing.T) {
				h := newHarness(t)
				ids := ruleWorld(t, h, "ghost")
				old, err := h.svc.Request(ctx, tc.was.ask(ids["nova"], class, "sha256:k1"))
				if err != nil {
					t.Fatal(err)
				}
				tc.breaks(h, ids)
				in := tc.now.ask(ids["nova"], class, "sha256:k1")
				check := func(what string, err error) {
					var un *UnroutableError
					if tc.is == nil && !errors.As(err, &un) || tc.is != nil && !errors.Is(err, tc.is) {
						t.Errorf("%s = %v, want %v", what, err, tc.is)
					}
				}
				if err := h.svc.Routable(ctx, in); tc.routable {
					if err != nil {
						t.Errorf("Routable = %v, want nil", err)
					}
				} else {
					check("Routable", err)
				}
				_, err = h.svc.Request(ctx, in)
				check("Request", err)
				h.svc.st = h.st
				if rows := h.listAll(t); len(rows) != 1 || rows[0].ID != old.ID || rows[0].State != StatePending {
					t.Errorf("requests = %+v, want the first one still open", rows)
				}
				if recs := phases(t, h.st); len(recs) != 1 {
					t.Errorf("records = %v, want the first request's alone", recs)
				}
			})
		}
	}
}
