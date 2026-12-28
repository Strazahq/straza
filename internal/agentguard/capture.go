package agentguard

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Conversation capture, client half: the hook reads what the harness wrote
// and hands it to the Straza background service, which applies the capture
// mode and records it. Prompts are captured at prompt.submit (the hook
// payload carries the text), replies at session.end by reading the delta of
// the harness transcript file since the last capture. The watermarks live
// in the user's straza home, because the service cannot read the user's
// files. Capture is observational and MUST never block or fail a session.

// maxTranscriptLine bounds one transcript record. A longer one is skipped, and
// longRecordSkipped names the same limit.
const maxTranscriptLine = 8 << 20

// watermarkPath is the per-transcript watermark file. The key is a wide hash
// of the path: a short one lets two unrelated transcripts share a watermark
// and cross-contaminate each other's deltas.
func watermarkPath(store *Store, path string) string {
	sum := sha256.Sum256([]byte(path))
	return store.statePath("capture-" + hex.EncodeToString(sum[:16]) + ".offset")
}

// legacyWatermarkPath is the 4-byte key older clients wrote. It is adopted,
// and removed, on first contact so the one turn that straddles a binary
// upgrade reads its delta from the old position instead of slurping from byte 0.
func legacyWatermarkPath(store *Store, path string) string {
	sum := sha256.Sum256([]byte(path))
	return store.statePath("capture-" + hex.EncodeToString(sum[:4]) + ".offset")
}

// governedMark, when present after the offset, records that the watermark was
// last written under an active capture directive. That flag is what lets the
// next prompt tell "a governed reply escaped capture because session.end never
// fired" (recover it) apart from "this text predates capture" (never touch).
const governedMark = "capturing"

// readWatermark returns the transcript's watermark, whether it was written
// under capture, and ok, whether it read a valid offset at all: ok is false
// when no file reads, or when the file is empty or its offset does not parse,
// as a torn write leaves it. A missing new-key file falls back to the legacy
// key, which never carries the flag (the safe direction: legacy state can
// only seed, not authorize recovery).
func readWatermark(store *Store, path string) (offset int64, governed, ok bool) {
	fields := offsetFields(store, path)
	if len(fields) == 0 {
		return 0, false, false
	}
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || n < 0 {
		return 0, false, false
	}
	return n, len(fields) > 1 && fields[1] == governedMark, true
}

// offsetFields returns the fields of path's offset file, none when it does not
// read.
func offsetFields(store *Store, path string) []string {
	raw, err := os.ReadFile(watermarkPath(store, path)) // #nosec G304 -- our own state file
	if err != nil {
		if raw, err = os.ReadFile(legacyWatermarkPath(store, path)); err != nil { // #nosec G304
			return nil
		}
	}
	return strings.Fields(string(raw))
}

// writeWatermark persists the watermark under the current key and retires any
// legacy-key file, completing the migration. It returns the error of a write
// that failed after every try, and the old offset then stands.
func writeWatermark(store *Store, path string, n int64, governed bool) error {
	content := strconv.FormatInt(n, 10)
	if governed {
		content += " " + governedMark
	}
	err := writeOffsetFile(watermarkPath(store, path), []byte(content))
	_ = os.Remove(legacyWatermarkPath(store, path))
	return err
}

// countedMark, after the other fields of an offset file, says that the text
// past the offset was counted as lost (countReply).
const countedMark = "counted"

// counted reports whether the text past path's offset was counted as lost.
func counted(store *Store, path string) bool {
	return slices.Contains(offsetFields(store, path), countedMark)
}

// markCounted adds countedMark to path's offset file. It leaves the offset and
// its flag, so that a later prompt still records the text, and the next offset
// that is saved drops the mark. A file with nothing else reads as no offset.
func markCounted(store *Store, path string) error {
	return writeOffsetFile(watermarkPath(store, path), []byte(strings.Join(append(offsetFields(store, path), countedMark), " ")))
}

// renameOffset is os.Rename, which a test replaces to make the rename of an
// offset file fail.
var renameOffset = os.Rename

// sleepOffset is time.Sleep, which a test replaces so that no test waits
// between the tries of a rename.
var sleepOffset = time.Sleep

// offsetWaits are the waits between the 5 tries of an offset file's rename,
// 150 ms in all, because capture must never block a hook. On Windows the
// rename fails while another program holds the offset file open.
var offsetWaits = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond}

// writeOffsetFile writes data to path through a temporary file in the same
// folder, renamed over path, so a write that fails on a full disk or at a
// kill leaves the old file as it was and never an empty one. A failed rename
// is tried again after each of offsetWaits, and the last try's error returns.
// The temporary name matches capture-*.offset, so the removal by age takes
// one that a kill left behind. It does not sync: a file a crash leaves empty
// reads as no offset, which uploads nothing.
func writeOffsetFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "capture-tmp-*.offset")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = renameOffset(tmp, path)
		for _, wait := range offsetWaits {
			if err == nil {
				break
			}
			sleepOffset(wait)
			err = renameOffset(tmp, path)
		}
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// pinTranscriptWatermark pins the reply watermark to the transcript's current
// end and returns any governed reply a missed session.end left behind. It runs
// at prompt.submit: the one point in a turn where the model has not yet
// written its reply, so everything already on disk is either captured, orphaned
// by a kill (recovered here iff BOTH then and now are governed), or was
// produced while capture was off and stays permanently out of reach.
//
// Pinning unconditionally, rather than only on a first sighting, is what makes
// enabling capture mid-session honest: a stale watermark would turn "capture
// from here on" into "capture the entire backlog as one giant turn". A session
// captured from its start is unaffected: at its first
// prompt the reply does not exist yet, so nothing is skipped. err is the
// error of a pin that was not saved after every try.
func pinTranscriptWatermark(store *Store, path string, capturing bool) (lateReply transcriptText, err error) {
	if path == "" {
		return transcriptText{}, nil
	}
	if capturing {
		offset, governed, _ := readWatermark(store, path)
		if fi, err := os.Stat(path); err == nil && offset > fi.Size() {
			// An offset past the end means the transcript was replaced,
			// which replyDelta treats as first seen, so nothing is recovered.
			governed = false
		}
		if governed {
			// The previous turn was governed and its watermark never advanced
			// past its reply: session.end did not fire (killed terminal,
			// crash). Recover the orphan instead of sealing it away. The pin
			// below overwrites the offset this read saves.
			if delta, _, err := takeDelta(store, path, turnReader{}); err == nil {
				lateReply = delta
			}
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		// A governed FIRST turn whose transcript does not exist yet still
		// deserves a watermark: without one, a kill during that turn would
		// leave its reply unrecoverable (no flag to authorize recovery).
		if capturing && os.IsNotExist(err) {
			return lateReply, writeWatermark(store, path, 0, true)
		}
		return lateReply, nil
	}
	if err = writeWatermark(store, path, fi.Size(), capturing); err != nil && !capturing {
		// An older governed offset left standing would let the next hook
		// with capture on upload what is written while capture is off.
		// Without the file the transcript reads as first seen.
		_ = os.Remove(watermarkPath(store, path))
	}
	return lateReply, err
}

// mayPredateRecording reports whether a delegate's transcript at path may
// hold text from before the recording was turned on: the offset of its main
// transcript was last saved with the recording off, and its own was not
// saved with it on. A main transcript that is not named or has no saved
// offset says nothing.
func mayPredateRecording(store *Store, main, path string) bool {
	if main == "" {
		return false
	}
	if _, governed, saved := readWatermark(store, main); !saved || governed {
		return false
	}
	_, governed, _ := readWatermark(store, path)
	return !governed
}

// replyDelta is takeDelta for the main transcript at session.end, with
// capture on. A transcript whose watermark file is missing, empty, does not
// parse, names a point past the transcript's end or was written while
// capture was off is seen for the first time: it predates the client or the
// recording, its file was removed for age, or a write of it was torn or
// failed, since prompt.submit pins every transcript that exists. A recording
// starts at a prompt that ran with capture on and never reaches back.
// Nothing in it before this moment is uploaded, so it is sealed at its end
// and nothing is read. A payload, the reply the event carries, is answered
// only when the offset is governed, also past the transcript's end, since
// the payload is not read from the file. A delegate's transcript, which no
// prompt pins, does not come here. unsaved is the error of an offset that
// was not saved after every try.
func replyDelta(store *Store, path, payload string) (reply transcriptText, unsaved, err error) {
	offset, governed, ok := readWatermark(store, path)
	if payload != "" && governed {
		return transcriptText{text: payload}, nil, nil
	}
	if fi, err := os.Stat(path); err == nil && offset > fi.Size() {
		ok = false
	}
	if !ok || !governed {
		// Capture is on at this event and nothing before the seal is read,
		// so the seal carries the flag, and a later session.end with no
		// prompt between uploads what follows it.
		return transcriptText{}, sealTranscript(store, path, true), nil
	}
	return takeDelta(store, path, turnReader{})
}

// The removal by age of watermark files: one is written for each transcript
// and is never needed again once its session is over, so a prompt removes
// those no hook wrote for watermarkMaxAge, at most once in prunePeriod.
const (
	watermarkMaxAge = 30 * 24 * time.Hour
	prunePeriod     = 24 * time.Hour
	pruneStamp      = "capture-prune.stamp"
)

// pruneWatermarks removes each capture-*.offset file in the state folder
// whose modification time is more than watermarkMaxAge before now. The
// stamp file holds the time of the last pass, and a pass less than
// prunePeriod ago means no directory is read. A stamp that does not read,
// or one in the future, lets the pass run. A removal that fails is skipped,
// since capture never fails a hook.
func pruneWatermarks(store *Store, now time.Time) {
	stamp := store.statePath(pruneStamp)
	if raw, err := os.ReadFile(stamp); err == nil { // #nosec G304 -- our own state file
		if last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw))); err == nil {
			if age := now.Sub(last); age >= 0 && age < prunePeriod {
				return
			}
		}
	}
	_ = os.WriteFile(stamp, []byte(now.UTC().Format(time.RFC3339)), 0o600)
	dir := filepath.Dir(stamp)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "capture-") || !strings.HasSuffix(name, ".offset") {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > watermarkMaxAge {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// sealTranscript advances a transcript's watermark to the file's current end
// WITHOUT capturing, with governed as its flag. A delegate's stop with
// capture off seals with the flag false, as the capture-off boundary of a
// file no prompt.submit pins: text sealed there was produced under an
// inactive directive and is permanently out of reach. A first-seen
// session.end with capture on seals with the flag true, since its recording
// starts at the seal, and so does a delegate's stop that may predate the
// recording. It returns the error of an offset that was not saved after
// every try.
func sealTranscript(store *Store, path string, governed bool) error {
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	return writeWatermark(store, path, fi.Size(), governed)
}

// takeDelta returns the assistant text appended to a transcript since the
// last capture, advancing a per-transcript byte-offset state file. turn is
// the zero value for a main transcript, and for a delegate's own it says
// what the stop told about it. A shrunken file (rotation/replacement) resets
// the offset. Every error path returns what it safely can; capture never
// blocks a hook. unsaved is the error of an offset that was not saved after
// every try: the text still returns, and the next read returns it again.
//
// The watermark only ever advances to the end of the last COMPLETE line. The
// harness appends to this file concurrently, so its tail is routinely a
// half-written record; consuming one would parse garbage and then skip the
// finished line on the next call, silently losing that turn forever.
func takeDelta(store *Store, path string, turn turnReader) (delta transcriptText, unsaved, err error) {
	delta, end, err := readDelta(store, path, turn)
	if end > 0 {
		// takeDelta only runs under an active capture directive, so the flag is
		// always set here.
		unsaved = writeWatermark(store, path, end, true)
	}
	return delta, unsaved, err
}

// readDelta is takeDelta without the advance: it returns the offset that
// takeDelta saves, 0 when nothing finished since the last capture and beside
// an error.
func readDelta(store *Store, path string, turn turnReader) (delta transcriptText, end int64, err error) {
	f, err := os.Open(path) // #nosec G304 -- path comes from the harness's own hook payload
	if err != nil {
		return transcriptText{}, 0, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return transcriptText{}, 0, err
	}

	offset, _, saved := readWatermark(store, path)
	if offset > fi.Size() {
		offset = 0 // transcript rotated or replaced; start over
	}
	end, err = lastCompleteLineEnd(f, fi.Size())
	if err != nil {
		return transcriptText{}, 0, err
	}
	if end <= offset {
		return transcriptText{nothingNew: saved}, 0, nil // nothing finished since last time
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return transcriptText{}, 0, err
	}

	turn.fromStart = offset == 0
	skipped, err := eachTranscriptLine(io.LimitReader(f, end-offset), turn.read)
	if err != nil {
		return transcriptText{}, 0, err // transient: leave the watermark, retry this range
	}
	if skipped {
		store.logClientError(ClientError{Kind: "capture", Err: fmt.Sprintf(longRecordSkipped, path)})
	}
	// Claude Code names no turn. A Codex turn that began before the offset
	// was taken there, unless a message reached the delegate since, as one
	// does right after its own prompt saved the offset.
	earlier := turn.turnID == "" && !turn.mixed()
	if !turn.own && turn.turnID != "" && offset > 0 {
		turn.own = turnStartedBefore(f, offset, turn.turnID)
		earlier = turn.own && !turn.asked
	}
	delta = turn.result()
	delta.nothingNew = saved && offset > 0 && earlier && delta.text == ""
	return delta, end, nil
}

// longRecordSkipped is the error log's sentence for a read of a transcript
// that skipped one or more records over maxTranscriptLine. Its verb takes
// the transcript's path.
const longRecordSkipped = "skipped a record of more than 8 MiB in the transcript %s, so the recording of this turn may lack part of a reply"

// eachTranscriptLine calls fn with each line of r that is not empty, in
// order, and reports whether it skipped any. A line over maxTranscriptLine is
// skipped in a stream, as the audit spool's reader does, so one long record
// neither ends the read nor holds more than maxTranscriptLine plus one reader
// page of memory. line is valid only until fn returns.
func eachTranscriptLine(r io.Reader, fn func(line []byte)) (skipped bool, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	tooLong := false
	for {
		chunk, rerr := br.ReadSlice('\n')
		if !tooLong {
			line = append(line, chunk...)
		}
		if rerr == bufio.ErrBufferFull { // mid-line: keep accumulating (or skipping)
			if len(line) > maxTranscriptLine {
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
		case tooLong || len(rec) > maxTranscriptLine:
			skipped = true
		case len(rec) > 0:
			fn(rec)
		}
		tooLong, line = false, line[:0]
		if rerr == io.EOF {
			return skipped, nil
		}
	}
}

// lastCompleteLineEnd returns the offset just past the final newline in the
// file: the end of the last record the harness finished writing. Zero means
// no complete line exists yet. It reads backwards, so a large transcript costs
// one buffer rather than a full scan.
func lastCompleteLineEnd(f *os.File, size int64) (int64, error) {
	const chunk = 64 << 10
	buf := make([]byte, chunk)
	for pos := size; pos > 0; {
		n := int64(chunk)
		if pos < n {
			n = pos
		}
		pos -= n
		if _, err := f.ReadAt(buf[:n], pos); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return pos + int64(i) + 1, nil
		}
	}
	return 0, nil
}
