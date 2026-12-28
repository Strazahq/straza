package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/events/eventstest"
	"github.com/strazahq/straza/internal/identity"
	"github.com/strazahq/straza/internal/store"
)

// rebuildRmRule is a dev rule that denies rm -rf, so a decision shows by its
// rule id whether the subject held dev.
const rebuildRmRule = `    - id: no-rm-rf
      tools: [shell.exec]
      command: { denyPatterns: ["rm -rf *"] }
      effect: deny
      reason: "Destructive delete blocked"
`

// wantNoSubjectMsg is the message of the Info line of a request answered
// 401 for a missing subject.
const wantNoSubjectMsg = "a request got 401 because this server holds no subject for its session and could not rebuild one " +
	"from the store. The client checks in again by itself. The reason field says what the rebuild found"

// rebuildRm is the hook event rebuildRmRule denies.
var rebuildRm = map[string]any{"kind": "tool.pre", "tool": "shell.exec", "command": "rm -rf /tmp/x"}

// rebuildWorld is replica a, on which kim holds dev, dev reaches every tool
// of echoapp, and dev's policy allows echoapp and denies rm -rf.
type rebuildWorld struct {
	a     *App
	baseA string
	kim   store.User
	dev   store.Role
}

// newRebuildWorld boots a with mutators applied to its config.
func newRebuildWorld(t *testing.T, mutators ...func(*config.Config)) rebuildWorld {
	t.Helper()
	ctx := context.Background()
	mutators = append([]func(*config.Config){func(cfg *config.Config) { cfg.Apps.HealthInterval = time.Hour }}, mutators...)
	a, baseA := testApp(t, mutators...)
	up := startGatewayUpstream(t)
	dev, err := a.store.Roles().Create(ctx, store.Role{Name: "dev", Kind: store.RoleKindApplication})
	if err != nil {
		t.Fatal(err)
	}
	kim := seedGatewayUser(t, a, "kim", "dev")
	setAccess(t, a, dev.ID, putServer(t, a, echoManifest(up.URL)), true, `["*"]`)
	activateSets(t, a, map[string]string{"base": policyText("base", 100, allowEchoapp+rebuildRmRule)})
	if err := a.converge(ctx); err != nil {
		t.Fatal(err)
	}
	return rebuildWorld{a: a, baseA: baseA, kim: kim, dev: dev}
}

// coldReplica boots a replica of a over a's store, with a's key material and
// token issuer, as a pod that starts while a runs and never saw a check-in.
// Its store counts reads, its log is captured at every level, and pre runs
// on it before it runs.
func coldReplica(t *testing.T, a *App, baseA string, pre ...func(*App)) (*App, string, *countingStore, *syncBuffer) {
	t.Helper()
	cfg := a.cfg
	cfg.DataDir, cfg.Server.Listen = eventstest.Dir(t), "127.0.0.1:0"
	cfg.Secrets.KEKFile = a.cfg.KEKFile()
	cs := &countingStore{inner: a.store}
	log, logs := captureLogger()
	ctx, cancel := context.WithCancel(context.Background())
	b, err := build(ctx, cfg, log, keptStore{cs})
	if err != nil {
		cancel()
		t.Fatalf("build replica b: %v", err)
	}
	baseB := "http://" + b.Addr()
	b.cfg.Server.PublicURL = baseB
	tokens, err := authn.NewTokenService(ctx, b.store.SigningKeys(), b.kek, baseA, 0)
	if err != nil {
		cancel()
		b.close()
		t.Fatal(err)
	}
	b.tokens = tokens
	b.http.Handler = b.routes()
	for _, p := range pre {
		p(b)
	}
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("replica b did not stop in time")
		}
	})
	if err := b.converge(ctx); err != nil {
		t.Fatal(err)
	}
	return b, baseB, cs, logs
}

// rebuildUser creates a user of userType, "" for a person, who holds role.
func rebuildUser(t *testing.T, app *App, name, userType string, role store.Role) store.User {
	t.Helper()
	ctx := context.Background()
	u, err := app.store.Users().Create(ctx, store.User{Username: name, UserType: userType})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: u.ID, RoleID: role.ID}); err != nil {
		t.Fatal(err)
	}
	app.resolver.Bump()
	return u
}

// keyedDevice enrolls key for userID as a key enrollment through a browser
// sign-in leaves the row, with account custody, signed in now.
func keyedDevice(t *testing.T, app *App, userID string, key ed25519.PrivateKey) store.Device {
	t.Helper()
	pub := key.Public().(ed25519.PublicKey)
	d, err := app.store.Devices().Create(context.Background(), store.Device{
		UserID: userID, Name: "laptop", Platform: "linux", Fingerprint: "sha256:" + dpop.Thumbprint(pub),
		Status: "active", ClientKind: store.DeviceClientKit,
		KeyJWK:        fmt.Sprintf(`{"crv":"Ed25519","kty":"OKP","x":%q}`, base64.RawURLEncoding.EncodeToString(pub)),
		KeyThumbprint: dpop.Thumbprint(pub), Custody: `{"kind":"account","sign_in":"browser","platform":"linux/amd64","version":"0.1.0"}`,
		MachineBinding: "machine-" + userID, SignedInAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// mintSession stores ses as a check-in starts it and answers a session
// token minted on app with the claims a check-in mints, bound to key when
// key is set.
func mintSession(t *testing.T, app *App, ses store.Session, key ed25519.PrivateKey) (string, authn.Claims) {
	t.Helper()
	ctx := context.Background()
	ses, err := app.store.Sessions().Create(ctx, ses)
	if err != nil {
		t.Fatal(err)
	}
	u, err := app.store.Users().GetByID(ctx, ses.UserID)
	if err != nil {
		t.Fatal(err)
	}
	roles, _, err := app.resolver.ResolveRolesUntil(ctx, u.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(roles))
	for i, r := range roles {
		ids[i] = r.ID
	}
	c := authn.Claims{Subject: u.ID, Session: ses.ID, Device: ses.DeviceID, Harness: joinHarness(ses.HarnessName, ses.HarnessVersion),
		Attestation: ses.AttestationLevel, RolesHash: authn.RolesHash(ids), Snapshot: app.snapshots.Current().ID,
		EntraAgentID: u.EntraAgentID}
	if key != nil {
		c.CNF = dpop.Thumbprint(key.Public().(ed25519.PublicKey))
	}
	tok, claims, err := app.tokens.Mint(c)
	if err != nil {
		t.Fatal(err)
	}
	return tok, claims
}

// sendAs posts body to path on app at base with tok as the Straza client
// sends it: under DPoP with a proof from key when key is set, else under
// Bearer, and in the body with no Authorization header when inBody is set,
// as on refresh. It answers the status and the decoded body.
func sendAs(t *testing.T, app *App, base, path, tok string, key ed25519.PrivateKey, body any, inBody bool) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(mustJSON(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	scheme := schemeBearer
	if key != nil {
		scheme = dpop.Scheme
		p, err := dpop.NewProof(key, http.MethodPost, base+path, app.proofs.Nonce(time.Now()), tok, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(dpop.HeaderProof, p)
	}
	if !inBody {
		req.Header.Set("Authorization", scheme+" "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// refreshBody is the body of a refresh check-in of tok.
func refreshBody(tok string) map[string]any {
	return map[string]any{"session_token": tok, "harness": map[string]string{"name": "claude-code", "version": "2.1.0"},
		"attestation": map[string]any{"managed": false, "hashes": map[string]string{"self": "x"}}}
}

// decideText answers what a decision says: the error of a refusal, else
// the effect and the rule id.
func decideText(body map[string]any) string {
	if e, ok := body["error"].(string); ok {
		return e
	}
	return fmt.Sprint(body["effect"], " ", body["ruleId"])
}

// noSubjectLines answers the lines a 401 for a missing subject of session
// left in logs.
func noSubjectLines(logs *syncBuffer, session string) []string {
	var out []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, noSubjectLogMsg) && strings.Contains(line, "session="+session) {
			out = append(out, line)
		}
	}
	return out
}

// rebuildRepos are the repos a rebuild reads.
var rebuildRepos = []string{"sessions", "users", "devices", "roles", "drafts"}

// readsOf answers how often cs handed out each repo of rebuildRepos.
func readsOf(cs *countingStore) map[string]int64 {
	out := map[string]int64{}
	for _, name := range rebuildRepos {
		out[name] = cs.count(name)
	}
	return out
}

// quietReads answers readsOf once the counts have stood still for 150 ms.
// An event of the test's own setup, such as a role given on the other pod,
// reaches a replica a moment later and makes it read its sessions, and that
// read must not fall into a window a test counts.
func quietReads(t *testing.T, cs *countingStore) map[string]int64 {
	t.Helper()
	last := readsOf(cs)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		time.Sleep(150 * time.Millisecond)
		now := readsOf(cs)
		if fmt.Sprint(now) == fmt.Sprint(last) {
			return now
		}
		last = now
	}
	t.Fatal("the store reads of the replica did not come to rest within 5 seconds")
	return nil
}

// TestSubjectRebuildServesAColdReplica pins that a replica that never saw a
// session's check-in serves it. On a pod that starts after the check-ins, each
// reader of the subject cache serves the first request a session sends it
// as the pod of the check-in does, with no check-in, from a subject it
// rebuilt from the store that equals field by field the subject the
// check-in cached, for a bearer session, a key-bound session and an agent
// with a sponsor. The rebuild touches no session row. Once the subject is
// cached a decision reads no store. A pod that restarts after a check-in on
// it serves the next request the same way.
func TestSubjectRebuildServesAColdReplica(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	seedAgent(t, w.a, "drafter", "kim", DraftConfigRole)
	b, baseB, cs, _ := coldReplica(t, w.a, w.baseA)
	// b starts its own instance of echoapp after it booted, so a session
	// that no row uses, checked in on b, waits for it.
	warm := checkInAgain(t, baseB, sessionToken(t, w.baseA, "kim"))
	waitFor(t, "b runs echoapp", func() bool {
		_, _, raw := mcpCall(t, baseB, warm, "tools/call", echoParams)
		return strings.Contains(string(raw), "echo: hi")
	})
	lastSeen := func(session string) time.Time {
		ses, err := w.a.store.Sessions().GetByID(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		return ses.LastSeen
	}
	person := func(t *testing.T) (string, ed25519.PrivateKey) { return sessionToken(t, w.baseA, "kim"), nil }
	keyBound := func(t *testing.T) (string, ed25519.PrivateKey) {
		h := newKeyHolder(t, w.baseA)
		seedKeyDevice(t, w.a, h, w.kim.ID)
		tok, _ := h.mustCheckin()
		return tok, h.priv
	}
	agent := func(t *testing.T) (string, ed25519.PrivateKey) {
		return agentSessionToken(t, w.a, w.baseA, "drafter"), nil
	}
	tool := func(name string, args map[string]any) func(*testing.T, *App, string, string, ed25519.PrivateKey) string {
		return func(t *testing.T, _ *App, base, tok string, _ ed25519.PrivateKey) string {
			code, body, _ := mcpCall(t, base, tok, "tools/call", map[string]any{"name": name, "arguments": args})
			res, _ := body["result"].(map[string]any)
			sc, _ := res["structuredContent"].(map[string]any)
			content, _ := res["content"].([]any)
			text := ""
			if c, _ := firstOf(content).(map[string]any); c != nil {
				text, _ = c["text"].(string)
			}
			return fmt.Sprint(code, " ", sc["user"], " ", sc["kind"], " ", sc["roles"], " ", text)
		}
	}
	for _, tc := range []struct {
		name    string
		session func(*testing.T) (string, ed25519.PrivateKey)
		send    func(t *testing.T, app *App, base, tok string, key ed25519.PrivateKey) string
		want    string // what the answer holds
	}{
		{name: "a hook decision", session: person, want: "200 deny no-rm-rf",
			send: func(t *testing.T, app *App, base, tok string, key ed25519.PrivateKey) string {
				code, body := sendAs(t, app, base, "/v1/decide", tok, key, map[string]any{"event": rebuildRm}, false)
				return fmt.Sprint(code, " ", decideText(body))
			}},
		{name: "a hook decision of a key-bound session", session: keyBound, want: "200 deny no-rm-rf",
			send: func(t *testing.T, app *App, base, tok string, key ed25519.PrivateKey) string {
				code, body := sendAs(t, app, base, "/v1/decide", tok, key, map[string]any{"event": rebuildRm}, false)
				return fmt.Sprint(code, " ", decideText(body))
			}},
		{name: "a tools/call on /mcp", session: person, want: "echo: hi", send: tool("echoapp__echo", map[string]any{"text": "hi"})},
		{name: "the whoami tool", session: person, want: "200 kim person [dev]", send: tool("straza__whoami", map[string]any{})},
		{name: "a git grant", session: person, want: grantUnboundMsg,
			send: func(t *testing.T, _ *App, base, tok string, _ ed25519.PrivateKey) string {
				code, body := postJSONAuth(t, base+"/v1/grants", tok, map[string]any{})
				return fmt.Sprint(code, " ", body["error"])
			}},
		{name: "a drafting tool of an agent", session: agent, want: fmt.Sprintf(draftNoSuchRefusal, "1"),
			send: tool("straza__draft_status", map[string]any{"draft": "1"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tok, key := tc.session(t)
			claims, err := w.a.tokens.Verify(tok)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := b.subjects.lookup(claims.Session); ok {
				t.Fatal("b holds the session before its first request there")
			}
			seen := lastSeen(claims.Session)
			got := tc.send(t, b, baseB, tok, key)
			if want := tc.send(t, w.a, w.baseA, tok, key); got != want || !strings.Contains(got, tc.want) {
				t.Errorf("b answered %s, a answered %s, want both to hold %q", got, want, tc.want)
			}
			ea, okA := w.a.subjects.lookup(claims.Session)
			eb, okB := b.subjects.lookup(claims.Session)
			if !okA || !okB || !reflect.DeepEqual(ea, eb) {
				t.Errorf("b rebuilt %+v (cached %v), the check-in on a cached %+v (cached %v)", eb, okB, ea, okA)
			}
			if got := lastSeen(claims.Session); !got.Equal(seen) {
				t.Errorf("the session row was touched: last seen %v, was %v", got, seen)
			}
		})
	}

	before := cs.snapshot()
	if code, body := decide(t, baseB, warm, rebuildRm); code != http.StatusOK || body["ruleId"] != "no-rm-rf" {
		t.Errorf("decide on a hit = %d %v, want the role-matched deny", code, body)
	}
	assertNoRepoAccess(t, cs, "a decision of a session b holds", before)

	tokB := checkInAgain(t, baseB, warm)
	c, baseC, _, _ := coldReplica(t, w.a, w.baseA)
	if code, body := decide(t, baseC, tokB, rebuildRm); code != http.StatusOK || body["ruleId"] != "no-rm-rf" {
		t.Errorf("decide after b restarted as c = %d %v, want the role-matched deny with no check-in", code, body)
	}
	if _, ok := c.subjects.lookup(sessionOf(t, w.a, warm)); !ok {
		t.Error("c holds no subject for the session after serving it")
	}
}

// firstOf answers the first element of list, nil when it is empty.
func firstOf(list []any) any {
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

// usersUnread is a store whose read of the user bad fails as a read the
// database cannot finish does, while the store answers.
type usersUnread struct {
	store.Store
	bad atomic.Value // string
}

func (s *usersUnread) Users() store.UserRepo { return usersUnreadRepo{s.Store.Users(), s} }

type usersUnreadRepo struct {
	store.UserRepo
	s *usersUnread
}

func (r usersUnreadRepo) GetByID(ctx context.Context, id string) (store.User, error) {
	if bad, _ := r.s.bad.Load().(string); bad != "" && bad == id {
		return store.User{}, errors.New("the row could not be decoded")
	}
	return r.UserRepo.GetByID(ctx, id)
}

// rebuildRow is one way the session-token lane of check-in refuses a
// session, as a rebuild must refuse it too.
type rebuildRow struct {
	name string
	// harness is the session's harness name, "claude-code" when empty.
	harness string
	agent   bool // the session's user is an agent
	device  bool // the session holds a keyed device of its user
	foreign bool // the session holds a keyed device of another user
	bound   bool // the token is bound to the device's key
	level   string
	// arm makes the session refused after its token was minted.
	arm func(t *testing.T, w rebuildWorld, b *App, u store.User, ses store.Session)
	// The answers: of /v1/decide on b, and of a refresh on b, and the
	// reason of the gate that refuses, which the refresh's record and the
	// rebuild both give.
	decide  string
	refresh int
	why     string
	reason  string
}

// changeDevice applies change to the device row id.
func changeDevice(t *testing.T, app *App, id string, change func(d *store.Device)) {
	t.Helper()
	d := deviceRow(t, app, id)
	change(&d)
	if _, err := app.store.Devices().Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

// rebuildRows are the refusals of the refresh lane on b, after two control
// rows that neither path refuses. unread is b's store.
func rebuildRows(b *App, unread *usersUnread) []rebuildRow {
	expired := fmt.Sprint(http.StatusUnauthorized, " ", sessionStateExpiredMsg)
	device := func(change func(d *store.Device)) func(*testing.T, rebuildWorld, *App, store.User, store.Session) {
		return func(t *testing.T, w rebuildWorld, _ *App, _ store.User, ses store.Session) {
			changeDevice(t, w.a, ses.DeviceID, change)
		}
	}
	passed, _ := b.signInPassed(store.Device{}, time.Now())
	return []rebuildRow{
		{name: "control: a bearer session", decide: "200 deny no-rm-rf", refresh: http.StatusOK},
		{name: "control: a key-bound session of a keyed device", device: true, bound: true,
			decide: "200 deny no-rm-rf", refresh: http.StatusOK},
		{name: "the session row is not active", decide: expired,
			refresh: http.StatusUnauthorized, why: "session is no longer active", reason: "session is no longer active",
			arm: func(t *testing.T, w rebuildWorld, _ *App, _ store.User, ses store.Session) {
				if err := w.a.store.Sessions().SetStatus(context.Background(), ses.ID, store.SessionClosed); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the user is disabled", decide: expired, refresh: http.StatusForbidden, why: disabledUserMsg, reason: "user is disabled",
			arm: func(t *testing.T, w rebuildWorld, _ *App, u store.User, _ store.Session) {
				u.Status = store.UserDisabled
				if _, err := w.a.store.Users().Update(context.Background(), u); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the user row is deleted", decide: expired, refresh: http.StatusForbidden, why: disabledUserMsg, reason: "user is disabled",
			arm: func(t *testing.T, w rebuildWorld, _ *App, u store.User, _ store.Session) {
				if _, err := w.a.store.Users().SoftDelete(context.Background(), u.ID, nil); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the user row cannot be read", decide: expired, refresh: http.StatusForbidden,
			why: unreadSessionUserMsg, reason: "user record could not be read",
			arm: func(_ *testing.T, _ rebuildWorld, _ *App, u store.User, _ store.Session) { unread.bad.Store(u.ID) }},
		{name: "the session is revoked through the denylist", decide: "200 deny revoked",
			refresh: http.StatusUnauthorized, why: "session is no longer active", reason: "session is no longer active",
			arm: func(_ *testing.T, _ rebuildWorld, b *App, _ store.User, ses store.Session) {
				b.denylist.revokeSession(ses.ID)
			}},
		{name: "the user is revoked through the denylist", decide: "200 deny revoked",
			refresh: http.StatusForbidden, why: revokedIdentityMsg, reason: "device or user revoked",
			arm: func(_ *testing.T, _ rebuildWorld, b *App, u store.User, _ store.Session) { b.denylist.revokeUser(u.ID) }},
		{name: "the device is revoked through the denylist", device: true, decide: "200 deny revoked",
			refresh: http.StatusForbidden, why: revokedIdentityMsg, reason: "device or user revoked",
			arm: func(_ *testing.T, _ rebuildWorld, b *App, _ store.User, ses store.Session) {
				b.denylist.RevokeDevice(ses.DeviceID)
			}},
		{name: "the device is not active", device: true, decide: expired,
			refresh: http.StatusForbidden, why: "device not enrolled for this user", reason: "device not enrolled for this user",
			arm: device(func(d *store.Device) { d.Status = "disabled" })},
		{name: "the device belongs to another user", foreign: true, decide: expired,
			refresh: http.StatusForbidden, why: "device not enrolled for this user", reason: "device not enrolled for this user"},
		{name: "the device enrolled another key", device: true, bound: true, decide: expired,
			refresh: http.StatusUnauthorized, why: staleKeyMsg, reason: "the session's key is no longer the device's key",
			arm: device(func(d *store.Device) { d.KeyThumbprint = "sha256-of-another-key" })},
		{name: "the sign-in deadline passed", device: true, bound: true, decide: expired,
			refresh: http.StatusForbidden, why: passed, reason: signInPassedReason,
			arm: device(func(d *store.Device) { d.SignedInAt = time.Time{} })},
		{name: "the key custody is below the minimum", device: true, bound: true, decide: expired,
			refresh: http.StatusForbidden, why: custodyRefusedMsg, reason: custodyBelowReason,
			arm: device(func(d *store.Device) {
				d.Custody = `{"kind":"user","sign_in":"browser","platform":"linux/amd64","version":"0.1.0"}`
			})},
		{name: "the sign-in lane is below the minimum", device: true, bound: true, decide: expired,
			refresh: http.StatusForbidden, why: fmt.Sprintf(codeMachineMsg, b.enrollCommand("")), reason: signInBelowReason,
			arm: device(func(d *store.Device) {
				d.Custody = `{"kind":"account","sign_in":"code","platform":"linux/amd64","version":"0.1.0"}`
			})},
		{name: "the device row holds no key", device: true, decide: expired,
			refresh: http.StatusForbidden, why: oldClientMsg, reason: bearerRetiredReason,
			arm: device(func(d *store.Device) { d.KeyThumbprint, d.KeyJWK = "", "" })},
		{name: "the device was enrolled by strazactl", device: true, decide: expired,
			refresh: http.StatusForbidden, why: strazactlSignInMsg, reason: strazactlSignInReason,
			arm: device(func(d *store.Device) { d.ClientKind = store.DeviceClientHuman })},
		{name: "a kit device under a human client's name", harness: "console", device: true, decide: expired,
			refresh: http.StatusForbidden, reason: "device credential is bound to the enforcement kit",
			why: "this device credential belongs to the enforcement kit and cannot open a console session. " + humanClientHint("console")},
		{name: "a session strazactl checked in", harness: strazactlHarness, decide: expired,
			refresh: http.StatusForbidden, why: strazactlSignInMsg, reason: strazactlSignInReason},
		{name: "an agent under a human client's name", harness: "console", agent: true, decide: expired,
			refresh: http.StatusForbidden, reason: "only a person can open a human client session",
			why: "the user %s is an agent, and only a person can open a console session. Sign in as yourself in your own browser"},
		{name: "an attestation level below the minimum", level: config.AttestationNone, decide: "200 deny attestation",
			refresh: http.StatusForbidden,
			why:     fmt.Sprintf("attestation level %q is below the required level %q. "+managedInstallStep, config.AttestationNone, config.AttestationAdvisory, "claude-code"),
			reason:  fmt.Sprintf("attestation level %q is below the required level %q", config.AttestationNone, config.AttestationAdvisory)},
	}
}

// TestSubjectRebuildRefusesWhatRefreshRefuses pins that a rebuild never
// succeeds where a refresh check-in of the same session is refused, and
// that both refuse it at the same gate. For each refusal of the
// session-token lane, a cold replica answers the session's decision, caches
// nothing and logs the gate's reason when the decision
// reached the rebuild, a rebuild asked for directly fails with that reason,
// and a refresh on the replica is refused with the lane's own answer and
// its one login failure record, which carries the same reason, so the
// rebuild wrote none. The control rows pass both paths. A gate that one
// path judges and the other does not, or judges in another order, fails a
// row.
func TestSubjectRebuildRefusesWhatRefreshRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t, func(cfg *config.Config) {
		cfg.Governance.MinAttestation = config.AttestationAdvisory
		cfg.Governance.MinCustody, cfg.Governance.MinSignIn = config.CustodyAccount, config.SignInBrowser
	})
	var unread *usersUnread
	b, baseB, _, logs := coldReplica(t, w.a, w.baseA, func(b *App) {
		unread = &usersUnread{Store: b.store}
		b.store = unread
	})
	for i, tc := range rebuildRows(b, unread) {
		t.Run(tc.name, func(t *testing.T) {
			userType := ""
			if tc.agent {
				userType = store.UserTypeAgent
			}
			u := rebuildUser(t, w.a, fmt.Sprintf("row-%d", i), userType, w.dev)
			ses := store.Session{UserID: u.ID, HarnessName: "claude-code", HarnessVersion: "2.1.0", AttestationLevel: config.AttestationAdvisory}
			if tc.harness != "" {
				ses.HarnessName = tc.harness
			}
			if tc.level != "" {
				ses.AttestationLevel = tc.level
			}
			key := newProofKey(t)
			switch {
			case tc.device:
				ses.DeviceID = keyedDevice(t, w.a, u.ID, key).ID
			case tc.foreign:
				other := rebuildUser(t, w.a, fmt.Sprintf("other-%d", i), "", w.dev)
				ses.DeviceID = keyedDevice(t, w.a, other.ID, key).ID
			}
			if !tc.bound {
				key = nil
			}
			tok, claims := mintSession(t, w.a, ses, key)
			ses.ID = claims.Session
			if tc.arm != nil {
				tc.arm(t, w, b, u, ses)
			}
			refused := tc.refresh != http.StatusOK

			code, body := sendAs(t, b, baseB, "/v1/decide", tok, key, map[string]any{"event": rebuildRm}, false)
			if got := fmt.Sprint(code, " ", decideText(body)); got != tc.decide {
				t.Errorf("decide on b = %s, want %s", got, tc.decide)
			}
			if _, cached := b.subjects.lookup(ses.ID); cached == refused {
				t.Errorf("after the decision b caches a subject = %v, want %v", cached, !refused)
			}
			if lines := noSubjectLines(logs, ses.ID); code == http.StatusUnauthorized &&
				(len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("reason=%q", tc.reason))) {
				t.Errorf("lines = %q, want one with the gate's reason %q", lines, tc.reason)
			}
			b.subjects.drop(ses.ID)
			_, rebuilt := b.subjectFor(ctx, claims)
			if _, cached := b.subjects.lookup(ses.ID); rebuilt == refused || cached == refused {
				t.Errorf("a rebuild asked for directly answered %v and cached %v, want %v", rebuilt, cached, !refused)
			}
			if why, _ := b.subjects.missToLog(ses.ID, claims.JTI); why != tc.reason {
				t.Errorf("the rebuild's reason = %q, want the gate's %q", why, tc.reason)
			}

			code, body = sendAs(t, b, baseB, "/v1/checkin", tok, key, refreshBody(tok), true)
			why := tc.why
			if strings.Contains(why, "%s") {
				why = fmt.Sprintf(why, u.Username)
			}
			if code != tc.refresh || (refused && body["error"] != why) {
				t.Fatalf("refresh on b = %d %v, want %d %q", code, body, tc.refresh, why)
			}
			if !refused {
				return
			}
			failure := func(d map[string]any) bool {
				return d["action"] == "login" && d["outcome"] == "failure" && d["userId"] == u.ID
			}
			if rec := waitAuthn(t, b, tc.name, failure); rec["reason"] != tc.reason {
				t.Errorf("the refresh's record gives the reason %v, want %q", rec["reason"], tc.reason)
			}
			if n := countAuthn(t, b, failure); n != 1 {
				t.Errorf("login failure records of the user = %d, want the refresh's one", n)
			}
		})
	}
}

// TestSubjectRebuildRemembersAMiss pins what a rebuild that produced no hit
// costs: the first request answers the check-in-again 401 and logs one
// Info line with the session, the lane and the reason, and the next
// request inside rebuildMemory answers the same with no store read and no
// line. A token minted before the roles or the Entra agent id changed then
// heals with a check-in on the replica.
func TestSubjectRebuildRemembersAMiss(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	night, err := w.a.store.Roles().Create(ctx, store.Role{Name: "night"})
	if err != nil {
		t.Fatal(err)
	}
	b, baseB, cs, logs := coldReplica(t, w.a, w.baseA)
	for i, tc := range []struct {
		name, reason string
		agent        bool
		arm          func(t *testing.T, u store.User, ses store.Session)
		heals        bool
	}{
		{name: "a session row that is not active", reason: "session is no longer active",
			arm: func(t *testing.T, _ store.User, ses store.Session) {
				if err := w.a.store.Sessions().SetStatus(ctx, ses.ID, store.SessionClosed); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "roles that changed after the token was minted", reason: reasonRolesDiffer, heals: true,
			arm: func(t *testing.T, u store.User, _ store.Session) {
				if _, err := w.a.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: u.ID, RoleID: night.ID}); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "an Entra agent id given after the token was minted", reason: reasonEntraDiffers, agent: true, heals: true,
			arm: func(t *testing.T, u store.User, _ store.Session) {
				u.EntraAgentID = "5f8c2a1e-3b4d-4e6f-9a7b-1c2d3e4f5a6b"
				if _, err := w.a.store.Users().Update(ctx, u); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userType := ""
			if tc.agent {
				userType = store.UserTypeAgent
			}
			u := rebuildUser(t, w.a, fmt.Sprintf("miss-%d", i), userType, w.dev)
			tok, claims := mintSession(t, w.a, store.Session{UserID: u.ID, HarnessName: "claude-code", HarnessVersion: "2.1.0"}, nil)
			tc.arm(t, u, store.Session{ID: claims.Session})

			reads := quietReads(t, cs)
			if code, body := decide(t, baseB, tok, rebuildRm); code != http.StatusUnauthorized || body["error"] != sessionStateExpiredMsg {
				t.Fatalf("the first decision = %d %v, want 401 %q", code, body, sessionStateExpiredMsg)
			}
			if after := readsOf(cs); after["sessions"] != reads["sessions"]+1 {
				t.Errorf("the first decision read the sessions %d times, want 1 rebuild", after["sessions"]-reads["sessions"])
			}
			lines := noSubjectLines(logs, claims.Session)
			if len(lines) != 1 || !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[0], fmt.Sprintf("msg=%q", wantNoSubjectMsg)) ||
				!strings.Contains(lines[0], "lane=hook") || !strings.Contains(lines[0], fmt.Sprintf("reason=%q", tc.reason)) ||
				strings.Contains(lines[0], tok) {
				t.Fatalf("lines = %q, want one Info line with the message, lane=hook and reason %q and no token", lines, tc.reason)
			}

			reads = quietReads(t, cs)
			if code, body := decide(t, baseB, tok, rebuildRm); code != http.StatusUnauthorized || body["error"] != sessionStateExpiredMsg {
				t.Errorf("the second decision = %d %v, want 401 %q", code, body, sessionStateExpiredMsg)
			}
			if after := readsOf(cs); fmt.Sprint(after) != fmt.Sprint(reads) {
				t.Errorf("the second decision read the store: %v, was %v", after, reads)
			}
			if n := len(noSubjectLines(logs, claims.Session)); n != 1 {
				t.Errorf("lines after the second decision = %d, want 1", n)
			}
			if !tc.heals {
				return
			}
			next := checkInAgain(t, baseB, tok)
			if code, body := decide(t, baseB, next, rebuildRm); code != http.StatusOK || body["ruleId"] != "no-rm-rf" {
				t.Errorf("decide after the check-in on b = %d %v, want the role-matched deny", code, body)
			}
			if _, ok := b.subjects.forToken(claims); ok {
				t.Error("b serves the token from before the role change")
			}
		})
	}
}

// TestSubjectRebuildAtARoleWindowEdge pins a role window edge on a replica
// that rebuilt the subject: at the edge the subject ends, the next request
// rebuilds it with the roles of the new time, and runs only when those
// roles still hash to the token's claim.
func TestSubjectRebuildAtARoleWindowEdge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	reader, err := w.a.store.Roles().Create(ctx, store.Role{Name: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.a.store.Roles().AddImplication(ctx, w.dev.ID, reader.ID); err != nil {
		t.Fatal(err)
	}
	night, err := w.a.store.Roles().Create(ctx, store.Role{Name: "night"})
	if err != nil {
		t.Fatal(err)
	}
	clk := &edgeClock{t: time.Now()}
	edge := clk.now().Add(time.Hour).Truncate(time.Second)
	b, baseB, _, _ := coldReplica(t, w.a, w.baseA, func(b *App) { b.subjects.now = clk.now })
	for i, tc := range []struct {
		name   string
		window store.Role // held until the edge, beside dev
		runs   bool
	}{
		{name: "a window whose role dev implies anyway", window: reader, runs: true},
		{name: "a window whose role only it grants", window: night},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := rebuildUser(t, w.a, fmt.Sprintf("edge-%d", i), "", w.dev)
			if _, err := w.a.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: u.ID,
				RoleID: tc.window.ID, ValidTo: &edge}); err != nil {
				t.Fatal(err)
			}
			w.a.resolver.Bump()
			tok, claims := mintSession(t, w.a, store.Session{UserID: u.ID, HarnessName: "claude-code", HarnessVersion: "2.1.0"}, nil)

			clk.set(edge.Add(-time.Second))
			if code, body := decide(t, baseB, tok, rebuildRm); code != http.StatusOK || body["ruleId"] != "no-rm-rf" {
				t.Fatalf("decide a second before the edge = %d %v, want the role-matched deny", code, body)
			}
			if e, ok := b.subjects.lookup(claims.Session); !ok || !e.until.Equal(edge) {
				t.Fatalf("the rebuilt subject ends at %v (cached %v), want the edge %v", e.until, ok, edge)
			}
			clk.set(edge)
			code, body := decide(t, baseB, tok, rebuildRm)
			if runs := code == http.StatusOK && body["ruleId"] == "no-rm-rf"; runs != tc.runs {
				t.Errorf("decide at the edge = %d %v, want it to run %v", code, body, tc.runs)
			}
			if !tc.runs && (code != http.StatusUnauthorized || body["error"] != sessionStateExpiredMsg) {
				t.Errorf("decide at the edge = %d %v, want 401 %q", code, body, sessionStateExpiredMsg)
			}
		})
	}
}

// sessionsDown is a store whose session reads fail as a lost connection
// does while down is set.
type sessionsDown struct {
	store.Store
	down atomic.Bool
}

func (s *sessionsDown) Sessions() store.SessionRepo { return sessionsDownRepo{s.Store.Sessions(), s} }

type sessionsDownRepo struct {
	store.SessionRepo
	s *sessionsDown
}

func (r sessionsDownRepo) GetByID(ctx context.Context, id string) (store.Session, error) {
	if r.s.down.Load() {
		return store.Session{}, driver.ErrBadConn
	}
	return r.SessionRepo.GetByID(ctx, id)
}

// TestSubjectRebuildStoreOutage pins a store outage during a rebuild: the
// request answers the check-in-again 401 with an Info line whose
// reason is the outage, nothing is cached, a request inside rebuildMemory
// reads no store even after the store is back, and the first request after
// rebuildMemory runs.
func TestSubjectRebuildStoreOutage(t *testing.T) {
	t.Parallel()
	w := newRebuildWorld(t)
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	clk := &edgeClock{t: time.Now()}
	var down *sessionsDown
	b, baseB, cs, logs := coldReplica(t, w.a, w.baseA, func(b *App) {
		b.subjects.now = clk.now
		down = &sessionsDown{Store: b.store}
		b.store = down
	})

	down.down.Store(true)
	if code, body := decide(t, baseB, tok, rebuildRm); code != http.StatusUnauthorized || body["error"] != sessionStateExpiredMsg {
		t.Fatalf("decide during the outage = %d %v, want 401 %q", code, body, sessionStateExpiredMsg)
	}
	if _, ok := b.subjects.lookup(claims.Session); ok {
		t.Error("b cached a subject from a failed rebuild")
	}
	if lines := noSubjectLines(logs, claims.Session); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("reason=%q", reasonStoreOutage)) {
		t.Errorf("lines = %q, want one with reason %q", lines, reasonStoreOutage)
	}

	down.down.Store(false)
	clk.set(clk.now().Add(rebuildMemory - time.Second))
	reads := quietReads(t, cs)
	if code, _ := decide(t, baseB, tok, rebuildRm); code != http.StatusUnauthorized {
		t.Errorf("decide inside the memory = %d, want 401", code)
	}
	if after := readsOf(cs); fmt.Sprint(after) != fmt.Sprint(reads) {
		t.Errorf("decide inside the memory read the store: %v, was %v", after, reads)
	}
	clk.set(clk.now().Add(time.Second))
	if code, body := decide(t, baseB, tok, rebuildRm); code != http.StatusOK || body["ruleId"] != "no-rm-rf" {
		t.Errorf("decide after the memory = %d %v, want the role-matched deny", code, body)
	}
}

// decideFrom sends the rm decision of tok to base from any goroutine and
// answers its status and decideText, or the transport error.
func decideFrom(base, tok string) string {
	req, err := http.NewRequest(http.MethodPost, base+"/v1/decide", bytes.NewReader(mustJSON(map[string]any{"event": rebuildRm})))
	if err != nil {
		return err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return fmt.Sprint(resp.StatusCode, " ", decideText(out))
}

// holdReplica is the pre-run hook that gives b a resolver over hold.
func holdReplica(hold *holdImpl) func(*App) {
	return func(b *App) {
		hold.Store = b.store
		b.resolver = identity.NewResolver(hold)
	}
}

// TestSubjectRebuildOnceForConcurrentRequests pins that 50 requests of one
// session on a cold replica share one rebuild: the store is read for the
// session once, and every request runs.
func TestSubjectRebuildOnceForConcurrentRequests(t *testing.T) {
	t.Parallel()
	w := newRebuildWorld(t)
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	hold := &holdImpl{reached: make(chan struct{}), release: make(chan struct{})}
	b, baseB, cs, _ := coldReplica(t, w.a, w.baseA, holdReplica(hold))

	reads := quietReads(t, cs)
	hold.armed.Store(true)
	const n = 50
	codes := make(chan string, n)
	send := func() { codes <- decideFrom(baseB, tok) }
	go send()
	select {
	case <-hold.reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the rebuild never read the roles")
	}
	for range n - 1 {
		go send()
	}
	waitFor(t, "the rebuild is in flight", func() bool {
		b.subjects.mu.RLock()
		defer b.subjects.mu.RUnlock()
		return b.subjects.rebuilding[claims.Session] != nil
	})
	time.Sleep(200 * time.Millisecond)
	close(hold.release)
	for range n {
		if got := <-codes; got != "200 deny no-rm-rf" {
			t.Errorf("a request answered %s, want the role-matched deny", got)
		}
	}
	if got := readsOf(cs)["sessions"] - reads["sessions"]; got != 1 {
		t.Errorf("session reads = %d, want 1 rebuild", got)
	}
}

// TestSubjectRebuildKeepsTheEpochGuard pins that a rebuild caches roles
// through settleRoles: when a role change drops the session on the replica
// while the rebuild reads the roles, the roles it read are not cached, the
// request answers the check-in-again 401, and the cached subject holds the
// roles after the change.
func TestSubjectRebuildKeepsTheEpochGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	night, err := w.a.store.Roles().Create(ctx, store.Role{Name: "night"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.a.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: w.kim.ID, RoleID: night.ID}); err != nil {
		t.Fatal(err)
	}
	w.a.resolver.Bump()
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	hold := &holdImpl{reached: make(chan struct{}), release: make(chan struct{})}
	b, baseB, _, _ := coldReplica(t, w.a, w.baseA, holdReplica(hold))

	hold.armed.Store(true)
	answer := make(chan string, 1)
	go func() { answer <- decideFrom(baseB, tok) }()
	select {
	case <-hold.reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the rebuild never read the roles")
	}
	asg, err := w.a.store.Roles().ListAssignments(ctx, store.SubjectUser, w.kim.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range asg {
		if a.RoleID == night.ID {
			if err := w.a.store.Roles().Unassign(ctx, a.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := b.identityHeard(ctx, w.kim.ID); err != nil {
		t.Fatal(err)
	}
	close(hold.release)
	if got, want := <-answer, fmt.Sprint(http.StatusUnauthorized, " ", sessionStateExpiredMsg); got != want {
		t.Errorf("decide = %s, want %s", got, want)
	}
	e, ok := b.subjects.lookup(claims.Session)
	if !ok || slices.Contains(e.sub.Roles, "night") {
		t.Errorf("cached subject = %v (cached %v), want one without the role removed during the rebuild", e.sub.Roles, ok)
	}
}

// TestSubjectRebuildInsideTheTools pins the second read of the subject in
// the tools that read it again after the gateway authenticated the call:
// when the entry is dropped between the two, as a role change or a revoke
// drops it, whoami and the drafting gate rebuild it for the call's token.
// The tools are called directly with the call's claims, which is where the
// drop lands. The grant route's second read sits in grantSession right
// after gatewayAuth, with no hook between them, so no test drops the entry
// there.
func TestSubjectRebuildInsideTheTools(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	seedAgent(t, w.a, "drafter", "kim", DraftConfigRole)
	tok := agentSessionToken(t, w.a, w.baseA, "drafter")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	held, ok := w.a.subjects.forToken(claims)
	if !ok {
		t.Fatal("the check-in cached no subject")
	}
	for _, tc := range []struct {
		name string
		call func() string // the refusal, "" when the tool served the call
	}{
		{name: "the whoami tool", call: func() string {
			res, msg := w.a.whoami(ctx, claims, held.sub, nil)
			if msg == "" && res == nil {
				return "no result"
			}
			return msg
		}},
		{name: "the drafting gate", call: func() string {
			_, msg := w.a.draftingSubject(ctx, claims, nativeToolDraftStatus, nil)
			return msg
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w.a.subjects.drop(claims.Session)
			if msg := tc.call(); msg != "" {
				t.Errorf("after a drop the tool answered %q, want it served from a rebuilt subject", msg)
			}
		})
	}
}

// TestDraftingSubjectJudgesTheTokensRoles pins that the drafting gate
// judges the roles the call's token carries. When the session's entry was
// dropped after the gateway passed the call, as a role change drops it,
// and the user gained straza-draft-config since the token was minted, the
// rebuilt entry holds that role, but the token's rol claim does not, so
// the gate refuses.
func TestDraftingSubjectJudgesTheTokensRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRebuildWorld(t)
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, msg := w.a.draftingSubject(ctx, claims, nativeToolDraftStatus, nil); msg == "" {
		t.Fatal("control: kim's token without the drafting role passed the drafting gate")
	}
	role, err := w.a.store.Roles().GetByName(ctx, DraftConfigRole)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.a.store.Roles().Assign(ctx, store.RoleAssignment{SubjectKind: store.SubjectUser, SubjectID: w.kim.ID, RoleID: role.ID}); err != nil {
		t.Fatal(err)
	}
	w.a.resolver.Bump()
	w.a.holdingChanged(ctx, w.kim.ID)

	_, msg := w.a.draftingSubject(ctx, claims, nativeToolDraftStatus, nil)
	if want := fmt.Sprintf(draftRoleRefusal, nativeAppName+"__"+nativeToolDraftStatus, DraftConfigRole); msg != want {
		t.Errorf("the drafting gate answered %q for a token whose rol claim lacks %s, want %q", msg, DraftConfigRole, want)
	}
}

// TestSubjectRebuildOutlivesItsRequest pins that a rebuild runs on a
// context the request's client does not end: a request whose client
// already left still finishes the rebuild, the session's next request is
// served, and no line gives a refusal reason for a healthy session.
func TestSubjectRebuildOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	w := newRebuildWorld(t)
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	b, baseB, _, logs := coldReplica(t, w.a, w.baseA)

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := b.subjectFor(gone, claims); !ok {
		t.Error("a request whose client left did not finish the rebuild of a healthy session")
	}
	if code, body := decide(t, baseB, tok, rebuildRm); code != http.StatusOK || body["ruleId"] != "no-rm-rf" {
		t.Errorf("the next request of the healthy session = %d %v, want the role-matched deny", code, body)
	}
	if lines := noSubjectLines(logs, claims.Session); len(lines) != 0 {
		t.Errorf("lines = %q, want none for a healthy session", lines)
	}
}

// TestSubjectRebuildSurvivesItsLeaderLeaving pins that the request that
// started a rebuild does not take it down when its client leaves while the
// rebuild reads the store: a request of the session that waited on it is
// served, and so is the session's next request.
func TestSubjectRebuildSurvivesItsLeaderLeaving(t *testing.T) {
	t.Parallel()
	w := newRebuildWorld(t)
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	hold := &holdImpl{reached: make(chan struct{}), release: make(chan struct{})}
	b, _, _, _ := coldReplica(t, w.a, w.baseA, holdReplica(hold))

	hold.armed.Store(true)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leader := make(chan bool, 1)
	go func() { _, ok := b.subjectFor(leaderCtx, claims); leader <- ok }()
	select {
	case <-hold.reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the rebuild never read the roles")
	}
	waiter := make(chan bool, 1)
	go func() { _, ok := b.subjectFor(context.Background(), claims); waiter <- ok }()
	time.Sleep(200 * time.Millisecond) // the waiter is parked on the rebuild in flight
	cancelLeader()
	close(hold.release)
	<-leader
	if ok := <-waiter; !ok {
		t.Error("a request that waited on the rebuild was refused because the request that started it ended")
	}
	if _, ok := b.subjectFor(context.Background(), claims); !ok {
		b.subjects.mu.RLock()
		m := b.subjects.misses[claims.Session][claims.JTI]
		b.subjects.mu.RUnlock()
		t.Errorf("the next request of the healthy session is refused: remembered miss %q", m.reason)
	}
}

// sessionsHang is a store whose session reads wait until their context
// ends while hang is set, as a store that stopped answering does.
type sessionsHang struct {
	store.Store
	hang atomic.Bool
}

func (s *sessionsHang) Sessions() store.SessionRepo { return sessionsHangRepo{s.Store.Sessions(), s} }

type sessionsHangRepo struct {
	store.SessionRepo
	s *sessionsHang
}

func (r sessionsHangRepo) GetByID(ctx context.Context, id string) (store.Session, error) {
	if r.s.hang.Load() {
		<-ctx.Done()
		return store.Session{}, ctx.Err()
	}
	return r.SessionRepo.GetByID(ctx, id)
}

// TestSubjectRebuildEndsAtItsBound pins the bound of a rebuild on a store
// that stops answering: the rebuild of a request with no deadline of its
// own ends after rebuildBound, the request answers as a miss, and the
// reason remembered is a store outage.
func TestSubjectRebuildEndsAtItsBound(t *testing.T) {
	t.Parallel()
	w := newRebuildWorld(t)
	tok := sessionToken(t, w.baseA, "kim")
	claims, err := w.a.tokens.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	var hang *sessionsHang
	b, _, _, _ := coldReplica(t, w.a, w.baseA, func(b *App) {
		hang = &sessionsHang{Store: b.store}
		b.store = hang
	})
	hang.hang.Store(true)
	done := make(chan bool, 1)
	start := time.Now()
	go func() { _, ok := b.subjectFor(context.Background(), claims); done <- ok }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a rebuild on a store that does not answer served the session")
		}
	case <-time.After(rebuildBound + 10*time.Second):
		t.Fatal("the rebuild on a store that does not answer never ended")
	}
	if took := time.Since(start); took < rebuildBound {
		t.Errorf("the rebuild ended after %s, before its bound %s", took, rebuildBound)
	}
	if reason, _ := b.subjects.missToLog(claims.Session, claims.JTI); reason != reasonStoreOutage {
		t.Errorf("the remembered reason = %q, want %q", reason, reasonStoreOutage)
	}
}
