package snapshot

import (
	"context"
	"fmt"
	"testing"

	"github.com/strazahq/straza/internal/policy"
)

// regoSet answers a set named name with an escape block of Rego.
func regoSet(name string) string {
	return fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata: { name: %s }
spec:
  match: { roles: [dev] }
  rules:
    - id: %s-shell
      tools: [shell.exec]
      effect: allow
  escape:
    rego: |
      package straza.ext

      deny contains "never" if { input.event.toolName == "nothing" }
`, name, name)
}

// TestCurrentCountsRegoSets pins RegoSets, the number of sets in the live
// snapshot that carry Rego, which the doors of strazad charge for. It is
// worked out when a snapshot becomes live, on each path: a recompile, a
// load at boot of the stored snapshot, and a publish adopted by this
// process or loaded from another.
func TestCurrentCountsRegoSets(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name   string
		active []string
		draft  []string
		want   int
	}{
		{"no sets", nil, nil, 0},
		{"one set without Rego", []string{rmPolicy}, nil, 0},
		{"one set with Rego", []string{regoSet("r1")}, nil, 1},
		{"two of three sets with Rego", []string{regoSet("r1"), rmPolicy, regoSet("r2")}, nil, 2},
		{"a draft set with Rego is not counted", []string{rmPolicy}, []string{regoSet("r3")}, 0},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := testStore(t)
			signer := testSigner(t, st)
			for i, doc := range row.active {
				createSet(t, st, fmt.Sprintf("set-%d", i), "active", doc)
			}
			for i, doc := range row.draft {
				createSet(t, st, fmt.Sprintf("draft-%d", i), "draft", doc)
			}
			svc := New(st, signer, nil, policy.EffectAllow, 300, nil)
			if _, err := svc.Recompile(ctx); err != nil {
				t.Fatalf("Recompile: %v", err)
			}
			if got := svc.Current().RegoSets; got != row.want {
				t.Errorf("after a recompile RegoSets = %d, want %d", got, row.want)
			}
			booted := New(st, signer, nil, policy.EffectAllow, 300, nil)
			if err := booted.Load(ctx); err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := booted.Current().RegoSets; got != row.want {
				t.Errorf("after a load RegoSets = %d, want %d", got, row.want)
			}
			// A publish of one more Rego set, adopted here and loaded by a
			// process that did not build it.
			b, err := svc.Build(ctx, svc.Current().ID, map[string][]byte{"added": []byte(regoSet("added"))})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			svc.Adopt(b)
			if got := svc.Current().RegoSets; got != row.want+1 {
				t.Errorf("after an adopted publish RegoSets = %d, want %d", got, row.want+1)
			}
			booted.AdoptLoaded(b)
			if got := booted.Current().RegoSets; got != row.want+1 {
				t.Errorf("after a loaded publish RegoSets = %d, want %d", got, row.want+1)
			}
		})
	}
}
