package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
)

// TestUsersGetByUsernameAnyCase pins that the exact username wins, that one
// live user whose name differs only in case is found, that several are
// ErrConflict, and that a deleted user is never answered.
func TestUsersGetByUsernameAnyCase(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		for _, name := range []string{"ADA@example.com", "ben", "BEN", "Kim", "KIM", "a_b", "Zoë", "ZOË-2"} {
			createOldName(t, s, name)
		}
		for _, name := range []string{"Gone", "GONE", "Eve"} {
			u := createOldName(t, s, name)
			if name != "GONE" {
				if _, err := s.Users().SoftDelete(ctx, u.ID, nil); err != nil {
					t.Fatalf("SoftDelete %s: %v", name, err)
				}
			}
		}
		for _, tc := range []struct {
			name, username, want string
			err                  error
		}{
			{"the exact name", "ADA@example.com", "ADA@example.com", nil},
			{"one name in another case", "ada@EXAMPLE.com", "ADA@example.com", nil},
			{"the exact name beside another case", "ben", "ben", nil},
			{"the other exact name", "BEN", "BEN", nil},
			{"two names in another case", "kim", "", ErrConflict},
			{"a deleted name in another case does not count", "gone", "GONE", nil},
			{"a deleted exact name does not hide the live one", "Gone", "GONE", nil},
			{"only a deleted name", "eve", "", ErrNotFound},
			{"an unknown name", "nobody", "", ErrNotFound},
			{"an empty name", "", "", ErrNotFound},
			{"no character is a wildcard", "a%b", "", ErrNotFound},
			{"an underscore means itself", "aXb", "", ErrNotFound},
			{"the ASCII letters of a name with others fold", "ZOë", "Zoë", nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				u, err := s.Users().GetByUsernameAnyCase(ctx, tc.username)
				if !errors.Is(err, tc.err) || u.Username != tc.want {
					t.Errorf("GetByUsernameAnyCase(%q) = %q, %v, want %q, %v", tc.username, u.Username, err, tc.want, tc.err)
				}
			})
		}
		// A letter outside ASCII folds as the database's lower does, which
		// SQLite never does and Postgres does by its locale.
		t.Run("a letter outside ASCII folds as the database folds it", func(t *testing.T) {
			var folds bool
			sq := s.(*sqlStore)
			if err := sq.queryRow(ctx, `SELECT lower('Ë') = 'ë'`).Scan(&folds); err != nil {
				t.Fatal(err)
			}
			if folds && sq.d == dialectSQLite {
				t.Error("SQLite folded a letter outside ASCII")
			}
			u, err := s.Users().GetByUsernameAnyCase(ctx, "zoë-2")
			if folds && (err != nil || u.Username != "ZOË-2") || !folds && !errors.Is(err, ErrNotFound) {
				t.Errorf("GetByUsernameAnyCase(zoë-2) = %q, %v while the database folds Ë is %v", u.Username, err, folds)
			}
		})
	})
}

// createOldName creates the user username as an older strazad could, beside
// a user who has the name in another case.
func createOldName(t *testing.T, s Store, username string) User {
	t.Helper()
	u, err := s.Users().Create(context.Background(), User{Username: "old-" + newID()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.(*sqlStore).exec(context.Background(), `UPDATE users SET username = $1 WHERE id = $2`, username, u.ID); err != nil {
		t.Fatalf("store the name %s: %v", username, err)
	}
	u.Username = username
	return u
}

// TestUsernameIsOneNameInAnyCase pins that no write gives a user a name
// another live user has in another case, that a user may change the case of
// the own name, and that a pair an older strazad stored can still be written.
func TestUsernameIsOneNameInAnyCase(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		ada, ben := createOldName(t, s, "ada"), createOldName(t, s, "ben")
		gone := createOldName(t, s, "Eve")
		if _, err := s.Users().SoftDelete(ctx, gone.ID, nil); err != nil {
			t.Fatal(err)
		}
		if names, err := s.Users().ListNameVariants(ctx); err != nil || len(names) != 0 {
			t.Errorf("ListNameVariants without a pair = %v, %v, want none", names, err)
		}
		kim, twin := createOldName(t, s, "Kim"), createOldName(t, s, "KIM")
		if names, err := s.Users().ListNameVariants(ctx); err != nil || len(names) != 2 || !strings.EqualFold(names[0], "kim") || !strings.EqualFold(names[1], "kim") {
			t.Errorf("ListNameVariants = %v, %v, want Kim and KIM", names, err)
		}

		create := func(name string) error { _, err := s.Users().Create(ctx, User{Username: name}); return err }
		rename := func(id, name string) error { _, _, err := s.Users().Rename(ctx, id, name); return err }
		update := func(id, name string) error {
			u, err := s.Users().GetByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			u.Username, u.Display = name, "changed"
			_, _, err = s.Users().UpdateRenaming(ctx, u)
			return err
		}
		for _, tc := range []struct {
			name string
			err  error
			want error
		}{
			{"a create in another case", create("ADA"), ErrConflict},
			{"a create of the same name", create("ada"), ErrConflict},
			{"a create of a name only a deleted user had in another case", create("eve"), nil},
			{"a rename onto another case", rename(ben.ID, "Ada"), ErrConflict},
			{"an update onto another case", update(ben.ID, "Ada"), ErrConflict},
			{"a rename of the own name to another case", rename(ada.ID, "Ada"), nil},
			{"an update of the own name to another case", update(ada.ID, "aDA"), nil},
			{"an update of one user of an old pair", update(kim.ID, "Kim"), nil},
			{"an update of the other one", update(twin.ID, "KIM"), nil},
			{"a rename of one user of an old pair to a third spelling", rename(kim.ID, "kIM"), ErrConflict},
		} {
			if !errors.Is(tc.err, tc.want) {
				t.Errorf("%s = %v, want %v", tc.name, tc.err, tc.want)
			}
		}
		for id, want := range map[string]string{ada.ID: "aDA", ben.ID: "ben", kim.ID: "Kim", twin.ID: "KIM"} {
			if u, err := s.Users().GetByID(ctx, id); err != nil || u.Username != want {
				t.Errorf("user %s is named %q, %v, want %s", id, u.Username, err, want)
			}
		}

		// A create that starts while another write of the name is not
		// committed waits for it and then sees it.
		sq := s.(*sqlStore)
		tx, err := sq.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := (userRepo{sq}).nameFree(ctx, tx, "nova", ben.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, sq.q(`UPDATE users SET username = $1 WHERE id = $2`), "nova", ben.ID); err != nil {
			t.Fatal(err)
		}
		second := make(chan error, 1)
		go func() { second <- create("Nova") }()
		select {
		case err := <-second:
			t.Fatalf("a create of Nova beside an open write of nova answered %v, want it to wait", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-second; !errors.Is(err, ErrConflict) {
			t.Errorf("a create of Nova after nova was stored = %v, want ErrConflict", err)
		}
	})
}

// TestCreateBesideAnotherWriter pins that a create on SQLite waits for
// another process that writes the same file, as strazad and a command on its
// host do, and never fails because the file is locked.
func TestCreateBesideAnotherWriter(t *testing.T) {
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "two.db")
	var stores []Store
	for range 2 {
		s, err := Open(config.Config{Store: config.Store{Driver: config.DriverSQLite, DSN: dsn}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		stores = append(stores, s)
	}
	errs := make(chan error, len(stores))
	for i, s := range stores {
		go func() {
			var err error
			for n := range 150 {
				if _, e := s.Users().Create(ctx, User{Username: fmt.Sprintf("user-%d-%d", i, n)}); e != nil {
					err = errors.Join(err, e)
				}
			}
			errs <- err
		}()
	}
	for range stores {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}
