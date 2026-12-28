package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
)

const testKeyPrefix = "test.key."

// TestSessionStarters pins which stored credential starts a session: a key
// row under the prefix, and a device that is active, holds a key and was not
// enrolled by strazactl. Every other device, a deleted one, a key under
// another prefix and another user's credential start none.
func TestSessionStarters(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		device := func(status, thumbprint, client string) func(id string) {
			return func(id string) {
				t.Helper()
				if _, err := s.Devices().Create(ctx, Device{UserID: id, Name: "m", Status: status, KeyThumbprint: thumbprint, ClientKind: client}); err != nil {
					t.Fatal(err)
				}
			}
		}
		key := func(prefix string) func(id string) {
			return func(id string) {
				t.Helper()
				if err := s.Settings().Set(ctx, prefix+id, `{}`); err != nil {
					t.Fatal(err)
				}
			}
		}
		both := func(fns ...func(id string)) func(id string) {
			return func(id string) {
				for _, fn := range fns {
					fn(id)
				}
			}
		}
		cases := []struct {
			name string
			give func(id string)
			want bool
		}{
			{"a-key", key(testKeyPrefix), true},
			{"a-machine", device("active", "tp-machine", DeviceClientKit), true},
			{"a-machine-of-no-kind", device("active", "tp-nokind", ""), true},
			{"key-and-two-machines", both(key(testKeyPrefix), device("active", "tp-both1", DeviceClientKit), device("active", "tp-both2", DeviceClientKit)), true},
			{"nothing", func(string) {}, false},
			{"a-disabled-machine", device("disabled", "tp-disabled", DeviceClientKit), false},
			{"a-machine-with-no-key", device("active", "", DeviceClientKit), false},
			{"a-strazactl-device", device("active", "tp-ctl", DeviceClientHuman), false},
			{"a-key-of-another-prefix", key("other.key."), false},
			{"a-revoked-machine", func(id string) {
				d, err := s.Devices().Create(ctx, Device{UserID: id, Name: "m", KeyThumbprint: "tp-revoked", ClientKind: DeviceClientKit})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Devices().Revoke(ctx, d.ID, "device revoked by admin", OutboxEvent{Subject: "straza.revocation.device", CE: `{"id":"` + d.ID + `"}`}); err != nil {
					t.Fatal(err)
				}
			}, false},
			{"a-removed-key", both(key(testKeyPrefix), func(id string) {
				if err := s.Settings().Delete(ctx, testKeyPrefix+id); err != nil {
					t.Fatal(err)
				}
			}), false},
		}
		ids := map[string]string{}
		var asked []string
		for _, tc := range cases {
			u, err := s.Users().Create(ctx, User{Username: tc.name})
			if err != nil {
				t.Fatal(err)
			}
			tc.give(u.ID)
			ids[tc.name] = u.ID
			asked = append(asked, u.ID)
		}
		// A user who holds a key and is not asked about stays out of the answer.
		other, err := s.Users().Create(ctx, User{Username: "not-asked"})
		if err != nil {
			t.Fatal(err)
		}
		key(testKeyPrefix)(other.ID)

		got, err := s.Users().SessionStarters(ctx, asked, testKeyPrefix)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{}
		for _, tc := range cases {
			if got[ids[tc.name]] != tc.want {
				t.Errorf("%s: starts a session = %v, want %v", tc.name, got[ids[tc.name]], tc.want)
			}
			if tc.want {
				want[ids[tc.name]] = true
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("SessionStarters = %v, want exactly the ids %v", got, slices.Collect(maps.Keys(want)))
		}
		if empty, err := s.Users().SessionStarters(ctx, nil, testKeyPrefix); err != nil || len(empty) != 0 {
			t.Errorf("no ids = %v (err %v), want an empty map", empty, err)
		}
	})
}

// countedConn is a sqlite connection that counts its queries in n.
type countedConn struct {
	driver.Conn
	n *int
}

func (c countedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	*c.n++
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

// countedConnector opens countedConn connections to one sqlite file.
type countedConnector struct {
	inner driver.Driver
	dsn   string
	n     *int
}

func (c countedConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return countedConn{conn, c.n}, nil
}

func (c countedConnector) Driver() driver.Driver { return c.inner }

// TestSessionStartersReadsOnce pins that a page of any length costs one
// query, and that a page with nobody to ask about costs none.
func TestSessionStartersReadsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	seedSQLite(t, path)
	plain, err := openSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	inner := plain.(*sqlStore).db.Driver()
	_ = plain.Close()
	n := 0
	db := sql.OpenDB(countedConnector{inner: inner, dsn: "file:" + url.PathEscape(filepath.ToSlash(path)), n: &n})
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	counted := &sqlStore{db: db, d: dialectSQLite}

	for _, size := range []int{0, 1, 50} {
		ids := make([]string, size)
		for i := range ids {
			ids[i] = fmt.Sprintf("user-%02d", i)
		}
		n = 0
		if _, err := counted.Users().SessionStarters(context.Background(), ids, testKeyPrefix); err != nil {
			t.Fatal(err)
		}
		if want := min(size, 1); n != want {
			t.Errorf("%d users cost %d queries, want %d", size, n, want)
		}
	}
}
