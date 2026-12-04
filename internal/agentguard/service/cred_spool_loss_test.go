package service

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/agentguard/spool"
)

// TestCredSpoolLossReachesStrazad pins the service's half of the loss
// record: a loss ledger with no spooled record behind it still starts a
// drain, the drain sends the loss record to strazad, and status counts every
// lost record until strazad took the record, a refused upload included. A
// record the spool could not take is counted in memory, and status counts
// it while the folder refuses writes. Once the folder takes writes again,
// strazad gets one loss record with the count and the times of the first and
// the last, under one id however often the report was refused, and ahead of
// a record that lands after it.
func TestCredSpoolLossReachesStrazad(t *testing.T) {
	ledger := "2026-11-04T10:00:00Z dropped 2 parked file(s) holding 7 record(s) over the 33554432-byte spool cap\n"
	rows := []struct {
		name      string
		ledger    string // a loss ledger written before the drain
		unwritten int    // records the spool refused while its folder refused writes
		refused   bool   // strazad refuses the first report
		landed    bool   // one record lands once the folder takes writes again
		want      map[string]float64
	}{
		{name: "a ledger, accepted at once", ledger: ledger,
			want: map[string]float64{"droppedRecords": 7, "evictedRecords": 7, "unwrittenRecords": 0}},
		{name: "a ledger, refused, then accepted", ledger: ledger, refused: true,
			want: map[string]float64{"droppedRecords": 7, "evictedRecords": 7, "unwrittenRecords": 0}},
		{name: "40 unwritten records, accepted at once", unwritten: 40,
			want: map[string]float64{"droppedRecords": 40, "unwrittenRecords": 40, "evictedRecords": 0, "dropEvents": 40}},
		{name: "40 unwritten records, refused after the ledger took them, then accepted", unwritten: 40, refused: true,
			want: map[string]float64{"droppedRecords": 40, "unwrittenRecords": 40, "evictedRecords": 0, "dropEvents": 40}},
		{name: "3 unwritten records, then a record that lands", unwritten: 3, landed: true,
			want: map[string]float64{"droppedRecords": 3, "unwrittenRecords": 3, "evictedRecords": 0, "dropEvents": 3}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.unwritten > 0 && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
				t.Skip("a read-only mode stops writes into a folder only on Linux and macOS")
			}
			if row.unwritten > 0 && os.Getuid() == 0 {
				t.Skip("root writes into a read-only folder")
			}
			r := newCredRig(t)
			r.enroll(alice)
			if _, err := r.start(alice, "w1"); err != nil {
				t.Fatal(err)
			}
			a := r.s.account(alice.UID)
			lost := 7
			var first, last time.Time
			if row.unwritten > 0 {
				lost = row.unwritten
				if err := os.Chmod(a.dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(a.dir, 0o700) }) // #nosec G302 -- a test's own folder
				for i := range row.unwritten {
					r.clock.Advance(time.Second)
					if i == 0 {
						first = r.clock.Now()
					}
					last = r.clock.Now()
					if r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow", "command": "ls"}) == nil {
						t.Fatalf("positive control: record %d landed in a folder that refuses writes", i+1)
					}
				}
				if got := r.s.Status(alice).Spool.Dropped; got != row.unwritten {
					t.Fatalf("status dropped = %d while the folder refuses writes, want the %d records counted in memory", got, row.unwritten)
				}
				if st := spool.Dropped(a.dir); st.Events != 0 {
					t.Fatalf("the ledger counts %+v in a folder that refuses writes", st)
				}
			}
			if row.refused {
				r.srv.with(func() { r.srv.auditFail = http.StatusInternalServerError })
			}
			if row.ledger != "" {
				if err := os.WriteFile(filepath.Join(a.dir, spool.DroppedMarkerName), []byte(row.ledger), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.unwritten > 0 {
				if err := os.Chmod(a.dir, 0o700); err != nil { // #nosec G302 -- a test's own folder
					t.Fatal(err)
				}
			}
			if row.landed {
				if err := r.s.Record(alice, "straza.audit.tool", map[string]any{"session": "s", "effect": "allow"}); err != nil {
					t.Fatal(err)
				}
			}
			if row.refused {
				a.kickDrain()
				waitFor(t, "the refused report", func() bool { return r.s.Status(alice).Spool.LastError != "" })
				if got := r.s.Status(alice).Spool.Dropped; got != lost {
					t.Fatalf("status dropped = %d after a refused report, want all %d records counted once", got, lost)
				}
				if row.unwritten > 0 {
					if st := spool.Dropped(a.dir); st.Unwritten != row.unwritten {
						t.Fatalf("the ledger counts %d unwritten records after the refused report, want the %d it took before the upload", st.Unwritten, row.unwritten)
					}
				}
				r.srv.with(func() { r.srv.auditFail = 0 })
			}
			a.kickDrain()
			waitFor(t, "the report taken and the ledger cleared", func() bool {
				st := r.s.Status(alice).Spool
				return st.Dropped == 0 && st.Pending == 0 && st.LastError == "" && !st.LastDrain.IsZero()
			})
			want := 1
			if row.landed {
				want = 2
			}
			r.srv.with(func() {
				if r.srv.batches != want {
					t.Errorf("strazad took %d records, want %d with the one loss record", r.srv.batches, want)
				}
			})
			losses, tries := lossUploads(r)
			if len(losses) != 1 || tries == 0 || (row.refused && tries < 2) {
				t.Fatalf("loss records under %d ids in %d uploads, want one id, sent once per try", len(losses), tries)
			}
			for _, data := range losses {
				for k, v := range row.want {
					if data[k] != v {
						t.Errorf("loss record %s = %v, want %v", k, data[k], v)
					}
				}
				sum := 0.0
				for _, k := range []string{"oversizeRecords", "evictedRecords", "refusedCalls", "unwrittenRecords"} {
					n, _ := data[k].(float64)
					sum += n
				}
				if data["droppedRecords"] != sum {
					t.Errorf("droppedRecords = %v, want the sum of the four kinds %v", data["droppedRecords"], sum)
				}
				if row.unwritten > 0 && (data["firstDrop"] != first.UTC().Format(time.RFC3339) || data["lastDrop"] != last.UTC().Format(time.RFC3339)) {
					t.Errorf("loss record from %v to %v, want the first unwritten record at %s and the last at %s",
						data["firstDrop"], data["lastDrop"], first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339))
				}
			}
		})
	}
}

// lossUploads returns the data of every loss record r's service sent to
// strazad, by record id, and how many times it sent one.
func lossUploads(r *credRig) (map[string]map[string]any, int) {
	losses, tries := map[string]map[string]any{}, 0
	for _, line := range r.sent.carrying("/v1/audit/batch") {
		var body struct {
			Events []struct {
				ID   string         `json:"id"`
				Data map[string]any `json:"data"`
			} `json:"events"`
		}
		if i := strings.Index(line, `{"events"`); i < 0 || json.Unmarshal([]byte(line[i:]), &body) != nil {
			continue
		}
		for _, ev := range body.Events {
			if ev.Data["event"] == spool.LossEvent {
				losses[ev.ID] = ev.Data
				tries++
			}
		}
	}
	return losses, tries
}

// TestCredUnwrittenCountMovesOnce pins the count of records the spool could
// not take while records keep failing on many goroutines, drains keep moving
// the count into the loss ledger and status keeps reading it. Status never
// counts less than it counted before or more than failed, and in the end the
// memory and the ledger hold every failure once. A ledger that refuses every
// move keeps the whole count in memory.
func TestCredUnwrittenCountMovesOnce(t *testing.T) {
	rows := []struct {
		name     string
		readOnly bool
	}{
		{"the ledger takes every move", false},
		{"the ledger refuses every move", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.readOnly && (runtime.GOOS != "linux" && runtime.GOOS != "darwin" || os.Getuid() == 0) {
				t.Skip("a read-only mode stops writes into a folder only on Linux and macOS, and not for root")
			}
			dir := t.TempDir()
			a := &account{dir: dir, spool: spool.NewSpool(filepath.Join(dir, spoolFile))}
			if row.readOnly {
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // #nosec G302 -- a test's own folder
			}
			const workers, each = 8, 200
			stop := make(chan struct{})
			var bg sync.WaitGroup
			bg.Add(2)
			go func() {
				defer bg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						a.moveUnwritten()
					}
				}
			}()
			go func() {
				defer bg.Done()
				seen := 0
				for {
					select {
					case <-stop:
						return
					default:
					}
					got := a.spoolStatus("").Dropped
					if got < seen || got > workers*each {
						t.Errorf("status counted %d after %d, of %d failures in all", got, seen, workers*each)
						return
					}
					seen = got
				}
			}()
			var wg sync.WaitGroup
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for range each {
						a.unwritten.add(time.Now())
					}
				}()
			}
			wg.Wait()
			close(stop)
			bg.Wait()
			a.moveUnwritten()
			ledger := spool.Dropped(dir).Unwritten
			a.unwritten.mu.Lock()
			held := a.unwritten.n
			a.unwritten.mu.Unlock()
			if ledger+held != workers*each || (row.readOnly && ledger != 0) || (!row.readOnly && held != 0) {
				t.Fatalf("the ledger holds %d and memory %d, want %d in all", ledger, held, workers*each)
			}
		})
	}
}

// TestCredRefusedCallReachesStrazad pins the credential half of a refused
// call's note: it lands in the caller's loss ledger, status counts it, and
// the next drain's loss record carries it.
func TestCredRefusedCallReachesStrazad(t *testing.T) {
	r := newCredRig(t)
	r.enroll(alice)
	if _, err := r.start(alice, "w1"); err != nil {
		t.Fatal(err)
	}
	r.srv.with(func() { r.srv.auditFail = http.StatusInternalServerError })
	r.s.NoteRefused(alice, "capture")
	r.s.NoteRefused(alice, "decide")
	waitFor(t, "the refused report", func() bool { return r.s.Status(alice).Spool.LastError != "" })
	if got := r.s.Status(alice).Spool.Dropped; got != 2 {
		t.Fatalf("status dropped = %d, want the 2 refused calls", got)
	}
	r.srv.with(func() { r.srv.auditFail = 0 })
	a := r.s.account(alice.UID)
	waitFor(t, "every note reported", func() bool {
		a.kickDrain()
		st := r.s.Status(alice).Spool
		return st.Dropped == 0 && st.LastError == "" && !st.LastDrain.IsZero()
	})
	// A retry resends a report under the same id, so the sum runs over ids.
	refused := map[string]float64{}
	for _, line := range r.sent.carrying("/v1/audit/batch") {
		var body struct {
			Events []struct {
				ID   string         `json:"id"`
				Data map[string]any `json:"data"`
			} `json:"events"`
		}
		if i := strings.Index(line, `{"events"`); i < 0 || json.Unmarshal([]byte(line[i:]), &body) != nil {
			continue
		}
		for _, ev := range body.Events {
			if ev.Data["event"] == spool.LossEvent {
				refused[ev.ID], _ = ev.Data["refusedCalls"].(float64)
			}
		}
	}
	total := 0.0
	for _, n := range refused {
		total += n
	}
	if total != 2 {
		t.Fatalf("refused calls reported = %v, want the 2 notes", refused)
	}
}
