package store

import (
	"context"
	"errors"
	"testing"
)

// TestApproverAppVersionMigration pins migration 49 on both drivers: a device
// stored below it reads an empty app version and build 0 after the move up,
// the move down drops the reported app and keeps the row, and the move up
// again reads an empty version and 0. Below 49 the device read names columns
// that are gone, so it must fail with an error that is not ErrNotFound,
// which would read as a revoked device.
func TestApproverAppVersionMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 49 {
			t.Fatalf("newest migration = %d, want 49 or later", head)
		}
		down := func() {
			t.Helper()
			for v := head; v >= 49; v-- {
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
		type app struct {
			version string
			build   int
		}
		rows := []struct {
			name     string
			user     string
			setAbove app // the app set after the move up, or none
		}{
			{"a device stored below 49", "u-kim", app{}},
			{"a device stored below 49 and given an app above it", "u-lee", app{"0.1.28", 29}},
		}
		ids := make([]string, len(rows))
		appOf := func(id string) app {
			t.Helper()
			d, err := s.Approvers().GetDevice(ctx, id)
			if err != nil {
				t.Fatalf("GetDevice(%s): %v", id, err)
			}
			listed, err := s.Approvers().ListDevices(ctx, d.UserID)
			if err != nil || len(listed) != 1 || listed[0].AppVersion != d.AppVersion || listed[0].AppBuild != d.AppBuild {
				t.Fatalf("ListDevices(%s) = %+v, %v; want the one device with the app %q %d", d.UserID, listed, err, d.AppVersion, d.AppBuild)
			}
			return app{d.AppVersion, d.AppBuild}
		}

		down()
		// The rows are written with the columns of migration 48, because
		// InsertDevice names the columns of the newest one.
		for i, row := range rows {
			ids[i] = "apd_" + newID()
			if _, err := sq.exec(ctx, `INSERT INTO approver_devices (id, user_id, name, created_at)
				VALUES ($1, $2, $3, $4)`, ids[i], row.user, row.name, sq.tArg(now())); err != nil {
				t.Fatalf("%s: insert below 49: %v", row.name, err)
			}
		}

		up()
		for i, row := range rows {
			if got := appOf(ids[i]); got != (app{}) {
				t.Errorf("%s after the move up has the app %q %d, want empty and 0", row.name, got.version, got.build)
			}
			if row.setAbove == (app{}) {
				continue
			}
			if won, err := s.Approvers().SetDeviceApp(ctx, ids[i], 0, row.setAbove.version, row.setAbove.build); err != nil || !won {
				t.Fatalf("%s: SetDeviceApp = %v, %v; want it recorded", row.name, won, err)
			}
			if got := appOf(ids[i]); got != row.setAbove {
				t.Errorf("%s has the app %q %d after the set, want %q %d",
					row.name, got.version, got.build, row.setAbove.version, row.setAbove.build)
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
			var goneVersion string
			if err := sq.queryRow(ctx, `SELECT app_version FROM approver_devices WHERE id = $1`, ids[i]).Scan(&goneVersion); err == nil {
				t.Errorf("%s after the move down still has the app version %q, want the column gone", row.name, goneVersion)
			}
			var goneBuild int
			if err := sq.queryRow(ctx, `SELECT app_build FROM approver_devices WHERE id = $1`, ids[i]).Scan(&goneBuild); err == nil {
				t.Errorf("%s after the move down still has the app build %d, want the column gone", row.name, goneBuild)
			}
			if _, err := s.Approvers().GetDevice(ctx, ids[i]); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("%s: GetDevice below 49 = %v, want an error that is not ErrNotFound", row.name, err)
			}
		}

		up()
		for i, row := range rows {
			if got := appOf(ids[i]); got != (app{}) {
				t.Errorf("%s after the move up again has the app %q %d, want empty and 0", row.name, got.version, got.build)
			}
		}
	})
}
