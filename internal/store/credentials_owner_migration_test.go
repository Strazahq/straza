package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestCredentialsOnePerOwnerMigration pins migration 55 on both drivers.
// Before 55 the table holds duplicate rows of one owner, rows of different
// owners and the rows of servers whose stored manifest names the credential
// kind service_token. The move up keeps the row of each owner that was
// written last, gives the kind service_token to the server's and the roles'
// rows of such a server, and refuses a second row of one owner. The move
// down deletes a server's or a role's row whose kind its server's manifest
// no longer names, puts the other service_token rows back to static, keeps
// what the move up deleted deleted and lets a second row in again. A second
// move up keeps one row of each owner, and every row that matches its
// server has the kind it had before the move down.
func TestCredentialsOnePerOwnerMigration(t *testing.T) {
	forEachStore(t, func(t *testing.T, s Store) {
		ctx := context.Background()
		sq := s.(*sqlStore)
		_, head, err := sq.migrationRange()
		if err != nil {
			t.Fatal(err)
		}
		if head < 55 {
			t.Fatalf("newest migration = %d, want 55 or later", head)
		}
		for v := head; v > 54; v-- {
			if got, err := sq.MigrateTo(ctx, v-1); err != nil || got != v-1 {
				t.Fatalf("MigrateTo(%d) = %d, %v", v-1, got, err)
			}
		}

		manifest := func(runtime, credential string) string {
			if credential == "" {
				return `{"straza":{"runtime":{"kind":"` + runtime + `"}}}`
			}
			return `{"straza":{"runtime":{"kind":"` + runtime + `"},"credential":{"kind":"` + credential + `"}}}`
		}
		server := func(name, runtime, credential string) App {
			t.Helper()
			a, err := s.Apps().Create(ctx, App{Name: name, RuntimeKind: runtime, Manifest: manifest(runtime, credential)})
			if err != nil {
				t.Fatalf("store the server %s at 54: %v", name, err)
			}
			return a
		}
		plain := server("plain-api", "remote", CredStatic)
		bare := server("bare-api", "remote", "")
		token := server("token-api", "rest", CredServiceToken)
		gone := server("gone-api", "rest", CredServiceToken)
		if err := s.Apps().SoftDelete(ctx, gone.ID); err != nil {
			t.Fatal(err)
		}
		// left leaves service_token for static after the move up, and
		// joined takes service_token in place of static.
		left := server("left-api", "rest", CredServiceToken)
		joined := server("joined-api", "rest", CredStatic)

		t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		at := func(d time.Duration) any { return sq.tArg(t0.Add(d)) }
		// rows are stored at 54 with what as their payload. kind55 is the
		// kind a row has after the move up, and "" means the move up
		// deletes it. A row with oldText holds time text in the form every
		// release up to 2.4.0 wrote on SQLite, and Postgres skips it. A
		// mismatch row disagrees with its server once left and joined
		// change kind, and the move down deletes it.
		rows := []struct {
			what               string
			id                 string
			app                App
			scope, owner, kind string
			created, rotated   any
			kind55             string
			oldText, mismatch  bool
		}{
			{what: "the own row of a server that left service_token", id: "l1", app: left, scope: CredScopeApp, owner: left.ID, kind: CredStatic, created: at(0), kind55: CredServiceToken, mismatch: true},
			{what: "a role's row of a server that left service_token", id: "l2", app: left, scope: CredScopeRole, owner: "role-dev", kind: CredStatic, created: at(0), kind55: CredServiceToken, mismatch: true},
			{what: "a person's row of a server that left service_token", id: "l3", app: left, scope: CredScopeUser, owner: "user-ann", kind: CredToken, created: at(0), kind55: CredToken},
			{what: "the listing row of a server that left service_token", id: "l4", app: left, scope: CredScopeListing, owner: left.ID, kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "the own row of a server that took service_token", id: "j1", app: joined, scope: CredScopeApp, owner: joined.ID, kind: CredStatic, created: at(0), kind55: CredStatic, mismatch: true},
			{what: "a role's row of a server that took service_token", id: "j2", app: joined, scope: CredScopeRole, owner: "role-dev", kind: CredStatic, created: at(0), kind55: CredStatic, mismatch: true},
			{what: "the listing row of a server that took service_token", id: "j3", app: joined, scope: CredScopeListing, owner: joined.ID, kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "the older of two rows nothing touched", id: "a1", app: plain, scope: CredScopeRole, owner: "role-dev", kind: CredStatic, created: at(0)},
			{what: "the newer of two rows nothing touched", id: "a2", app: plain, scope: CredScopeRole, owner: "role-dev", kind: CredStatic, created: at(time.Second), kind55: CredStatic},
			{what: "the older row, rotated after the newer was stored", id: "b1", app: plain, scope: CredScopeApp, owner: plain.ID, kind: CredStatic, created: at(0), rotated: at(5 * time.Second), kind55: CredStatic},
			{what: "the newer row, never rotated", id: "b2", app: plain, scope: CredScopeApp, owner: plain.ID, kind: CredStatic, created: at(time.Second)},
			{what: "a person's older pasted token", id: "c1", app: plain, scope: CredScopeUser, owner: "user-ann", kind: CredToken, created: at(0)},
			{what: "a person's newer grant", id: "c2", app: plain, scope: CredScopeUser, owner: "user-ann", kind: CredOAuth, created: at(time.Second), kind55: CredOAuth},
			{what: "a person's older grant, rotated last", id: "d1", app: plain, scope: CredScopeUser, owner: "user-bob", kind: CredOAuth, created: at(0), rotated: at(5 * time.Second), kind55: CredOAuth},
			{what: "a person's newer grant, never rotated", id: "d2", app: plain, scope: CredScopeUser, owner: "user-bob", kind: CredOAuth, created: at(time.Second)},
			{what: "the first of three rows of one role", id: "e1", app: plain, scope: CredScopeRole, owner: "role-ops", kind: CredStatic, created: at(0)},
			{what: "the second of three rows of one role", id: "e2", app: plain, scope: CredScopeRole, owner: "role-ops", kind: CredStatic, created: at(time.Second)},
			{what: "the third of three rows of one role", id: "e3", app: plain, scope: CredScopeRole, owner: "role-ops", kind: CredStatic, created: at(2 * time.Second), kind55: CredStatic},
			{what: "a row rotated when the other was stored", id: "f1", app: plain, scope: CredScopeRole, owner: "role-qa", kind: CredStatic, created: at(0), rotated: at(2 * time.Second)},
			{what: "a row stored when the other was rotated", id: "f2", app: plain, scope: CredScopeRole, owner: "role-qa", kind: CredStatic, created: at(2 * time.Second), kind55: CredStatic},
			{what: "a row rotated 300 microseconds after the other was stored", id: "q1", app: plain, scope: CredScopeRole, owner: "role-tie", kind: CredStatic, created: at(0), rotated: at(time.Second + 300*time.Microsecond), kind55: CredStatic},
			{what: "a row stored inside the millisecond before the other was rotated", id: "q2", app: plain, scope: CredScopeRole, owner: "role-tie", kind: CredStatic, created: at(time.Second)},
			{what: "a row stored at the same time with the smaller id", id: "g1", app: plain, scope: CredScopeRole, owner: "role-twin", kind: CredStatic, created: at(0)},
			{what: "a row stored at the same time with the greater id", id: "g2", app: plain, scope: CredScopeRole, owner: "role-twin", kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "a role's only row", id: "h1", app: plain, scope: CredScopeRole, owner: "role-lone", kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "the listing row, owned by the server as its own row is", id: "h2", app: plain, scope: CredScopeListing, owner: plain.ID, kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "a person's only row", id: "h3", app: plain, scope: CredScopeUser, owner: "user-cy", kind: CredToken, created: at(0), kind55: CredToken},
			{what: "a role's row on a server with no credential block", id: "h4", app: bare, scope: CredScopeRole, owner: "role-dev", kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "the own row of the service_token server", id: "k1", app: token, scope: CredScopeApp, owner: token.ID, kind: CredStatic, created: at(0), kind55: CredServiceToken},
			{what: "a role's row of the service_token server", id: "k2", app: token, scope: CredScopeRole, owner: "role-dev", kind: CredStatic, created: at(0), kind55: CredServiceToken},
			{what: "a person's row of the service_token server", id: "k3", app: token, scope: CredScopeUser, owner: "user-ann", kind: CredToken, created: at(0), kind55: CredToken},
			{what: "the listing row of the service_token server", id: "k4", app: token, scope: CredScopeListing, owner: token.ID, kind: CredStatic, created: at(0), kind55: CredStatic},
			{what: "the older of two rows of a role of the service_token server", id: "n1", app: token, scope: CredScopeRole, owner: "role-ops", kind: CredStatic, created: at(0)},
			{what: "the newer of two rows of a role of the service_token server", id: "n2", app: token, scope: CredScopeRole, owner: "role-ops", kind: CredStatic, created: at(time.Second), kind55: CredServiceToken},
			{what: "the own row of a removed service_token server", id: "m1", app: gone, scope: CredScopeApp, owner: gone.ID, kind: CredStatic, created: at(0), kind55: CredServiceToken},
			{what: "an older row an older release wrote inside one second", id: "p1", app: plain, scope: CredScopeRole, owner: "role-old", kind: CredStatic, created: "2026-12-01T10:00:00.12Z", oldText: true},
			{what: "a newer row an older release wrote inside one second", id: "p2", app: plain, scope: CredScopeRole, owner: "role-old", kind: CredStatic, created: "2026-12-01T10:00:00.123Z", kind55: CredStatic, oldText: true},
			{what: "an older row an older release wrote inside one millisecond, its text shorter", id: "t2", app: plain, scope: CredScopeRole, owner: "role-old-ms", kind: CredStatic, created: "2026-12-01T10:00:00.1234Z", oldText: true},
			{what: "a newer row an older release wrote inside one millisecond, with the smaller id", id: "t1", app: plain, scope: CredScopeRole, owner: "role-old-ms", kind: CredStatic, created: "2026-12-01T10:00:00.12345Z", kind55: CredStatic, oldText: true},
			{what: "an older row an older release wrote on a whole second, its text with no fraction", id: "u2", app: plain, scope: CredScopeRole, owner: "role-old-zero", kind: CredStatic, created: "2026-12-01T10:00:00Z", oldText: true},
			{what: "a newer row an older release wrote 300 microseconds later, with the smaller id", id: "u1", app: plain, scope: CredScopeRole, owner: "role-old-zero", kind: CredStatic, created: "2026-12-01T10:00:00.0003Z", kind55: CredStatic, oldText: true},
		}
		stored := 0
		for _, r := range rows {
			if r.oldText && sq.d != dialectSQLite {
				continue
			}
			if _, err := sq.exec(ctx, `INSERT INTO credentials (id, app_id, scope, owner_id, kind, enc_payload, oauth_meta, rotated_at, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				r.id, r.app.ID, r.scope, r.owner, r.kind, []byte(r.what), "{}", r.rotated, r.created); err != nil {
				t.Fatalf("store %s at 54: %v", r.what, err)
			}
			stored++
		}

		type held struct{ kind, payload string }
		read := func() map[string]held {
			t.Helper()
			out := map[string]held{}
			q, err := sq.query(ctx, `SELECT id, kind, enc_payload FROM credentials`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = q.Close() }()
			for q.Next() {
				var id, kind string
				var payload []byte
				if err := q.Scan(&id, &kind, &payload); err != nil {
					t.Fatal(err)
				}
				out[id] = held{kind, string(payload)}
			}
			if err := q.Err(); err != nil {
				t.Fatal(err)
			}
			return out
		}
		indexQuery := `SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'credentials' AND indexname = $1`
		if sq.d == dialectSQLite {
			indexQuery = `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'credentials' AND name = $1`
		}
		indexes := func(when string, owner int) {
			t.Helper()
			for name, want := range map[string]int{"idx_credentials_owner": owner, "idx_credentials_app": 1} {
				var n int
				if err := sq.queryRow(ctx, indexQuery, name).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != want {
					t.Errorf("%s, %s found %d times, want %d", when, name, n, want)
				}
			}
		}
		// kinds wants each row the move up keeps with its payload and with
		// the kind stamped answers for its kind after the move up, and
		// besides them only the extra rows stored since. Once moved down, a
		// mismatch row is gone too.
		kinds := func(when string, stamped func(kind55 string) string, down bool, extra int) map[string]held {
			t.Helper()
			got := read()
			kept := 0
			for _, r := range rows {
				if r.oldText && sq.d != dialectSQLite {
					continue
				}
				keep := r.kind55 != "" && (!down || !r.mismatch)
				h, ok := got[r.id]
				switch {
				case !keep && ok:
					t.Errorf("%s, %s is still stored", when, r.what)
				case keep && !ok:
					t.Errorf("%s, %s is gone, want it kept", when, r.what)
				case keep && (h.kind != stamped(r.kind55) || h.payload != r.what):
					t.Errorf("%s, %s reads kind %s and payload %q, want kind %s and its own payload", when, r.what, h.kind, h.payload, stamped(r.kind55))
				}
				if keep {
					kept++
				}
			}
			if len(got) != kept+extra || kept == stored {
				t.Errorf("%s, %d of %d rows are stored, want %d", when, len(got), stored, kept+extra)
			}
			return got
		}
		asIs := func(kind string) string { return kind }
		static := func(kind string) string {
			if kind == CredServiceToken {
				return CredStatic
			}
			return kind
		}

		if got, err := sq.MigrateTo(ctx, 55); err != nil || got != 55 {
			t.Fatalf("MigrateTo(55) = %d, %v", got, err)
		}
		kinds("after the move up", asIs, false, 0)
		indexes("after the move up", 1)

		// writes stores a row through Create at a version and wants it
		// refused or stored. A refusal for an owner who holds a row is a
		// conflict.
		writes := []struct {
			at       uint
			what     string
			c        Credential
			ok       bool
			conflict bool
		}{
			{55, "a second row of a server's own secret", Credential{AppID: plain.ID, Scope: CredScopeApp, OwnerID: plain.ID, Kind: CredStatic}, false, true},
			{55, "a second row of a role", Credential{AppID: plain.ID, Scope: CredScopeRole, OwnerID: "role-dev", Kind: CredStatic}, false, true},
			{55, "a second row of a person, of the other kind", Credential{AppID: plain.ID, Scope: CredScopeUser, OwnerID: "user-ann", Kind: CredToken}, false, true},
			{55, "a second listing row", Credential{AppID: plain.ID, Scope: CredScopeListing, OwnerID: plain.ID, Kind: CredStatic}, false, true},
			{55, "a second row of a role, of the kind service_token", Credential{AppID: token.ID, Scope: CredScopeRole, OwnerID: "role-dev", Kind: CredServiceToken}, false, true},
			{55, "a first row of a new role, of the kind service_token", Credential{AppID: token.ID, Scope: CredScopeRole, OwnerID: "role-new", Kind: CredServiceToken}, true, false},
			{55, "a row of an unknown kind", Credential{AppID: token.ID, Scope: CredScopeRole, OwnerID: "role-odd", Kind: "bogus"}, false, false},
			{54, "a row of the kind service_token", Credential{AppID: token.ID, Scope: CredScopeRole, OwnerID: "role-late", Kind: CredServiceToken}, false, false},
			{54, "a second row of a role", Credential{AppID: plain.ID, Scope: CredScopeRole, OwnerID: "role-dev", Kind: CredStatic, EncPayload: []byte("a row stored again below 55")}, true, false},
		}
		write := func(at uint) map[string]string {
			t.Helper()
			ids := map[string]string{}
			for _, w := range writes {
				if w.at != at {
					continue
				}
				if w.c.EncPayload == nil {
					w.c.EncPayload = []byte(w.what)
				}
				row, err := s.Credentials().Create(ctx, w.c)
				if got := err == nil; got != w.ok {
					t.Errorf("at %d, %s stored = %v (%v), want %v", at, w.what, got, err, w.ok)
				}
				if w.conflict && !errors.Is(err, ErrConflict) {
					t.Errorf("at %d, %s answered %v, want a conflict", at, w.what, err)
				}
				ids[w.what] = row.ID
			}
			return ids
		}
		newRole := write(55)["a first row of a new role, of the kind service_token"]
		// The two servers change kind under the build at 55, which then
		// refuses their mismatch rows.
		for _, sv := range []struct {
			app  App
			kind string
		}{{left, CredStatic}, {joined, CredServiceToken}} {
			if _, err := sq.exec(ctx, `UPDATE apps SET manifest = $1 WHERE id = $2`, manifest("rest", sv.kind), sv.app.ID); err != nil {
				t.Fatal(err)
			}
		}

		if got, err := sq.MigrateTo(ctx, 54); err != nil || got != 54 {
			t.Fatalf("MigrateTo(54) = %d, %v", got, err)
		}
		down := kinds("after the move down", static, true, 1)
		if h := down[newRole]; h.kind != CredStatic {
			t.Errorf("after the move down, the row stored at 55 reads kind %q, want static", h.kind)
		}
		indexes("after the move down", 0)
		again := write(54)["a second row of a role"]

		if got, err := sq.MigrateTo(ctx, 55); err != nil || got != 55 {
			t.Fatalf("MigrateTo(55) again = %d, %v", got, err)
		}
		up := read()
		if h, ok := up[again]; !ok || h.kind != CredStatic {
			t.Errorf("after the second move up, the row stored below 55 reads %+v, %v; want it kept as the newest of its owner", h, ok)
		}
		if _, ok := up["a2"]; ok {
			t.Error("after the second move up, the older row of role-dev is still stored")
		}
		if h := up[newRole]; h.kind != CredServiceToken {
			t.Errorf("after the second move up, the row stored at 55 reads kind %q, want service_token", h.kind)
		}
		// Every row kept below 55 that matches its server has the kind it
		// had before the move down, and no mismatch row came back.
		for _, r := range rows {
			if r.kind55 == "" || r.id == "a2" || (r.oldText && sq.d != dialectSQLite) {
				continue
			}
			h, ok := up[r.id]
			switch {
			case r.mismatch && ok:
				t.Errorf("after the second move up, %s is back with kind %s", r.what, h.kind)
			case !r.mismatch && h.kind != r.kind55:
				t.Errorf("after the second move up, %s reads kind %q, %v; want %s", r.what, h.kind, ok, r.kind55)
			}
		}
		indexes("after the second move up", 1)
		if head > 55 {
			if got, err := sq.MigrateTo(ctx, head); err != nil || got != head {
				t.Fatalf("MigrateTo(head) again = %d, %v", got, err)
			}
		}
	})
}
