package spool

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// shrinkSegments makes a segment segment bytes and the cap spoolBytes until
// the test ends, and leaves out the sync of each record, which would take
// most of the test's time.
func shrinkSegments(t *testing.T, segment, spoolBytes int64) {
	t.Helper()
	oldSegment, oldCap, oldSync := segmentBytes, maxSpoolBytes, syncSpoolFile
	segmentBytes, maxSpoolBytes = segment, spoolBytes
	syncSpoolFile = func(*os.File) error { return nil }
	t.Cleanup(func() { segmentBytes, maxSpoolBytes, syncSpoolFile = oldSegment, oldCap, oldSync })
}

// appendNumbered appends the record numbered n, padded with pad bytes.
func appendNumbered(t *testing.T, sp *Spool, n, pad int) {
	t.Helper()
	if err := sp.AppendCE("straza.audit.tool", numbered(n, pad)); err != nil {
		t.Fatalf("append %d: %v", n, err)
	}
}

// numbered is the data of the record numbered n.
func numbered(n, pad int) map[string]any {
	return map[string]any{"n": n, "pad": strings.Repeat("x", pad)}
}

// numberOf reads the number of a record, or -1 for one without a number,
// as a loss record is.
func numberOf(t *testing.T, rec []byte) int {
	t.Helper()
	var ce struct {
		Data struct {
			N *int `json:"n"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec, &ce); err != nil {
		t.Fatalf("record %q is not JSON: %v", rec, err)
	}
	if ce.Data.N == nil {
		return -1
	}
	return *ce.Data.N
}

// onDisk returns the numbers of the records in sp's parked files and its
// live file, in the order a drain would send them.
func onDisk(t *testing.T, sp *Spool) []int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(sp.path), "audit-pending-*.jsonl"))
	sortParked(files)
	var got []int
	for _, p := range append(files, sp.path) {
		if _, err := eachRecord(p, func(rec []byte) error { got = append(got, numberOf(t, rec)); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

// accepted returns the numbers of the records srv took, in order, without
// the loss records.
func accepted(t *testing.T, srv *orderedServer) []int {
	t.Helper()
	srv.mu.Lock()
	defer srv.mu.Unlock()
	var got []int
	for _, up := range srv.accepted {
		for _, rec := range up {
			if n := numberOf(t, rec); n >= 0 {
				got = append(got, n)
			}
		}
	}
	return got
}

// upTo returns the numbers from lo up to and without hi.
func upTo(lo, hi int) []int {
	var s []int
	for n := lo; n < hi; n++ {
		s = append(s, n)
	}
	return s
}

// TestSpoolGrowthWithoutASession pins the spool of a machine with no live
// session, where the service applies the cap after each record and drains
// nothing: the spool is cut into segments, its files never stay past the cap
// together, the oldest segments go first and one at a time, and the ledger
// counts exactly the records that went. The newest records reach strazad in
// order once a session is back, after a loss record that blames no failed
// upload.
func TestSpoolGrowthWithoutASession(t *testing.T) {
	const segment, capBytes = 3 << 10, 32 << 10
	rows := []struct {
		name   string
		older  []string // files an older client parked, one record each, numbered from 0
		pads   []int    // the padding of the records, repeated
		n      int      // records appended
		drops  bool     // the cap drops some
		capped int      // appends within the cap once the spool is full
	}{
		{name: "under one segment", pads: []int{100}, n: 5},
		{name: "a few segments under the cap", pads: []int{100, 700, 20}, n: 50},
		{name: "three times the cap", pads: []int{100, 700, 20}, n: 300, drops: true},
		{name: "one record in each segment", pads: []int{2 << 10}, n: 40, drops: true},
		{name: "an older client's files go first", older: []string{"zzz", "aaa"}, pads: []int{100, 700}, n: 200, drops: true},
		{name: "an older client's files under the cap", older: []string{"zzz", "aaa"}, pads: []int{100}, n: 40},
		{name: "appends within the cap drop nothing", pads: []int{500}, n: 100, drops: true, capped: 40},
		{name: "appends within the cap alone fill the spool and drop nothing", capped: 150},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			shrinkSegments(t, segment, capBytes)
			dir := t.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			total := 0
			for i, name := range row.older {
				line, err := encodeCE(name, "straza.audit.tool", numbered(total, 1000))
				if err != nil {
					t.Fatal(err)
				}
				p := filepath.Join(dir, "audit-pending-"+name+".jsonl")
				if err := os.WriteFile(p, append(line, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
				at := time.Now().Add(time.Duration(i-len(row.older)) * time.Hour)
				if err := os.Chtimes(p, at, at); err != nil {
					t.Fatal(err)
				}
				total++
			}
			for i := range row.n {
				appendNumbered(t, sp, total, row.pads[i%len(row.pads)])
				sp.EnforceCap()
				total++
				if got := sp.bytes(); got > capBytes {
					t.Fatalf("the spool holds %d bytes after record %d, past its cap of %d", got, total, capBytes)
				}
				if fi, err := os.Stat(sp.path); err != nil || fi.Size() > segment {
					t.Fatalf("the live file after record %d: %v, %v, want at most one segment", total, fi, err)
				}
			}
			before := Dropped(dir)
			if (before.Lost() > 0) != row.drops {
				t.Fatalf("ledger = %+v, want records dropped %v", before, row.drops)
			}
			for range row.capped {
				err := sp.AppendCEWithinCap("straza.audit.tool", numbered(total, 200))
				if err != nil && !errors.Is(err, ErrFull) {
					t.Fatal(err)
				}
				if err == nil {
					total++
				}
				sp.EnforceCap()
			}
			if row.capped > 0 {
				if err := sp.AppendCEWithinCap("straza.audit.tool", numbered(total, 200)); !errors.Is(err, ErrFull) {
					t.Fatalf("a capped append to a full spool = %v, want ErrFull", err)
				}
				if after := Dropped(dir); after != before {
					t.Fatalf("appends within the cap moved the ledger from %+v to %+v", before, after)
				}
			}
			st := Dropped(dir)
			kept := onDisk(t, sp)
			if !slices.Equal(kept, upTo(st.Lost(), total)) {
				t.Fatalf("the spool keeps %v with %d counted lost, want the newest of %d in order", kept, st.Lost(), total)
			}
			if row.drops && (st.WaitedRecords != st.Lost() || st.WaitedFiles != st.Files || st.Files > st.Events+len(row.older)) {
				t.Fatalf("ledger = %+v, want one segment in each drop beside the older client's small files, all without a failed upload", st)
			}
			if row.drops && sp.bytes() < capBytes-2*segment {
				t.Fatalf("the spool keeps only %d bytes of its %d", sp.bytes(), capBytes)
			}

			srv := &orderedServer{}
			if _, err := sp.Drain(context.Background(), srv, "tok"); err != nil {
				t.Fatal(err)
			}
			if got := accepted(t, srv); !slices.Equal(got, kept) {
				t.Fatalf("strazad got %v, want %v in order", got, kept)
			}
			ce, ok := lossOf(t, srv.accepted[0][0])
			if ok != row.drops {
				t.Fatalf("first upload %s, want a loss record %v", srv.accepted[0][0], row.drops)
			}
			if !ok {
				return
			}
			reason, _ := ce.Data["reason"].(string)
			if ce.Data["evictedRecords"] != float64(st.Lost()) || strings.Contains(reason, "uploads failed") || strings.Contains(reason, "failed uploads") ||
				!strings.Contains(reason, waitedSentence(st.Lost())) {
				t.Fatalf("loss record %s, want the %d dropped records and no failed upload named", srv.accepted[0][0], st.Lost())
			}
		})
	}
}

// waitedSentence is the sentence of a loss record on n records the cap
// dropped with no failed upload.
func waitedSentence(n int) string {
	if n == 1 {
		return " 1 audit record was dropped because the audit spool on this machine was at its limit of 32 MiB while it could not be uploaded."
	}
	return " " + count(n, "audit record") + " were dropped because the audit spool on this machine was at its limit of 32 MiB while they could not be uploaded."
}

// TestSpoolSegmentBounds pins where the live file is cut: a record that
// fills the segment to its last byte stays, one byte more starts the next
// segment, and a record larger than a segment stands alone in its file.
func TestSpoolSegmentBounds(t *testing.T) {
	size := func(pad int) int {
		line, err := encodeCE("0197fa3d-1111-7abc-9def-000000000001", "straza.audit.tool", map[string]any{"n": 1, "pad": strings.Repeat("x", pad)})
		if err != nil {
			t.Fatal(err)
		}
		return len(line) + 1
	}
	const segment = 4 << 10
	rows := []struct {
		name  string
		pads  []int
		files []int // records in each parked file, then in the live file
	}{
		{"a record past the segment", []int{1000, 1000, 1000, 1000}, []int{3, 1}},
		{"a record larger than a segment between two small ones", []int{10, 2 * segment, 10}, []int{1, 1, 1}},
		{"a large record into an empty spool", []int{2 * segment}, []int{1}},
		{"two large records", []int{2 * segment, 2 * segment}, []int{1, 1}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			shrinkSegments(t, segment, 1<<20)
			dir := t.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			for i, pad := range row.pads {
				appendNumbered(t, sp, i, pad)
			}
			files, _ := filepath.Glob(filepath.Join(dir, "audit-pending-*.jsonl"))
			sortParked(files)
			var got []int
			for _, p := range append(files, sp.path) {
				got = append(got, countRecords(p, 0))
			}
			if !slices.Equal(got, row.files) {
				t.Fatalf("records in each file = %v, want %v", got, row.files)
			}
			if st := Dropped(dir); st.Events != 0 {
				t.Fatalf("ledger = %+v, want nothing dropped", st)
			}
		})
	}
	for _, over := range []int{0, 1} {
		// The time of a record is written with as many digits as it needs,
		// so the segment is sized from the file and not from the record.
		dir := t.TempDir()
		sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
		shrinkSegments(t, 1<<20, 1<<21)
		appendNumbered(t, sp, 0, 1000)
		fi, err := os.Stat(sp.path)
		if err != nil {
			t.Fatal(err)
		}
		line := int64(size(1000))
		segmentBytes = fi.Size() + line - int64(over)
		sp.mu.Lock()
		sp.startSegment(line)
		sp.mu.Unlock()
		_, err = os.Stat(sp.path)
		if cut := errors.Is(err, fs.ErrNotExist); cut != (over == 1) {
			t.Fatalf("a record %d byte past the segment cut the live file %v", over, cut)
		}
	}
}

// TestSpoolFailedUploadDropsOnlyWhatIsOver pins what one failed upload of a
// backlog costs: nothing while the live and the parked files fit under the
// cap together, and otherwise the oldest segments until they fit. A segment
// that parks while the drain runs counts with the others, and the segments
// an append left behind the cap lose nothing to a failed upload.
func TestSpoolFailedUploadDropsOnlyWhatIsOver(t *testing.T) {
	const segment, capBytes = 3 << 10, 32 << 10
	rows := []struct {
		name   string
		parked int // full segments parked before the drain
		during int // records of about one segment appended while the upload runs
		drops  int // segments the failed upload costs
	}{
		{"a backlog under the cap", 9, 0, 0},
		{"a backlog of half as much again", 16, 0, 6},
		{"segments parked while the upload runs", 10, 3, 3},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			shrinkSegments(t, segment, capBytes)
			dir := t.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			// Parked by hand, because an append would apply the cap itself.
			for i := range row.parked {
				line, err := encodeCE("id", "straza.audit.tool", numbered(i, 2900))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sp.path, append(line, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
				if !sp.park() {
					t.Fatal("the live file did not park")
				}
			}
			srv := &refusingServer{during: func() {
				for i := range row.during {
					appendNumbered(t, sp, row.parked+i, 2900)
				}
			}}
			if _, err := sp.Drain(context.Background(), srv, "tok"); err == nil {
				t.Fatal("a drain against a refusing server succeeded")
			}
			if got, want := onDisk(t, sp), upTo(row.drops, row.parked+row.during); !slices.Equal(got, want) {
				t.Fatalf("the spool keeps %v, want %v", got, want)
			}
			if st := Dropped(dir); st.FileRecords != row.drops || st.WaitedRecords != 0 {
				t.Fatalf("ledger = %+v, want %d records dropped after a failed upload", st, row.drops)
			}
			if got := sp.bytes(); got > capBytes {
				t.Fatalf("the spool holds %d bytes after the drain, past its cap", got)
			}
		})
	}
}

// refusingServer refuses every upload and calls during once on the first.
type refusingServer struct{ during func() }

func (s *refusingServer) AuditBatch(context.Context, string, []json.RawMessage) (int, error) {
	if s.during != nil {
		s.during()
		s.during = nil
	}
	return 0, errors.New("HTTP 503")
}

// TestSpoolAppendBesideADrain pins that a file whose upload is in flight is
// never dropped under it. Records are appended past the cap while a drain
// runs against a server that is slow and refuses some uploads and while the
// cap is applied beside it, and in the end every record is with the server,
// on disk or counted lost, exactly once: none counted lost that landed, and
// none missing from all three.
func TestSpoolAppendBesideADrain(t *testing.T) {
	shrinkSegments(t, 2<<10, 12<<10)
	dropped := 0
	for round := range 50 {
		dir := t.TempDir()
		sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
		srv := &slowServer{orderedServer: orderedServer{refuse: func(n int) bool { return n%3 == round%3 }}}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for _, pass := range []func(){func() { _, _ = sp.Drain(context.Background(), srv, "tok") }, sp.EnforceCap} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						pass()
					}
				}
			}()
		}
		const n = 120
		for i := range n {
			appendNumbered(t, sp, i, 300)
		}
		close(stop)
		wg.Wait()

		found := map[int]bool{}
		for _, got := range [][]int{accepted(t, &srv.orderedServer), onDisk(t, sp)} {
			for _, i := range got {
				found[i] = true
			}
		}
		lost := Dropped(dir).FileRecords
		srv.mu.Lock()
		for _, up := range srv.accepted {
			if ce, ok := lossOf(t, up[0]); ok {
				lost += int(ce.Data["evictedRecords"].(float64))
			}
		}
		srv.mu.Unlock()
		if len(found)+lost != n {
			t.Fatalf("round %d: %d records landed or wait and %d are counted lost, want %d in all", round, len(found), lost, n)
		}
		dropped += lost
	}
	if dropped == 0 {
		t.Fatal("positive control: no round dropped a record")
	}
}

// slowServer is an orderedServer whose answers take a moment, so appends
// meet an upload in flight.
type slowServer struct{ orderedServer }

func (s *slowServer) AuditBatch(ctx context.Context, tok string, events []json.RawMessage) (int, error) {
	time.Sleep(4 * time.Millisecond)
	return s.orderedServer.AuditBatch(ctx, tok, events)
}

// TestSpoolOlderClientsLiveFile pins the first appends after an upgrade on
// a machine whose older client left its whole backlog in one live file. The
// append parks it and the cap leaves it, so a drain that works delivers it
// whole, whatever its size. It goes once the next segment is full and no
// upload took it, and the ledger counts each of its records.
func TestSpoolOlderClientsLiveFile(t *testing.T) {
	const segment, capBytes = 3 << 10, 32 << 10
	rows := []struct {
		name  string
		left  int  // records of about 1 KiB the older client left
		drain bool // a drain works before the next segment is full
	}{
		{"just under the cap, then a drain", 30, true},
		{"past the cap, then a drain", 60, true},
		{"past the cap with no drain", 60, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			shrinkSegments(t, 1<<40, capBytes)
			dir := t.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			for i := range row.left {
				appendNumbered(t, sp, i, 900)
			}
			segmentBytes = segment
			appendNumbered(t, sp, row.left, 900)
			sp.EnforceCap()
			if got := onDisk(t, sp); !slices.Equal(got, upTo(0, row.left+1)) || Dropped(dir).Events != 0 {
				t.Fatalf("after the first append the spool keeps %v with ledger %+v, want all %d records", got, Dropped(dir), row.left+1)
			}
			if row.drain {
				srv := &orderedServer{}
				if _, err := sp.Drain(context.Background(), srv, "tok"); err != nil {
					t.Fatal(err)
				}
				if got := accepted(t, srv); !slices.Equal(got, upTo(0, row.left+1)) || Dropped(dir).Events != 0 {
					t.Fatalf("strazad got %v with ledger %+v, want all %d records", got, Dropped(dir), row.left+1)
				}
				return
			}
			for i := range 4 {
				appendNumbered(t, sp, row.left+1+i, 900)
				sp.EnforceCap()
			}
			if got, st := onDisk(t, sp), Dropped(dir); !slices.Equal(got, upTo(row.left, row.left+5)) || st.WaitedRecords != row.left || st.WaitedFiles != 1 {
				t.Fatalf("the spool keeps %v with ledger %+v, want the older file gone and its %d records counted", got, st, row.left)
			}
		})
	}
}

// TestSpoolAppendLeavesTheCap pins that an append never applies the cap. It
// drops nothing however far the parked files are past it, so its cost does
// not grow with their number, and the cap drops the oldest once it runs.
func TestSpoolAppendLeavesTheCap(t *testing.T) {
	shrinkSegments(t, 3<<10, 32<<10)
	dir := t.TempDir()
	sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
	n := 0
	for ; sp.bytes() < 64<<10; n++ {
		appendNumbered(t, sp, n, 700)
	}
	if got := onDisk(t, sp); !slices.Equal(got, upTo(0, n)) || Dropped(dir).Events != 0 {
		t.Fatalf("the appends alone keep %v with ledger %+v, want all %d records", got, Dropped(dir), n)
	}
	sp.EnforceCap()
	st := Dropped(dir)
	if got := onDisk(t, sp); sp.bytes() > maxSpoolBytes || st.WaitedRecords == 0 || !slices.Equal(got, upTo(st.WaitedRecords, n)) {
		t.Fatalf("the cap leaves %d bytes, %v with ledger %+v, want the newest records under the cap", sp.bytes(), got, st)
	}
}

// TestSpoolCrashBetweenParkAndNewFile pins a service that ended after it
// parked the live file and before it made the next one: the next service
// appends to a new live file and drains both in order, and nothing is
// counted lost.
func TestSpoolCrashBetweenParkAndNewFile(t *testing.T) {
	shrinkSegments(t, 3<<10, 32<<10)
	dir := t.TempDir()
	sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
	for i := range 5 {
		appendNumbered(t, sp, i, 100)
	}
	if !sp.park() {
		t.Fatal("the live file did not park")
	}
	next := NewSpool(sp.path)
	for i := 5; i < 8; i++ {
		appendNumbered(t, next, i, 100)
	}
	if n, err := next.Pending(); err != nil || n != 8 {
		t.Fatalf("pending = %d, %v; want the 8 records of both files", n, err)
	}
	srv := &orderedServer{}
	if _, err := next.Drain(context.Background(), srv, "tok"); err != nil {
		t.Fatal(err)
	}
	if got := accepted(t, srv); !slices.Equal(got, upTo(0, 8)) {
		t.Fatalf("strazad got %v, want all 8 records in order", got)
	}
	if st := Dropped(dir); st.Events != 0 {
		t.Fatalf("ledger = %+v, want nothing counted lost", st)
	}
}

// TestSpoolRefusedParkKeepsAppending pins a rename that an open handle
// refuses, as Windows does: the live file grows past its segment and past
// the cap, no record is dropped for it, and the first append after the
// handle closed parks it.
func TestSpoolRefusedParkKeepsAppending(t *testing.T) {
	shrinkSegments(t, 3<<10, 32<<10)
	dir := t.TempDir()
	sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
	old := renameSpoolFile
	renameSpoolFile = func(from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: errors.New("sharing violation")}
	}
	t.Cleanup(func() { renameSpoolFile = old })
	n := 0
	for ; sp.bytes() < 8<<10; n++ {
		appendNumbered(t, sp, n, 300)
	}
	if parked := parkedFiles(dir); len(parked) != 0 || Dropped(dir).Events != 0 {
		t.Fatalf("parked %v and ledger %+v while the rename is refused, want neither", parked, Dropped(dir))
	}
	renameSpoolFile = old
	appendNumbered(t, sp, n, 300)
	if parked := parkedFiles(dir); len(parked) != 1 {
		t.Fatalf("parked files after the handle closed = %v, want the grown live file", parked)
	}
	if got := onDisk(t, sp); !slices.Equal(got, upTo(0, n+1)) || Dropped(dir).Events != 0 {
		t.Fatalf("the spool keeps %v with ledger %+v, want all %d records", got, Dropped(dir), n+1)
	}
}

// TestSpoolFullDiskAtTheCap pins an append on a full disk that also starts
// a new segment: the record is not written and its error returns, the parked
// records stay, and the next append works on.
func TestSpoolFullDiskAtTheCap(t *testing.T) {
	shrinkSegments(t, 1<<10, 32<<10)
	dir := t.TempDir()
	sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
	for i := range 2 {
		appendNumbered(t, sp, i, 300)
	}
	restore := fillDisk(t, true)
	if err := sp.AppendCE("straza.audit.tool", numbered(99, 500)); err == nil {
		t.Fatal("positive control: an append on a full disk succeeded")
	}
	restore()
	appendNumbered(t, sp, 2, 300)
	if got := onDisk(t, sp); !slices.Equal(got, upTo(0, 3)) || Dropped(dir).Events != 0 {
		t.Fatalf("the spool keeps %v with ledger %+v, want the 3 records that were written", got, Dropped(dir))
	}
	if parked := parkedFiles(dir); len(parked) != 1 {
		t.Fatalf("parked files = %v, want one", parked)
	}
}
