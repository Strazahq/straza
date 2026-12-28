// Package service is `straza service`: the one process on a machine that
// holds each enrolled user's key and every Straza session, and answers the
// thin clients (the hooks, `straza mcp`, the git helper and the CLI) over a
// local socket where the kernel names the caller. It has two halves. The
// credential half owns keys, the check-in counter, the DPoP transport,
// enrollment, check-in, refresh, re-acquire, push, the snapshot cache, the
// audit spool and its drain, the git grants and the git host file. The API
// half owns the listener, the caller's uid, rate limits, decide, capture
// intake, the MCP and connect proxies, the git door and status. The API
// half reaches the credential half only through the credentials interface.
package service

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/strazahq/straza/internal/agentguard"
	"github.com/strazahq/straza/internal/agentguard/localapi"
	"github.com/strazahq/straza/internal/policy"
)

// Options configure one service process.
type Options struct {
	// Socket is the path the service listens on when systemd passes no
	// socket.
	Socket string
	// StateDir holds the directory lock, the machine id and one directory
	// per enrolled uid.
	StateDir string
	// UserMode is set when STRAZA_HOME selected the paths.
	UserMode bool
	// Log receives lifecycle lines and one line per refusal.
	Log *slog.Logger
	// Ready, when set, is called once after the service listens and before
	// it serves. A service that stops before it listens never calls it.
	Ready func()
}

// Caller is the peer of one local API connection, read from the socket.
// UID names the caller's OS account: the decimal uid on Linux and macOS,
// and the account's SID on Windows. It names the caller's folder in the state
// directory, so its Linux spelling never changes. Process and Periodic are
// what a session start or a bridge says of itself, and the kernel did not
// check them: the harness process it runs under, empty when it names none,
// and whether the bridge sends this by itself (localapi.HeaderPeriodic).
type Caller struct {
	UID      string
	PID      int32
	Process  string
	Periodic bool
}

// RenewalClass is what the last renewal of a session observed. The zero
// value covers both "not attempted" and "succeeded".
type RenewalClass int

// Renewal classes, as the offline gate words them (D11, D30).
const (
	RenewNone      RenewalClass = iota
	RenewTransport              // unreachable or a 5xx: the token's state is unknown
	RenewRejected               // a 401 whose re-acquire could not complete
	RenewTerminal               // a refusal retrying cannot fix
	RenewUnjudged               // an answer below 500 that judged nothing
)

// Renewal is the class and the server's sentence of the last renewal.
type Renewal struct {
	Class  RenewalClass
	Detail string
}

// Session is what the API half sees of one server session. It is a copy,
// and it never carries the session token.
type Session struct {
	UID            string
	Harness        localapi.Harness
	ServerURL      string
	ID             string
	User           string
	Roles          []string
	Attestation    string
	UserType       string
	AgencyMode     string
	SwarmID        string
	SnapshotID     string
	IssuedAt       time.Time
	ExpiresAt      time.Time
	PolicyRefused  string
	PolicyDeadline time.Time
	Renewal        Renewal
	Reused         bool
	// Nameless is set when the caller this copy went to named no window, and
	// CallerVersion is the harness version it named. Such a caller never
	// renews a window it was given.
	Nameless      bool
	CallerVersion string
	// ByProcess is set when the caller this copy went to named no window and
	// got the window of its harness process. It renews that window as a caller
	// that named it does, and reads the refusals of one that named none.
	ByProcess bool
	// Periodic is set for what the bridge sends by itself on that window. It
	// uses the session as it is and renews nothing.
	Periodic bool
	// StartText is the sentence the server wrote at check-in,
	// nil when the server sent none.
	StartText *string
	// Folder is the folder the window that started the session started in,
	// as its session start named it, empty when it named none.
	Folder string
}

// caller is the harness as the caller of the lookup named it.
func (s Session) caller() localapi.Harness {
	if s.Nameless {
		return localapi.Harness{Name: s.Harness.Name, Version: s.CallerVersion}
	}
	return s.Harness
}

// Subject builds the policy subject of the session, the same way strazad
// builds it, so a rule decides identically on both enforcement points.
func (s Session) Subject() policy.Subject {
	return policy.Subject{
		User:        s.User,
		Roles:       s.Roles,
		Attestation: s.Attestation,
		Harness:     harnessLabel(s.Harness),
		UserType:    s.UserType,
		AgencyMode:  s.AgencyMode,
		SwarmID:     s.SwarmID,
	}
}

// harnessLabel is the harness as a subject and an audit record name it:
// name/version, or the name alone.
func harnessLabel(h localapi.Harness) string {
	if h.Version == "" {
		return h.Name
	}
	return h.Name + "/" + h.Version
}

// Refused is a failure the API half answers with Sentence as it is: the
// caller is not enrolled, the session was revoked, the server refused the
// check-in, the key waits after a lost answer, or the machine changed.
// Status is the local API's answer code.
type Refused struct {
	Status   int
	Sentence string
}

func (r *Refused) Error() string { return r.Sentence }

// DecideOutcome is strazad's answer to one /v1/decide call, with the status
// and correlation id the decision journal records and whether a 401 bounce
// ran.
type DecideOutcome struct {
	Answer      agentguard.DecideResponse
	Status      int
	Correlation string
	Bounced     bool
}

// credentials is the credential half as the API half uses it. Every method
// is safe for concurrent use and acts only on the given caller's
// enrollment, key, sessions and spool.
type credentials interface {
	// Enroll enrolls c, a person by device code or an agent headless, and
	// hands each progress event to emit.
	Enroll(ctx context.Context, c Caller, req localapi.EnrollRequest, emit func(localapi.EnrollEvent)) (localapi.EnrollResult, error)
	// Keygen makes c's agent key and returns its public half.
	Keygen(ctx context.Context, c Caller, req localapi.KeygenRequest) (localapi.KeygenAnswer, error)
	// Status fills c's enrollment, sessions and spool.
	Status(c Caller) localapi.Status
	// Session returns c's session for h. It renews a session with 120
	// seconds or less left, re-acquires once through the enrollment on a
	// 401 (D30), and reports that renewal on Session.Renewal. With start
	// set it checks in when h has no live session. An empty h.Session
	// picks a live window of h.Name, which it never renews, or else the
	// nameless session, unless one was revoked since. Failures are *Refused. The
	// refusal of a window the server revoked comes with the revoked
	// session, and every other failure with none. A check-in for a window c
	// still holds, revoked or lapsed, sends that window's folder. With an
	// empty h.Session and a c.Process that runs a window of h.Name, it answers
	// for that window, and start never starts a revoked one again. When c is
	// Periodic, that window is not renewed, and one with no usable session
	// answers errWindowIdle.
	Session(ctx context.Context, c Caller, h localapi.Harness, start bool) (Session, error)
	// Start is Session with start set, for a session start that names
	// folder, the folder the window started in. A session it checks in for
	// h keeps folder and sends it with the check-in. A live session it
	// reuses keeps its own folder. An empty folder is Session's case. The
	// window keeps c.Process either way.
	Start(ctx context.Context, c Caller, h localapi.Harness, folder string) (Session, error)
	// Policy returns the verified policy of the session's current snapshot
	// pin, the snapshot's maxAge in seconds and the id of the snapshot it
	// used, fetching the snapshot when the service does not hold it. The
	// audit record names that id, never the pin of an older Session copy.
	// A failure's text is the deny sentence.
	Policy(ctx context.Context, s Session) (pol *snapshotPolicy, maxAge int64, snapshotID string, err error)
	// NoteTools keeps names, the tools of one answer of strazad to a tools/list
	// that a bridge of c sent for harness, as listed to c.Process.
	NoteTools(c Caller, harness string, names []string)
	// ToolListed reports whether strazad listed the tool of an event with app
	// and toolName to the window of s, so that a call of it reaches the
	// gateway.
	ToolListed(s Session, app, toolName string) bool
	// Decide asks strazad's /v1/decide for s. A 401 bounces once through a
	// renewal, and a 429 is asked again at most twice with no renewal.
	// input is a classified tool's input for strazad's record, nil when the
	// hook sent none.
	Decide(ctx context.Context, s Session, ev policy.Event, agentType, agentID string, input *localapi.ToolInput) (DecideOutcome, error)
	// Record appends one audit record of type ceType to c's spool, and the
	// credential half drains it.
	Record(c Caller, ceType string, data map[string]any) error
	// RecordWithinCap is Record for a record that may not take c's spool
	// past its cap. One that would is not written and is counted in the
	// loss ledger, and no older record is dropped for it.
	RecordWithinCap(c Caller, ceType string, data map[string]any) error
	// Transport sends a request for s to strazad with the session token and
	// a fresh proof, renewing the token first when it is near expiry. The
	// API half sets the request's URL to strazad's.
	Transport(s Session) http.RoundTripper
	// UploadTransport is Transport for one request whose body carries files.
	// It sends the body once, as it comes, over a connection of its own, and
	// renews what a 401 names before it returns that 401, because only the
	// caller can send the files again.
	UploadTransport(s Session) http.RoundTripper
	// FileSession returns c's session of h with the id that strazad named when
	// it asked for the files of a call, as Session would give it to c, and
	// false when the service holds no such session. UploadTransport refuses a
	// revoked one.
	FileSession(c Caller, h localapi.Harness, id string) (Session, bool)
	// GitResolve asks s's strazad whether it serves git for upstream, the
	// URL git gave the helper. Failures are *Refused.
	GitResolve(ctx context.Context, s Session, upstream string) (bool, error)
	// GitGrant asks s's strazad for a git grant for upstream and req, and
	// holds it for s's uid and the helper run opID until it expires. It
	// never returns the grant. While an approval is open it asks again until
	// the approval ends, calling wait on the caller's goroutine with the
	// sentence for the person at once and then at least every 5 seconds. It
	// asks on the session the approval is open for, whose token it refreshes
	// for itself alone when s's caller named no window. Failures are *Refused.
	GitGrant(ctx context.Context, s Session, opID, upstream string, req localapi.GitGrantRequest, wait func(sentence string)) error
	// GitSend sends in, one smart HTTP request of the helper run opID, to
	// the resource server under the grant that run holds for route, with a
	// fresh proof from the enrollment key, and returns the answer as it
	// came. It streams in's body once and follows no redirect. Failures are
	// *Refused.
	GitSend(s Session, opID string, route gitRoute, in *http.Request) (*http.Response, error)
}
