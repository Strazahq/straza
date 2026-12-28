package spool

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestParseDroppedMarker pins the audit-dropped marker grammar: every line
// noteDropped ever wrote (plain and compacted) parses back into totals, and a
// foreign line degrades to "one drop event, unknown size" instead of being
// silently ignored: the marker exists to make loss visible, so an
// unparseable line must still count as loss. A parked-file line that does
// not count its records counts each file as one record.
func TestParseDroppedMarker(t *testing.T) {
	ts1 := "2026-07-29T10:00:00Z"
	ts2 := "2026-07-30T04:05:06Z"
	cases := []struct {
		name        string
		raw         string
		events      int
		records     int
		files       int
		fileRecords int
		first, last string // RFC3339, "" = zero time
		lastLine    string
	}{
		{"empty", "", 0, 0, 0, 0, "", "", ""},
		{"blank lines only", "\n\n", 0, 0, 0, 0, "", "", ""},
		{"oversize records",
			ts1 + " dropped 5 oversize record(s)\n",
			1, 5, 0, 0, ts1, ts1, ts1 + " dropped 5 oversize record(s)"},
		{"parked files with cap bytes not miscounted",
			ts1 + " dropped 2 parked file(s) over the 30720-byte spool cap\n",
			1, 0, 2, 2, ts1, ts1, ts1 + " dropped 2 parked file(s) over the 30720-byte spool cap"},
		{"parked files that count their records",
			ts1 + " dropped 2 parked file(s) holding 17 record(s) over the 30720-byte spool cap\n",
			1, 0, 2, 17, ts1, ts1, ts1 + " dropped 2 parked file(s) holding 17 record(s) over the 30720-byte spool cap"},
		{"mixed lines sum and the last line wins",
			ts1 + " dropped 2 parked file(s) over the 30720-byte spool cap\n" +
				ts2 + " dropped 1 oversize record(s)\n",
			2, 1, 2, 2, ts1, ts2, ts2 + " dropped 1 oversize record(s)"},
		{"compacted summary line carries its event span",
			ts2 + " dropped 7 oversize record(s) and 3 parked file(s) spanning 9 drop event(s) [compacted]\n",
			9, 7, 3, 3, ts2, ts2, ts2 + " dropped 7 oversize record(s) and 3 parked file(s) spanning 9 drop event(s) [compacted]"},
		{"compacted summary with records and its first drop",
			ts2 + " dropped 7 oversize record(s) and 3 parked file(s) holding 40 record(s) spanning 9 drop event(s) since " + ts1 + " [compacted]\n",
			9, 7, 3, 40, ts1, ts2, ts2 + " dropped 7 oversize record(s) and 3 parked file(s) holding 40 record(s) spanning 9 drop event(s) since " + ts1 + " [compacted]"},
		{"compacted summary plus later plain lines",
			ts1 + " dropped 7 oversize record(s) and 3 parked file(s) spanning 9 drop event(s) [compacted]\n" +
				ts2 + " dropped 4 parked file(s) over the 33554432-byte spool cap\n",
			10, 7, 7, 7, ts1, ts2, ts2 + " dropped 4 parked file(s) over the 33554432-byte spool cap"},
		{"foreign line still counts as one drop event",
			"something ate the spool\n",
			1, 0, 0, 0, "", "", "something ate the spool"},
		{"out-of-order times keep the newest and the oldest",
			ts2 + " dropped 1 oversize record(s)\n" +
				ts1 + " dropped 1 oversize record(s)\n",
			2, 2, 0, 0, ts1, ts2, ts1 + " dropped 1 oversize record(s)"},
	}
	at := func(s string) time.Time {
		if s == "" {
			return time.Time{}
		}
		ts, _ := time.Parse(time.RFC3339, s)
		return ts
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := ParseDroppedMarker([]byte(tc.raw))
			if st.Events != tc.events || st.Records != tc.records || st.Files != tc.files || st.FileRecords != tc.fileRecords {
				t.Fatalf("events/records/files/fileRecords = %d/%d/%d/%d, want %d/%d/%d/%d",
					st.Events, st.Records, st.Files, st.FileRecords, tc.events, tc.records, tc.files, tc.fileRecords)
			}
			if !st.First.Equal(at(tc.first)) || !st.Last.Equal(at(tc.last)) {
				t.Fatalf("first/last = %v/%v, want %s/%s", st.First, st.Last, tc.first, tc.last)
			}
			if st.LastLine != tc.lastLine {
				t.Fatalf("lastLine = %q, want %q", st.LastLine, tc.lastLine)
			}
		})
	}
}

// TestParseDroppedMarkerUnwritten pins the ledger grammar of records the
// service could not write to its spool, alone and in a compacted summary,
// and what an older client reads in the same lines: it has no unwritten
// kind, so it must count them as records of evicted files, with the same
// total, events and times, and lose no count on a downgrade.
func TestParseDroppedMarkerUnwritten(t *testing.T) {
	ts1 := "2026-11-26T10:00:00Z"
	ts2 := "2026-11-26T10:05:00Z"
	cases := []struct {
		name                                             string
		raw                                              string
		events, records, fileRecords, refused, unwritten int
		first, last                                      string
	}{
		{"unwritten records with their first drop",
			ts2 + " dropped 40 record(s) unwritten to the spool spanning 40 drop event(s) since " + ts1 + "\n",
			40, 0, 0, 0, 40, ts1, ts2},
		{"compacted summary with all four kinds",
			ts2 + " dropped 1 oversize record(s) and 2 parked file(s) holding 11 record(s) and 3 refused call(s) and 40 record(s) unwritten spanning 46 drop event(s) since " + ts1 + " [compacted]\n",
			46, 1, 11, 3, 40, ts1, ts2},
		{"compacted summary of an older client",
			ts2 + " dropped 1 oversize record(s) and 2 parked file(s) holding 11 record(s) and 3 refused call(s) spanning 6 drop event(s) since " + ts1 + " [compacted]\n",
			6, 1, 11, 3, 0, ts1, ts2},
		{"unwritten records beside an evicted file",
			ts1 + " dropped 2 parked file(s) holding 9 record(s) over the 33554432-byte spool cap\n" +
				ts2 + " dropped 4 record(s) unwritten to the spool spanning 4 drop event(s) since " + ts1 + "\n",
			5, 0, 9, 0, 4, ts1, ts2},
		{"a record count at the end of a line",
			ts1 + " dropped 1 parked file(s) holding 5 record(s)\n",
			1, 0, 5, 0, 0, ts1, ts1},
		{"a negative unwritten count is not read",
			ts1 + " dropped -40 record(s) unwritten to the spool spanning -40 drop event(s) since " + ts1 + "\n",
			1, 0, 0, 0, 0, ts1, ts1},
		{"the unwritten word with no count",
			ts1 + " dropped record(s) unwritten\n",
			1, 0, 0, 0, 0, ts1, ts1},
	}
	at := func(s string) time.Time {
		ts, _ := time.Parse(time.RFC3339, s)
		return ts
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := ParseDroppedMarker([]byte(tc.raw))
			if st.Events != tc.events || st.Records != tc.records || st.FileRecords != tc.fileRecords || st.Refused != tc.refused || st.Unwritten != tc.unwritten {
				t.Fatalf("events/oversize/fileRecords/refused/unwritten = %d/%d/%d/%d/%d, want %d/%d/%d/%d/%d",
					st.Events, st.Records, st.FileRecords, st.Refused, st.Unwritten, tc.events, tc.records, tc.fileRecords, tc.refused, tc.unwritten)
			}
			if !st.First.Equal(at(tc.first)) || !st.Last.Equal(at(tc.last)) {
				t.Fatalf("first/last = %v/%v, want %s/%s", st.First, st.Last, tc.first, tc.last)
			}
			older := olderParseDroppedMarker([]byte(tc.raw))
			if older.Lost() != st.Lost() || older.Events != st.Events || older.FileRecords != st.FileRecords+st.Unwritten ||
				!older.First.Equal(st.First) || !older.Last.Equal(st.Last) {
				t.Fatalf("an older client reads %+v, want the %d lost records of %+v with the unwritten ones as records of evicted files",
					older, st.Lost(), st)
			}
		})
	}
}

// olderParseDroppedMarker is ParseDroppedMarker as clients before the
// unwritten kind run it, kept unchanged so a test can read the current
// ledger lines as a downgraded client does.
func olderParseDroppedMarker(raw []byte) DroppedStats {
	var st DroppedStats
	seen := func(ts time.Time) {
		if st.First.IsZero() || ts.Before(st.First) {
			st.First = ts
		}
		if ts.After(st.Last) {
			st.Last = ts
		}
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		st.LastLine = line
		fields := strings.Fields(line)
		if ts, err := time.Parse(time.RFC3339, fields[0]); err == nil {
			seen(ts)
		}
		lineEvents, files, fileRecords, counted := 1, 0, 0, false
		for i, f := range fields[:len(fields)-1] {
			next := fields[i+1]
			if f == "since" {
				if ts, err := time.Parse(time.RFC3339, next); err == nil {
					seen(ts)
				}
				continue
			}
			n, err := strconv.Atoi(f)
			if err != nil || n < 0 {
				continue
			}
			switch {
			case strings.HasPrefix(next, "oversize"):
				st.Records += n
			case strings.HasPrefix(next, "parked"):
				files += n
			case strings.HasPrefix(next, "record"):
				fileRecords, counted = fileRecords+n, true
			case strings.HasPrefix(next, "refused"):
				st.Refused += n
			case strings.HasPrefix(next, "drop"):
				lineEvents = max(n, 1)
			}
		}
		if !counted {
			fileRecords = files
		}
		st.Events += lineEvents
		st.Files += files
		st.FileRecords += fileRecords
	}
	return st
}

// TestCompactionKeepsRecordsAndFirstDrop pins what a compacted summary
// carries beyond the counts: the records in evicted files and the time of
// the first drop, so a loss record sent after a compaction still names the
// whole loss and its whole time range.
func TestCompactionKeepsRecordsAndFirstDrop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DroppedMarkerName)
	claim := path + DroppedCompactingSuffix + "test"
	if err := os.WriteFile(claim,
		[]byte("2026-07-29T10:00:00Z dropped 2 oversize record(s)\n"+
			"2026-07-29T11:00:00Z dropped 3 parked file(s) holding 30 record(s) over the 512-byte spool cap\n"+
			"2026-07-29T12:00:00Z dropped 1 parked file(s) over the 512-byte spool cap\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	foldOneClaim(path, claim)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st := ParseDroppedMarker(raw)
	first, _ := time.Parse(time.RFC3339, "2026-07-29T10:00:00Z")
	last, _ := time.Parse(time.RFC3339, "2026-07-29T12:00:00Z")
	if st.Records != 2 || st.Files != 4 || st.FileRecords != 31 || st.Events != 3 || !st.First.Equal(first) || !st.Last.Equal(last) {
		t.Fatalf("folded ledger %q parsed to %+v, want 2 oversize, 4 files holding 31 records, 3 events, 10:00 to 12:00", raw, st)
	}
}

// TestNoteDroppedCompactionBoundsMarker pins the marker's own bound: a box
// that stays over the spool cap appends one line per drain, and the marker
// must not become its own unbounded file. Past markerCompactBytes it folds
// into one summary line that PRESERVES the running totals; bounding the file
// must never shrink the evidence of how much audit was lost.
func TestNoteDroppedCompactionBoundsMarker(t *testing.T) {
	old := markerCompactBytes
	markerCompactBytes = 512
	t.Cleanup(func() { markerCompactBytes = old })

	dir := t.TempDir()
	for i := 0; i < 100; i++ {
		noteDropped(dir, "1 oversize record(s)")
	}
	raw, err := os.ReadFile(filepath.Join(dir, DroppedMarkerName))
	if err != nil {
		t.Fatalf("marker missing after drops: %v", err)
	}
	if int64(len(raw)) > 2*markerCompactBytes {
		t.Fatalf("marker grew to %d bytes despite the %d-byte compaction bound", len(raw), markerCompactBytes)
	}
	st := ParseDroppedMarker(raw)
	if st.Records != 100 || st.Events != 100 {
		t.Fatalf("totals after compaction = %d record(s) / %d event(s), want 100/100 (compaction lost evidence)", st.Records, st.Events)
	}
	if st.Last.IsZero() {
		t.Fatal("last-drop time lost in compaction")
	}
	if !strings.Contains(string(raw), "[compacted]") {
		t.Fatalf("marker over the bound never compacted: %q", raw)
	}
	claims, _ := filepath.Glob(filepath.Join(dir, DroppedMarkerName) + DroppedCompactingSuffix + "*")
	if len(claims) != 0 {
		t.Fatalf("compaction left claim files behind: %v", claims)
	}
}

// TestCompactionClaimPreservesRacingAppend pins the no-truncation contract
// under the cross-process interleave that would otherwise erase evidence: compaction
// CLAIMS the oversized marker by atomic rename, so an appender either landed
// before the rename (inside the claim, counted by its summary) or O_CREATEs
// a fresh live marker whose line survives beside the appended summary. No
// interleaving may lose a line; compaction never truncates the live path.
func TestCompactionClaimPreservesRacingAppend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DroppedMarkerName)
	if err := os.WriteFile(path,
		[]byte("2026-07-29T10:00:00Z dropped 2 oversize record(s)\n"+
			"2026-07-29T11:00:00Z dropped 3 parked file(s) over the 512-byte spool cap\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	claim := path + DroppedCompactingSuffix + "test"
	if err := os.Rename(path, claim); err != nil { // the compactor's claim
		t.Fatal(err)
	}
	// A racing appender in another process lands AFTER the claim: O_APPEND|
	// O_CREATE recreates the live marker (the raw write noteDropped does).
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	racing := "2026-07-30T04:05:06Z dropped 4 oversize record(s)\n"
	if _, err := f.WriteString(racing); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	foldOneClaim(path, claim)

	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Fatalf("claim not removed after fold: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), strings.TrimSuffix(racing, "\n")) {
		t.Fatalf("racing append lost by the fold: %q", raw)
	}
	st := ParseDroppedMarker(raw)
	if st.Records != 6 || st.Files != 3 || st.Events != 3 {
		t.Fatalf("fold totals = %d records / %d files / %d events, want 6/3/3 (claimed + racing)", st.Records, st.Files, st.Events)
	}
}

// writeParkedFiles writes parked spool files of size bytes each into dir,
// mtimes oldest-first in slice order, returning their paths.
func writeParkedFiles(t *testing.T, dir string, names []string, size int) []string {
	t.Helper()
	now := time.Now()
	var paths []string
	for i, name := range names {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(strings.Repeat("x", size-1)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(time.Duration(i-len(names)) * time.Hour)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

// TestEnforceSpoolCapCountsOnlyRealRemovals pins the accounting rule: a
// "dropped" parked file is one THIS process's os.Remove actually discarded.
// A refused removal (a Windows handle holding the file) means the file
// SURVIVED: it stays parked for the next drain and is never counted;
// IsNotExist means a concurrent drainer already discarded (and
// counted) it: gone, but not this process's drop. The marker exists to make
// real loss visible, and counting survivors would turn the doctor
// audit-dropped check into false FAILs.
func TestEnforceSpoolCapCountsOnlyRealRemovals(t *testing.T) {
	names := []string{"audit-pending-aaa.jsonl", "audit-pending-bbb.jsonl", "audit-pending-ccc.jsonl"}
	lockErr := func(p string) error {
		return &fs.PathError{Op: "remove", Path: p, Err: errors.New("sharing violation")}
	}
	cases := []struct {
		name      string
		remove    func(oldest string) func(string) error // nil = real os.Remove
		wantFiles int                                    // marker total: files actually dropped
		wantKept  []string                               // parked files left on disk, in name order
	}{
		{"every removal real: both evictions counted", nil, 2,
			[]string{"audit-pending-ccc.jsonl"}},
		{"locked file survives: uncounted and still drained",
			func(oldest string) func(string) error {
				return func(p string) error {
					if p == oldest {
						return lockErr(p)
					}
					return os.Remove(p)
				}
			}, 1,
			[]string{"audit-pending-aaa.jsonl", "audit-pending-ccc.jsonl"}},
		{"already removed by a concurrent drainer: not this process's drop",
			func(oldest string) func(string) error {
				return func(p string) error {
					if p == oldest {
						_ = os.Remove(p)
						return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
					}
					return os.Remove(p)
				}
			}, 1,
			[]string{"audit-pending-ccc.jsonl"}},
		{"no removal succeeds: no loss recorded at all",
			func(string) func(string) error {
				return func(p string) error { return lockErr(p) }
			}, 0,
			names},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldCap := maxSpoolBytes
			maxSpoolBytes = 30 << 10
			t.Cleanup(func() { maxSpoolBytes = oldCap })
			dir := t.TempDir()
			paths := writeParkedFiles(t, dir, names, 20<<10) // 60 KiB over a 30 KiB cap
			if tc.remove != nil {
				oldRm := removeSpoolFile
				removeSpoolFile = tc.remove(paths[0])
				t.Cleanup(func() { removeSpoolFile = oldRm })
			}

			NewSpool(filepath.Join(dir, "spool.jsonl")).enforceSpoolCap(paths, 0, false)

			var keptNames []string
			for _, p := range paths {
				if _, err := os.Stat(p); err == nil {
					keptNames = append(keptNames, filepath.Base(p))
				}
			}
			if strings.Join(keptNames, " ") != strings.Join(tc.wantKept, " ") {
				t.Fatalf("kept = %v, want %v", keptNames, tc.wantKept)
			}
			marker, err := os.ReadFile(filepath.Join(dir, DroppedMarkerName))
			if tc.wantFiles == 0 {
				if !os.IsNotExist(err) {
					t.Fatalf("no file was discarded, yet loss was recorded: %v %q", err, marker)
				}
				return
			}
			if err != nil {
				t.Fatalf("dropped marker missing: %v", err)
			}
			if st := ParseDroppedMarker(marker); st.Files != tc.wantFiles || st.Events != 1 {
				t.Fatalf("parsed marker = %+v, want %d file(s) / 1 event", st, tc.wantFiles)
			}
		})
	}
}

// TestSpoolLockedFileNotCountedAndDrainsNextPass pins the end-to-end case of
// a parked file whose removal fails (Windows: an open handle survives
// os.Remove) while its records are still on disk and upload fine. Nothing
// about it is counted: it stays in the drain list, its records reach the server, and the
// file simply retries removal on a later pass (re-uploads dedupe by CE id):
// zero loss AND zero false loss reports.
func TestSpoolLockedFileNotCountedAndDrainsNextPass(t *testing.T) {
	shrinkChunks(t, 3<<20, 1000, 30<<10)
	dir := t.TempDir()
	spool := NewSpool(filepath.Join(dir, "spool.jsonl"))

	// Two 20 KiB parked files over the 30 KiB cap, which a drain whose uploads land never applies.
	names := []string{"audit-pending-old.jsonl", "audit-pending-new.jsonl"}
	now := time.Now()
	for i, name := range names {
		var b strings.Builder
		for j := 0; j < 10; j++ {
			b.WriteString(spoolLineOfLen(t, name+"-"+strconv.Itoa(j), 2<<10))
			b.WriteString("\n")
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(time.Duration(i-2) * time.Hour)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(dir, names[0])
	oldRm := removeSpoolFile
	removeSpoolFile = func(p string) error {
		if p == locked {
			return &fs.PathError{Op: "remove", Path: p, Err: errors.New("sharing violation")}
		}
		return os.Remove(p)
	}
	t.Cleanup(func() { removeSpoolFile = oldRm })

	srv := &captureBatchServer{ids: map[string]bool{}}

	n, err := spool.Drain(context.Background(), srv, "tok")
	if err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if n != 20 || len(srv.ids) != 20 {
		t.Fatalf("drained %d, server saw %d unique, want 20/20 (the locked file must still upload)", n, len(srv.ids))
	}
	if _, err := os.Stat(locked); err != nil {
		t.Fatalf("locked file should have survived its refused removal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, DroppedMarkerName)); !os.IsNotExist(err) {
		t.Fatalf("a file that survived was recorded as dropped (marker stat err = %v)", err)
	}
	if p, _ := spool.Pending(); p != 10 {
		t.Fatalf("pending = %d, want 10 (the surviving file's records)", p)
	}

	// The lock clears; the next pass delivers and removes it, still no drop.
	removeSpoolFile = oldRm
	n, err = spool.Drain(context.Background(), srv, "tok")
	if err != nil || n != 10 {
		t.Fatalf("next-pass drain = %d, %v; want 10", n, err)
	}
	if len(srv.ids) != 20 {
		t.Fatalf("server unique ids = %d, want 20 (re-upload dedupes)", len(srv.ids))
	}
	if p, _ := spool.Pending(); p != 0 {
		t.Fatalf("pending after next pass = %d, want 0", p)
	}
	if _, err := os.Stat(filepath.Join(dir, DroppedMarkerName)); !os.IsNotExist(err) {
		t.Fatalf("delivered audit ended up recorded as dropped (marker stat err = %v)", err)
	}
}

// TestSpoolConcurrentDrainerRemovalNotDoubleCounted: two drainers can
// legally drain the same parked file (Drain's documented model). The loser's
// os.Remove sees IsNotExist: the winner's pass uploaded the same records and
// its removal did the oversize accounting. The loser must record NOTHING, or
// every oversize drop near a drain race is counted twice.
func TestSpoolConcurrentDrainerRemovalNotDoubleCounted(t *testing.T) {
	shrinkChunks(t, 4<<10, 1000, 32<<20)
	dir := t.TempDir()
	spool := NewSpool(filepath.Join(dir, "spool.jsonl"))
	target := filepath.Join(dir, "audit-pending-race.jsonl")
	content := spoolLineOfLen(t, "big", 8<<10) + "\n" + // oversize for a 4 KiB chunk
		spoolLineOfLen(t, "g1", 64) + "\n" + spoolLineOfLen(t, "g2", 64) + "\n"
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	oldRm := removeSpoolFile
	removeSpoolFile = func(p string) error {
		if p == target { // the winning drainer got here between our upload and our remove
			_ = os.Remove(p)
			return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
		}
		return os.Remove(p)
	}
	t.Cleanup(func() { removeSpoolFile = oldRm })

	srv := &captureBatchServer{ids: map[string]bool{}}

	n, err := spool.Drain(context.Background(), srv, "tok")
	if err != nil || n != 2 {
		t.Fatalf("Drain = %d, %v; want 2 uploads and no error", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, DroppedMarkerName)); !os.IsNotExist(err) {
		t.Fatalf("losing drainer recorded the winner's drop too (marker stat err = %v)", err)
	}
	if p, _ := spool.Pending(); p != 0 {
		t.Fatalf("pending = %d, want 0", p)
	}
}

// TestStaleClaimFoldedOnNextDrop pins crash resilience: a claim orphaned by
// a crash between the rename and the summary append is folded back into the
// live marker on the next drop: the ledger reappears instead of rotting in
// a file only doctor reads.
func TestStaleClaimFoldedOnNextDrop(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DroppedMarkerName)
	claim := path + DroppedCompactingSuffix + "crashed"
	if err := os.WriteFile(claim,
		[]byte("2026-07-29T10:00:00Z dropped 1 oversize record(s)\n"+
			"2026-07-29T11:00:00Z dropped 2 parked file(s) over the 512-byte spool cap\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	noteDropped(dir, "5 oversize record(s)")

	claims, _ := filepath.Glob(path + DroppedCompactingSuffix + "*")
	if len(claims) != 0 {
		t.Fatalf("stale claim not folded: %v", claims)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st := ParseDroppedMarker(raw)
	if st.Records != 6 || st.Files != 2 || st.Events != 3 {
		t.Fatalf("totals after recovery = %d records / %d files / %d events, want 6/2/3", st.Records, st.Files, st.Events)
	}
}
