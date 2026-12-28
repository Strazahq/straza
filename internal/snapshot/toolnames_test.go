package snapshot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/fxamacker/cbor/v2"

	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/store"
)

// tableOf is a table of codex names, each with the kind given for it.
func tableOf(kinds map[string]string) policy.ToolNames {
	return policy.ToolNames{"codex": {Kinds: kinds}}
}

// servedNames answers the table the snapshot in signed carries.
func servedNames(t *testing.T, signed []byte) policy.ToolNames {
	t.Helper()
	var env policy.SignedSnapshot
	var snap policy.Snapshot
	if err := cbor.Unmarshal(signed, &env); err != nil {
		t.Fatal(err)
	}
	if err := cbor.Unmarshal(env.Payload, &snap); err != nil {
		t.Fatal(err)
	}
	return snap.ToolNames
}

// changeRecorder collects what SealToolNames asks the records of, and
// answers one outbox row for each call.
type changeRecorder struct {
	mu      sync.Mutex
	changes []ToolNamesChange
	err     error
}

func (r *changeRecorder) records(c ToolNamesChange) ([]store.OutboxEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changes = append(r.changes, c)
	return []store.OutboxEvent{{Subject: "straza.audit.admin", CE: `{"snapshot":"` + c.New + `"}`}}, r.err
}

// stored answers the ids of every stored snapshot and the number of outbox
// rows.
func stored(t *testing.T, st store.Store) (ids []string, rows int) {
	t.Helper()
	snaps, err := st.Snapshots().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		ids = append(ids, s.ID)
	}
	recent, err := st.Outbox().ListRecent(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	return ids, len(recent)
}

// booted is a service over st that serves names, loaded as a boot loads it.
func booted(t *testing.T, st store.Store, localDefault string, grace int64, names policy.ToolNames, log *slog.Logger) *Service {
	t.Helper()
	svc := New(st, testSigner(t, st), nil, localDefault, grace, log)
	svc.ServeToolNames(names)
	if err := svc.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return svc
}

// TestEverySealCarriesTheToolNames pins that each way a snapshot is made
// puts the service's table into it: the boot of an empty store, a recompile
// and the build of a publish. A service without a table makes one without.
func TestEverySealCarriesTheToolNames(t *testing.T) {
	ctx := context.Background()
	names := tableOf(map[string]string{"webrun": policy.ToolNetFetch})
	st := testStore(t)
	createSet(t, st, "block-rm", "active", rmPolicy)
	svc := booted(t, st, policy.EffectDeny, 300, names, nil)
	if got := servedNames(t, svc.Current().Signed); !reflect.DeepEqual(got, names) {
		t.Errorf("the first snapshot carries %v, want %v", got, names)
	}
	if _, err := svc.Recompile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := servedNames(t, svc.Current().Signed); !reflect.DeepEqual(got, names) {
		t.Errorf("a recompiled snapshot carries %v, want %v", got, names)
	}
	b, err := svc.Build(ctx, svc.Current().ID, map[string][]byte{"block-push": []byte(pushPolicy)})
	if err != nil {
		t.Fatal(err)
	}
	if got := servedNames(t, b.Blob); !reflect.DeepEqual(got, names) {
		t.Errorf("a published snapshot carries %v, want %v", got, names)
	}
	plain := New(testStore(t), svc.signer, nil, policy.EffectDeny, 300, nil)
	if err := plain.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if got := servedNames(t, plain.Current().Signed); got != nil {
		t.Errorf("a service without a table sealed %v", got)
	}
}

// TestSealToolNamesAtBoot pins what a boot does with the table of the
// active snapshot: an equal one is left alone and nothing is written, and
// another one, or none, is replaced by one new snapshot with one set of
// records. That snapshot decides as the old one did: it carries the same
// documents, not an edit saved over them, and the profile default and the
// offline grace the old one was published with, although the configuration
// has others by now.
func TestSealToolNamesAtBoot(t *testing.T) {
	ctx := context.Background()
	old := policy.ToolNames{
		"codex":  {Kinds: map[string]string{"Bash": policy.ToolShellExec, "webrun": policy.ToolFileRead, "gone": policy.ToolFileRead, "typed": policy.ToolShellExec}},
		"gemini": {Kinds: map[string]string{"glob": policy.ToolFileRead}},
	}
	next := policy.ToolNames{
		"codex": {Kinds: map[string]string{"Bash": policy.ToolShellExec, "webrun": policy.ToolNetFetch, "write_stdin": policy.ToolShellExec, "typed": policy.ToolShellExec},
			Inputs: map[string]policy.ToolInputKeys{"typed": {Command: []string{"chars"}}}},
		"claude-code": {Kinds: map[string]string{"Read": policy.ToolFileRead}},
	}
	rows := []struct {
		name    string
		before  policy.ToolNames
		after   policy.ToolNames
		seals   bool
		added   []string
		changed []string
		removed []string
	}{
		{name: "an equal table", before: next, after: next},
		{name: "no table before and none now"},
		{name: "a snapshot made before there was a table", after: tableOf(map[string]string{"b": policy.ToolFileRead, "a": policy.ToolFileRead}), seals: true,
			added: []string{"codex/a", "codex/b"}},
		{name: "another table", before: old, after: next, seals: true, added: []string{"claude-code/Read", "codex/write_stdin"},
			changed: []string{"codex/typed", "codex/webrun"}, removed: []string{"codex/gone", "gemini/glob"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			st := testStore(t)
			createSet(t, st, "block-rm", "active", rmPolicy)
			createSet(t, st, "block-push", "active", pushPolicy)
			first := booted(t, st, policy.EffectAllow, 300, row.before, nil).Current()
			saveOver(t, st, "block-rm", rmPolicyEdited)
			idsBefore, rowsBefore := stored(t, st)

			var logs bytes.Buffer
			svc := booted(t, st, policy.EffectDeny, 0, row.after, slog.New(slog.NewTextHandler(&logs, nil)))
			var rec changeRecorder
			id, err := svc.SealToolNames(ctx, rec.records)
			if err != nil {
				t.Fatal(err)
			}
			ids, outbox := stored(t, st)
			act, err := st.Snapshots().GetActive(ctx)
			if err != nil || act.ID != svc.Current().ID {
				t.Fatalf("active snapshot %q (%v), live %q, want one", act.ID, err, svc.Current().ID)
			}
			if !row.seals {
				if id != "" || act.ID != first.ID || len(ids) != len(idsBefore) || outbox != rowsBefore || len(rec.changes) != 0 {
					t.Errorf("an equal table sealed %q, with %d snapshots, %d events and %d records asked for", id, len(ids), outbox, len(rec.changes))
				}
				return
			}
			if id == "" || id != act.ID || id == first.ID || len(ids) != len(idsBefore)+1 || outbox != rowsBefore+1 {
				t.Fatalf("sealed %q, active %q, %d snapshots and %d events, want one new snapshot and one event", id, act.ID, len(ids), outbox)
			}
			want := ToolNamesChange{Old: first.ID, New: id, Sets: 2, Added: row.added, Changed: row.changed, Removed: row.removed}
			if len(rec.changes) != 1 || !reflect.DeepEqual(rec.changes[0], want) {
				t.Errorf("records of %+v, want one of %+v", rec.changes, want)
			}
			if got := servedNames(t, act.Blob); !reflect.DeepEqual(got, row.after) {
				t.Errorf("the new snapshot carries %v, want %v", got, row.after)
			}
			cur := svc.Current()
			if cur.MaxAge != 300 {
				t.Errorf("the new snapshot's grace is %d, want the 300 it was published with", cur.MaxAge)
			}
			if d := evaluate(t, cur, "rm -rf /tmp/x"); d.Reason != "Destructive delete blocked" {
				t.Errorf("the new snapshot decides with %q, want the published text", d.Reason)
			}
			if d := evaluate(t, cur, "ls"); d.Effect != policy.EffectAllow || !d.Default {
				t.Errorf("the new snapshot's default is %+v, want the allow it was published with", d)
			}
			if !hasAttr(logs.String(), "source", "tool-names") || !hasAttr(logs.String(), "previous", first.ID) {
				t.Errorf("log %q, want the swap with its source and the previous snapshot", logs.String())
			}
			again, err := svc.SealToolNames(ctx, rec.records)
			if err != nil || again != "" || len(rec.changes) != 1 {
				t.Errorf("a second call sealed %q (%v), want nothing", again, err)
			}
		})
	}
}

// TestSealToolNamesNeverOlder pins the time of the new snapshot: a client
// never adopts one compiled before the one it holds, so a replica whose
// clock is behind gives the new snapshot the old one's time.
func TestSealToolNamesNeverOlder(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	const ahead = int64(4102444800) // 2100-01-01
	snap, err := policy.Compile(policy.CompileInput{LocalDefault: policy.EffectDeny, MaxAge: 60, CreatedUnix: ahead})
	if err != nil {
		t.Fatal(err)
	}
	kid, priv, err := testSigner(t, st).Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	signed, id, err := snap.Sign(kid, priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Snapshots().Create(ctx, store.Snapshot{ID: id, SignerKeyID: kid, Blob: signed, Active: true}); err != nil {
		t.Fatal(err)
	}
	svc := booted(t, st, policy.EffectDeny, 60, tableOf(map[string]string{"a": policy.ToolFileRead}), nil)
	var rec changeRecorder
	if _, err := svc.SealToolNames(ctx, rec.records); err != nil {
		t.Fatal(err)
	}
	var env policy.SignedSnapshot
	var got policy.Snapshot
	if err := cbor.Unmarshal(svc.Current().Signed, &env); err != nil {
		t.Fatal(err)
	}
	if err := cbor.Unmarshal(env.Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.CreatedUnix != ahead || len(got.ToolNames) != 1 {
		t.Errorf("sealed at %d with %v, want the old snapshot's time %d and the table", got.CreatedUnix, got.ToolNames, ahead)
	}
}

// lateStore runs before once, right before the first ReplaceActive, and
// fails the call with err when err is set.
type lateStore struct {
	store.Store
	before func()
	err    error
}

type lateSnaps struct {
	store.SnapshotRepo
	s *lateStore
}

func (s *lateStore) Snapshots() store.SnapshotRepo { return lateSnaps{s.Store.Snapshots(), s} }

func (r lateSnaps) ReplaceActive(ctx context.Context, sn store.Snapshot, from string, events []store.OutboxEvent) error {
	if before := r.s.before; before != nil {
		r.s.before = nil
		before()
	}
	if r.s.err != nil {
		return r.s.err
	}
	return r.SnapshotRepo.ReplaceActive(ctx, sn, from, events)
}

// TestSealToolNamesLosesTheRace pins that a publish or another boot that
// lands first wins: the service makes what is active now its live snapshot,
// writes nothing and reports no error, so a publish is never undone.
func TestSealToolNamesLosesTheRace(t *testing.T) {
	ctx := context.Background()
	st := &lateStore{Store: testStore(t)}
	createSet(t, st, "block-rm", "active", rmPolicy)
	booted(t, st, policy.EffectAllow, 300, nil, nil)
	svc := booted(t, st, policy.EffectAllow, 300, tableOf(map[string]string{"a": policy.ToolFileRead}), nil)
	var published string
	st.before = func() {
		other := booted(t, st, policy.EffectAllow, 300, nil, nil)
		b, err := other.Build(ctx, other.Current().ID, map[string][]byte{"block-rm": []byte(rmPolicyEdited)})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Store.Snapshots().ReplaceActive(ctx, store.Snapshot{ID: b.ID, SignerKeyID: b.SignerKeyID, Blob: b.Blob}, b.Base, nil); err != nil {
			t.Fatal(err)
		}
		published = b.ID
	}
	var rec changeRecorder
	id, err := svc.SealToolNames(ctx, rec.records)
	if err != nil || id != "" {
		t.Fatalf("SealToolNames = %q, %v, want no seal and no error", id, err)
	}
	act, err := st.Snapshots().GetActive(ctx)
	if err != nil || act.ID != published || svc.Current().ID != published {
		t.Errorf("active %q (%v) and live %q, want the publish %q", act.ID, err, svc.Current().ID, published)
	}
	if d := evaluate(t, svc.Current(), "rm -rf /tmp/x"); d.Reason != "Saved but not published" {
		t.Errorf("the live snapshot decides with %q, want the text the other replica published", d.Reason)
	}
	if ids, rows := stored(t, st); len(ids) != 2 || rows != 0 {
		t.Errorf("%d snapshots and %d events, want the first and the publish and no event", len(ids), rows)
	}
}

// TestSealToolNamesTwoBootsAtOnce pins two replicas that start together
// after an upgrade: one new snapshot, one set of events, and both serve it.
func TestSealToolNamesTwoBootsAtOnce(t *testing.T) {
	ctx := context.Background()
	for range 5 {
		st := testStore(t)
		createSet(t, st, "block-rm", "active", rmPolicy)
		booted(t, st, policy.EffectAllow, 300, nil, nil)
		names := tableOf(map[string]string{"a": policy.ToolFileRead})
		pods := []*Service{booted(t, st, policy.EffectAllow, 300, names, nil), booted(t, st, policy.EffectAllow, 300, names, nil)}
		var rec changeRecorder
		var wg sync.WaitGroup
		sealed := make([]string, len(pods))
		for i, svc := range pods {
			wg.Add(1)
			go func() {
				defer wg.Done()
				id, err := svc.SealToolNames(ctx, rec.records)
				if err != nil {
					t.Errorf("pod %d: %v", i, err)
				}
				sealed[i] = id
			}()
		}
		wg.Wait()
		ids, rows := stored(t, st)
		if len(ids) != 2 || rows != 1 || (sealed[0] == "") == (sealed[1] == "") {
			t.Fatalf("%d snapshots, %d events, sealed %q, want one new snapshot with one event by one pod", len(ids), rows, sealed)
		}
		if a, b := pods[0].Current().ID, pods[1].Current().ID; a != b || a != sealed[0]+sealed[1] {
			t.Fatalf("the pods serve %s and %s, want both the new one", a, b)
		}
	}
}

// TestSealToolNamesFailure pins that a re-seal that cannot be made or stored
// answers its error and leaves the old snapshot live and active.
func TestSealToolNamesFailure(t *testing.T) {
	ctx := context.Background()
	many := map[string]string{}
	for i := range 513 {
		many["tool_"+strconv.Itoa(i)] = policy.ToolFileRead
	}
	good := tableOf(map[string]string{"a": policy.ToolFileRead})
	down := errors.New("the database is down")
	rows := []struct {
		name  string
		names policy.ToolNames
		store error
		recs  error
		want  string
	}{
		{"a store that fails", good, down, nil, "the database is down"},
		{"records that cannot be made", good, nil, down, "the database is down"},
		{"a table the compiler refuses", tableOf(many), nil, nil, "512"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			st := &lateStore{Store: testStore(t)}
			createSet(t, st, "block-rm", "active", rmPolicy)
			first := booted(t, st, policy.EffectAllow, 300, nil, nil).Current()
			svc := booted(t, st, policy.EffectAllow, 300, row.names, nil)
			st.err = row.store
			id, err := svc.SealToolNames(ctx, (&changeRecorder{err: row.recs}).records)
			if id != "" || err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("SealToolNames = %q, %v, want an error that says %q", id, err, row.want)
			}
			act, aerr := st.Snapshots().GetActive(ctx)
			ids, events := stored(t, st)
			if aerr != nil || act.ID != first.ID || svc.Current().ID != first.ID || len(ids) != 1 || events != 0 {
				t.Errorf("active %q (%v), live %q, %d snapshots, %d events, want the old snapshot alone", act.ID, aerr, svc.Current().ID, len(ids), events)
			}
		})
	}
}

// TestBootRefusalStandsBeforeToolNames pins that a stored snapshot whose set
// no longer parses still refuses the boot in Load, with the table set, and
// that nothing is sealed in its place.
func TestBootRefusalStandsBeforeToolNames(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	kid, priv, err := testSigner(t, st).Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	signed, id, err := policy.Snapshot{Format: 1, Documents: [][]byte{[]byte("kind: NotAPolicySet")}, LocalDefault: policy.EffectDeny}.Sign(kid, priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Snapshots().Create(ctx, store.Snapshot{ID: id, SignerKeyID: kid, Blob: signed, Active: true}); err != nil {
		t.Fatal(err)
	}
	svc := New(st, testSigner(t, st), nil, policy.EffectDeny, 300, nil)
	svc.ServeToolNames(tableOf(map[string]string{"a": policy.ToolFileRead}))
	if err := svc.Load(ctx); err == nil || !strings.Contains(err.Error(), "snapshot: load active "+id) {
		t.Fatalf("Load = %v, want the refusal of the stored snapshot", err)
	}
	if ids, rows := stored(t, st); len(ids) != 1 || rows != 0 {
		t.Errorf("%d snapshots and %d events after the refusal, want the old one alone", len(ids), rows)
	}
}
