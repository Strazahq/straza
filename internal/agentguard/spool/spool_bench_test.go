package spool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// parkSegments writes n parked files of size bytes each into dir, filled
// with records of about 1 KiB, under names in the order of parking.
func parkSegments(tb testing.TB, dir string, n, size int) {
	tb.Helper()
	line := `{"id":"` + strings.Repeat("r", 1000) + `"}` + "\n"
	body := []byte(strings.Repeat(line, size/len(line)))
	for range n {
		p := filepath.Join(dir, "audit-pending-"+uuid.Must(uuid.NewV7()).String()+".jsonl")
		if err := os.WriteFile(p, body, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
}

// BenchmarkSpoolAppend measures one append, without the sync to disk, whose
// cost belongs to the disk: to an empty spool, beside 32 MiB of parked
// files, beside 30,000 parked files of one record, which failed drains
// leave, and one that parks a full live file.
func BenchmarkSpoolAppend(b *testing.B) {
	oldSync := syncSpoolFile
	syncSpoolFile = func(*os.File) error { return nil }
	b.Cleanup(func() { syncSpoolFile = oldSync })
	const segment = 3 << 20
	rec := toolRecord("ls", "allow", "s1", "snap")
	rows := []struct {
		name   string
		parked int
		size   int  // bytes of one parked file
		full   bool // the live file is full before each append
	}{
		{"empty spool", 0, 0, false},
		{"beside 32 MiB of parked files", 11, segment, false},
		{"beside 30000 parked files", 30000, 1100, false},
		{"that parks a full live file", 10, segment, true},
		{"that parks a full live file beside 30000 parked files", 30000, 1100, true},
	}
	for _, row := range rows {
		b.Run(row.name, func(b *testing.B) {
			dir := b.TempDir()
			sp := NewSpool(filepath.Join(dir, "spool.jsonl"))
			parkSegments(b, dir, row.parked, row.size)
			full := []byte(strings.Repeat(`{"id":"`+strings.Repeat("r", 1000)+`"}`+"\n", segment/1010))
			for b.Loop() {
				if row.full {
					b.StopTimer()
					if err := os.WriteFile(sp.path, full, 0o600); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if err := sp.AppendCE("straza.audit.tool", rec); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
