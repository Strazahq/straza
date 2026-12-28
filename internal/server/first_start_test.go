package server

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// createdPassword matches the account and the password of a text log line
// that announces a password this boot created.
var createdPassword = regexp.MustCompile(`username=(\S+) password=(\S+)`)

// TestFirstStartBlock pins what a boot shows in the operator's terminal
// beside its log: the passwords it created, once, and on a first start only.
// Every password is masked before a comparison, so no test log carries one.
func TestFirstStartBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	addUser := func(name string) func(*testing.T, store.Store) {
		return func(t *testing.T, st store.Store) {
			t.Helper()
			if _, err := st.Users().Create(ctx, store.User{Username: name, Display: name}); err != nil {
				t.Fatal(err)
			}
		}
	}
	bootOnce := func(t *testing.T, st store.Store) {
		t.Helper()
		a := bootAppAs(st, slog.New(slog.DiscardHandler), config.ProfileStandalone)
		if err := a.buildStandaloneAdmin(ctx, a.cfg); err != nil {
			t.Fatal(err)
		}
		if err := a.ensureBreakGlass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const head = "First start. Straza shows these passwords only now, so save them:\n"
	const foot = "Sign in at http://straza.example:8420/console/ as admin.\n"
	cases := []struct {
		name     string
		profile  string
		terminal bool
		// before changes the store ahead of the boot, and between changes it
		// after the boot created admin and before it looks for break-glass.
		before, between func(*testing.T, store.Store)
		want            string
	}{
		{name: "a first start in a terminal", profile: config.ProfileStandalone, terminal: true,
			want: head + "  admin         <admin>\n  break-glass   <break-glass>\n" + foot},
		{name: "a first start with no terminal", profile: config.ProfileStandalone},
		{name: "a first start whose break-glass admin another replica created", profile: config.ProfileStandalone, terminal: true,
			between: addUser(BreakGlassUsername), want: head + "  admin         <admin>\n" + foot},
		{name: "a restart", profile: config.ProfileStandalone, terminal: true, before: bootOnce},
		{name: "an older store with people and no break-glass admin", profile: config.ProfileStandalone, terminal: true, before: addUser("alice")},
		{name: "a first start of the enterprise profile", profile: config.ProfileEnterprise, terminal: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := bootStore(t)
			if tc.before != nil {
				tc.before(t, st)
			}
			var logs, terminal bytes.Buffer
			a := bootAppAs(st, slog.New(slog.NewTextHandler(&logs, nil)), tc.profile)
			a.cfg.Server.PublicURL = "http://straza.example:8420"
			if tc.terminal {
				a.ShowFirstStart(&terminal)
			}
			if err := a.buildStandaloneAdmin(ctx, a.cfg); err != nil {
				t.Fatal(err)
			}
			if tc.between != nil {
				tc.between(t, st)
			}
			if err := a.ensureBreakGlass(ctx); err != nil {
				t.Fatal(err)
			}
			a.showFirstStart()

			got := terminal.String()
			for _, m := range createdPassword.FindAllStringSubmatch(logs.String(), -1) {
				got = strings.ReplaceAll(got, m[2], "<"+m[1]+">")
			}
			if got != tc.want {
				t.Errorf("the terminal shows\n%s\nwant\n%s", got, tc.want)
			}
			if a.firstStart != (firstStart{}) {
				t.Error("the server still holds the passwords or the terminal after the block had its turn")
			}
			shown := terminal.Len()
			a.showFirstStart()
			if terminal.Len() != shown {
				t.Error("a second call showed the block again")
			}
		})
	}
}
