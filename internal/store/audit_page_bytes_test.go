package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/audit"
)

// TestAuditPageStopsAtItsBytes pins the bound of one audit read: a page
// ends with the record that takes its text to AuditPageBytes, in both read
// orders and in the window read, so a thousand records near the size bound
// are never held at once. The cursor then reads the rest, and only an
// empty page ends a walk.
func TestAuditPageStopsAtItsBytes(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		const total, size = 100, 200 << 10
		pad := strings.Repeat("x", size)
		var events []ChainEvent
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("big-%03d", i)
			events = append(events, ChainEvent{CEID: id, CE: fmt.Sprintf(`{"id":%q,"type":"straza.audit.tool","data":{"pad":%q}}`, id, pad)})
		}
		if n, err := s.Audit().AppendChained(ctx, events, audit.Genesis, audit.Link); err != nil || n != total {
			t.Fatalf("AppendChained = %d, %v", n, err)
		}
		// One page holds the records whose text reaches the bound and no more.
		page := 0
		for sum := 0; sum < AuditPageBytes; page++ {
			sum += len(events[page].CE)
		}
		if page >= total {
			t.Fatalf("the seed of %d records fits one page of %d", total, page)
		}
		since := time.Now().Add(-time.Hour)
		reads := []struct {
			name      string
			read      func(after int64) ([]AuditRecord, error)
			wantFirst int
		}{
			{"oldest first", func(after int64) ([]AuditRecord, error) {
				return s.Audit().ListFiltered(ctx, AuditFilter{}, after, 1000)
			}, 0},
			{"the window read", func(after int64) ([]AuditRecord, error) {
				return s.Audit().ListSince(ctx, since, after, 1000)
			}, 0},
		}
		for _, tt := range reads {
			t.Run(tt.name, func(t *testing.T) {
				var got, pages int
				for after := int64(0); ; pages++ {
					recs, err := tt.read(after)
					if err != nil {
						t.Fatal(err)
					}
					if len(recs) == 0 {
						break
					}
					if pages == 0 && len(recs) != page {
						t.Errorf("the first page holds %d records, want %d", len(recs), page)
					}
					got += len(recs)
					after = recs[len(recs)-1].Seq
				}
				if got != total {
					t.Errorf("the walk read %d records in %d pages, want %d", got, pages, total)
				}
			})
		}
		t.Run("newest first", func(t *testing.T) {
			recs, err := s.Audit().ListRecentFiltered(ctx, AuditFilter{}, 1000)
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != page {
				t.Fatalf("the page holds %d records, want %d", len(recs), page)
			}
			if want := fmt.Sprintf(`{"id":"big-%03d"`, total-1); !strings.HasPrefix(recs[0].CE, want) {
				t.Errorf("the page starts with %.20s, want the newest record %s", recs[0].CE, want)
			}
		})
		t.Run("a page under the bound is whole", func(t *testing.T) {
			recs, err := s.Audit().ListFiltered(ctx, AuditFilter{}, 0, 10)
			if err != nil || len(recs) != 10 {
				t.Errorf("a page of 10 = %d records, %v", len(recs), err)
			}
		})
	})
}
