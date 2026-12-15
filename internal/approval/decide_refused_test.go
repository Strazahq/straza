package approval

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// decideRefusedRecords answers the data of every straza.audit.approval
// record with the phase decide-refused in the outbox, oldest first.
func decideRefusedRecords(t *testing.T, st store.Store) []map[string]any {
	t.Helper()
	evs, err := st.Outbox().ListUnpublished(context.Background(), 1000)
	if err != nil {
		t.Fatalf("Outbox: %v", err)
	}
	var out []map[string]any
	for _, e := range evs {
		if e.Subject != auditSubject {
			continue
		}
		var ce struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(e.CE), &ce); err != nil {
			t.Fatalf("approval CE does not parse: %v", err)
		}
		if ce.Type == auditSubject && ce.Data["phase"] == "decide-refused" {
			out = append(out, ce.Data)
		}
	}
	return out
}

// refusalRig is a service with the Slack lane wired and an enrolled phone
// for each user it seeds, so that one user can try a decision on the
// console, on a phone and in Slack.
type refusalRig struct {
	h       *harness
	slack   *slackFake
	keys    map[string]*ecdsa.PrivateKey
	devices map[string]string
	opened  int
}

func newRefusalRig(t *testing.T) *refusalRig {
	t.Helper()
	h := newHarness(t)
	fake := newSlackFake(t, "", true)
	attachSlack(t, h, fake.srv.URL, "", true)
	return &refusalRig{h: h, slack: fake, keys: map[string]*ecdsa.PrivateKey{}, devices: map[string]string{}}
}

// enrolled gives u an enrolled phone and answers u.
func (rg *refusalRig) enrolled(t *testing.T, u store.User) store.User {
	t.Helper()
	priv, spki := genP256(t)
	rg.devices[u.ID] = rg.h.enroll(t, u.ID, spki)
	rg.keys[u.ID] = priv
	return u
}

// person seeds a person who holds roles and has an enrolled phone.
func (rg *refusalRig) person(t *testing.T, name string, roles ...string) store.User {
	t.Helper()
	return rg.enrolled(t, rg.h.seedUser(t, name, roles...))
}

// slackAnswer is the text of a Slack tap's answer, which try answers as its
// error when the tap recorded nothing.
type slackAnswer string

func (a slackAnswer) Error() string { return string(a) }

// try makes u's verdict, approved or denied, on the request id on lane and
// answers what refused it, nil when the decision was recorded. The console
// and the phone answer the service's error, and Slack the words of its tap.
func (rg *refusalRig) try(t *testing.T, lane string, u store.User, id, verdict string) error {
	t.Helper()
	ctx := context.Background()
	wire := map[string]string{"approved": "approve", "denied": "deny"}[verdict]
	switch lane {
	case "console":
		_, err := rg.h.svc.Decide(ctx, id, verdict, u.ID, "console", "", "")
		return err
	case "phone":
		ch, err := rg.h.svc.mintChallenge(ctx, rg.devices[u.ID], id)
		if err != nil {
			t.Fatalf("mintChallenge: %v", err)
		}
		ts := time.Now().Unix()
		_, err = rg.h.svc.DecideSigned(ctx, SignedDecision{
			RequestID: id, Verdict: wire, Challenge: ch, SignatureB64: signDecision(t, rg.keys[u.ID], id, wire, ch, ts),
			TS: ts, DeviceID: rg.devices[u.ID], DeciderUserID: u.ID,
		})
		return err
	case "slack":
		rg.slack.email = u.Email
		exp := time.Now().Add(time.Minute)
		if rec, err := rg.h.svc.Get(ctx, id); err == nil {
			exp = rec.ExpiresAt
		}
		w := slackCallback(t, rg.h, id, wire, verdict, exp, "U-"+u.Username)
		var out struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("Slack answer %q does not parse: %v", w.Body.String(), err)
		}
		if strings.HasPrefix(out.Text, "Recorded: ") {
			return nil
		}
		return slackAnswer(out.Text)
	}
	t.Fatalf("no lane %q", lane)
	return nil
}

// refusedWith reports whether err, an answer of try, is the refusal want:
// the error itself on the console and the phone, and on Slack the words
// decideErrorText gives it.
func refusedWith(err, want error) bool {
	var words slackAnswer
	if errors.As(err, &words) {
		return strings.HasPrefix(string(words), "Could not record decision: "+decideErrorText(want)+".")
	}
	return errors.Is(err, want)
}

// The specs of the records the refusal tests open: a four-eyes rule, a rule
// that lets the requester approve, and a confirm record that only its
// requester decides.
var (
	fourEyesSpec = policy.ApproveSpec{Roles: []string{"sec-approvers"}, TimeoutSeconds: 90, RetryTTLSeconds: 60}
	selfOKSpec   = policy.ApproveSpec{Roles: []string{"sec-approvers"}, SelfApproval: true, TimeoutSeconds: 90, RetryTTLSeconds: 60}
)

// open opens a pending record that requester raised under spec, as a
// confirm record when confirm is set, with a session and a call of its own.
func (rg *refusalRig) open(t *testing.T, requester store.User, spec policy.ApproveSpec, confirm bool) Record {
	t.Helper()
	rg.opened++
	in := req(fmt.Sprintf("s-%d", rg.opened), requester.ID, requester.Username, spec)
	in.ArgvHash = fmt.Sprintf("sha256:k%d", rg.opened)
	in.Confirm = confirm
	rec, err := rg.h.svc.Request(context.Background(), in)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	return rec
}

// TestDecideRefusedRecord pins the straza.audit.approval decide-refused
// record of spec/events revision 86: each refusal of a person's decision by
// the rule of the decision, on each lane where it can happen, writes exactly
// one record that names the request, the person who tried, the verdict they
// tried, the lane and the reason, and no decider. The request stays pending,
// and the person who may decide it still can.
func TestDecideRefusedRecord(t *testing.T) {
	cases := []struct {
		name     string
		spec     policy.ApproveSpec
		confirm  bool
		decider  string // nova is the requester, kim an approver, olaf neither
		lane     string
		verdict  string
		want     error
		reason   string
		rightful string // who then decides the request
		rightOn  string // and on which lane
	}{
		{"own request on the console", fourEyesSpec, false, "nova", "console", "approved", ErrSelfApproval, "own request", "kim", "console"},
		{"own request on a phone", fourEyesSpec, false, "nova", "phone", "denied", ErrSelfApproval, "own request", "kim", "phone"},
		{"own request in Slack", fourEyesSpec, false, "nova", "slack", "approved", ErrSelfApproval, "own request", "kim", "slack"},
		{"not an approver on the console", fourEyesSpec, false, "olaf", "console", "denied", ErrNotApprover, "not an approver for this rule", "kim", "console"},
		{"not an approver on a phone", fourEyesSpec, false, "olaf", "phone", "approved", ErrNotApprover, "not an approver for this rule", "kim", "phone"},
		{"not an approver in Slack", fourEyesSpec, false, "olaf", "slack", "denied", ErrNotApprover, "not an approver for this rule", "kim", "console"},
		{"not the requester on the console", fourEyesSpec, true, "kim", "console", "approved", ErrNotRequester, "not the requester", "nova", "phone"},
		{"not the requester on a phone", fourEyesSpec, true, "kim", "phone", "denied", ErrNotRequester, "not the requester", "nova", "phone"},
		{"not the requester in Slack", fourEyesSpec, true, "kim", "slack", "approved", ErrNotRequester, "not the requester", "nova", "phone"},
		{"own decision without a signature on the console", selfOKSpec, false, "nova", "console", "approved", ErrUnsignedOwnDecision, "own decision without a signature", "nova", "phone"},
		{"own decision without a signature in Slack", selfOKSpec, false, "nova", "slack", "denied", ErrUnsignedOwnDecision, "own decision without a signature", "kim", "slack"},
		{"own confirm record without a signature on the console", fourEyesSpec, true, "nova", "console", "denied", ErrUnsignedOwnDecision, "own decision without a signature", "nova", "phone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rg := newRefusalRig(t)
			users := map[string]store.User{
				"nova": rg.person(t, "nova", "sec-approvers"),
				"kim":  rg.person(t, "kim", "sec-approvers"),
				"olaf": rg.person(t, "olaf"),
			}
			rec := rg.open(t, users["nova"], tc.spec, tc.confirm)
			decider := users[tc.decider]

			if err := rg.try(t, tc.lane, decider, rec.ID, tc.verdict); !refusedWith(err, tc.want) {
				t.Fatalf("%s's %s on the %s lane = %v, want %v", tc.decider, tc.verdict, tc.lane, err, tc.want)
			}
			got := decideRefusedRecords(t, rg.h.st)
			if len(got) != 1 {
				t.Fatalf("%d decide-refused records, want exactly 1: %v", len(got), got)
			}
			want := map[string]any{
				"phase": "decide-refused", "approvalId": rec.ID, "session": rec.SessionID, "user": users["nova"].ID,
				"rule": "r-1", "set": "guardrails", "lane": "hook", "summary": auditSummary(rec.Summary),
				"state": "pending", "channel": tc.lane, "triedBy": decider.ID, "verdict": tc.verdict, "reason": tc.reason,
			}
			if len(got[0]) != len(want) {
				t.Errorf("record %v, want exactly %v", got[0], want)
			}
			for k, v := range want {
				if got[0][k] != v {
					t.Errorf("record %s = %v, want %v", k, got[0][k], v)
				}
			}
			for _, k := range []string{"decidedBy", "decidedReason", "decidedDeviceId"} {
				if _, ok := got[0][k]; ok {
					t.Errorf("record carries %s, want none: %v", k, got[0])
				}
			}
			if cur, _ := rg.h.svc.Get(context.Background(), rec.ID); cur.State != StatePending {
				t.Fatalf("the refusal left the request %s, want pending", cur.State)
			}

			if err := rg.try(t, tc.rightOn, users[tc.rightful], rec.ID, "approved"); err != nil {
				t.Fatalf("%s's approval on the %s lane after the refusal = %v, want it recorded", tc.rightful, tc.rightOn, err)
			}
			if cur, _ := rg.h.svc.Get(context.Background(), rec.ID); cur.State != StateApproved || cur.DecidedBy != users[tc.rightful].ID {
				t.Errorf("the request reads %s by %s, want approved by %s", cur.State, cur.DecidedBy, tc.rightful)
			}
			if n := len(decideRefusedRecords(t, rg.h.st)); n != 1 {
				t.Errorf("the rightful decision left %d decide-refused records, want 1", n)
			}
		})
	}
}

// TestDecideRefusedOncePerPersonRequestReason pins how often a repeated
// refusal writes the record: each replica remembers, for each person, the
// request and the reason of the last record it wrote, so a person who tries
// again on one lane or on several writes one, and another request, another
// reason or another person writes again.
func TestDecideRefusedOncePerPersonRequestReason(t *testing.T) {
	type step struct {
		lane, who string
		request   int // 0 is a four-eyes request, 1 a second one, 2 one whose rule lets its requester approve
		verdict   string
		times     int
		records   int // decide-refused records after the step
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"one hundred equal refusals", []step{
			{"console", "nova", 0, "approved", 100, 1},
		}},
		{"the same refusal on other lanes and with the other verdict", []step{
			{"console", "nova", 0, "approved", 1, 1},
			{"slack", "nova", 0, "denied", 1, 1},
			{"phone", "nova", 0, "approved", 3, 1},
		}},
		{"a second request, then the first again", []step{
			{"console", "olaf", 0, "approved", 2, 1},
			{"console", "olaf", 1, "approved", 2, 2},
			{"slack", "olaf", 0, "denied", 2, 3},
		}},
		{"a second reason on the first request, then the first reason again", []step{
			{"console", "rosa", 2, "approved", 2, 1},
			{"phone", "rosa", 2, "approved", 2, 2},
			{"slack", "rosa", 2, "denied", 1, 3},
		}},
		{"another person on the same request", []step{
			{"console", "nova", 0, "approved", 1, 1},
			{"console", "olaf", 0, "approved", 1, 2},
			{"phone", "nova", 0, "denied", 1, 2},
			{"phone", "olaf", 0, "denied", 1, 2},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rg := newRefusalRig(t)
			nova := rg.person(t, "nova", "sec-approvers")
			// rosa raises a request whose rule lets her approve it without
			// holding its role, so the console refuses her unsigned decision
			// and her phone refuses her as no approver.
			rosa := rg.person(t, "rosa")
			users := map[string]store.User{"nova": nova, "rosa": rosa, "olaf": rg.person(t, "olaf")}
			requests := []Record{
				rg.open(t, nova, fourEyesSpec, false),
				rg.open(t, nova, policy.ApproveSpec{Roles: []string{"sec-approvers"}, TimeoutSeconds: 90, RetryTTLSeconds: 60}, false),
				rg.open(t, rosa, selfOKSpec, false),
			}
			for i, s := range tc.steps {
				for range s.times {
					if err := rg.try(t, s.lane, users[s.who], requests[s.request].ID, s.verdict); err == nil {
						t.Fatalf("step %d: %s's decision was recorded, want it refused", i, s.who)
					}
				}
				if got := decideRefusedRecords(t, rg.h.st); len(got) != s.records {
					t.Fatalf("step %d: %d decide-refused records, want %d: %v", i, len(got), s.records, got)
				}
			}
			for _, rec := range requests {
				if cur, _ := rg.h.svc.Get(context.Background(), rec.ID); cur.State != StatePending {
					t.Errorf("request %s reads %s, want pending", rec.ID, cur.State)
				}
			}
		})
	}
}

// TestDecideRefusedReasonFollowsTheLane pins that one person can be refused
// on one request for two reasons, by the lane they try, and that each record
// names its own: the requester of a request whose rule lets her approve it,
// who holds none of its roles, is refused an unsigned decision on the
// console and in Slack, and as no approver on her phone.
func TestDecideRefusedReasonFollowsTheLane(t *testing.T) {
	rg := newRefusalRig(t)
	rosa := rg.person(t, "rosa")
	rec := rg.open(t, rosa, selfOKSpec, false)
	for _, s := range []struct {
		lane   string
		want   error
		reason string
	}{
		{"console", ErrUnsignedOwnDecision, "own decision without a signature"},
		{"phone", ErrNotApprover, "not an approver for this rule"},
		{"slack", ErrUnsignedOwnDecision, "own decision without a signature"},
	} {
		before := len(decideRefusedRecords(t, rg.h.st))
		if err := rg.try(t, s.lane, rosa, rec.ID, "approved"); !refusedWith(err, s.want) {
			t.Fatalf("rosa on the %s lane = %v, want %v", s.lane, err, s.want)
		}
		got := decideRefusedRecords(t, rg.h.st)
		if len(got) != before+1 {
			t.Fatalf("the %s lane wrote %d decide-refused records, want 1", s.lane, len(got)-before)
		}
		if last := got[len(got)-1]; last["reason"] != s.reason || last["channel"] != s.lane {
			t.Errorf("the %s lane's record = %v, want the reason %q", s.lane, last, s.reason)
		}
	}
}

// TestDecideRefusedNoRecord pins what writes no decide-refused record: a
// request that is missing, decided or expired, whatever its answer, a
// malformed decision, and a decider who is not a person. Each of these is
// still refused.
func TestDecideRefusedNoRecord(t *testing.T) {
	cases := []struct {
		name string
		fire func(t *testing.T, rg *refusalRig, u map[string]store.User) error
		want error
	}{
		{"a missing request on the console", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			return rg.try(t, "console", u["olaf"], "no-such-request", "approved")
		}, ErrNotFound},
		{"a missing request in Slack", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			return rg.try(t, "slack", u["olaf"], "no-such-request", "approved")
		}, ErrNotFound},
		{"a decided request that its requester tries", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			if err := rg.try(t, "console", u["kim"], rec.ID, "approved"); err != nil {
				t.Fatal(err)
			}
			return rg.try(t, "console", u["nova"], rec.ID, "approved")
		}, ErrSelfApproval},
		{"a decided request that a person who is no approver tries", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			if err := rg.try(t, "console", u["kim"], rec.ID, "denied"); err != nil {
				t.Fatal(err)
			}
			return rg.try(t, "phone", u["olaf"], rec.ID, "approved")
		}, ErrNotApprover},
		{"a request past its expiry", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			// The clock is replaced before the record opens and moved through
			// an atomic afterwards, because the Slack announce of the new
			// record reads the clock on a goroutine of its own.
			var skew atomic.Int64
			rg.h.svc.now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			skew.Store(int64(time.Until(rec.ExpiresAt) + time.Second))
			_, err := rg.h.svc.Decide(context.Background(), rec.ID, "approved", u["nova"].ID, "console", "", "")
			return err
		}, ErrExpired},
		{"an expired request that a person who is no approver tries", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			if won, err := rg.h.st.Approvals().ClaimExpired(context.Background(), rec.ID, rec.ExpiresAt.Add(time.Second)); err != nil || !won {
				t.Fatalf("ClaimExpired = %v, %v", won, err)
			}
			return rg.try(t, "slack", u["olaf"], rec.ID, "approved")
		}, ErrNotApprover},
		{"an expired request that its requester tries", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			if won, err := rg.h.st.Approvals().ClaimExpired(context.Background(), rec.ID, rec.ExpiresAt.Add(time.Second)); err != nil || !won {
				t.Fatalf("ClaimExpired = %v, %v", won, err)
			}
			return rg.try(t, "console", u["nova"], rec.ID, "denied")
		}, ErrSelfApproval},
		{"a reason the producer refuses", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			_, err := rg.h.svc.Decide(context.Background(), rec.ID, "approved", u["nova"].ID, "console", "bad\x00words", "")
			return err
		}, ErrBadReason},
		{"a verdict the producer refuses", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			_, err := rg.h.svc.Decide(context.Background(), rec.ID, "maybe", u["olaf"].ID, "console", "", "")
			return err
		}, ErrBadVerdict},
		{"a signed decision whose signature does not verify", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			ctx := context.Background()
			ch, err := rg.h.svc.mintChallenge(ctx, rg.devices[u["olaf"].ID], rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			wrong, _ := genP256(t)
			ts := time.Now().Unix()
			_, err = rg.h.svc.DecideSigned(ctx, SignedDecision{
				RequestID: rec.ID, Verdict: "approve", Challenge: ch, SignatureB64: signDecision(t, wrong, rec.ID, "approve", ch, ts),
				TS: ts, DeviceID: rg.devices[u["olaf"].ID], DeciderUserID: u["olaf"].ID,
			})
			return err
		}, ErrBadSignature},
		{"an agent who holds the approver role", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			return rg.try(t, "phone", u["robot"], rec.ID, "approved")
		}, ErrNHIDecider},
		{"an agent on its own request", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["robot"], fourEyesSpec, false)
			return rg.try(t, "phone", u["robot"], rec.ID, "approved")
		}, ErrSelfApproval},
		{"an agent on a person's confirm record", func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, true)
			return rg.try(t, "phone", u["robot"], rec.ID, "denied")
		}, ErrNotRequester},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rg := newRefusalRig(t)
			users := map[string]store.User{
				"nova":  rg.person(t, "nova", "sec-approvers"),
				"kim":   rg.person(t, "kim", "sec-approvers"),
				"olaf":  rg.person(t, "olaf"),
				"robot": rg.enrolled(t, rg.h.seedNHI(t, "robot", "sec-approvers")),
			}
			if err := tc.fire(t, rg, users); !refusedWith(err, tc.want) {
				t.Fatalf("answer = %v, want %v", err, tc.want)
			}
			if got := decideRefusedRecords(t, rg.h.st); len(got) != 0 {
				t.Errorf("%d decide-refused records, want none: %v", len(got), got)
			}
		})
	}
}

// TestDecideRefusedLostWriteWritesAgain pins that a decide-refused record
// lost after its retry leaves no mark, so the person's next equal refusal
// writes it, and that the loss is logged once and counted once.
func TestDecideRefusedLostWriteWritesAgain(t *testing.T) {
	var logs bytes.Buffer
	outbox := &flakyOutbox{failures: 2}
	lost := 0
	svc := &Service{st: flakyOutboxStore{outbox: outbox}, log: slog.New(slog.NewTextHandler(&logs, nil)),
		now: time.Now, OnRecordLost: func() { lost++ }}
	rec := Record{ID: "a-1", UserID: "u-req", State: StatePending}
	for range 3 {
		svc.auditDecideRefused(context.Background(), rec, "approved", "u-1", "console", ErrNotApprover)
	}
	if outbox.attempts != 3 || len(outbox.rows) != 1 || lost != 1 {
		t.Errorf("%d attempts, %d rows and %d lost, want 3, 1 and 1", outbox.attempts, len(outbox.rows), lost)
	}
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 {
		t.Errorf("%d Error lines, want 1:\n%s", n, logs.String())
	}
}

// personReadStore answers every user read with err when err is set, and
// with the read's context error once that context has ended.
type personReadStore struct {
	store.Store
	err error
}

type personReadUsers struct {
	store.UserRepo
	err error
}

func (s personReadStore) Users() store.UserRepo { return personReadUsers{s.Store.Users(), s.err} }

func (u personReadUsers) GetByID(ctx context.Context, id string) (store.User, error) {
	if u.err != nil {
		return store.User{}, u.err
	}
	if err := ctx.Err(); err != nil {
		return store.User{}, err
	}
	return u.UserRepo.GetByID(ctx, id)
}

// TestDecideRefusedPersonRead pins the read that asks whether the decider of
// an own request or of another's confirm record is a person: it runs on a
// context the caller cannot cancel, so a request that has ended still
// writes the record, and a read that fails writes no record and logs one
// Error line that says so. A decider who is no person writes nothing and
// logs nothing.
func TestDecideRefusedPersonRead(t *testing.T) {
	const sentence = "approval: a refused decision left no record, because the user who tried it could not be read"
	cases := []struct {
		name    string
		readErr error
		fire    func(t *testing.T, rg *refusalRig, u map[string]store.User) error
		want    error
		records int
		logged  bool
	}{
		{"a request context that has ended", nil, func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			rg.h.svc.auditDecideRefused(ctx, rec, "approved", u["nova"].ID, "console", ErrSelfApproval)
			return ErrSelfApproval
		}, ErrSelfApproval, 1, false},
		{"a users read that fails on an own request", pgDown, func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, false)
			_, err := rg.h.svc.Decide(context.Background(), rec.ID, "approved", u["nova"].ID, "console", "", "")
			return err
		}, ErrSelfApproval, 0, true},
		{"a users read that fails on another's confirm record", pgDown, func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["nova"], fourEyesSpec, true)
			_, err := rg.h.svc.Decide(context.Background(), rec.ID, "denied", u["kim"].ID, "console", "", "")
			return err
		}, ErrNotRequester, 0, true},
		{"a decider who is no person", nil, func(t *testing.T, rg *refusalRig, u map[string]store.User) error {
			rec := rg.open(t, u["robot"], fourEyesSpec, false)
			_, err := rg.h.svc.Decide(context.Background(), rec.ID, "approved", u["robot"].ID, "phone", "", "dev-1")
			return err
		}, ErrSelfApproval, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rg := newRefusalRig(t)
			users := map[string]store.User{
				"nova":  rg.h.seedUser(t, "nova", "sec-approvers"),
				"kim":   rg.h.seedUser(t, "kim", "sec-approvers"),
				"robot": rg.h.seedNHI(t, "robot", "sec-approvers"),
			}
			var logs bytes.Buffer
			rg.h.svc.log = slog.New(slog.NewTextHandler(&logs, nil))
			rg.h.svc.st = personReadStore{Store: rg.h.st, err: tc.readErr}
			if err := tc.fire(t, rg, users); !errors.Is(err, tc.want) {
				t.Fatalf("answer = %v, want %v", err, tc.want)
			}
			if got := decideRefusedRecords(t, rg.h.st); len(got) != tc.records {
				t.Errorf("%d decide-refused records, want %d: %v", len(got), tc.records, got)
			}
			errorLines := strings.Count(logs.String(), "level=ERROR")
			if !tc.logged {
				if errorLines != 0 {
					t.Errorf("%d Error lines, want none:\n%s", errorLines, logs.String())
				}
				return
			}
			if errorLines != 1 || strings.Count(logs.String(), sentence) != 1 {
				t.Errorf("want exactly one Error line that reads %q:\n%s", sentence, logs.String())
			}
			for _, key := range []string{" approval=", " user=", " reason=", " err="} {
				if !strings.Contains(logs.String(), key) {
					t.Errorf("the Error line has no key %q:\n%s", key, logs.String())
				}
			}
		})
	}
}
