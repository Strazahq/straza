// Package spool is the client kit's audit buffer: governed decisions and
// captured conversation turns are appended as JSONL CloudEvents and drained
// to the server in bounded chunks with zero loss (rotate aside, upload,
// remove only on success), a bounded parked backlog, and a loss ledger that
// each drain reports to the server. It knows nothing about harness events
// or the HTTP client: agentguard shapes the records (spoolwrite.go) and
// supplies the Uploader.
package spool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Spool is the client audit buffer: governed decisions are appended as JSONL
// and drained to the server in batches. Records survive a network outage: the
// spool is only truncated after a successful upload, so a kill mid-drain
// loses nothing (at-least-once; the server dedupes by CE id).
type Spool struct {
	path string
	// mu serializes appends with the rotate of the live file and with
	// Pending, and drainMu serializes drains, so an append never waits on
	// an upload.
	mu      sync.Mutex
	drainMu sync.Mutex
	// landed is how many records of a parked file the server took, for a
	// file that is still there, so the cap does not count them as lost.
	// drainMu guards it, and a restart of the service forgets it.
	landed map[string]int
}

// NewSpool returns the spool at path.
func NewSpool(path string) *Spool { return &Spool{path: path, landed: map[string]int{}} }

// LastDrainMarkerName is the marker file (same directory as the spool)
// stamped by every successful drain that left the spool empty. Its mtime is
// the "last successful drain" surface `straza doctor` reports: drained
// pending files are deleted and nothing else records that the upload
// happened, so without the marker "when did audit last flush?" has no honest
// answer. Content is an informational RFC3339 timestamp; readers use mtime.
const LastDrainMarkerName = "audit-last-drain"

// AppendCE appends one CloudEvent of ceType carrying data as a JSONL line,
// fsync'd. The record shapes themselves live with their producers in
// agentguard (spoolwrite.go); this and AppendCEWithinCap are the only
// writers of the file.
func (s *Spool) AppendCE(ceType string, data map[string]any) error {
	return s.appendCE(ceType, data, false)
}

// ErrFull refuses a record that would take the spool past its cap. A
// failed write returns another error, so a caller can count the two apart.
var ErrFull = errors.New("the audit spool is at its byte cap, so the record was not written")

// AppendCEWithinCap is AppendCE for a record that may not take the spool,
// its live file and its parked files together, past maxSpoolBytes. It
// writes nothing for one that would and returns ErrFull, and it never
// drops an older record to make room.
func (s *Spool) AppendCEWithinCap(ceType string, data map[string]any) error {
	return s.appendCE(ceType, data, true)
}

// appendCE is AppendCE, within the cap when capped.
func (s *Spool) appendCE(ceType string, data map[string]any, capped bool) error {
	line, err := encodeCE(uuid.NewString(), ceType, data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if capped && s.bytes()+int64(len(line))+1 > maxSpoolBytes {
		return ErrFull
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	s.startSegment(int64(len(line)) + 1)
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- our own spool
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	err = writeSpoolLine(f, append(line, '\n'))
	if err == nil {
		err = syncSpoolFile(f)
	}
	if err != nil {
		// A full disk can stop the write part way. The next record would
		// land on that torn line, so a failed append cuts the file back.
		_ = os.Truncate(s.path, fi.Size())
	}
	return err
}

// bytes is the size of the live file and the parked files together. The
// caller holds s.mu, so no drain parks the live file meanwhile.
func (s *Spool) bytes() int64 {
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(s.path), "audit-pending-*.jsonl"))
	var n int64
	for _, p := range append(files, s.path) {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// encodeCE is the CloudEvent of ceType carrying data under id, as the
// client writes every record it sends.
func encodeCE(id, ceType string, data map[string]any) ([]byte, error) {
	return json.Marshal(map[string]any{
		"specversion": "1.0",
		"id":          id,
		"type":        ceType,
		"source":      "straza",
		"time":        time.Now().UTC().Format(time.RFC3339Nano),
		"data":        data,
	})
}

// Upload and backlog bounds. The server rejects any /v1/audit/batch body
// over 4 MiB, so an unchunked spool that grew past that (64 capture turns at
// the 64 KiB cap) would be a PERMANENT poison pill: every drain would re-send
// the whole oversize batch, be refused, and keep the files forever. Vars, not
// consts, so tests can shrink them.
var (
	// drainChunkBytes caps one upload's record bytes; 1 MiB of headroom
	// under the server's 4 MiB body cap covers the JSON envelope.
	drainChunkBytes = 3 << 20
	// drainChunkRecords caps records per upload independent of size.
	drainChunkRecords = 1000
	// maxSpoolBytes bounds the live file and the parked files together.
	// Beyond it the OLDEST parked files are dropped and counted: on a
	// long-offline box, losing the oldest audit beats growing without bound
	// (the client-side mirror of the standalone drop-with-counter
	// backpressure stance; a client cannot "block" the way the enterprise
	// server spool does).
	maxSpoolBytes int64 = 32 << 20
)

// writeSpoolLine and syncSpoolFile are a file's Write and Sync behind seams,
// so tests can make a write of the spool or the loss ledger stop part way,
// or a sync fail after the write landed, as a full disk does.
var (
	writeSpoolLine = func(f *os.File, line []byte) error { _, err := f.Write(line); return err }
	syncSpoolFile  = (*os.File).Sync
)

// removeSpoolFile is os.Remove behind a seam so tests can deterministically
// inject the removal outcomes a live fleet produces: a Windows handle
// refusing the delete, or a concurrent drainer winning the remove race.
var removeSpoolFile = os.Remove

// spoolReadCap is the largest single record eachRecord will buffer, DERIVED
// from drainChunkBytes so the two bounds can never drift apart.
//
// Size invariant: read cap >= the largest chunk-carryable record, which is
// drainChunkBytes-1 (uploadFile keeps a record iff len+1 <= drainChunkBytes,
// so it always has a chunk for it). Three outcomes, none an error:
//
//	len < drainChunkBytes         -> buffered and uploaded
//	drainChunkBytes <= len <= cap -> buffered, counted by uploadFile
//	len > cap                     -> skip-streamed, counted the same way
//
// An independent scanner cap under the chunk size breaks that first relation:
// a carryable but unreadable record would make the read fail and Drain abort
// at that file every pass, halting audit delivery. Pinned by
// TestSpoolReadCapDominatesCarryableMax and TestSpoolRecordSizeInvariant.
func spoolReadCap() int { return drainChunkBytes }

// DroppedMarkerName records audit loss: one `<RFC3339> dropped <what>` line
// per event the spool cap or the oversize-record guard discarded records on.
// It is the only trace those records ever existed. The next drain sends it
// to the server as one loss record (reportLoss) and removes it once the
// server took that record. Until then the service's status, and so
// `straza doctor`, count it.
const DroppedMarkerName = "audit-dropped"

// markerCompactBytes bounds the marker itself: a box parked over the spool
// cap appends a line per drain attempt, and the loss ledger must not become
// its own unbounded file. Past the bound it folds into one summary line that
// preserves the running totals. Var, not const, so tests can shrink it.
var markerCompactBytes int64 = 64 << 10

// DroppedCompactingSuffix + a random id names a compaction claim: the
// oversized marker renamed aside while its summary is appended to the live
// name. Unique per claim so no rename can ever land ON an existing claim and
// erase it (os.Rename replaces on Unix). Anything matching marker+suffix+*
// is unfolded loss evidence: noteDropped and reportLoss fold claims back in
// first, and Dropped counts them.
const DroppedCompactingSuffix = ".compacting-"

// DroppedReportingSuffix plus a random id names a report claim: the ledger
// renamed aside while its loss record goes to the server. A drop noted
// meanwhile starts a new live ledger, and compaction never folds a report
// claim, so an accepted report removes only what it sent.
const DroppedReportingSuffix = ".reporting-"

// LossEvent is the event of the loss record, the straza.audit.tool record
// that tells the server how much audit this spool discarded.
const LossEvent = "audit.dropped"

// Uploader is the one server call Drain needs: the audit batch upload.
// *agentguard.Client satisfies it; tests supply fakes.
type Uploader interface {
	AuditBatch(ctx context.Context, sessionToken string, events []json.RawMessage) (int, error)
}

// Drain uploads all spooled records to the server and removes them only on
// success (zero loss). It first ROTATES the live file aside (atomic rename):
// several processes share this spool, hooks appending while a daemon tick, a
// detached post-decision drainer or a session start/end drains, and a
// truncate-after-read scheme would eat a record another process appended
// between the read and the truncate. After rotation, appenders recreate a
// fresh live file and this drain owns the rotated one; a rename refused
// because an appender holds the file open (Windows) just waits for the next
// drain. Concurrent drainers may double-upload (the server dedupes by CE id)
// but can never lose a record. Uploads go file by file in chunks of at most
// drainChunkRecords records and drainChunkBytes bytes, and a file's records
// leave disk only after every one of its chunks landed; a mid-drain failure
// keeps the current and later files and re-sends next drain.
// Only the rotate holds the append lock, so no append waits on the network.
func (s *Spool) Drain(ctx context.Context, client Uploader, sessionToken string) (int, error) {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()

	dir := filepath.Dir(s.path)
	s.mu.Lock()
	if fi, err := os.Stat(s.path); err == nil && fi.Size() > 0 {
		s.park()
	}
	s.mu.Unlock()
	total, err := s.upload(ctx, client, sessionToken, dir, parkedFiles(dir))
	if err != nil {
		// What a drain could not deliver is the backlog the cap bounds, so it
		// applies now, and never to a file the server would have taken. The
		// files are listed again, because an append may have parked one during
		// the upload.
		s.enforceSpoolCap(parkedFiles(dir), s.liveBytes(), false)
		return total, err
	}
	s.mu.Lock()
	s.markDrainedIfFlushed()
	s.mu.Unlock()
	return total, nil
}

// sortParked puts the parked files at pending into the order they were
// parked, because the server numbers records in the order they arrive. A
// drain parks a file under a version 7 UUID, which is time-ordered, so those
// files go in name order. Any other name is an older client's random UUID
// with no park time in it. Those files were parked before the upgrade, so
// they go first, oldest modification time first and the name on a tie.
func sortParked(pending []string) {
	type parked struct {
		path string
		v7   bool
		mod  time.Time
	}
	files := make([]parked, len(pending))
	for i, p := range pending {
		files[i].path = p
		mid := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "audit-pending-"), ".jsonl")
		if id, err := uuid.Parse(mid); err == nil && id.Version() == 7 {
			files[i].v7 = true
		} else if fi, err := os.Stat(p); err == nil {
			files[i].mod = fi.ModTime()
		}
	}
	sort.Slice(files, func(i, j int) bool {
		a, b := files[i], files[j]
		switch {
		case a.v7 != b.v7:
			return b.v7
		case !a.v7 && !a.mod.Equal(b.mod):
			return a.mod.Before(b.mod)
		}
		return a.path < b.path
	})
	for i, f := range files {
		pending[i] = f.path
	}
}

// upload sends the loss ledger first, so loss reaches the server ahead of
// whatever followed it, then the pending files in order, and removes each
// file once all of its records landed. It stops at the first failure and
// returns how many spooled records landed. The caller holds s.drainMu.
func (s *Spool) upload(ctx context.Context, client Uploader, sessionToken, dir string, pending []string) (int, error) {
	if err := reportLoss(ctx, client, sessionToken, dir); err != nil {
		return 0, fmt.Errorf("audit drain failed (the record of discarded audit was not accepted, kept it and the spooled records up to the spool cap): %w", err)
	}
	total := 0
	for _, p := range pending {
		n, oversize, err := uploadFile(ctx, client, sessionToken, p)
		total += n
		if n > s.landed[p] {
			s.landed[p] = n
		}
		if err != nil {
			return total, fmt.Errorf("audit drain failed (uploaded %d, kept the rest up to the spool cap): %w", total, err)
		}
		if removeDrained(dir, p, oversize) {
			delete(s.landed, p)
		}
	}
	return total, nil
}

// uploadFile uploads the records of the spool file at path in chunks of at
// most drainChunkRecords records and drainChunkBytes bytes, and reads the
// records after a chunk only once it landed, so a file of any size costs
// one chunk of memory. It returns how many records landed and how many it
// skips because no chunk can carry them or they are not JSON.
func uploadFile(ctx context.Context, client Uploader, sessionToken, path string) (sent, oversize int, err error) {
	var chunk []json.RawMessage
	size := 0
	flush := func() error {
		if len(chunk) == 0 {
			return nil
		}
		if _, err := client.AuditBatch(ctx, sessionToken, chunk); err != nil {
			return err
		}
		sent += len(chunk)
		chunk, size = nil, 0
		return nil
	}
	skipped, err := eachRecord(path, func(rec []byte) error {
		// A line that is not JSON, such as one a crash tore, would fail
		// every upload, so it is skipped and counted as an oversize record.
		if len(rec)+1 > drainChunkBytes || !json.Valid(rec) {
			oversize++
			return nil
		}
		if len(chunk) == drainChunkRecords || size+len(rec)+1 > drainChunkBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		chunk = append(chunk, append(json.RawMessage(nil), rec...))
		size += len(rec) + 1
		return nil
	})
	if err == nil {
		err = flush()
	}
	return sent, oversize + skipped, err
}

// removeDrained removes a fully-uploaded pending file and, only when THIS
// process's removal is what discarded it, writes the marker line for the
// oversize records that went with it, as uploadFile counted them.
// Counting is tied to the discard, never the read: a refused removal (a
// Windows handle) keeps the file WHOLE (nothing is lost yet, the next drain
// re-reads it and re-uploads dedupe by CE id), and IsNotExist means a
// concurrent drainer discarded it, so its drain did the accounting. The
// fail-closed stance elsewhere in this file (unknown loss counts as loss;
// ParseDroppedMarker) is about evidence we cannot READ; a file we know
// survived, or one another process accounted for, is not loss, and counting
// it would be a false alarm the doctor audit-dropped check turns into a hard
// FAIL. A crash before removal re-uploads on the next drain; the server
// dedupes. It reports whether the file is gone.
func removeDrained(dir, path string, oversize int) bool {
	err := removeSpoolFile(path)
	if err == nil && oversize > 0 {
		noteDropped(dir, fmt.Sprintf("%d oversize record(s)", oversize))
	}
	return err == nil || errors.Is(err, fs.ErrNotExist)
}

// enforceSpoolCap drops the oldest files of pending, which are in the order
// they were parked, until the rest and kept, the bytes of the files that
// stay whatever they hold, fit maxSpoolBytes. It notes the files and their
// records that never landed, with waited when no failed upload applies the
// cap. The caller holds s.drainMu.
// A file counts as dropped ONLY when this process's os.Remove discarded it.
// A refused removal (an open Windows handle) means that the file SURVIVED
// for the next drain, and IsNotExist that a concurrent drainer discarded and
// counted it. Unknown loss is loss (ParseDroppedMarker) for evidence we
// cannot READ, never for files we know survived, or doctor's audit-dropped
// check would FAIL over audit that was delivered. Either way the file's
// bytes leave the eviction budget, so one stuck file cannot cascade the
// eviction onto newer files: the byte bound is best-effort until the lock
// clears, and the next drain retries.
func (s *Spool) enforceSpoolCap(pending []string, kept int64, waited bool) {
	type pf struct {
		path string
		size int64
	}
	var files []pf
	total := kept
	for _, p := range pending {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		files = append(files, pf{p, fi.Size()})
		total += fi.Size()
	}
	droppedFiles, droppedRecords := 0, 0
	for _, f := range files {
		if total <= maxSpoolBytes {
			break
		}
		recs := countRecords(f.path, s.landed[f.path])
		err := removeSpoolFile(f.path)
		total -= f.size
		if err == nil && recs > 0 {
			droppedFiles++
			droppedRecords += recs
		}
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			delete(s.landed, f.path)
		}
	}
	if droppedFiles > 0 {
		words := fmt.Sprintf("record(s) over the %d-byte spool cap", maxSpoolBytes)
		if waited {
			words = waitedWords
		}
		noteDropped(filepath.Dir(s.path), fmt.Sprintf("%d parked file(s) holding %d %s", droppedFiles, droppedRecords, words))
	}
}

// countRecords counts the records of the spool file at path past the landed
// ones the server took, without holding them, before an eviction discards
// them. A file it cannot read whole, or one with no record and none landed,
// counts at least one record, because unknown loss is loss.
func countRecords(path string, landed int) int {
	n := 0
	skipped, err := eachRecord(path, func([]byte) error { n++; return nil })
	if lost := n + skipped - landed; lost > 0 || err == nil && landed > 0 {
		return max(lost, 0)
	}
	return 1
}

// markDrainedIfFlushed stamps the last-drain marker, but only when this
// drain actually left the live file empty. A rotation refused by a concurrent
// appender's open handle (Windows) leaves live records behind; stamping then
// would tell doctor the spool flushed when it did not. Best-effort: the
// marker is diagnostics, never worth failing a drain over.
func (s *Spool) markDrainedIfFlushed() {
	if fi, err := os.Stat(s.path); err == nil && fi.Size() > 0 {
		return
	}
	_ = os.WriteFile(filepath.Join(filepath.Dir(s.path), LastDrainMarkerName),
		[]byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

// Pending returns the number of spooled records, live + parked
// (diagnostics). It counts without holding them, so a large spool costs no
// memory here either.
func (s *Spool) Pending() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	files := []string{s.path}
	parked, _ := filepath.Glob(filepath.Join(filepath.Dir(s.path), "audit-pending-*.jsonl"))
	files = append(files, parked...)
	n := 0
	for _, p := range files {
		if _, err := eachRecord(p, func([]byte) error { n++; return nil }); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// eachRecord calls fn with each record of the spool file at path, in order,
// never holding more than spoolReadCap() plus one reader page of it, and
// returns how many lines it skipped. rec is valid only until fn returns. A
// line past the cap is, by the size invariant on spoolReadCap, unuploadable
// anyway: it is skipped in a stream and counted so Drain records it as an
// oversize drop when the file is discarded. Record SIZE must never be a read
// error (a read error aborts Drain at this file on every pass), so the
// error carries real I/O faults and fn's own error only. A missing file has
// no records.
func eachRecord(path string, fn func(rec []byte) error) (skipped int, err error) {
	f, err := os.Open(path) // #nosec G304 -- our own spool files
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	readCap := spoolReadCap()
	r := bufio.NewReaderSize(f, 64<<10)
	var line []byte
	tooLong := false
	for {
		chunk, rerr := r.ReadSlice('\n')
		if !tooLong {
			line = append(line, chunk...)
		}
		if rerr == bufio.ErrBufferFull { // mid-line: keep accumulating (or skipping)
			if len(line) > readCap {
				tooLong, line = true, line[:0]
			}
			continue
		}
		if rerr != nil && rerr != io.EOF {
			return skipped, rerr
		}
		rec := bytes.TrimSuffix(line, []byte{'\n'})
		rec = bytes.TrimSuffix(rec, []byte{'\r'})
		switch {
		case tooLong || len(rec) > readCap:
			skipped++
		case len(rec) > 0:
			if err := fn(rec); err != nil {
				return skipped, err
			}
		}
		tooLong, line = false, line[:0]
		if rerr == io.EOF {
			return skipped, nil
		}
	}
}
