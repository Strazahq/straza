package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/spine"
	"github.com/strazahq/straza/internal/store"
)

func postBatch(t *testing.T, base, token string) *http.Response {
	t.Helper()
	body := []byte(`{"events":[{"specversion":"1.0","id":"bp-` + t.Name() + `","type":"straza.audit.tool","source":"straza","data":{"command":"ls"}}]}`)
	req, err := http.NewRequest(http.MethodPost, base+"/v1/audit/batch", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// TestAuditIngestRateLimit pins the per-session ingest bucket: a burst over the
// configured RPS answers 429 + Retry-After, and nothing is lost server-side
// to enforce it (the client spool retries).
func TestAuditIngestRateLimit(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) {
		c.Governance.AuditIngestPerSessionRPS = 1 // burst = 1: second call trips
	})
	seedIdentity(t, app)
	token, _ := checkinToken(t, app, base)

	if resp := postBatch(t, base, token); resp.StatusCode != http.StatusOK {
		t.Fatalf("first batch = %d, want 200", resp.StatusCode)
	}
	resp := postBatch(t, base, token)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("burst batch = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
}

// TestAuditIngestBacklogGate pins the ingest depth gate: with the outbox backlog
// at the limit, ingest answers 429 until the relay drains it.
func TestAuditIngestBacklogGate(t *testing.T) {
	t.Parallel()
	app, base := testApp(t, func(c *config.Config) {
		c.Governance.AuditIngestBacklogLimit = 5
		c.Governance.AuditIngestPerSessionRPS = 0 // isolate the depth gate
	})
	seedIdentity(t, app)
	token, _ := checkinToken(t, app, base)

	// Fill the outbox past the limit with rows on a subject the relay is
	// not asked to publish yet (insert directly; the relay may drain them,
	// so assert against the cached gate immediately after seeding).
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		if _, err := app.store.Outbox().Insert(ctx, store.OutboxEvent{
			Subject: "straza.audit.tool", CE: `{"id":"backlog-seed"}`,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !app.auditBacklogOver(ctx) {
		t.Fatal("backlog gate not tripped at 6 rows with limit 5")
	}
	if resp := postBatch(t, base, token); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("batch over backlog = %d, want 429", resp.StatusCode)
	}
}

// TestAuditIngestRelayHeld pins the relay gate: while the relay holds audit
// records back for its byte budget, an upload answers 429 with Retry-After
// and stores nothing, and once the relay caught up the same upload answers
// 200. The relay goes into debt the way it does in production, through one
// pass over rows whose bytes are more than its budget for one second. Its
// clock moves only when the test moves it, so the hold lasts as long as the
// checks of it take.
func TestAuditIngestRelayHeld(t *testing.T) {
	t.Parallel()
	clk := &edgeClock{t: time.Now()}
	// The test config turns the rate and backlog gates off.
	app, base := testAppPreRun(t, []func(*App){func(a *App) { a.relay.SetClock(clk.now) }})
	seedIdentity(t, app)
	token, _ := checkinToken(t, app, base)

	// A pass checks the budget before each batch of 128 rows, so it ends held
	// when its full batches published more than one second of budget.
	const rowBytes = 250 << 10
	batches := int(spine.RelayBudget(debug.SetMemoryLimit(-1))/(128*rowBytes)) + 1
	data := strings.Repeat("x", rowBytes)
	rows := make([]store.OutboxEvent, 0, 128*batches)
	for i := range 128 * batches {
		rows = append(rows, store.OutboxEvent{Subject: "straza.audit.tool",
			CE: fmt.Sprintf(`{"specversion":"1.0","id":"held-%d","type":"straza.audit.tool","source":"straza","data":{"command":%q}}`, i, data)})
	}
	if _, err := app.store.Outbox().InsertBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	app.relay.Nudge()
	waitFor(t, "the relay holds audit records back", app.relay.Held)

	resp := postBatch(t, base, token)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "30" ||
		!strings.Contains(string(body), "audit backlog at capacity; the spool retries") {
		t.Fatalf("upload while the relay is held = %d, Retry-After %q, body %s; want 429, 30 and the backlog answer",
			resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if uploadStored(t, app) {
		t.Fatal("the upload refused with 429 was stored")
	}

	clk.set(clk.now().Add(time.Minute))
	waitFor(t, "the relay catches up", func() bool { return !app.relay.Held() })
	if resp := postBatch(t, base, token); resp.StatusCode != http.StatusOK {
		t.Fatalf("upload after the relay caught up = %d, want 200", resp.StatusCode)
	}
	if !uploadStored(t, app) {
		t.Fatal("the upload answered 200 was not stored")
	}
}

// uploadStored reports whether the newest outbox rows hold the record that
// postBatch uploads for this test.
func uploadStored(t *testing.T, app *App) bool {
	t.Helper()
	recent, err := app.store.Outbox().ListRecent(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range recent {
		if strings.Contains(e.CE, `"bp-`+t.Name()+`"`) {
			return true
		}
	}
	return false
}
