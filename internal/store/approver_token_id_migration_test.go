package store

import (
	"context"
	"errors"
	"testing"
)

// TestApproverTokenIDMigration pins migration 48 on both drivers: a device
// stored below it reads an empty token id after the move up, the move down
// drops the id and keeps the row, and the move up again reads an empty id.
// Below 48 the device read names a column that is gone, so it must fail
// with an error that is not ErrNotFound, which would read as a revoked
// device.
func TestApproverTokenIDMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 48 {
			t.Fatalf("newest migration = %d, want 48 or later", head)
		}
		down := func() {
			t.Helper()
			for v := head; v >= 48; v-- {
				if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
					t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
				}
			}
		}
		up := func() {
			t.Helper()
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(head) = %d, %v", got, err)
			}
		}
		rows := []struct {
			name     string
			user     string
			setAbove string // the token id set after the move up, or none
		}{
			{"a device stored below 48", "u-kim", ""},
			{"a device stored below 48 and given an id above it", "u-lee", "jti-a"},
		}
		ids := make([]string, len(rows))
		tokenID := func(id string) string {
			t.Helper()
			d, err := s.Approvers().GetDevice(ctx, id)
			if err != nil {
				t.Fatalf("GetDevice(%s): %v", id, err)
			}
			listed, err := s.Approvers().ListDevices(ctx, d.UserID)
			if err != nil || len(listed) != 1 || listed[0].TokenID != d.TokenID {
				t.Fatalf("ListDevices(%s) = %+v, %v; want the one device with the id %q", d.UserID, listed, err, d.TokenID)
			}
			return d.TokenID
		}

		down()
		// The rows are written with the columns of migration 47, because
		// InsertDevice names the columns of the newest one.
		for i, row := range rows {
			ids[i] = "apd_" + newID()
			if _, err := sq.exec(ctx, `INSERT INTO approver_devices (id, user_id, name, created_at)
				VALUES ($1, $2, $3, $4)`, ids[i], row.user, row.name, sq.tArg(now())); err != nil {
				t.Fatalf("%s: insert below 48: %v", row.name, err)
			}
		}

		up()
		for i, row := range rows {
			if got := tokenID(ids[i]); got != "" {
				t.Errorf("%s after the move up has the token id %q, want empty", row.name, got)
			}
			if row.setAbove == "" {
				continue
			}
			if err := s.Approvers().SetDeviceTokenID(ctx, ids[i], row.setAbove, ""); err != nil {
				t.Fatalf("%s: SetDeviceTokenID: %v", row.name, err)
			}
			if got := tokenID(ids[i]); got != row.setAbove {
				t.Errorf("%s has the token id %q after the set, want %q", row.name, got, row.setAbove)
			}
		}

		down()
		var n int
		if err := sq.queryRow(ctx, `SELECT COUNT(*) FROM approver_devices`).Scan(&n); err != nil || n != len(rows) {
			t.Errorf("the devices after the move down = %d, %v; want %d", n, err, len(rows))
		}
		for i, row := range rows {
			var name string
			if err := sq.queryRow(ctx, `SELECT name FROM approver_devices WHERE id = $1`, ids[i]).Scan(&name); err != nil || name != row.name {
				t.Errorf("%s after the move down reads %q, %v; want the row with its name", row.name, name, err)
			}
			var gone string
			if err := sq.queryRow(ctx, `SELECT token_id FROM approver_devices WHERE id = $1`, ids[i]).Scan(&gone); err == nil {
				t.Errorf("%s after the move down still has the token id %q, want the column gone", row.name, gone)
			}
			if _, err := s.Approvers().GetDevice(ctx, ids[i]); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("%s: GetDevice below 48 = %v, want an error that is not ErrNotFound", row.name, err)
			}
		}

		up()
		for i, row := range rows {
			if got := tokenID(ids[i]); got != "" {
				t.Errorf("%s after the move up again has the token id %q, want empty", row.name, got)
			}
		}
	})
}
