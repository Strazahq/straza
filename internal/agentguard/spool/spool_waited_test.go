package spool

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSpoolWaitedInTheLedger pins the ledger lines of records EnforceCap
// dropped, which takes no failed upload, alone and beside files that a
// failed upload cost, before and after a compaction. Earlier clients read
// them as records of evicted files with the same total, and the loss record
// carries them in evictedFiles and evictedRecords.
func TestSpoolWaitedInTheLedger(t *testing.T) {
	const at = "2026-12-21T10:00:00Z dropped "
	failed := at + "2 parked file(s) holding 9 record(s) over the 33554432-byte spool cap\n"
	waited := at + "1 parked file(s) holding 7 record(s) that waited at the spool cap\n"
	rows := []struct {
		name                                             string
		raw                                              string
		events, files, records, waitedFiles, waitedCount int
	}{
		{"one segment", waited, 1, 1, 7, 1, 7},
		{"three segments", waited + waited + waited, 3, 3, 21, 3, 21},
		{"beside files a failed upload cost", failed + waited, 2, 3, 16, 1, 7},
		{"files a failed upload cost alone", failed, 1, 2, 9, 0, 0},
		{"a line that names both kinds", at + "2 parked file(s) holding 9 record(s) and 1 parked file(s) holding 7 record(s) that waited at the spool cap spanning 2 drop event(s)\n", 2, 3, 16, 1, 7},
		{"the words with no count", at + "record(s) that waited at the spool cap\n", 1, 0, 0, 0, 0},
		{"a negative count is not read", at + "-1 parked file(s) holding -7 record(s) that waited at the spool cap\n", 1, 0, 0, 0, 0},
	}
	for _, row := range rows {
		for _, compact := range []bool{false, true} {
			name := row.name
			if compact {
				name += ", compacted"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, DroppedMarkerName)
				if err := os.WriteFile(path, []byte(row.raw), 0o600); err != nil {
					t.Fatal(err)
				}
				if compact {
					claim := path + DroppedCompactingSuffix + "test"
					if err := os.Rename(path, claim); err != nil {
						t.Fatal(err)
					}
					foldOneClaim(path, claim)
				}
				raw, err := os.ReadFile(path)
				if err != nil || compact != strings.Contains(string(raw), "[compacted]") {
					t.Fatalf("ledger %q, %v; want it compacted %v", raw, err, compact)
				}
				st := ParseDroppedMarker(raw)
				if st.Events != row.events || st.Files != row.files || st.FileRecords != row.records || st.WaitedFiles != row.waitedFiles || st.WaitedRecords != row.waitedCount {
					t.Fatalf("%q reads as %+v, want %d events, %d files with %d records, of them %d with %d that waited",
						raw, st, row.events, row.files, row.records, row.waitedFiles, row.waitedCount)
				}
				downgraded(t, raw, st)
				srv := &orderedServer{}
				if _, err := NewSpool(filepath.Join(dir, "spool.jsonl")).Drain(context.Background(), srv, "tok"); err != nil {
					t.Fatal(err)
				}
				ce, ok := lossOf(t, srv.accepted[0][0])
				if !ok || ce.Data["evictedFiles"] != float64(row.files) || ce.Data["evictedRecords"] != float64(row.records) || ce.Data["droppedRecords"] != float64(row.records) {
					t.Fatalf("loss record = %s, want %d files with %d records", srv.accepted[0][0], row.files, row.records)
				}
			})
		}
	}
}
