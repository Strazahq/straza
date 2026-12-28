package spool

import (
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// segmentBytes is how far the live file grows before an append parks it and
// starts the next one. The cap drops whole parked files, so a segment is
// what one drop costs, and an upload that fails starts again at the segment
// it was sending. Var, not const, so tests can shrink it.
var segmentBytes int64 = 3 << 20

// renameSpoolFile is os.Rename behind a seam, so tests can refuse a park as
// an open handle on Windows does.
var renameSpoolFile = os.Rename

// park renames the live file aside and reports whether it did. The
// time-ordered name is what sortParked reads the park order from. A rename
// that an open handle on Windows refuses leaves the live file to grow until
// a later append or drain can park it. The caller holds s.mu.
func (s *Spool) park() bool {
	name := "audit-pending-" + uuid.Must(uuid.NewV7()).String() + ".jsonl"
	return renameSpoolFile(s.path, filepath.Join(filepath.Dir(s.path), name)) == nil
}

// startSegment parks the live file when a record of n bytes would take it
// past segmentBytes. A record larger than that so stands alone in its file.
// It leaves the cap to Drain and EnforceCap, which list every parked file,
// so an append costs the same beside any number of them. The caller holds
// s.mu.
func (s *Spool) startSegment(n int64) {
	if fi, err := os.Stat(s.path); err == nil && fi.Size() > 0 && fi.Size()+n > segmentBytes {
		s.park()
	}
}

// EnforceCap drops the oldest parked files of a spool past its cap, for a
// machine with no live session, where no drain uploads and none fails. It
// waits for a drain, because a file whose upload is in flight would be
// counted lost after it landed. The newest parked file stays, because an
// older client left its whole backlog in one live file, and an upload gets a
// chance at that file first.
func (s *Spool) EnforceCap() {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	files, kept := parkedFiles(filepath.Dir(s.path)), s.liveBytes()
	if n := len(files) - 1; n >= 0 {
		if fi, err := os.Stat(files[n]); err == nil {
			kept += fi.Size()
		}
		files = files[:n]
	}
	s.enforceSpoolCap(files, kept, true)
}

// liveBytes is what the live file counts for against the cap. One that an
// open handle kept from parking counts as one segment, so the parked files
// do not go to make room for its growth.
func (s *Spool) liveBytes() int64 {
	fi, err := os.Stat(s.path)
	if err != nil {
		return 0
	}
	return min(fi.Size(), segmentBytes)
}

// parkedFiles returns the parked files in dir in the order they were parked.
func parkedFiles(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "audit-pending-*.jsonl"))
	sortParked(files)
	return files
}
