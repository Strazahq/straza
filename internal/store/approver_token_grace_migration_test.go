package store

import (
	"context"
	"errors"
	"testing"
)

// TestApproverTokenGraceMigration pins migration 50 on both drivers: a
// device stored below it reads no replaced token after the move up and
// keeps its token id, the move down drops the replaced token and keeps the
// row and its token id, and the move up again reads no replaced token.
// Below 50 the device read names a column that is gone, so it must fail
// with an error that is not ErrNotFound, which would read as a revoked
// device.
func TestApproverTokenGraceMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 50 {
			t.Fatalf("newest migration = %d, want 50 or later", head)
		}
		down := func() {
			t.Helper()
			for v := head; v >= 50; v-- {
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
			setAbove string // the token recorded after the move up, or none
			token    string // the token id the row holds after it
			prev     string // the replaced token it holds after it
		}{
			{"a device stored below 50", "u-kim", "", "jti-below", ""},
			{"a device stored below 50 and given a token above it", "u-lee", "jti-above", "jti-above", "jti-below"},
		}
		ids := make([]string, len(rows))
		tokens := func(id string) (token, prev string) {
			t.Helper()
			d, err := s.Approvers().GetDevice(ctx, id)
			if err != nil {
				t.Fatalf("GetDevice(%s): %v", id, err)
			}
			listed, err := s.Approvers().ListDevices(ctx, d.UserID)
			if err != nil || len(listed) != 1 || listed[0].PrevTokenID != d.PrevTokenID {
				t.Fatalf("ListDevices(%s) = %+v, %v; want the one device with the replaced token %q", d.UserID, listed, err, d.PrevTokenID)
			}
			return d.TokenID, d.PrevTokenID
		}

		down()
		// The rows are written with the columns of migration 49, because
		// InsertDevice names the columns of the newest one.
		for i, row := range rows {
			ids[i] = "apd_" + newID()
			if _, err := sq.exec(ctx, `INSERT INTO approver_devices (id, user_id, name, created_at, token_id)
				VALUES ($1, $2, $3, $4, $5)`, ids[i], row.user, row.name, sq.tArg(now()), "jti-below"); err != nil {
				t.Fatalf("%s: insert below 50: %v", row.name, err)
			}
		}

		up()
		for i, row := range rows {
			if token, prev := tokens(ids[i]); token != "jti-below" || prev != "" {
				t.Errorf("%s after the move up reads token %q and replaced %q, want %q and none", row.name, token, prev, "jti-below")
			}
			if row.setAbove == "" {
				continue
			}
			if err := s.Approvers().SetDeviceTokenID(ctx, ids[i], row.setAbove, ""); err != nil {
				t.Fatalf("%s: SetDeviceTokenID: %v", row.name, err)
			}
			if token, prev := tokens(ids[i]); token != row.token || prev != row.prev {
				t.Errorf("%s after the set reads token %q and replaced %q, want %q and %q", row.name, token, prev, row.token, row.prev)
			}
		}

		down()
		var n int
		if err := sq.queryRow(ctx, `SELECT COUNT(*) FROM approver_devices`).Scan(&n); err != nil || n != len(rows) {
			t.Errorf("the devices after the move down = %d, %v; want %d", n, err, len(rows))
		}
		for i, row := range rows {
			var token string
			if err := sq.queryRow(ctx, `SELECT token_id FROM approver_devices WHERE id = $1`, ids[i]).Scan(&token); err != nil || token != row.token {
				t.Errorf("%s after the move down reads token %q, %v; want %q", row.name, token, err, row.token)
			}
			var prev string
			if err := sq.queryRow(ctx, `SELECT prev_token_id FROM approver_devices WHERE id = $1`, ids[i]).Scan(&prev); err == nil {
				t.Errorf("%s after the move down still has the replaced token %q, want the column gone", row.name, prev)
			}
			if _, err := s.Approvers().GetDevice(ctx, ids[i]); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("%s: GetDevice below 50 = %v, want an error that is not ErrNotFound", row.name, err)
			}
		}

		up()
		for i, row := range rows {
			if token, prev := tokens(ids[i]); token != row.token || prev != "" {
				t.Errorf("%s after the move up again reads token %q and replaced %q, want %q and none", row.name, token, prev, row.token)
			}
		}
	})
}
