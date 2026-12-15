package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/store"
)

// draftStates answers every draft the store holds as id/revision/state, the
// working drafts included.
func draftStates(t *testing.T, app *App) []string {
	t.Helper()
	rows, err := app.store.Drafts().List(context.Background(), store.DraftFilter{}, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = strconv.FormatInt(row.ID, 10) + "/" + strconv.Itoa(row.Revision) + "/" + row.State
	}
	slices.Sort(out)
	return out
}

// TestWorkingAddChargesHeldItems pins the charge of a draft request that
// joins a working draft: the request reads, takes in and checks the items
// the draft holds with the body's, so its lease is the cost of the merged
// draft, and a body alone is charged as itself.
func TestWorkingAddChargesHeldItems(t *testing.T) {
	t.Parallel()
	small := budgetSet("small", 1)
	rows := []struct {
		name string
		held []store.DraftItemRow
	}{
		{"a body alone", nil},
		{"a small body joining a working draft of 600 KB", []store.DraftItemRow{{Kind: "PolicySet", Name: "big", Op: "put", Doc: budgetSet("big", 12_000)}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			budget, _, _ := testBudget(t, 1<<30)
			app := &App{mem: budget}
			_, fs, lease, busy := app.readDraftTexts(context.Background(), []string{small}, nil, "", row.held)
			if len(fs) > 0 || busy != "" {
				t.Fatalf("readDraftTexts refused: %v %q", fs, busy)
			}
			defer lease.release()
			merged, _ := drafts.DraftSize([]string{small}, itemsOf(row.held), "")
			if got, want := lease.cost.Load(), draftCost(int64(merged)); got != want {
				t.Errorf("a body of %d bytes over %d items held is charged %d bytes, want the merged draft's %d", len(small), len(row.held), got, want)
			}
		})
	}
}

// TestDraftChecksMemoryBudget pins the charge of every path that checks a
// draft and reads no draft body: the read of an open draft, a publish, Check
// again, a direct route, an undo and the objects draft of a server. With the
// budget full each is answered 429 with Retry-After 2 and the busy sentence,
// stores and changes no draft, and counts once under the door drafts. With
// room the same request is served, and each request releases its charge.
func TestDraftChecksMemoryBudget(t *testing.T) {
	t.Parallel()
	f := newDraftsFixture(t, nil)
	type request struct {
		method, path string
		body         any
	}
	// exempt marks an admin's publish and direct change, which are not
	// charged, so the admin can change policy while agents fill the budget.
	paths := []struct {
		name   string
		served int
		exempt bool
		setup  func(t *testing.T) request
	}{
		{"the read of an open draft", http.StatusOK, false, func(t *testing.T) request {
			id := f.create(t, f.root, draftRole("budget-read", "A role.")).Draft.ID
			return request{http.MethodGet, "/v1/admin/drafts/" + id, nil}
		}},
		{"a publish", http.StatusOK, true, func(t *testing.T) request {
			id := f.create(t, f.root, draftRole("budget-publish", "A role.")).Draft.ID
			rev, v := f.read(t, f.root, id)
			return request{http.MethodPost, "/v1/admin/drafts/" + id + "/publish", acksFor(rev, v)}
		}},
		{"Check again", http.StatusOK, false, func(t *testing.T) request {
			id := f.create(t, f.root, draftApp("jira", "https://jira.example/mcp", "A new description.")).Draft.ID
			putServer(t, f.app, limitedApp("jira", "https://jira.example/mcp", "The Jira server.", "10"))
			return request{http.MethodPost, "/v1/admin/drafts/" + id + "/rebase", map[string]any{"revision": 1}}
		}},
		{"a direct route", http.StatusCreated, true, func(*testing.T) request {
			return request{http.MethodPost, "/v1/admin/roles", map[string]any{"name": "budget-direct", "description": "A role."}}
		}},
		{"an undo", http.StatusCreated, false, func(t *testing.T) request {
			id := f.create(t, f.root, draftRole("budget-undo", "A role.")).Draft.ID
			if code, a := f.publishAll(t, f.root, id); code != http.StatusOK {
				t.Fatalf("publish = %d %q", code, a.Error)
			}
			return request{http.MethodPost, "/v1/admin/drafts/" + id + "/revert", map[string]any{"note": "Undo the role."}}
		}},
		{"the objects draft of a server", http.StatusCreated, false, func(t *testing.T) request {
			up, _ := objectsUpstream(t, nil)
			if code, out, _ := adminBytes(t, http.MethodPost, f.base+"/v1/admin/apps", f.root, "application/yaml", []byte(objectsManifest(up.URL, ""))); code != http.StatusCreated {
				t.Fatalf("install repos = %d %s", code, out)
			}
			waitAppStatus(t, f.base, f.root, "repos", "running")
			return request{http.MethodPost, "/v1/admin/apps/repos/objects/draft", nil}
		}},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			req := path.setup(t)
			var raw []byte
			if req.body != nil {
				raw, _ = json.Marshal(req.body)
			}
			rows := []struct {
				name   string
				full   bool
				status int
			}{
				{"with the budget full", true, http.StatusTooManyRequests},
				{"with room", false, path.served},
			}
			if path.exempt {
				// Served with the budget full, so a second row would repeat a
				// change that already landed.
				rows = rows[:1]
				rows[0].status = path.served
			}
			for _, row := range rows {
				var filler *memLease
				if row.full {
					filler = fillBudget(t, f.app, 0)
				}
				before, refused := draftStates(t, f.app), draftsRefused(t, f.app)
				code, out, header := adminBytes(t, req.method, f.base+req.path, f.root, "application/json", raw)
				filler.release()
				waitInFlightZero(t, f.app)
				if code != row.status {
					t.Fatalf("%s: answer = %d %s, want %d", row.name, code, out, row.status)
				}
				if !row.full {
					continue
				}
				if path.exempt {
					if got := draftsRefused(t, f.app); got != refused {
						t.Errorf("%s: straza_memory_refused_total{door=\"drafts\"} = %v, want %v, since it is not charged", row.name, got, refused)
					}
					continue
				}
				if retry, msg := header.Get("Retry-After"), apiErrorOf(out); retry != "2" || msg != wantDraftBusyMsg {
					t.Errorf("%s: 429 with Retry-After %q and %q, want 2 and %q", row.name, retry, msg, wantDraftBusyMsg)
				}
				if after := draftStates(t, f.app); !slices.Equal(after, before) {
					t.Errorf("%s: drafts after the refusal = %v, want %v as before", row.name, after, before)
				}
				if got := draftsRefused(t, f.app); got != refused+1 {
					t.Errorf("%s: straza_memory_refused_total{door=\"drafts\"} = %v, want %v", row.name, got, refused+1)
				}
			}
		})
	}
}

// TestDraftReadsUnderPodBudget fires ten reads at once of one stored draft,
// the largest PolicySet a draft takes, against the budget of a 512 MiB
// pod. Each read of an open draft checks it again, so each is served or
// answered 429 with Retry-After 2 and the busy sentence, at least one is
// served, and the reads grow the heap of the test process by less than the
// budget, 204 MiB. It runs alone, so the heap is its own.
func TestDraftReadsUnderPodBudget(t *testing.T) {
	const goLimit = 409 << 20
	f := newDraftsFixture(t, []func(*App){func(a *App) { a.mem = newMemBudget(goLimit, a.log, a.metrics) }})
	code, first := f.call(t, http.MethodPost, "/v1/admin/drafts", f.root, map[string]any{"documents": []string{budgetSet("budget-read", 12_498)}})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %q", code, first.Error)
	}
	waitInFlightZero(t, f.app)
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
	answers := make([]answer, 10)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range answers {
		wg.Go(func() {
			<-start
			req, _ := http.NewRequest(http.MethodGet, f.base+"/v1/admin/drafts/"+first.Draft.ID, nil)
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

	served := 0
	for i, a := range answers {
		switch {
		case a.code == http.StatusOK:
			served++
		case a.code != http.StatusTooManyRequests || a.retry != "2" || a.msg != wantDraftBusyMsg:
			t.Errorf("read %d = %d with Retry-After %q: %q, want 200 or 429 with 2 and the busy sentence", i, a.code, a.retry, a.msg)
		}
	}
	if served == 0 {
		t.Error("no read was served, want at least one")
	}
	t.Logf("%d of 10 served; heap %d MiB before, peak %d MiB", served, base>>20, most>>20)
	if grew := int64(most) - int64(base); grew >= f.app.mem.size {
		t.Errorf("the reads grew the heap by %d MiB, want under the budget of %d MiB", grew>>20, f.app.mem.size>>20)
	}
	waitInFlightZero(t, f.app)
}
