package store

import (
	"context"
	"regexp"
	"testing"
	"time"
)

// storeTimeText is the text tArg writes on sqlite: UTC with nine fraction
// digits.
var storeTimeText = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)

// TestSettingsWritesStampTheStoreTime pins settings.updated_at after each
// write of a settings row. On sqlite the row holds the text the store's
// other times have, with nine fraction digits, and on Postgres the write
// still lands. A row stored by the column default stands in for one an
// older strazad wrote.
func TestSettingsWritesStampTheStoreTime(t *testing.T) {
	const key = "test.setting"
	stored := func(key, value string) func(t *testing.T, s Store) {
		return func(t *testing.T, s Store) {
			t.Helper()
			if _, err := s.(*sqlStore).exec(context.Background(), `INSERT INTO settings (key, value) VALUES ($1, $2)`, key, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name  string
		key   string
		setup func(t *testing.T, s Store)
		write func(t *testing.T, s Store) error
		want  string
	}{
		{"Set writes a new key", key, nil,
			func(t *testing.T, s Store) error { return s.Settings().Set(context.Background(), key, "new") }, "new"},
		{"Set overwrites a key", key, stored(key, "old"),
			func(t *testing.T, s Store) error { return s.Settings().Set(context.Background(), key, "new") }, "new"},
		{"SetIfAbsent writes a new key", key, nil,
			func(t *testing.T, s Store) error { return s.Settings().SetIfAbsent(context.Background(), key, "new") }, "new"},
		{"Update rewrites a key", key, stored(key, "old"),
			func(t *testing.T, s Store) error { return s.Settings().Update(context.Background(), key, "new") }, "new"},
		{"a publish takes a removed server out of the pause set", pausedKey,
			func(t *testing.T, s Store) {
				seedServers(t, s, "demo")
				stored(pausedKey, `["demo","other"]`)(t, s)
			},
			func(t *testing.T, s Store) error {
				_, err := s.Drafts().Publish(context.Background(), planOf(t, s, removal(kindApp, "demo")))
				return err
			}, `["other"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachStore(t, func(t *testing.T, s Store) {
				ctx := context.Background()
				sq := s.(*sqlStore)
				if tc.setup != nil {
					tc.setup(t, s)
				}
				before := time.Now().UTC().Truncate(time.Microsecond)
				if err := tc.write(t, s); err != nil {
					t.Fatal(err)
				}
				after := time.Now().UTC()
				var value string
				var at scanTime
				if err := sq.queryRow(ctx, `SELECT value, updated_at FROM settings WHERE key = $1`, tc.key).Scan(&value, &at); err != nil {
					t.Fatalf("read the row back: %v", err)
				}
				if value != tc.want {
					t.Errorf("value = %q, want %q", value, tc.want)
				}
				if at.t.Before(before) || at.t.After(after) {
					t.Errorf("updated_at = %v, want a time from %v to %v", at.t, before, after)
				}
				if sq.d != dialectSQLite {
					return
				}
				var text string
				if err := sq.queryRow(ctx, `SELECT CAST(updated_at AS TEXT) FROM settings WHERE key = $1`, tc.key).Scan(&text); err != nil {
					t.Fatal(err)
				}
				if !storeTimeText.MatchString(text) {
					t.Errorf("sqlite stores updated_at as %q, want UTC text with nine fraction digits", text)
				}
			})
		})
	}
}
