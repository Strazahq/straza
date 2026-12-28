package spine

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// TestPurgeCapturedDeadLetters pins which parked events the retention of
// recorded text takes: the prompts and replies of every sink that were said
// before the cutoff, whenever they were parked, and no event of another
// kind. The time is the one the turns go by, so a time that cannot be right
// gives way to the time of the parking.
func TestPurgeCapturedDeadLetters(t *testing.T) {
	bus, ctx := startSpineBus(t)
	now := time.Now()
	old, young := now.Add(-48*time.Hour), now.Add(-time.Hour)
	// id is the event that the CloudEvent names, and ce its other fields.
	park := func(sink, subject, id, ce string) {
		raw, err := json.Marshal(newDeadLetterRecord(sink, "STRAZA_AUDIT", subject, 1, 3, "HTTP 413", []byte(`{"id":"`+id+`"`+ce+`}`)))
		if err != nil {
			t.Fatal(err)
		}
		if err := bus.ParkDeadLetter(ctx, DeadLetterKey(sink), raw); err != nil {
			t.Fatal(err)
		}
	}
	timed := func(at time.Time) string { return `,"time":"` + at.UTC().Format(time.RFC3339Nano) + `"` }
	// left answers the id of every parked event, oldest first, and
	// "unreadable" for a record that is no JSON.
	left := func() []string {
		cons, err := bus.DeadLetterConsumer(ctx, ">")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for range cons.CachedInfo().NumPending {
			m, err := cons.Next(jetstream.FetchMaxWait(5 * time.Second))
			if err != nil {
				t.Fatal(err)
			}
			var rec DeadLetterRecord
			var ce struct{ ID string }
			if json.Unmarshal(m.Data(), &rec) != nil || json.Unmarshal(rec.CE, &ce) != nil {
				ce.ID = "unreadable"
			}
			out = append(out, ce.ID)
		}
		return out
	}
	purge := func(cutoff time.Time, wantGone int, want ...string) {
		t.Helper()
		if n, err := PurgeCapturedDeadLetters(ctx, bus, cutoff); err != nil || n != wantGone {
			t.Errorf("the purge deleted %d, %v, want %d", n, err, wantGone)
		}
		if got := left(); !slices.Equal(got, want) {
			t.Errorf("parked are %v, want %v", got, want)
		}
	}

	purge(now, 0)
	park("es", "straza.audit.prompt", "young prompt", timed(young))
	park("es", "straza.audit.prompt", "old prompt", timed(old))
	park("es", "straza.audit.tool", "old call", timed(old))
	if err := bus.ParkDeadLetter(ctx, "es", []byte("no JSON")); err != nil {
		t.Fatal(err)
	}
	// More than one fetch, so a purge that stops after the first shows.
	for range 60 {
		park("a.siem", "straza.audit.reply", "old reply", timed(old))
	}
	park("es", "straza.audit.reply", "reply without a time", "")
	park("es", "straza.audit.reply", "reply of the year 3000", `,"time":"3000-01-01T00:00:00Z"`)
	park("es", "straza.audit.reply", "reply with an odd time", `,"time":7`)

	kept := []string{"young prompt", "old call", "unreadable", "reply without a time", "reply of the year 3000", "reply with an odd time"}
	purge(now.Add(-24*time.Hour), 61, kept...)
	purge(now.Add(-24*time.Hour), 0, kept...)
	purge(time.Now().Add(time.Second), 4, "old call", "unreadable")
}
