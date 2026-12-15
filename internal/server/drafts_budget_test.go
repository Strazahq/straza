package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// The answers of a draft request that does not fit the memory budget,
// pinned word for word.
const (
	wantDraftBusyMsg     = "Straza: this draft request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds, or split the draft into smaller drafts."
	wantDraftTooLargeMsg = "Straza: this draft request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was stored. Split the draft into smaller drafts, or ask an admin to raise the server's memory limit."
	wantDraftValuesMsg   = "The draft holds more than 100,000 values, counting the ones its aliases repeat. Split it into smaller drafts."
)

// budgetSet is the PolicySet name with n rules, each allowing mcp.call: 8
// YAML values and about 50 bytes a rule. At 12,498 rules it is the largest
// PolicySet of this shape a draft takes, about 650 KB.
func budgetSet(name string, n int) string {
	var sb strings.Builder
	sb.WriteString("apiVersion: straza.dev/v1beta1\nkind: PolicySet\nmetadata:\n  name: " + name + "\nspec:\n  priority: 100\n  rules:\n")
	for i := range n {
		fmt.Fprintf(&sb, "    - {id: r%d, tools: [mcp.call], effect: allow}\n", i)
	}
	return sb.String()
}

// padded is doc with a comment of n bytes after it, which adds to the
// draft's size and to no value of it.
func padded(doc string, n int) string {
	return doc + "# " + strings.Repeat("x", n) + "\n"
}

// draftsRefused answers straza_memory_refused_total of the door drafts,
// and 0 before any door refused.
func draftsRefused(t *testing.T, app *App) float64 {
	t.Helper()
	families, err := app.metrics.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "straza_memory_refused_total" {
			continue
		}
		for _, s := range f.GetMetric() {
			for _, l := range s.GetLabel() {
				if l.GetName() == "door" && l.GetValue() == "drafts" {
					return s.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

// heldDrafts answers every draft the store holds as id/revision, the
// working drafts included.
func heldDrafts(t *testing.T, app *App) []string {
	t.Helper()
	rows, err := app.store.Drafts().List(context.Background(), store.DraftFilter{}, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = strconv.FormatInt(row.ID, 10) + "/" + strconv.Itoa(row.Revision)
	}
	slices.Sort(out)
	return out
}

// TestDraftRoutesMemoryBudget pins the charge of the drafts routes that
// read a draft, against a budget of 2 MiB. A draft whose cost fits is
// served. With the budget filled by other leases it is answered 429 with
// Retry-After 2 and the busy sentence, and nothing is stored. A draft whose
// cost is above the whole budget is served when nothing else is charged,
// and answered 429 with the too-large sentence beside another lease. A
// draft over 1 MiB is refused for its size before any charge. Every 429
// counts once under the door drafts, and each request releases its charge.
func TestDraftRoutesMemoryBudget(t *testing.T) {
	t.Parallel()
	f := newDraftsFixture(t, []func(*App){func(a *App) { a.mem = newMemBudget(4<<20, a.log, a.metrics) }},
		func(c *config.Config) { c.Server.MaxBodyBytes = 2 << 20 })
	if f.app.mem.size != 2<<20 {
		t.Fatalf("budget = %d bytes, want 2 MiB", f.app.mem.size)
	}
	// small costs the floor, large about 4 MB, above the whole budget, and
	// over holds more than a draft may.
	small := draftRole("budget-small", "A role.")
	large := padded(draftRole("budget-large", "A role."), 20_000)
	over := padded(draftRole("budget-over", "A role."), 1<<20)
	updated := f.create(t, f.root, draftRole("budget-update", "A role."))

	// send answers the route's status, Retry-After and error for doc.
	send := func(t *testing.T, route, doc string) (int, string, string) {
		t.Helper()
		method, path, bearer := http.MethodPost, "/v1/admin/drafts", f.root
		body := map[string]any{"documents": []string{doc}}
		switch route {
		case "working":
			body["working"], bearer = true, f.console
		case "check":
			path = "/v1/admin/drafts/check"
		case "update":
			row, _ := f.stored(t, updated.Draft.ID)
			method, path, body["revision"] = http.MethodPut, "/v1/admin/drafts/"+updated.Draft.ID, row.Revision
		}
		raw, _ := json.Marshal(body)
		code, out, header := adminBytes(t, method, f.base+path, bearer, "application/json", raw)
		return code, header.Get("Retry-After"), apiErrorOf(out)
	}
	// A row's room is what other leases leave of the budget, and idle
	// charges nothing beside the request.
	const idle = -1
	served := map[string]int{"create": http.StatusCreated, "working": 0, "check": http.StatusOK, "update": http.StatusOK}
	overStatus := map[string]int{"create": http.StatusUnprocessableEntity, "working": http.StatusUnprocessableEntity,
		"check": http.StatusOK, "update": http.StatusUnprocessableEntity}
	refusals := 0.0
	for _, route := range []string{"create", "working", "check", "update"} {
		rows := []struct {
			name   string
			doc    string
			room   int64
			status int // 0 is any 2xx
			msg    string
		}{
			{"a draft under the budget", small, idle, served[route], ""},
			{"a draft with the budget full", small, 0, http.StatusTooManyRequests, wantDraftBusyMsg},
			{"a draft above the whole budget, alone", large, idle, served[route], ""},
			{"a draft above the whole budget beside another lease", large, (2 << 20) - 1, http.StatusTooManyRequests, wantDraftTooLargeMsg},
			{"a draft over 1 MiB with the budget full", over, 0, overStatus[route], ""},
		}
		for _, row := range rows {
			t.Run(route+": "+row.name, func(t *testing.T) {
				var filler *memLease
				if row.room != idle {
					filler = fillBudget(t, f.app, row.room)
				}
				before := heldDrafts(t, f.app)
				code, retry, msg := send(t, route, row.doc)
				filler.release()
				waitInFlightZero(t, f.app)
				switch {
				case row.status == 0 && code/100 != 2, row.status != 0 && code != row.status:
					t.Fatalf("answer = %d %q, want %d", code, msg, row.status)
				case row.status != http.StatusTooManyRequests:
					return
				}
				refusals++
				if retry != "2" || msg != row.msg {
					t.Errorf("429 with Retry-After %q and %q, want 2 and %q", retry, msg, row.msg)
				}
				if after := heldDrafts(t, f.app); !slices.Equal(after, before) {
					t.Errorf("drafts after the refusal = %v, want %v as before", after, before)
				}
				if got := draftsRefused(t, f.app); got != refusals {
					t.Errorf("straza_memory_refused_total{door=\"drafts\"} = %v, want %v", got, refusals)
				}
			})
		}
	}
	if got := draftsRefused(t, f.app); got != refusals {
		t.Errorf("straza_memory_refused_total{door=\"drafts\"} after every row = %v, want %v", got, refusals)
	}
}

// TestDraftSubmitMemoryBudget pins straza__draft_submit's charge: the
// gateway's lease of the call is raised to the draft's cost, so a draft
// that fits is stored, and one that does not is answered with the busy
// sentence as the tool's error, stores nothing and counts once under the
// door drafts. The lease is released once the call is answered.
func TestDraftSubmitMemoryBudget(t *testing.T) {
	t.Parallel()
	r := newDoorRig(t)
	// The draft costs about 4 MB once read, and the gateway's own charge of
	// the call stays under 1 MiB.
	doc := padded(draftApp("weather", weatherURL, "The weather."), 20_000)
	rows := []struct {
		name   string
		room   int64
		stored bool
		msg    string
	}{
		{"a draft whose cost fits", 8 << 20, true, ""},
		{"a draft whose cost does not fit", 1 << 20, false, wantDraftBusyMsg},
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, tok := r.agent(t, "budget-agent-"+strconv.Itoa(i))
			before, refused := heldDrafts(t, r.app), draftsRefused(t, r.app)
			filler := fillBudget(t, r.app, row.room)
			text, isErr, sc := submit(t, r.base, tok, map[string]any{"documents": []string{doc}})
			filler.release()
			after := heldDrafts(t, r.app)
			if row.stored {
				if isErr || len(after) != len(before)+1 {
					t.Fatalf("submit = %q, error %v, drafts %v after %v, want one stored", text, isErr, after, before)
				}
				// The submit woke the checker, whose pass is charged too.
				id, _ := sc["draft"].(string)
				r.awaitChecked(t, id)
				waitInFlightZero(t, r.app)
				return
			}
			waitInFlightZero(t, r.app)
			if !isErr || text != row.msg {
				t.Errorf("submit = %q, error %v, want the error %q", text, isErr, row.msg)
			}
			if !slices.Equal(after, before) {
				t.Errorf("drafts after the refusal = %v, want %v as before", after, before)
			}
			if got := draftsRefused(t, r.app); got != refused+1 {
				t.Errorf("straza_memory_refused_total{door=\"drafts\"} = %v, want %v", got, refused+1)
			}
		})
	}
}

// TestCheckerMemoryBudget pins the checker's charge: a tick whose pass of a
// draft does not fit the memory budget leaves that draft unchecked, answers
// no error and counts no refusal, and a later tick with room checks it.
func TestCheckerMemoryBudget(t *testing.T) {
	t.Parallel()
	p := newPolicyRig(t)
	ctx := context.Background()
	door := storeDoorDraft(t, p.app, time.Now().Add(time.Hour), draftApp("weather", "https://weather.example/mcp", "The weather."))
	ticks := []struct {
		name    string
		full    bool
		checked bool
	}{
		{"a tick with the budget full", true, false},
		{"a later tick with room", false, true},
	}
	for _, tick := range ticks {
		var filler *memLease
		if tick.full {
			filler = fillBudget(t, p.app, 0)
		}
		err := p.app.checkDrafts(ctx)
		filler.release()
		if err != nil {
			t.Fatalf("%s: %v", tick.name, err)
		}
		row, _ := draftRow(t, p.app, door.ID)
		if checked := row.CheckedRevision == row.Revision; checked != tick.checked {
			t.Errorf("%s: checked = %v, want %v", tick.name, checked, tick.checked)
		}
		if got := draftsRefused(t, p.app); got != 0 {
			t.Errorf("%s: straza_memory_refused_total{door=\"drafts\"} = %v, want 0", tick.name, got)
		}
		waitInFlightZero(t, p.app)
	}
}

// TestWorkingAddCountsHeldValues pins the YAML read of a working add over
// the merged draft: the items the working draft holds count against the
// 100,000 values with the new body, so an add that is small alone and
// takes the merged draft over the limit is refused, and the working draft
// keeps its revision.
func TestWorkingAddCountsHeldValues(t *testing.T) {
	t.Parallel()
	f := newDraftsFixture(t, nil)
	add := func(doc string) (int, wireAnswer) {
		return f.call(t, http.MethodPost, "/v1/admin/drafts", f.console, map[string]any{"documents": []string{doc}, "working": true})
	}
	// Each rule is 8 values: 7,000 rules hold 56,000 values.
	code, first := add(budgetSet("budget-held", 7_000))
	if code != http.StatusCreated {
		t.Fatalf("first working add = %d %q %v, want 201", code, first.Error, first.Findings)
	}
	rows := []struct {
		name     string
		rules    int
		status   int
		msg      string
		revision int
	}{
		{"an add that takes the merged draft over 100,000 values", 6_000, http.StatusUnprocessableEntity, wantDraftValuesMsg, 1},
		{"an add that keeps the merged draft under", 2_000, http.StatusOK, "", 2},
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			code, a := add(budgetSet("budget-add-"+strconv.Itoa(i), row.rules))
			if code != row.status || a.Error != row.msg {
				t.Errorf("add = %d %q, want %d %q", code, a.Error, row.status, row.msg)
			}
			if got, _ := f.stored(t, first.Draft.ID); got.Revision != row.revision {
				t.Errorf("working draft at revision %d, want %d", got.Revision, row.revision)
			}
		})
	}
}

// TestDraftCreatesUnderPodBudget fires ten creates of the largest
// PolicySet a draft takes at once, against the budget of a 512 MiB pod,
// whose Go limit is 409 MiB. Each is stored or answered 429 with the busy
// sentence, at least one is stored, and the creates grow the heap of the
// test process by less than the budget, 204 MiB. It runs alone, so the
// heap is its own.
func TestDraftCreatesUnderPodBudget(t *testing.T) {
	const goLimit = 409 << 20
	f := newDraftsFixture(t, []func(*App){func(a *App) { a.mem = newMemBudget(goLimit, a.log, a.metrics) }})
	bodies := make([][]byte, 10)
	for i := range bodies {
		bodies[i], _ = json.Marshal(map[string]any{"documents": []string{budgetSet("budget-pod-"+strconv.Itoa(i), 12_498)}})
	}
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	base := sample[0].Value.Uint64()
	stop, peak := make(chan struct{}), make(chan uint64)
	go func() {
		var most uint64
		for {
			metrics.Read(sample)
			most = max(most, sample[0].Value.Uint64())
			select {
			case <-stop:
				peak <- most
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()

	type answer struct {
		code       int
		retry, msg string
	}
	answers := make([]answer, len(bodies))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Go(func() {
			<-start
			req, _ := http.NewRequest(http.MethodPost, f.base+"/v1/admin/drafts", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+f.root)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				answers[i] = answer{msg: err.Error()}
				return
			}
			defer func() { _ = resp.Body.Close() }()
			out, _ := io.ReadAll(resp.Body)
			answers[i] = answer{resp.StatusCode, resp.Header.Get("Retry-After"), apiErrorOf(out)}
		})
	}
	close(start)
	wg.Wait()
	close(stop)
	most := <-peak

	stored := 0
	for i, a := range answers {
		switch {
		case a.code == http.StatusCreated:
			stored++
		case a.code != http.StatusTooManyRequests || a.retry != "2" || a.msg != wantDraftBusyMsg:
			t.Errorf("create %d = %d with Retry-After %q: %q, want 201 or 429 with 2 and the busy sentence", i, a.code, a.retry, a.msg)
		}
	}
	if stored == 0 {
		t.Error("no create was stored, want at least one")
	}
	t.Logf("%d of 10 stored; heap %d MiB before, peak %d MiB", stored, base>>20, most>>20)
	if grew := int64(most) - int64(base); grew >= f.app.mem.size {
		t.Errorf("the creates grew the heap by %d MiB, want under the budget of %d MiB", grew>>20, f.app.mem.size>>20)
	}
	waitInFlightZero(t, f.app)
}
