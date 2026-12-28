package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// insertStateDevice stores a device of user in state, enrolled at at, and
// answers its id.
func insertStateDevice(t *testing.T, s Store, user, name, state string, at time.Time) string {
	t.Helper()
	d, err := s.Approvers().InsertDevice(context.Background(), ApproverDevice{
		UserID: user, Name: name, Platform: "android", State: state, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("InsertDevice(%s): %v", name, err)
	}
	return d.ID
}

// deviceNames answers the names of the devices left for user, in enrollment
// order.
func deviceNames(t *testing.T, s Store, user string) []string {
	t.Helper()
	devs, err := s.Approvers().ListDevices(context.Background(), user)
	if err != nil {
		t.Fatalf("ListDevices(%s): %v", user, err)
	}
	names := []string{}
	for _, d := range devs {
		names = append(names, d.Name)
	}
	return names
}

// TestApproverDeviceState pins the state column on both drivers: what an
// insert stores, what each read answers, and that a change of state lands
// only from the state it names.
func TestApproverDeviceState(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
		plain := insertStateDevice(t, s, "u-kim", "no state given", "", at)
		allowed := insertStateDevice(t, s, "u-kim", "allowed", ApproverAllowed, at.Add(time.Second))
		waits := insertStateDevice(t, s, "u-kim", "waits", ApproverPending, at.Add(2*time.Second))
		ended := insertStateDevice(t, s, "u-kim", "ended", ApproverEnded, at.Add(3*time.Second))
		insertStateDevice(t, s, "u-lee", "waits for lee", ApproverPending, at)

		for id, want := range map[string]string{plain: "allowed", allowed: "allowed", waits: "pending", ended: "ended"} {
			if d, err := s.Approvers().GetDevice(ctx, id); err != nil || d.State != want {
				t.Errorf("GetDevice(%s) state = %q, %v; want %q", d.Name, d.State, err, want)
			}
		}
		listed, err := s.Approvers().ListDevices(ctx, "u-kim")
		if err != nil || len(listed) != 4 || listed[2].State != "pending" || listed[3].State != "ended" {
			t.Errorf("ListDevices = %+v, %v; want every state, the ended row included", listed, err)
		}
		waiting, err := s.Approvers().ListWaitingDevices(ctx, "u-kim")
		if err != nil || len(waiting) != 2 || waiting[0].ID != ended || waiting[1].ID != waits {
			t.Errorf("ListWaitingDevices = %+v, %v; want the ended and the pending row of u-kim, newest first", waiting, err)
		}
		if n, err := s.Approvers().CountDevices(ctx); err != nil || n != 2 {
			t.Errorf("CountDevices = %d, %v; want the 2 allowed devices", n, err)
		}
		if _, err := s.Approvers().InsertDevice(ctx, ApproverDevice{UserID: "u-kim", Name: "bad", State: "asleep"}); err == nil {
			t.Error("a device with the state asleep was stored, want the check to refuse it")
		}

		for _, id := range []string{allowed, waits, ended} {
			if err := s.Approvers().UpsertPush(ctx, ApproverPush{DeviceID: id, Kind: "fcm", TokenOrEndpoint: "route-of-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		targets, err := s.Approvers().ListPushTargets(ctx)
		if err != nil || len(targets) != 1 || targets[0].DeviceID != allowed {
			t.Errorf("ListPushTargets = %+v, %v; want the allowed device's route alone", targets, err)
		}

		for _, step := range []struct {
			name, id, from, to string
			won                bool
			reads              string
		}{
			{"an allowed device cannot be allowed again", allowed, "pending", "allowed", false, "allowed"},
			{"an allowed device cannot be ended", allowed, "pending", "ended", false, "allowed"},
			{"an ended device cannot be allowed", ended, "pending", "allowed", false, "ended"},
			{"a waiting device is allowed", waits, "pending", "allowed", true, "allowed"},
			{"the second answer loses", waits, "pending", "ended", false, "allowed"},
			{"a device that is gone changes nothing", "apd_gone", "pending", "allowed", false, ""},
		} {
			won, err := s.Approvers().SetDeviceState(ctx, step.id, step.from, step.to)
			if err != nil || won != step.won {
				t.Errorf("%s: SetDeviceState = %v, %v; want %v", step.name, won, err, step.won)
			}
			d, err := s.Approvers().GetDevice(ctx, step.id)
			if step.reads == "" {
				if !errors.Is(err, ErrNotFound) {
					t.Errorf("%s: GetDevice = %v, want ErrNotFound", step.name, err)
				}
				continue
			}
			if err != nil || d.State != step.reads {
				t.Errorf("%s: the device reads %q, %v; want %q", step.name, d.State, err, step.reads)
			}
		}
		other := insertStateDevice(t, s, "u-kim", "denied", ApproverPending, at.Add(4*time.Second))
		if won, err := s.Approvers().SetDeviceState(ctx, other, ApproverPending, ApproverEnded); err != nil || !won {
			t.Errorf("a waiting device is ended: SetDeviceState = %v, %v; want true", won, err)
		}
	})
}

// TestDeviceChangeWritesItsEvents pins that a new device and a change of a
// device's state or app stand with their events or not at all: a change that counts writes each
// once, one that does not count writes none, and one whose events the outbox
// refuses changes nothing.
func TestDeviceChangeWritesItsEvents(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		devs := s.Approvers()
		waits := insertStateDevice(t, s, "u-kim", "waits", ApproverPending, now())
		phone, err := devs.InsertDevice(ctx, ApproverDevice{UserID: "u-kim", Name: "phone", Platform: "ios", AppVersion: "0.1.31", AppBuild: 39})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Outbox().Insert(ctx, OutboxEvent{ID: "taken", Subject: "x.taken", CE: "{}"}); err != nil {
			t.Fatal(err)
		}
		two := func(name string) []OutboxEvent {
			return []OutboxEvent{{Subject: "x." + name, CE: "{}"}, {Subject: "y." + name, CE: "{}"}}
		}
		refused := append(two("refused"), OutboxEvent{ID: "taken", Subject: "z.refused", CE: "{}"})
		state := func(from, to string) func([]OutboxEvent) (bool, error) {
			return func(evs []OutboxEvent) (bool, error) { return devs.SetDeviceState(ctx, waits, from, to, evs...) }
		}
		app := func(from, build int) func([]OutboxEvent) (bool, error) {
			return func(evs []OutboxEvent) (bool, error) {
				return devs.SetDeviceApp(ctx, phone.ID, from, "0.1.0", build, evs...)
			}
		}
		for _, tc := range []struct {
			name   string
			events []OutboxEvent
			change func([]OutboxEvent) (bool, error)
			won    bool
			err    error
			reads  string // the state of the one and the build of the other
		}{
			{"a state whose events are refused", refused, state(ApproverPending, ApproverAllowed), false, ErrConflict, "pending 39"},
			{"a state that counts", two("state"), state(ApproverPending, ApproverAllowed), true, nil, "allowed 39"},
			{"a state that crossed another", two("late state"), state(ApproverPending, ApproverEnded), false, nil, "allowed 39"},
			{"a build whose events are refused", refused, app(39, 38), false, ErrConflict, "allowed 39"},
			{"a build that counts", two("build"), app(39, 38), true, nil, "allowed 38"},
			{"a build that crossed another", two("late build"), app(39, 37), false, nil, "allowed 38"},
		} {
			before := outboxSubjects(t, s)
			won, err := tc.change(tc.events)
			if won != tc.won || !errors.Is(err, tc.err) {
				t.Errorf("%s = %v, %v; want %v, %v", tc.name, won, err, tc.won, tc.err)
			}
			want := before
			if tc.won {
				want = append(slices.Clone(before), tc.events[0].Subject, tc.events[1].Subject)
			}
			if got := outboxSubjects(t, s); !slices.Equal(got, want) {
				t.Errorf("%s: the outbox holds %v, want %v", tc.name, got, want)
			}
			a, errA := devs.GetDevice(ctx, waits)
			b, errB := devs.GetDevice(ctx, phone.ID)
			if got := fmt.Sprintf("%s %d", a.State, b.AppBuild); got != tc.reads || errA != nil || errB != nil {
				t.Errorf("%s: the rows read %q, %v, %v; want %q", tc.name, got, errA, errB, tc.reads)
			}
		}

		for _, tc := range []struct {
			id     string
			events []OutboxEvent
			err    error
		}{{"apd_refused", refused, ErrConflict}, {"apd_new", two("new"), nil}} {
			want := outboxSubjects(t, s)
			if tc.err == nil {
				want = append(want, "x.new", "y.new")
			}
			_, err := devs.InsertDevice(ctx, ApproverDevice{ID: tc.id, UserID: "u-kim", Name: "new", Platform: "ios"}, tc.events...)
			_, readErr := devs.GetDevice(ctx, tc.id)
			if !errors.Is(err, tc.err) || errors.Is(readErr, ErrNotFound) != (tc.err != nil) {
				t.Errorf("%s: InsertDevice = %v and the read = %v, want %v and a row only without it", tc.id, err, readErr, tc.err)
			}
			if got := outboxSubjects(t, s); !slices.Equal(got, want) {
				t.Errorf("%s: the outbox holds %v, want %v", tc.id, got, want)
			}
		}
	})
}

// outboxSubjects are the subjects of the outbox, oldest first.
func outboxSubjects(t *testing.T, s Store) []string {
	t.Helper()
	rows, err := s.Outbox().ListRecent(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range slices.Backward(rows) {
		out = append(out, r.Subject)
	}
	return out
}

// TestDeleteWaitingBefore pins what the sweep deletes, and that it answers
// the rows it deleted with the state each one had.
func TestDeleteWaitingBefore(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		cutoff := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
		old, young := cutoff.Add(-time.Second), cutoff.Add(time.Second)
		oldPending := insertStateDevice(t, s, "u-kim", "old pending", ApproverPending, old)
		oldEnded := insertStateDevice(t, s, "u-lee", "old ended", ApproverEnded, old)
		insertStateDevice(t, s, "u-kim", "old allowed", ApproverAllowed, old)
		insertStateDevice(t, s, "u-kim", "young pending", ApproverPending, young)
		insertStateDevice(t, s, "u-kim", "young ended", ApproverEnded, young)

		gone, err := s.Approvers().DeleteWaitingBefore(ctx, cutoff, noDeviceEvents)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, d := range gone {
			got[d.ID] = d.State + " " + d.UserID + " " + d.Name
		}
		if len(got) != 2 || got[oldPending] != "pending u-kim old pending" || got[oldEnded] != "ended u-lee old ended" {
			t.Errorf("DeleteWaitingBefore answered %v, want the old pending and the old ended row", got)
		}
		if names := deviceNames(t, s, ""); !slices.Equal(names, []string{"old allowed", "young pending", "young ended"}) {
			t.Errorf("the sweep left %q, want the old allowed row and the two young ones", names)
		}
		if gone, err := s.Approvers().DeleteWaitingBefore(ctx, cutoff, noDeviceEvents); err != nil || len(gone) != 0 {
			t.Errorf("a second sweep answered %+v, %v; want nothing", gone, err)
		}
	})
}

// TestDeleteWaitingOf pins that a person's waiting and ended rows go, and
// that their allowed devices and another person's waiting device stay.
func TestDeleteWaitingOf(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
		insertStateDevice(t, s, "u-kim", "allowed", ApproverAllowed, at)
		insertStateDevice(t, s, "u-kim", "waits", ApproverPending, at)
		insertStateDevice(t, s, "u-kim", "ended", ApproverEnded, at)
		insertStateDevice(t, s, "u-lee", "waits for lee", ApproverPending, at)

		gone, err := s.Approvers().DeleteWaitingOf(ctx, "u-kim", noDeviceEvents)
		if err != nil || len(gone) != 2 {
			t.Fatalf("DeleteWaitingOf = %+v, %v; want the pending and the ended row", gone, err)
		}
		if names := deviceNames(t, s, "u-kim"); !slices.Equal(names, []string{"allowed"}) {
			t.Errorf("u-kim keeps %q, want the allowed device alone", names)
		}
		if names := deviceNames(t, s, "u-lee"); !slices.Equal(names, []string{"waits for lee"}) {
			t.Errorf("u-lee keeps %q, want the waiting device", names)
		}
		if gone, err := s.Approvers().DeleteWaitingOf(ctx, "", noDeviceEvents); err != nil || len(gone) != 0 {
			t.Errorf("DeleteWaitingOf of nobody = %+v, %v; want nothing deleted", gone, err)
		}
	})
}

// TestGetEnrollToken pins that a read of an enroll code spends nothing: an
// unused code is still good after it, and a used and an expired one read as
// they are.
func TestGetEnrollToken(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
		for _, h := range []string{"hash-unused", "hash-used", "hash-expired"} {
			exp := at.Add(10 * time.Minute)
			if h == "hash-expired" {
				exp = at.Add(time.Minute)
			}
			if _, err := s.Approvers().InsertEnrollToken(ctx, ApproverEnrollToken{
				TokenHash: h, UserID: "u-kim", Channel: "mobile", CreatedAt: at, ExpiresAt: exp,
			}); err != nil {
				t.Fatal(err)
			}
		}
		now := at.Add(2 * time.Minute)
		if _, err := s.Approvers().ConsumeEnrollToken(ctx, "hash-used", now); err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{"hash-unused", "hash-used", "hash-expired"} {
			for range 2 {
				tok, err := s.Approvers().GetEnrollToken(ctx, h)
				if err != nil || tok.TokenHash != h || tok.UserID != "u-kim" || tok.Channel != "mobile" || (tok.UsedAt != nil) != (h == "hash-used") {
					t.Errorf("GetEnrollToken(%s) = %+v, %v; want the row as it is stored", h, tok, err)
				}
			}
		}
		if _, err := s.Approvers().GetEnrollToken(ctx, "hash-unknown"); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetEnrollToken of an unknown code = %v, want ErrNotFound", err)
		}
		if _, err := s.Approvers().ConsumeEnrollToken(ctx, "hash-unused", now); err != nil {
			t.Errorf("the unused code after two reads = %v, want it still good", err)
		}
	})
}

// TestApproverDeviceStateMigrationDown pins migration 57 on both drivers: a
// device stored below it reads allowed after the move up, and the move down
// deletes the pending and the ended row before the column goes, so no
// device that waited can approve under an older server.
func TestApproverDeviceStateMigrationDown(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 57 {
			t.Fatalf("newest migration = %d, want 57 or later", head)
		}
		down := func() {
			t.Helper()
			for v := head; v >= 57; v-- {
				if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
				}
			}
		}
		up := func() {
			t.Helper()
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(head) = %d, %v", got, err)
			}
		}
		below := func() (names []string) {
			t.Helper()
			rows, err := sq.query(ctx, `SELECT name FROM approver_devices ORDER BY name`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var n string
				if err := rows.Scan(&n); err != nil {
					t.Fatal(err)
				}
				names = append(names, n)
			}
			return names
		}

		down()
		old := "apd_" + newID()
		if _, err := sq.exec(ctx, `INSERT INTO approver_devices (id, user_id, name, created_at)
			VALUES ($1, $2, $3, $4)`, old, "u-kim", "a device stored below 57", sq.tArg(now())); err != nil {
			t.Fatal(err)
		}
		up()
		if d, err := s.Approvers().GetDevice(ctx, old); err != nil || d.State != ApproverAllowed {
			t.Errorf("a device stored below 57 reads %q, %v; want allowed", d.State, err)
		}
		insertStateDevice(t, s, "u-kim", "b allowed", ApproverAllowed, now())
		insertStateDevice(t, s, "u-kim", "c pending", ApproverPending, now())
		insertStateDevice(t, s, "u-kim", "d ended", ApproverEnded, now())

		down()
		if got := below(); !slices.Equal(got, []string{"a device stored below 57", "b allowed"}) {
			t.Errorf("the move down left %q, want the two allowed devices alone", got)
		}
		var gone string
		if err := sq.queryRow(ctx, `SELECT state FROM approver_devices WHERE id = $1`, old).Scan(&gone); err == nil {
			t.Errorf("the move down left the state %q, want the column gone", gone)
		}
		up()
		if names := deviceNames(t, s, "u-kim"); len(names) != 2 {
			t.Errorf("the move up again lists %q, want the two devices", names)
		}
	})
}
