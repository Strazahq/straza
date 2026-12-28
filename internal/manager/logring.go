package manager

import (
	"bytes"
	"strings"
	"sync"
	"time"

	"github.com/strazahq/straza/internal/redact"
)

// ringLineMax is the most bytes one line takes in a Ring, whose lines come
// from an MCP server and its process. partMax is the most of a line that
// Write holds until it ends, and partEdge what a line cut there loses of its
// end: more than the start of a token has before redact knows its shape.
const (
	ringLineMax = 8 << 10
	partMax     = 64 << 10
	partEdge    = 64
)

// Entry is one runtime log line with the time the ring received it, which
// is the only clock the console can trust across runtimes that stamp
// nothing, stamp local time, or stamp in their own format.
type Entry struct {
	At   time.Time
	Line string
}

// Ring is a bounded in-memory line buffer for app runtime output (stdout and
// stderr, served by `strazactl apps logs`). It is also an io.Writer that
// splits raw stream chunks into lines.
type Ring struct {
	mu    sync.Mutex
	lines []string
	times []time.Time
	next  int
	full  bool
	part  strings.Builder // trailing partial line from Write, at most partMax
	over  bool            // part lost the end of its line
}

// NewRing returns a ring holding at most capacity lines.
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = 256
	}
	return &Ring{lines: make([]string, capacity), times: make([]time.Time, capacity)}
}

// Append adds one complete line.
func (r *Ring) Append(line string) {
	r.mu.Lock()
	r.append(line)
	r.mu.Unlock()
}

// append keeps line as shown writes it, so no reader of the ring meets an
// address's user information or query, or a credential shape redact knows. A
// line longer than ringLineMax is then cut in the middle, so no cut leaves a
// part of a secret that has no such shape.
func (r *Ring) append(line string) {
	r.lines[r.next], _ = redact.Middle(shown(line), ringLineMax)
	r.times[r.next] = time.Now()
	r.next = (r.next + 1) % len(r.lines)
	if r.next == 0 {
		r.full = true
	}
}

// Write implements io.Writer for process stderr/stdout streams: complete
// lines are appended; a trailing partial line is buffered until its newline
// arrives. A line longer than partMax keeps its head and ends in "…".
func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for rest, ended := p, true; ended; {
		var chunk []byte
		chunk, rest, ended = bytes.Cut(rest, []byte("\n"))
		if room := partMax - r.part.Len(); len(chunk) > room {
			chunk, r.over = chunk[:room], true
		}
		r.part.Write(chunk)
		if !ended {
			break
		}
		line := strings.TrimRight(r.part.String(), "\r")
		if r.over {
			line = shown(line)
			line = strings.ToValidUTF8(line[:max(0, len(line)-partEdge)], "") + "…"
		}
		r.append(line)
		r.part.Reset()
		r.over = false
	}
	return len(p), nil
}

// Last returns up to n lines, oldest first.
func (r *Ring) Last(n int) []string {
	entries := r.Entries(n)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Line
	}
	return out
}

// Entries returns up to n entries, oldest first, each with its receive time.
func (r *Ring) Entries(n int) []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	size := r.next
	if r.full {
		size = len(r.lines)
	}
	if n <= 0 || n > size {
		n = size
	}
	out := make([]Entry, 0, n)
	start := r.next - n
	if start < 0 {
		start += len(r.lines)
	}
	for i := 0; i < n; i++ {
		j := (start + i) % len(r.lines)
		out = append(out, Entry{At: r.times[j], Line: r.lines[j]})
	}
	return out
}
