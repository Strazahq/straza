package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

// TestSinkReplayRecord pins the sink.replay record of a replay that ended
// and of one that failed, whose reason is the error's text, at most 300
// bytes of it and never half a character.
func TestSinkReplayRecord(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 299) + "é and more"
	for _, tc := range []struct {
		name string
		res  spine.ReplayResult
		err  error
		want map[string]any
	}{
		{"a replay that emptied the lane", spine.ReplayResult{Replayed: 3}, nil, map[string]any{"replayed": 3, "remaining": 0, "stopped": ""}},
		{"a replay the sink stopped", spine.ReplayResult{Replayed: 1, Remaining: 2, Stopped: "HTTP 503"}, nil, map[string]any{"replayed": 1, "remaining": 2, "stopped": "HTTP 503"}},
		{"a replay that failed before the first event", spine.ReplayResult{}, errors.New("no stream"), map[string]any{"replayed": 0, "outcome": "failed", "reason": "no stream"}},
		{"a failed count of the rest", spine.ReplayResult{Replayed: 2, Stopped: "HTTP 503"}, errors.New("no count"), map[string]any{"replayed": 2, "outcome": "failed", "reason": "no count"}},
		{"a long error", spine.ReplayResult{Replayed: 7}, errors.New(long), map[string]any{"replayed": 7, "outcome": "failed", "reason": strings.Repeat("a", 299)}},
	} {
		log, _ := captureLogger()
		outbox := &flakyOutbox{}
		app := &App{store: flakyOutboxStore{outbox: outbox}, log: log}
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/sinks/es/replay", nil)
		app.auditSinkReplay(req.WithContext(withActor(req.Context(), auditActor{Name: "kim", ID: "u-kim", Via: "session"})), "es", tc.res, tc.err)
		tc.want["action"], tc.want["sink"] = "sink.replay", "es"
		tc.want["actor"], tc.want["actorId"], tc.want["actorVia"] = "kim", "u-kim", "session"
		if len(outbox.rows) != 1 {
			t.Fatalf("%s wrote %d records, want 1", tc.name, len(outbox.rows))
		}
		if got, want := chainedData(t, outbox.rows[0]), string(mustJSON(tc.want)); got != want {
			t.Errorf("%s\n got %s\nwant %s", tc.name, got, want)
		}
	}
}

// chainedData answers the data of ev as JSON with sorted keys.
func chainedData(t *testing.T, ev store.OutboxEvent) string {
	t.Helper()
	var ce chainedRefusal
	if err := json.Unmarshal([]byte(ev.CE), &ce); err != nil {
		t.Fatal(err)
	}
	return string(mustJSON(ce.Data))
}

// TestSinkReplayThatFailsIsRecorded takes NATS away from a replay, by its
// connection and by its server, and pins the answer and one sink.replay
// record with the number of events that left the lane. The event the sink
// took last is not counted, because its parked copy is still there. Once the
// server is back, nothing goes to the sink until somebody replays again.
func TestSinkReplayThatFailsIsRecorded(t *testing.T) {
	t.Parallel()
	const silent = "The replay stopped, because the event bus did not answer for 10 seconds. %s went to the sink before that. Check that NATS runs, then replay again."
	for _, tc := range []struct {
		name     string
		stopAt   int32 // the event the sink takes when NATS goes, 0 for before the replay
		lose     bool  // the connection ends, and the server stays
		refused  bool  // the sink refuses that event
		code     int
		said     string
		replayed int
		reason   string
	}{
		{"the connection ends", 2, true, false, http.StatusInternalServerError, "replay failed; see strazad log", 1, "nats: connection closed"},
		{"the server stops while the first event is on its way", 1, false, false, http.StatusServiceUnavailable, fmt.Sprintf(silent, "0 events"), 0, "the event bus did not answer for 10s"},
		{"the server stops during the replay", 2, false, false, http.StatusServiceUnavailable, fmt.Sprintf(silent, "1 event"), 1, "the event bus did not answer for 10s"},
		{"the server stops after the last event", 3, false, false, http.StatusServiceUnavailable, fmt.Sprintf(silent, "2 events"), 2, "the event bus did not answer for 10s"},
		{"the server stops while the sink refuses an event", 2, false, true, http.StatusServiceUnavailable, fmt.Sprintf(silent, "1 event"), 1, "the event bus did not answer for 10s"},
		{"the server is away before the replay", 0, false, false, http.StatusServiceUnavailable, fmt.Sprintf(silent, "0 events"), 0, "the event bus did not answer for 10s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			port, dir := freePort(t), eventstest.Dir(t)
			ns := startFaultNATS(t, port, dir)
			var refuse atomic.Bool
			refuse.Store(true)
			var taken atomic.Int32
			var stop func()
			hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if refuse.Load() {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if taken.Add(1) == tc.stopAt {
					stop()
					if tc.refused {
						w.WriteHeader(http.StatusBadRequest)
					}
				}
			}))
			defer hook.Close()
			app, base := testApp(t, func(c *config.Config) {
				c.Events = config.Events{Embedded: false, URL: "nats://127.0.0.1:" + strconv.Itoa(port)}
				c.Sinks = []config.Sink{{Name: "es", Type: config.SinkWebhook, URL: hook.URL, Subjects: []string{"straza.audit.tool"}}}
			})
			stop = func() {
				if tc.lose {
					app.bus.Close()
					return
				}
				ns.Shutdown()
				ns.WaitForShutdown()
			}
			user := seedIdentity(t, app)
			grantAdmin(t, app, user.ID)
			tok, _ := checkinToken(t, app, base)
			for i := range 3 {
				if err := app.bus.Publish(t.Context(), "straza.audit.tool", []byte(`{"id":"parked-`+strconv.Itoa(i)+`","type":"straza.audit.tool"}`)); err != nil {
					t.Fatal(err)
				}
			}
			parked := func(what string, want uint64) {
				t.Helper()
				var n uint64
				var err error
				for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					n, err = app.bus.DeadLetterCount(ctx, spine.DeadLetterKey("es"))
					cancel()
					if err == nil && n == want {
						return
					}
				}
				t.Fatalf("%s, %d events are parked (%v), want %d", what, n, err, want)
			}
			parked("before the replay", 3)
			refuse.Store(false)
			if tc.stopAt == 0 {
				stop()
			}
			since := outboxSince(t, app)
			replay := func(want int) string {
				t.Helper()
				code, raw, _ := adminBytes(t, http.MethodPost, base+"/v1/admin/sinks/es/replay", tok, "application/json", nil)
				if code != want {
					t.Errorf("the replay = %d %s, want %d", code, raw, want)
				}
				return string(raw)
			}
			started := time.Now()
			var said struct {
				Error string `json:"error"`
			}
			if raw := replay(tc.code); json.Unmarshal([]byte(raw), &said) != nil || said.Error != tc.said {
				t.Errorf("the replay said %q, want %q", raw, tc.said)
			}
			if took := time.Since(started); took > 25*time.Second {
				t.Errorf("the replay answered after %s, and strazactl waits 30 seconds", took)
			}
			recs := since("straza.audit.admin", func(d map[string]any) bool { return d["action"] == "sink.replay" })
			if len(recs) != 1 || taken.Load() != tc.stopAt {
				t.Fatalf("%d records after the sink took %d events, want 1 after %d: %v", len(recs), taken.Load(), tc.stopAt, recs)
			}
			reason, _ := recs[0]["reason"].(string)
			delete(recs[0], "reason")
			want := map[string]any{"action": "sink.replay", "sink": "es", "replayed": tc.replayed, "outcome": "failed", "actor": "kim", "actorId": user.ID, "actorVia": "session"}
			if got := string(mustJSON(recs[0])); got != string(mustJSON(want)) || !strings.Contains(reason, tc.reason) {
				t.Errorf("the record is %s with the reason %q, want %s with %q", got, reason, mustJSON(want), tc.reason)
			}
			if tc.lose {
				return
			}

			startFaultNATS(t, port, dir)
			left := 3 - tc.replayed
			parked("with NATS back", uint64(left)) // #nosec G115 -- at most three
			time.Sleep(3 * time.Second)
			if got := taken.Load(); got != tc.stopAt {
				t.Errorf("the replay went on by itself: the sink took %d events, want %d", got, tc.stopAt)
			}
			if raw, want := replay(http.StatusOK), fmt.Sprintf(`"replayed":%d`, left); !strings.Contains(raw, want) {
				t.Errorf("the next replay answered %s, want %s", raw, want)
			}
			parked("after the next replay", 0)
		})
	}
}
