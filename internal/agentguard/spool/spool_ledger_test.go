package spool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAppendWithinCapTellsTheCapApart pins the error of a capped append: a
// record the cap refuses returns ErrFull, and a write that fails under the
// cap returns an error that is not ErrFull, so the service can count the
// two apart.
func TestAppendWithinCapTellsTheCapApart(t *testing.T) {
	const capBytes = 4 << 10
	rows := []struct {
		name   string
		parked int64 // bytes a parked file already holds
		disk   bool  // the write fails as on a full disk
		err    bool
		full   bool
	}{
		{name: "under the cap", parked: 1 << 10},
		{name: "at the cap", parked: capBytes, err: true, full: true},
		{name: "a record that would pass the cap", parked: capBytes - 64, err: true, full: true},
		{name: "a write that fails under the cap", parked: 1 << 10, disk: true, err: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			shrinkChunks(t, 3<<20, 1000, capBytes)
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "audit-pending-a.jsonl"), []byte(strings.Repeat("x", int(row.parked)-1)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if row.disk {
				fillDisk(t, true)
			}
			err := NewSpool(filepath.Join(dir, "spool.jsonl")).AppendCEWithinCap("straza.audit.tool", toolRecord("ls", "deny", "s1", "snap"))
			if (err != nil) != row.err || errors.Is(err, ErrFull) != row.full {
				t.Fatalf("append = %v, want an error %v and ErrFull %v", err, row.err, row.full)
			}
		})
	}
}

// The sentences of a loss record's reason, as the tests compare them.
const (
	boundWords     = " because this user already had as many decide and capture calls running as it takes at once, or because the call was malformed or too large to read. A refused tool call was denied with no record, and a refused captured turn was never recorded."
	revokedFmt     = " It did not record %s, because the session was revoked before the text reached it. That text is not in the recording."
	failedWords    = " to its spool on this machine. A tool call whose record it could not write was decided with no record, and a captured turn it could not write was never recorded."
	fullFmt        = " Its spool on this machine was full, so it kept no record of %s that it denied while the session was revoked. None of those calls ran."
	closingToday   = " That audit is lost. Look for the gap in this user's other records, and check the Straza service log on that machine for failed uploads."
	closingFull    = ` That audit is lost. Look for the gap in this user's other records. The Straza service log on that machine has a line with "spool: full" for the time the spool filled.`
	closingRevoked = " That audit is lost. Look for the gap in this user's other records."
)

// TestLossReasonByKind pins the reason of a loss record for the records
// the spool refused at its cap and the captures refused in a revoked
// window, and for the records EnforceCap dropped, which takes no failed
// upload, alone and beside the other kinds. Each gets its own sentence, and
// the refused and unwritten sentences count only the others. A loss with a
// failed write or a file discarded after failed uploads closes by pointing
// at the failed uploads in the service log. Without those, one with
// records refused at the cap closes by pointing at the spool's line in the
// service log, and one with captures refused in a revoked window or with
// records EnforceCap dropped closes with no log to look at. A
// loss with none of these kinds keeps the sentences of the others.
func TestLossReasonByKind(t *testing.T) {
	head := func(lost string) string {
		return "The Straza background service on this machine lost " + lost + " of this user before they reached strazad."
	}
	first, _ := time.Parse(time.RFC3339, "2026-12-01T10:00:00Z")
	last, _ := time.Parse(time.RFC3339, "2026-12-01T10:05:00Z")
	oversize := " 1 was larger than one upload can carry or was not a whole record."
	files := " It discarded 1 unsent spool file holding 4 records because uploads failed while the unsent backlog passed the spool cap."
	bound := func(n string) string { return " It refused " + n + boundWords }
	failed := func(n string) string { return " It could not write " + n + failedWords }
	rows := []struct {
		name string
		st   DroppedStats
		want string
	}{
		{"one record refused at the cap",
			DroppedStats{Events: 1, Unwritten: 1, Full: 1},
			head("1 audit record") + strings.Replace(fullFmt, "%s", "1 tool call", 1) + closingFull},
		{"records refused at the cap alone",
			DroppedStats{Events: 3, Unwritten: 3, Full: 3, First: first, Last: last},
			"The Straza background service on this machine lost 3 audit records of this user before they reached strazad, between 2026-12-01T10:00:00Z and 2026-12-01T10:05:00Z." +
				strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingFull},
		{"records refused at the cap beside a failed write",
			DroppedStats{Events: 5, Unwritten: 5, Full: 3},
			head("5 audit records") + failed("2 records") + strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingToday},
		{"records refused at the cap beside a file discarded after failed uploads",
			DroppedStats{Events: 4, Files: 1, FileRecords: 4, Unwritten: 3, Full: 3},
			head("7 audit records") + files + strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingToday},
		{"records refused at the cap beside refused calls and an oversize record",
			DroppedStats{Events: 6, Records: 1, Refused: 2, Unwritten: 3, Full: 3},
			head("6 audit records") + oversize + bound("2 decide or capture calls") + strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingFull},
		{"one capture refused in a revoked window",
			DroppedStats{Events: 1, Refused: 1, RevokedCaptures: 1},
			head("1 audit record") + strings.Replace(revokedFmt, "%s", "1 prompt or reply", 1) + closingRevoked},
		{"captures refused in a revoked window beside refused calls",
			DroppedStats{Events: 5, Refused: 5, RevokedCaptures: 3},
			head("5 audit records") + bound("2 decide or capture calls") + strings.Replace(revokedFmt, "%s", "3 prompts or replies", 1) + closingRevoked},
		{"captures refused in a revoked window beside an oversize record",
			DroppedStats{Events: 3, Records: 1, Refused: 2, RevokedCaptures: 2},
			head("3 audit records") + oversize + strings.Replace(revokedFmt, "%s", "2 prompts or replies", 1) + closingRevoked},
		{"captures refused in a revoked window beside a failed write",
			DroppedStats{Events: 3, Refused: 2, RevokedCaptures: 2, Unwritten: 1},
			head("3 audit records") + strings.Replace(revokedFmt, "%s", "2 prompts or replies", 1) + failed("1 record") + closingToday},
		{"captures refused in a revoked window beside a file discarded after failed uploads",
			DroppedStats{Events: 3, Files: 1, FileRecords: 4, Refused: 2, RevokedCaptures: 2},
			head("6 audit records") + files + strings.Replace(revokedFmt, "%s", "2 prompts or replies", 1) + closingToday},
		{"captures refused in a revoked window beside records refused at the cap",
			DroppedStats{Events: 5, Refused: 2, RevokedCaptures: 2, Unwritten: 3, Full: 3},
			head("5 audit records") + strings.Replace(revokedFmt, "%s", "2 prompts or replies", 1) + strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingFull},
		{"every kind",
			DroppedStats{Events: 17, Records: 1, Files: 1, FileRecords: 4, Refused: 5, RevokedCaptures: 2, Unwritten: 7, Full: 3},
			head("17 audit records") + oversize + files + bound("3 decide or capture calls") + strings.Replace(revokedFmt, "%s", "2 prompts or replies", 1) +
				failed("4 records") + strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingToday},
		{"one record dropped at the cap with no failed upload",
			DroppedStats{Events: 1, Files: 1, FileRecords: 1, WaitedFiles: 1, WaitedRecords: 1},
			head("1 audit record") + waitedSentence(1) + closingRevoked},
		{"records dropped at the cap with no failed upload",
			DroppedStats{Events: 2, Files: 2, FileRecords: 40, WaitedFiles: 2, WaitedRecords: 40},
			head("40 audit records") + waitedSentence(40) + closingRevoked},
		{"records dropped at the cap before and after an upload failed",
			DroppedStats{Events: 3, Files: 3, FileRecords: 44, WaitedFiles: 2, WaitedRecords: 40},
			head("44 audit records") + files + waitedSentence(40) + closingToday},
		{"records dropped at the cap with no failed upload beside a failed write",
			DroppedStats{Events: 3, Files: 2, FileRecords: 40, WaitedFiles: 2, WaitedRecords: 40, Unwritten: 1},
			head("41 audit records") + waitedSentence(40) + failed("1 record") + closingToday},
		{"records dropped at the cap with no failed upload beside records refused at the cap",
			DroppedStats{Events: 5, Files: 2, FileRecords: 40, WaitedFiles: 2, WaitedRecords: 40, Unwritten: 3, Full: 3},
			head("43 audit records") + waitedSentence(40) + strings.Replace(fullFmt, "%s", "3 tool calls", 1) + closingFull},
		{"neither new kind reads as before",
			DroppedStats{Events: 7, Refused: 3, Unwritten: 4},
			head("7 audit records") + bound("3 decide or capture calls") + failed("4 records") + closingToday},
		{"refused calls alone read as before",
			DroppedStats{Events: 2, Refused: 2},
			head("2 audit records") + bound("2 decide or capture calls") + closingToday},
		{"an oversize record alone reads as before",
			DroppedStats{Events: 1, Records: 1},
			head("1 audit record") + oversize + closingToday},
		{"a failed write alone reads as before",
			DroppedStats{Events: 1, Unwritten: 1},
			head("1 audit record") + failed("1 record") + closingToday},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := lossReason(row.st); got != row.want {
				t.Fatalf("reason =\n%s\nwant\n%s", got, row.want)
			}
		})
	}
}

// TestParseDroppedMarkerNewKinds pins the ledger grammar of the records
// the spool refused at its cap and the captures refused in a revoked
// window, alone and in a compacted summary, and what a downgraded client
// reads in the same lines. A client before these kinds counts them as
// unwritten records and as refused calls, and a client before the
// unwritten kind counts the records as records of evicted files, each with
// the same total, events and times.
func TestParseDroppedMarkerNewKinds(t *testing.T) {
	ts1 := "2026-12-01T10:00:00Z"
	ts2 := "2026-12-01T10:05:00Z"
	rows := []struct {
		name                                                      string
		raw                                                       string
		events, records, fileRecords, refused, revoked, unwritten int
		full                                                      int
	}{
		{"records refused at the cap",
			ts2 + " dropped 3 record(s) unwritten at the spool cap spanning 3 drop event(s) since " + ts1 + "\n",
			3, 0, 0, 0, 0, 3, 3},
		{"unwritten records that the cap did not refuse",
			ts2 + " dropped 4 record(s) unwritten to the spool spanning 4 drop event(s) since " + ts1 + "\n",
			4, 0, 0, 0, 0, 4, 0},
		{"a capture refused in a revoked window",
			ts1 + " dropped 1 refused capture call(s) of a revoked session\n",
			1, 0, 0, 1, 1, 0, 0},
		{"a capture refused for another reason",
			ts1 + " dropped 1 refused capture call(s)\n",
			1, 0, 0, 1, 0, 0, 0},
		{"compacted summary with all six kinds",
			ts2 + " dropped 1 oversize record(s) and 2 parked file(s) holding 11 record(s) and 3 refused call(s) and 2 refused capture call(s) of a revoked session and 4 record(s) unwritten and 5 record(s) unwritten at the spool cap spanning 17 drop event(s) since " + ts1 + " [compacted]\n",
			17, 1, 11, 5, 2, 9, 5},
		{"each new kind beside the line of another",
			ts1 + " dropped 2 parked file(s) holding 9 record(s) over the 33554432-byte spool cap\n" +
				ts1 + " dropped 1 refused capture call(s) of a revoked session\n" +
				ts2 + " dropped 4 record(s) unwritten at the spool cap spanning 4 drop event(s) since " + ts1 + "\n",
			6, 0, 9, 1, 1, 4, 4},
		{"the cap words with no count",
			ts1 + " dropped record(s) unwritten at the spool cap\n",
			1, 0, 0, 0, 0, 0, 0},
		{"a negative count at the cap is not read",
			ts1 + " dropped -3 record(s) unwritten at the spool cap spanning -3 drop event(s) since " + ts1 + "\n",
			1, 0, 0, 0, 0, 0, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			st := ParseDroppedMarker([]byte(row.raw))
			if st.Events != row.events || st.Records != row.records || st.FileRecords != row.fileRecords || st.Refused != row.refused ||
				st.RevokedCaptures != row.revoked || st.Unwritten != row.unwritten || st.Full != row.full {
				t.Fatalf("events/oversize/fileRecords/refused/revoked/unwritten/full = %d/%d/%d/%d/%d/%d/%d, want %d/%d/%d/%d/%d/%d/%d",
					st.Events, st.Records, st.FileRecords, st.Refused, st.RevokedCaptures, st.Unwritten, st.Full,
					row.events, row.records, row.fileRecords, row.refused, row.revoked, row.unwritten, row.full)
			}
			downgraded(t, []byte(row.raw), st)
		})
	}
}

// downgraded fails t unless both earlier parsers read raw as st with the
// new kinds under the kinds they know.
func downgraded(t *testing.T, raw []byte, st DroppedStats) {
	t.Helper()
	prior := priorParseDroppedMarker(raw)
	if prior.Lost() != st.Lost() || prior.Unwritten != st.Unwritten || prior.Refused != st.Refused || prior.Events != st.Events ||
		!prior.First.Equal(st.First) || !prior.Last.Equal(st.Last) {
		t.Fatalf("a client before the new kinds reads %q as %+v, want the %d lost records of %+v with the same unwritten and refused counts",
			raw, prior, st.Lost(), st)
	}
	older := olderParseDroppedMarker(raw)
	if older.Lost() != st.Lost() || older.Refused != st.Refused || older.FileRecords != st.FileRecords+st.Unwritten || older.Events != st.Events ||
		!older.First.Equal(st.First) || !older.Last.Equal(st.Last) {
		t.Fatalf("a client before the unwritten kind reads %q as %+v, want the %d lost records of %+v", raw, older, st.Lost(), st)
	}
}

// TestSpoolFullAndRevokedInTheLedger pins the ledger lines of records the
// spool refused at its cap and of captures refused in a revoked window,
// alone and beside the other kinds, before and after a compaction. The
// counts land and a compaction keeps them, both earlier parsers read the
// ledger with the same total, and the loss record carries them in
// unwrittenRecords and refusedCalls with their own sentences.
func TestSpoolFullAndRevokedInTheLedger(t *testing.T) {
	first, _ := time.Parse(time.RFC3339, "2026-12-01T10:00:00Z")
	last, _ := time.Parse(time.RFC3339, "2026-12-01T10:05:00Z")
	rows := []struct {
		name    string
		others  bool // an oversize record, an evicted file, a refused decide and 4 failed writes beside them
		compact bool // the ledger compacted before the drain
	}{
		{name: "alone"},
		{name: "after a compaction", compact: true},
		{name: "beside the other kinds", others: true},
		{name: "beside the other kinds after a compaction", others: true, compact: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			path := filepath.Join(dir, DroppedMarkerName)
			unwritten, refused, lost := 3, 2, 5
			if row.others {
				noteDropped(dir, "1 oversize record(s)")
				noteDropped(dir, "2 parked file(s) holding 11 record(s) over the 33554432-byte spool cap")
				sp.NoteRefused("decide")
				if err := sp.NoteUnwritten(4, first, last); err != nil {
					t.Fatal(err)
				}
				unwritten, refused, lost = 7, 3, 22
			}
			if err := sp.NoteFull(3, first, last); err != nil {
				t.Fatal(err)
			}
			sp.NoteRevokedCapture()
			sp.NoteRevokedCapture()
			if row.compact {
				claim := path + DroppedCompactingSuffix + "test"
				if err := os.Rename(path, claim); err != nil {
					t.Fatal(err)
				}
				foldOneClaim(path, claim)
				if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "[compacted]") {
					t.Fatalf("positive control: the ledger %q did not compact", raw)
				}
			}
			st := Dropped(dir)
			if st.Full != 3 || st.Unwritten != unwritten || st.RevokedCaptures != 2 || st.Refused != refused || st.Lost() != lost || !st.First.Equal(first) {
				t.Fatalf("ledger = %+v, want 3 records refused at the cap of %d unwritten and 2 revoked captures of %d refused, %d lost from %s",
					st, unwritten, refused, lost, first)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			downgraded(t, raw, st)
			srv := &orderedServer{}
			if _, err := sp.Drain(context.Background(), srv, "tok"); err != nil {
				t.Fatal(err)
			}
			ce, ok := lossOf(t, srv.accepted[0][0])
			if !ok || ce.Data["unwrittenRecords"] != float64(unwritten) || ce.Data["refusedCalls"] != float64(refused) || ce.Data["droppedRecords"] != float64(lost) {
				t.Fatalf("loss record = %s, want %d unwritten records and %d refused calls of %d lost", srv.accepted[0][0], unwritten, refused, lost)
			}
			reason, _ := ce.Data["reason"].(string)
			closing := closingFull
			if row.others {
				closing = closingToday
			}
			if !strings.Contains(reason, strings.Replace(revokedFmt, "%s", "2 prompts or replies", 1)) ||
				!strings.HasSuffix(reason, strings.Replace(fullFmt, "%s", "3 tool calls", 1)+closing) {
				t.Errorf("reason %q does not name the 3 records refused at the cap, the 2 revoked captures and the closing %q", reason, closing)
			}
		})
	}
}

// priorParseDroppedMarker is ParseDroppedMarker as clients with the
// unwritten kind and before the kinds of records refused at the cap and of
// captures refused in a revoked window run it, kept unchanged so a test can
// read the current ledger lines as a downgraded client does.
func priorParseDroppedMarker(raw []byte) DroppedStats {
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
			case strings.HasPrefix(next, "record") && i+2 < len(fields) && fields[i+2] == "unwritten":
				st.Unwritten += n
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
