package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// hashRig is a strazad that asks for a managed install, an administrator's
// login and the row of one hash that its start registered.
type hashRig struct {
	t             *testing.T
	app           *App
	base, idToken string
	row           attestationHashPayload
}

func newHashRig(t *testing.T) *hashRig {
	t.Helper()
	app, base := testApp(t, func(c *config.Config) {
		c.Governance.MinAttestation = config.AttestationManaged
	})
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	r := &hashRig{t: t, app: app, base: base, idToken: loginDeviceFlow(t, base, "kim", "hunter2!")}
	rows := r.rows()
	for _, row := range rows {
		if row.Artifact == "hooks.claude-code" && row.Platform == "linux/amd64" {
			r.row = row
		}
	}
	if !r.row.Current {
		t.Fatalf("the start registered no current hooks.claude-code row for linux/amd64: %+v", rows)
	}
	return r
}

func (r *hashRig) rows() []attestationHashPayload {
	r.t.Helper()
	var rows []attestationHashPayload
	if code := adminReq(r.t, http.MethodGet, r.base+"/v1/admin/attestation-hashes", r.idToken, nil, &rows); code != http.StatusOK {
		r.t.Fatalf("list = %d", code)
	}
	return rows
}

// registered answers the registry row of the rig's hash and platform.
func (r *hashRig) registered() (attestationHashPayload, bool) {
	r.t.Helper()
	for _, row := range r.rows() {
		if row.Artifact == r.row.Artifact && row.Harness == r.row.Harness && row.Platform == r.row.Platform && row.Hash == r.row.Hash {
			return row, true
		}
	}
	return attestationHashPayload{}, false
}

func (r *hashRig) retire(base, id string, want int) {
	r.t.Helper()
	if code := adminReq(r.t, http.MethodDelete, base+"/v1/admin/attestation-hashes/"+id, r.idToken, nil, nil); code != want {
		r.t.Fatalf("retire = %d, want %d", code, want)
	}
}

func (r *hashRig) register(base string, body map[string]string, want int) {
	r.t.Helper()
	if code := adminReq(r.t, http.MethodPost, base+"/v1/admin/attestation-hashes", r.idToken, body, nil); code != want {
		r.t.Fatalf("register = %d, want %d", code, want)
	}
}

// same is the body that registers the rig's hash as its start did.
func (r *hashRig) same() map[string]string {
	return map[string]string{"artifact": r.row.Artifact, "harness": r.row.Harness, "platform": r.row.Platform, "hash": r.row.Hash}
}

// olderReplica registers the rig's hash as a strazad does that does not know
// what an administrator retired.
func (r *hashRig) olderReplica() {
	r.t.Helper()
	if _, err := r.app.store.AttestationHashes().Create(context.Background(), store.AttestationHash{
		Artifact: r.row.Artifact, Harness: r.row.Harness, Platform: r.row.Platform, Hash: r.row.Hash,
	}); err != nil {
		r.t.Fatal(err)
	}
}

// managed reports whether a managed install with the rig's hash gets a
// session from the strazad at base.
func (r *hashRig) managed(base string) bool {
	r.t.Helper()
	code, body := postJSON(r.t, base+"/v1/checkin", map[string]any{
		"id_token": r.idToken,
		"harness":  map[string]string{"name": "claude-code", "version": "1.0"},
		"attestation": map[string]any{"managed": true, "platform": r.row.Platform,
			"hashes": map[string]string{"self": "sha256:aa11bb", r.row.Artifact: r.row.Hash}},
	})
	switch {
	case code == http.StatusOK && body["attestation"] == "managed":
		return true
	case code == http.StatusForbidden && strings.HasPrefix(body["error"].(string), `attestation level "advisory" is below the required level "managed".`):
		return false
	}
	r.t.Fatalf("check-in = %d %v, want 200 managed or 403 advisory", code, body)
	return false
}

// start starts another strazad on the rig's store and serves it.
func (r *hashRig) start(st store.Store) (base string, logs *syncBuffer) {
	r.t.Helper()
	b, logs := bootAgain(r.t, r.app, st)
	srv := httptest.NewServer(b.http.Handler)
	r.t.Cleanup(srv.Close)
	return srv.URL, logs
}

func (r *hashRig) keys() map[string]string {
	r.t.Helper()
	keys, err := r.app.store.Settings().ListPrefix(context.Background(), retiredHashKeyPrefix)
	if err != nil {
		r.t.Fatal(err)
	}
	return keys
}

// events counts the records that registered and removed the rig's hash. An
// administrator's removal names the row, and a start's names the hash's
// artifact and platform.
func (r *hashRig) events() (registered, removed int) {
	r.t.Helper()
	for _, d := range outboxDataFor(r.t, r.app, "straza.identity.updated") {
		same := d["artifact"] == r.row.Artifact && d["harness"] == r.row.Harness && d["platform"] == r.row.Platform
		switch {
		case d["action"] == "attestation-hash.registered" && same:
			registered++
		case d["action"] == "attestation-hash.removed" && (same || d["id"] != nil):
			removed++
		}
	}
	return registered, removed
}

func retiredLines(logs *syncBuffer) []string {
	var out []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "An administrator retired the hash") {
			out = append(out, line)
		}
	}
	return out
}

// TestRetiredHashOverStarts pins what a start of strazad does with a hash an
// administrator retired. One that was current then stays retired and refused
// over every start, until a person registers it again. One that was not is
// forgotten, so a rollback to its release registers it again. Each change
// sends its event once.
func TestRetiredHashOverStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		do   func(r *hashRig)
		// What two starts after it leave: whether the row and the key are
		// there, whether a check-in passes, whether each start warns, and
		// the records of the hash.
		row, key, managed, warned bool
		registered, removed       int
	}{
		{"nothing retired", func(*hashRig) {},
			true, false, true, false, 1, 0},
		{"retired while current", func(r *hashRig) { r.retire(r.base, r.row.ID, http.StatusOK) },
			false, true, false, true, 1, 1},
		{"retired twice", func(r *hashRig) {
			r.retire(r.base, r.row.ID, http.StatusOK)
			r.retire(r.base, r.row.ID, http.StatusNotFound)
		}, false, true, false, true, 1, 1},
		{"retired under another release and current again after a rollback", func(r *hashRig) {
			other, _ := bootAgain(r.t, r.app, keptStore{r.app.store})
			other.harnessCfgHooks = map[string]map[string]bool{"claude-code": {"sha256:" + strings.Repeat("ab", 32): true}}
			srv := httptest.NewServer(other.http.Handler)
			defer srv.Close()
			r.retire(srv.URL, r.row.ID, http.StatusOK)
			if r.managed(r.base) {
				r.t.Error("a check-in with the retired hash passed before the rollback")
			}
		}, true, false, true, false, 2, 1},
		{"registered again by a person", func(r *hashRig) {
			r.retire(r.base, r.row.ID, http.StatusOK)
			r.register(r.base, r.same(), http.StatusCreated)
		}, true, false, true, false, 2, 1},
		{"brought back by an older replica", func(r *hashRig) {
			r.retire(r.base, r.row.ID, http.StatusOK)
			r.olderReplica()
			if !r.managed(r.base) {
				r.t.Error("the row of the older replica does not let the check-in in, so this row proves nothing")
			}
		}, false, true, false, true, 1, 2},
		{"brought back by an older replica and then registered by a person", func(r *hashRig) {
			r.retire(r.base, r.row.ID, http.StatusOK)
			r.olderReplica()
			r.register(r.base, r.same(), http.StatusConflict)
		}, true, false, true, false, 2, 1},
		{"retired and then registered for every harness and platform", func(r *hashRig) {
			r.retire(r.base, r.row.ID, http.StatusOK)
			r.register(r.base, map[string]string{"artifact": r.row.Artifact, "hash": r.row.Hash}, http.StatusCreated)
		}, false, true, true, false, 1, 1},
		{"registered again and retired again", func(r *hashRig) {
			r.retire(r.base, r.row.ID, http.StatusOK)
			r.register(r.base, r.same(), http.StatusCreated)
			row, _ := r.registered()
			r.retire(r.base, row.ID, http.StatusOK)
		}, false, true, false, true, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHashRig(t)
			tc.do(r)
			for _, start := range []string{"the first start", "the second start"} {
				base, logs := r.start(keptStore{r.app.store})
				if _, ok := r.registered(); ok != tc.row {
					t.Errorf("after %s the row is there = %v, want %v", start, ok, tc.row)
				}
				keys := r.keys()
				at, ok := keys[retiredHashKey(store.AttestationHash{Artifact: r.row.Artifact, Harness: r.row.Harness, Platform: r.row.Platform, Hash: r.row.Hash})]
				if ok != tc.key || len(keys) > 1 {
					t.Errorf("after %s the keys are %v, want one of the hash = %v", start, keys, tc.key)
				}
				if got := r.managed(base); got != tc.managed {
					t.Errorf("after %s a check-in with the hash passes = %v, want %v", start, got, tc.managed)
				}
				lines := retiredLines(logs)
				if !tc.warned {
					if len(lines) != 0 {
						t.Errorf("%s warned: %q", start, lines)
					}
					continue
				}
				if when, err := time.Parse(time.RFC3339, at); err != nil || time.Since(when) > time.Minute || time.Since(when) < 0 {
					t.Errorf("the key holds %q, want the time of the retirement", at)
				}
				want := "msg=" + strconv.Quote("An administrator retired the hash of this hook configuration at "+at+", so strazad does not register it, "+
					"and machines with it get no managed session. To accept it again, run `strazactl attestation add --artifact hooks.claude-code "+
					"--harness claude-code --platform linux/amd64 --hash "+r.row.Hash+"`.") +
					" artifact=hooks.claude-code platform=linux/amd64 hash=" + r.row.Hash
				if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN "+want) {
					t.Errorf("%s wrote %q, want one warning %q", start, lines, want)
				}
			}
			if registered, removed := r.events(); registered != tc.registered || removed != tc.removed {
				t.Errorf("records = %d registered and %d removed, want %d and %d", registered, removed, tc.registered, tc.removed)
			}
			arm := r.row
			arm.Platform = "linux/arm64"
			if !(&hashRig{t: t, app: r.app, base: r.base, idToken: r.idToken, row: arm}).managed(r.base) {
				t.Error("a check-in of the platform whose row nobody retired is refused")
			}
		})
	}
}

// TestRetiredHashKept pins which retired rows leave a key: only one whose
// hash the answering strazad renders for that harness.
func TestRetiredHashKept(t *testing.T) {
	t.Parallel()
	r := newHashRig(t)
	old := "sha256:" + strings.Repeat("ab", 32)
	for _, tc := range []struct {
		name string
		body map[string]string
		kept bool
	}{
		{"the hash of an earlier release", map[string]string{"artifact": "hooks.claude-code", "harness": "claude-code", "platform": "linux/amd64", "hash": old}, false},
		{"a binary", map[string]string{"artifact": "self", "platform": "linux/amd64", "hash": "sha256:aa11bb"}, false},
		{"a harness strazad renders nothing for", map[string]string{"artifact": "hooks.cursor", "harness": "cursor", "hash": r.row.Hash}, false},
		{"the current hash without a harness", map[string]string{"artifact": "hooks.claude-code", "hash": r.row.Hash}, false},
		{"the current hash on another platform", map[string]string{"artifact": "hooks.claude-code", "harness": "claude-code", "platform": "linux/riscv64", "hash": r.row.Hash}, true},
		{"the current hash without a platform", map[string]string{"artifact": "hooks.claude-code", "harness": "claude-code", "hash": r.row.Hash}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var created attestationHashPayload
			if code := adminReq(t, http.MethodPost, r.base+"/v1/admin/attestation-hashes", r.idToken, tc.body, &created); code != http.StatusCreated {
				t.Fatalf("register = %d", code)
			}
			before := len(r.keys())
			r.retire(r.base, created.ID, http.StatusOK)
			if got := len(r.keys()) > before; got != tc.kept {
				t.Errorf("the retirement is kept = %v, want %v: %v", got, tc.kept, r.keys())
			}
		})
	}
	// The key without a platform names every platform, and the rows of the
	// start still accept the hash there, so no line says that it is refused.
	_, logs := r.start(keptStore{r.app.store})
	lines := retiredLines(logs)
	if len(lines) != 1 || !strings.Contains(lines[0], "platform=linux/riscv64") {
		t.Errorf("lines = %q, want one, of linux/riscv64", lines)
	}
}

// hashFaults is a store that fails the calls armed in fail, by name, runs
// afterKeys once the retired keys were read and counts the calls.
type hashFaults struct {
	store.Store
	fail      map[string]error
	calls     map[string]int
	afterKeys func()
}

func (f *hashFaults) Close() error { return nil }

func (f *hashFaults) call(name string) error {
	f.calls[name]++
	return f.fail[name]
}

type hashFaultSettings struct {
	store.SettingsRepo
	f *hashFaults
}

func (f *hashFaults) Settings() store.SettingsRepo { return hashFaultSettings{f.Store.Settings(), f} }

func (s hashFaultSettings) Set(ctx context.Context, key, value string) error {
	if err := s.f.fail["keep"]; err != nil && strings.HasPrefix(key, retiredHashKeyPrefix) {
		return err
	}
	return s.SettingsRepo.Set(ctx, key, value)
}

func (s hashFaultSettings) Delete(ctx context.Context, key string) error {
	if err := s.f.fail["forget"]; err != nil && strings.HasPrefix(key, retiredHashKeyPrefix) {
		return err
	}
	return s.SettingsRepo.Delete(ctx, key)
}

func (s hashFaultSettings) ListPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	if err := s.f.call("keys"); err != nil {
		return nil, err
	}
	out, err := s.SettingsRepo.ListPrefix(ctx, prefix)
	if s.f.afterKeys != nil {
		s.f.afterKeys()
	}
	return out, err
}

type hashFaultRows struct {
	store.AttestationRepo
	f *hashFaults
}

func (f *hashFaults) AttestationHashes() store.AttestationRepo {
	return hashFaultRows{f.Store.AttestationHashes(), f}
}

func (r hashFaultRows) List(ctx context.Context) ([]store.AttestationHash, error) {
	if err := r.f.call("list"); err != nil {
		return nil, err
	}
	return r.AttestationRepo.List(ctx)
}

func (r hashFaultRows) Delete(ctx context.Context, id string) error {
	if err := r.f.call("delete"); err != nil {
		return err
	}
	return r.AttestationRepo.Delete(ctx, id)
}

func (r *hashRig) faults() *hashFaults {
	return &hashFaults{Store: r.app.store, fail: map[string]error{}, calls: map[string]int{}}
}

// TestRetireHashOnAFailingStore pins that a retirement strazad could not
// remember retires nothing, and that a registration that could not lift one
// registers nothing. Each answers 500 and leaves no record.
func TestRetireHashOnAFailingStore(t *testing.T) {
	t.Parallel()
	r := newHashRig(t)
	f := r.faults()
	base, _ := r.start(f)

	for _, step := range []string{"list", "keep"} {
		f.fail[step] = errors.New("no database")
		r.retire(base, r.row.ID, http.StatusInternalServerError)
		delete(f.fail, step)
		if _, ok := r.registered(); !ok || len(r.keys()) != 0 {
			t.Errorf("a retirement whose %s failed left the row = %v and the keys %v, want the row and no key", step, ok, r.keys())
		}
	}
	r.retire(base, r.row.ID, http.StatusOK)

	f.fail["forget"] = errors.New("no database")
	r.register(base, r.same(), http.StatusInternalServerError)
	if _, ok := r.registered(); ok || len(r.keys()) != 1 {
		t.Errorf("a registration that could not lift the retirement left the row = %v and the keys %v, want no row and one key", ok, r.keys())
	}
	if registered, removed := r.events(); registered != 1 || removed != 1 {
		t.Errorf("records = %d registered and %d removed, want one of each", registered, removed)
	}
}

// TestRetiredHashReadAtAStart pins the reads of a start: one of the registry
// and one of the keys, before it registers anything. A start that cannot
// read either, or cannot remove a retired row, does not come up. One whose
// peer removed the row first does, and records nothing for it. A hash that
// is retired while a start runs is not registered by it.
func TestRetiredHashReadAtAStart(t *testing.T) {
	t.Parallel()
	r := newHashRig(t)
	cfg := r.app.cfg
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Secrets.KEKFile = r.app.cfg.KEKFile()
	refused := func(f *hashFaults) {
		t.Helper()
		log, _ := captureLogger()
		cfg.DataDir = t.TempDir()
		b, err := build(context.Background(), cfg, log, f)
		if err == nil {
			b.close()
			t.Fatal("strazad started")
		}
		if !strings.Contains(err.Error(), "harness config: ") || !strings.Contains(err.Error(), "no database") {
			t.Errorf("err = %v, want the harness config and the cause", err)
		}
	}
	for _, step := range []string{"list", "keys"} {
		f := r.faults()
		f.fail[step] = errors.New("no database")
		refused(f)
	}

	f := r.faults()
	f.afterKeys = func() { r.retire(r.base, r.row.ID, http.StatusOK) }
	r.start(f)
	if _, ok := r.registered(); ok {
		t.Error("a start registered the hash that was retired while it ran")
	}
	if f.calls["list"] != 1 || f.calls["keys"] != 1 {
		t.Errorf("a start read the registry %d times and the keys %d times, want once each", f.calls["list"], f.calls["keys"])
	}

	r.olderReplica()
	f = r.faults()
	f.fail["delete"] = errors.New("no database")
	refused(f)
	f.fail["delete"] = store.ErrNotFound
	_, logs := r.start(f)
	if len(retiredLines(logs)) != 1 {
		t.Errorf("lines = %q, want the one warning", retiredLines(logs))
	}
	if registered, removed := r.events(); registered != 1 || removed != 1 {
		t.Errorf("records = %d registered and %d removed, want one of each", registered, removed)
	}
}
