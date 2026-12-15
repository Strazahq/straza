package service

import (
	"net/http"
	"testing"
	"time"
)

// TestCredNewWindowCarriesTheRefusal checks that a window started while
// the account's newer policy stays refused carries the earliest
// outstanding refusal and its deadline, also when its own fetch fails
// without a refusal, so opening another window never escapes or extends a
// refusal. w1 and w2 hold different session times when the refusal
// reaches them, so their deadlines differ, and w3 must take w1's, the
// earlier.
func TestCredNewWindowCarriesTheRefusal(t *testing.T) {
	const why = "The server refused it: the snapshot route is closed."
	for _, row := range []struct {
		name     string
		renewals []string // the windows that meet the refusal, in order
		want     string   // the window whose deadline w3 carries
	}{
		{"one refused window", []string{"w1"}, "w1"},
		{"the later window refused first", []string{"w2", "w1"}, "w1"},
		{"the earlier window refused first", []string{"w1", "w2"}, "w1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCredRig(t)
			r.enroll(alice)
			held := map[string]Session{}
			for _, w := range []string{"w1", "w2"} {
				ses, err := r.start(alice, w)
				if err != nil {
					t.Fatal(err)
				}
				held[w] = ses
				r.clock.Advance(time.Minute)
			}
			r.srv.activate(t, 901)
			r.srv.with(func() { r.srv.snapFail, r.srv.snapMsg = http.StatusForbidden, "the snapshot route is closed" })
			for _, w := range row.renewals {
				got := r.renewNow(t, held[w])
				if got.PolicyRefused != why || !got.PolicyDeadline.Equal(held[w].ExpiresAt) {
					t.Fatalf("%s: refusal %q deadline %v, want %q at %v", w, got.PolicyRefused, got.PolicyDeadline, why, held[w].ExpiresAt)
				}
			}
			// The snapshot route now fails with a 503, which by itself starts
			// no refusal, so only the carried one can stop w3.
			r.srv.with(func() { r.srv.snapFail, r.srv.snapMsg = http.StatusServiceUnavailable, "the snapshot store is down" })
			w3, err := r.start(alice, "w3")
			if err != nil {
				t.Fatal(err)
			}
			if w3.PolicyRefused != why || !w3.PolicyDeadline.Equal(held[row.want].ExpiresAt) {
				t.Fatalf("w3: refusal %q deadline %v, want %q at %s's %v", w3.PolicyRefused, w3.PolicyDeadline, why, row.want, held[row.want].ExpiresAt)
			}
		})
	}
}
