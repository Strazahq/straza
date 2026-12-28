package spool

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// throttlingServer takes the first allow uploads and refuses the rest.
type throttlingServer struct {
	orderedServer
	allow int
}

func (s *throttlingServer) AuditBatch(ctx context.Context, tok string, events []json.RawMessage) (int, error) {
	if s.allow == 0 {
		return 0, errors.New("HTTP 429")
	}
	s.allow--
	return s.orderedServer.AuditBatch(ctx, tok, events)
}

// TestSpoolPartlyLandedSegment pins what the cap counts of a segment that
// takes several uploads, of which strazad took some: only the records that
// did not land, whether the failed drain or a later pass drops the segment
// and however many drains took a part. A segment that landed whole and
// could not be removed costs nothing. After a restart of the service nobody
// knows what landed, so every record of the segment counts.
func TestSpoolPartlyLandedSegment(t *testing.T) {
	const chunk = 5 // records in one upload
	rows := []struct {
		name    string
		allow   []int // uploads the server takes in each drain
		inDrain bool  // the last failed drain drops the segment, not a later pass
		locked  bool  // the first segment cannot be removed while the drains run
		restart bool  // a new service applies the cap
		landed  int   // records of the first segment that landed
		counted bool  // whether the ledger leaves the landed ones out
	}{
		{name: "one upload landed, then the cap", allow: []int{1}, landed: chunk, counted: true},
		{name: "one upload landed, and the failed drain drops it", allow: []int{1}, inDrain: true, landed: chunk, counted: true},
		{name: "two uploads landed, then one, then the cap", allow: []int{2, 1}, landed: 2 * chunk, counted: true},
		{name: "one upload landed, then two, then the cap", allow: []int{1, 2}, landed: 2 * chunk, counted: true},
		{name: "none landed", allow: []int{0}, counted: true},
		{name: "a segment that landed whole and could not be removed", allow: []int{3}, locked: true, landed: 12, counted: true},
		{name: "one upload landed, then a restart of the service", allow: []int{1}, restart: true, landed: chunk},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			shrinkSegments(t, 3<<10, 32<<10)
			shrinkChunks(t, 3<<10, chunk, 32<<10)
			dir := t.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			// Eight parked segments of 12 records, whose first and last upload
			// carry 5 and 2 records.
			for i := range 8 {
				var b []byte
				for j := range 12 {
					line, err := encodeCE("r"+strconv.Itoa(i*12+j), "straza.audit.tool", numbered(i*12+j, 50))
					if err != nil {
						t.Fatal(err)
					}
					b = append(append(b, line...), '\n')
				}
				if err := os.WriteFile(sp.path, b, 0o600); err != nil || !sp.park() {
					t.Fatalf("segment %d did not park: %v", i, err)
				}
			}
			const n = 8 * 12
			first, size := parkedFiles(dir)[0], sp.bytes()
			old := removeSpoolFile
			t.Cleanup(func() { removeSpoolFile = old })
			if row.locked {
				removeSpoolFile = func(p string) error {
					if p == first {
						return &fs.PathError{Op: "remove", Path: p, Err: errors.New("sharing violation")}
					}
					return os.Remove(p)
				}
			}
			srv := &throttlingServer{}
			for i, allow := range row.allow {
				srv.allow = allow
				if row.inDrain && i == len(row.allow)-1 {
					maxSpoolBytes = size - 1
				}
				if _, err := sp.Drain(context.Background(), srv, "tok"); err == nil {
					t.Fatal("positive control: the server took every upload")
				}
			}
			removeSpoolFile = old
			if !row.inDrain {
				if st := Dropped(dir); st.Events != 0 {
					t.Fatalf("ledger = %+v before the cap, want nothing", st)
				}
				if row.restart {
					sp = NewSpool(sp.path)
				}
				maxSpoolBytes = size - 1
				sp.EnforceCap()
			}
			if _, err := os.Stat(first); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("positive control: the cap left the oldest segment: %v", err)
			}
			got := map[int]bool{}
			for _, k := range accepted(t, &srv.orderedServer) {
				got[k] = true
			}
			if len(got) != row.landed {
				t.Fatalf("positive control: %d records landed, want %d", len(got), row.landed)
			}
			for _, k := range onDisk(t, sp) {
				got[k] = true
			}
			lost := n - len(got)
			want := lost
			if !row.counted {
				want += row.landed
			}
			if st := Dropped(dir); st.Lost() != want || (st.Events != 0) != (want > 0) {
				t.Fatalf("ledger = %+v, want %d lost, with %d of %d with neither strazad nor the disk", st, want, lost, n)
			}
			if len(sp.landed) != 0 {
				t.Fatalf("the spool still keeps a count for %v, want none for a file that is gone", sp.landed)
			}
		})
	}
}

// TestCountRecordsLeavesOutTheLanded pins the count of a file of which some
// records landed. One that cannot be read counts at least one record.
func TestCountRecordsLeavesOutTheLanded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit-pending-x.jsonl")
	if err := os.WriteFile(p, []byte("a\nb\nc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		name   string
		path   string
		landed int
		want   int
	}{
		{"none landed", p, 0, 3},
		{"two landed", p, 2, 1},
		{"all landed", p, 3, 0},
		{"a file that cannot be read", filepath.Dir(p), 2, 1},
	}
	for _, row := range rows {
		if got := countRecords(row.path, row.landed); got != row.want {
			t.Errorf("%s: countRecords = %d, want %d", row.name, got, row.want)
		}
	}
}
