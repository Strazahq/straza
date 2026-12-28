// Package events is the event spine: an embedded NATS server with
// JetStream in standalone mode, or a connection to an external NATS
// deployment in enterprise mode. Stream definitions for the Straza
// subject taxonomy are ensured at boot.
package events

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	neturl "net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/redact"
)

// Stream definitions per the subject taxonomy. Audit is its own
// stream: different retention pressure and consumers than control events.
var streamDefs = []jetstream.StreamConfig{
	{
		Name:     "STRAZA_AUDIT",
		Subjects: []string{"straza.audit.>"},
		Storage:  jetstream.FileStorage,
	},
	{
		Name: "STRAZA_EVENTS",
		Subjects: []string{
			"straza.policy.>",
			"straza.revocation.>",
			"straza.apps.>",
			"straza.identity.>",
		},
		Storage: jetstream.FileStorage,
	},
}

// defaultAuditStreamMaxBytes bounds STRAZA_AUDIT when the operator sets no
// explicit cap: small enough to fit a 5 GiB NATS volume, large enough for
// weeks of decision audit.
const defaultAuditStreamMaxBytes = 2 << 30

// defaultAuditStreamMaxAge is the least that STRAZA_AUDIT keeps a message
// when the operator sets no age. A short retention of recorded text does not
// shorten it, because a record that the chain had not taken when strazad
// went down is gone for good once the stream drops it.
const defaultAuditStreamMaxAge = 60 * 24 * time.Hour

// streamDefsFor resolves the stream definitions for this deployment: the
// STRAZA_AUDIT stream gets age and size bounds. Unbounded, the stream
// grows until the disk is full, at which point EVERY publish through the
// outbox relay fails (kill-switch revocations included) while health
// probes stay green. Bounded with DiscardOld, it sheds its oldest messages
// instead and publishes keep flowing. The hash chain holds the durable copy,
// so a discarded message that was already consumed costs nothing. One that
// was not is missing from the chain.
func streamDefsFor(cfg config.Config) []jetstream.StreamConfig {
	defs := make([]jetstream.StreamConfig, len(streamDefs))
	copy(defs, streamDefs)
	for i := range defs {
		if defs[i].Name != "STRAZA_AUDIT" {
			continue
		}
		maxAge := cfg.Events.AuditStreamMaxAge
		if maxAge == 0 {
			maxAge = max(2*cfg.EffectiveCaptureRetention(), defaultAuditStreamMaxAge)
		}
		maxBytes := cfg.Events.AuditStreamMaxBytes
		if maxBytes == 0 {
			maxBytes = defaultAuditStreamMaxBytes
		}
		defs[i].MaxAge = maxAge
		defs[i].MaxBytes = maxBytes
		defs[i].Discard = jetstream.DiscardOld // shed oldest; never refuse a publish
	}
	return defs
}

// Bus is the process-facing handle on the event spine.
type Bus struct {
	nc  *nats.Conn
	js  jetstream.JetStream
	srv *server.Server // non-nil only when embedded
}

// busWait and busRetryEvery bound the wait for an external NATS at start.
// They are variables so tests can shorten them. The Warn line and the error
// of startExternal name both numbers in words, so a change here changes them.
// busTryTimeout bounds one try of the wait, the connect and the stream
// ensures together, so a request that never gets an answer costs one try and
// not the whole wait.
var (
	busWait       = 60 * time.Second
	busRetryEvery = 2 * time.Second
	busTryTimeout = 5 * time.Second
)

// errBadURL stops the start on an events.url that does not parse. It holds
// no part of the URL and no parse error, as both can carry the password.
var errBadURL = errors.New("events.url does not read as a URL, so strazad stopped. Percent-encode any special character in its user or password, then start strazad again")

// Start boots the bus per cfg: an in-process nats-server (JetStream store
// under <dataDir>/nats) or a client connection to cfg.Events.URL. Stream
// definitions are ensured in both modes. An external NATS that does not
// answer yet is waited for as startExternal says, and log gets the Warn line
// of that wait.
func Start(ctx context.Context, cfg config.Config, log *slog.Logger) (*Bus, error) {
	b := &Bus{}
	if cfg.Events.Embedded {
		opts := &server.Options{
			ServerName:             "strazad-embedded",
			DontListen:             true, // in-process connections only
			JetStream:              true,
			StoreDir:               filepath.Join(cfg.DataDir, "nats"),
			NoLog:                  true,
			NoSigs:                 true,
			DisableJetStreamBanner: true,
		}
		srv, err := server.NewServer(opts)
		if err != nil {
			return nil, fmt.Errorf("events: init embedded nats: %w", err)
		}
		srv.Start()
		if !srv.ReadyForConnections(10 * time.Second) {
			srv.Shutdown()
			return nil, fmt.Errorf("events: embedded nats not ready within 10s")
		}
		b.srv = srv
		nc, err := nats.Connect("", nats.InProcessServer(srv))
		if err != nil {
			srv.Shutdown()
			return nil, fmt.Errorf("events: connect embedded nats: %w", err)
		}
		b.nc = nc
	} else {
		return startExternal(ctx, cfg, log)
	}
	if err := b.ensureStreams(ctx, cfg); err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}

// startExternal connects to the external NATS and ensures the streams. While
// NATS or its JetStream does not answer yet, as during a restart, it tries
// again every busRetryEvery for up to busWait and logs one Warn line at the
// first miss. Each try lasts at most busTryTimeout and closes its connection
// when it fails, and a try begun inside busWait runs to its end, so the stop
// can come up to busTryTimeout after busWait. An events.url that does not
// parse fails at once with errBadURL, refused credentials fail at once with a
// sentence that names events.url, any other error fails at once, and the wait
// ends at once with ctx.
func startExternal(ctx context.Context, cfg config.Config, log *slog.Logger) (*Bus, error) {
	// Redacted: a NATS URL can carry user:password@ credentials, and the
	// errors and the Warn line reach the boot log and stderr.
	url := redactServers(cfg.Events.URL)
	if slices.Contains(strings.Split(url, ","), "<unparseable url>") {
		return nil, errBadURL
	}
	stopped := fmt.Errorf("strazad was asked to stop while it waited for NATS at %s", url)
	waitCtx, cancel := context.WithTimeout(ctx, busWait)
	defer cancel()
	for missed := false; ; missed = true {
		began := time.Now()
		nc, err := nats.Connect(cfg.Events.URL,
			nats.Name("strazad"),
			nats.MaxReconnects(-1),
			nats.ReconnectHandler(func(nc *nats.Conn) { warnServerVersion(nc, log) }),
		)
		// A parse error prints the whole URL, password included.
		if errors.As(err, new(*neturl.Error)) {
			return nil, errBadURL
		}
		if errors.Is(err, nats.ErrAuthorization) {
			return nil, fmt.Errorf("NATS at %s refused strazad's credentials (%w), so strazad stopped. Check the user, password or token in events.url, then start strazad again", url, err)
		}
		if err != nil && !canHeal(err) {
			return nil, fmt.Errorf("events: connect %s: %w", url, err)
		}
		// noJetStream: NATS took the connection and its JetStream did not
		// answer, which a NATS run without JetStream also looks like, so
		// the sentences name JetStream and not the address.
		noJetStream := false
		if err == nil {
			b := &Bus{nc: nc}
			// nats.Connect takes no context, so the try's bound counts from
			// before the connect and the ensures get what is left of it. The
			// bound hangs off ctx and not waitCtx, so the end of the wait
			// never cuts a try short and the stop names what NATS answered.
			tryCtx, cancelTry := context.WithDeadline(ctx, began.Add(busTryTimeout))
			err = b.ensureStreams(tryCtx, cfg)
			cancelTry()
			if err == nil {
				warnServerVersion(nc, log)
				return b, nil
			}
			b.Close()
			if ctx.Err() != nil {
				return nil, stopped
			}
			if errors.Is(err, jetstream.ErrJetStreamNotEnabledForAccount) {
				return nil, fmt.Errorf("NATS at %s answered, but JetStream is not enabled for the account strazad signs in with (%w), so strazad stopped. Enable JetStream for that account, then start strazad again", url, err)
			}
			if !canHeal(err) {
				return nil, err
			}
			noJetStream = true
		}
		if !missed {
			if noJetStream {
				log.Warn(fmt.Sprintf("strazad reached NATS at %s, but its JetStream does not answer yet (%v). It tries again every 2 seconds for up to 60 seconds and then stops.", url, err))
			} else {
				log.Warn(fmt.Sprintf("strazad cannot reach NATS at %s yet (%v). It tries again every 2 seconds for up to 60 seconds and then stops.", url, err))
			}
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return nil, stopped
			}
			if noJetStream {
				return nil, fmt.Errorf("NATS at %s answered, but its JetStream did not for 60 seconds (%w), so strazad stopped. Check that NATS runs with JetStream enabled and that strazad's user may use it, then start strazad again", url, err)
			}
			return nil, fmt.Errorf("NATS at %s did not answer for 60 seconds (%w), so strazad stopped. Check that NATS runs and that events.url names it, then start strazad again", url, err)
		case <-time.After(busRetryEvery):
		}
	}
}

// redactServers returns the events URL safe to log. nats.Connect takes a
// comma-separated list of servers and reads a server without a scheme as
// nats://, so each server is redacted on its own, or the userinfo of every
// server after the first would survive.
func redactServers(s string) string {
	servers := strings.Split(s, ",")
	for i, srv := range servers {
		srv = strings.TrimSpace(srv)
		if !strings.Contains(srv, "://") {
			srv = "nats://" + srv
		}
		servers[i] = redact.URL(srv)
	}
	return strings.Join(servers, ",")
}

// canHeal reports whether err is a NATS or a JetStream that does not answer
// yet: no server took the connection, a name did not resolve, a dial or a
// request timed out, a proxy in front of NATS closed the connection,
// JetStream had no responder, or a JetStream cluster without a leader
// answered 503. Such a NATS is starting or restarting. Any other error, an
// authorization error and a port out of range included, is not waited out.
func canHeal(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && (opErr.Op == "remote error" || opErr.Op == "local error") {
		return false // a TLS alert, such as a refused client certificate
	}
	var addrErr *net.AddrError
	if errors.As(err, &addrErr) {
		return false // an address no dial can reach, such as port 99999
	}
	var apiErr *jetstream.APIError
	if errors.Is(err, nats.ErrNoServers) || errors.Is(err, nats.ErrTimeout) ||
		errors.Is(err, nats.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		(errors.As(err, &apiErr) && apiErr.Code == 503) {
		return true
	}
	var dnsErr *net.DNSError
	var netErr net.Error
	return errors.As(err, &dnsErr) || errors.As(err, &opErr) ||
		(errors.As(err, &netErr) && netErr.Timeout())
}

// ensureStreams opens JetStream on b's connection and ensures the stream
// definitions and the dead-letter stream. The caller closes b on an error.
func (b *Bus) ensureStreams(ctx context.Context, cfg config.Config) error {
	js, err := jetstream.New(b.nc)
	if err != nil {
		return fmt.Errorf("events: init jetstream: %w", err)
	}
	b.js = js

	for _, def := range streamDefsFor(cfg) {
		if _, err := js.CreateOrUpdateStream(ctx, def); err != nil {
			return fmt.Errorf("events: ensure stream %s: %w", def.Name, err)
		}
	}
	// The dead-letter lane is ensured beside the spine streams but kept out
	// of streamDefs on purpose (deadletter.go): sink filters intersect
	// StreamSubjects(), and parked records must never feed a sink.
	if _, err := js.CreateOrUpdateStream(ctx, deadLetterStreamDef); err != nil {
		return fmt.Errorf("events: ensure stream %s: %w", deadLetterStreamDef.Name, err)
	}
	return nil
}

// Publish writes a message to a Straza subject with JetStream ack.
func (b *Bus) Publish(ctx context.Context, subject string, data []byte) error {
	_, err := b.js.Publish(ctx, subject, data)
	return err
}

// MaxPayload answers the largest message in bytes that the bus's server
// accepts, its max_payload, 1 MiB by default.
func (b *Bus) MaxPayload() int64 { return b.nc.MaxPayload() }

// auditChainConsumer is the durable name of AuditConsumer.
const auditChainConsumer = "audit-chain"

// AuditConsumer returns (creating if needed) the durable pull consumer that
// drains the STRAZA_AUDIT stream into the hash chain. Durable + explicit ack
// so a consumer crash redelivers un-acked messages (at-least-once).
// MaxAckPending sizes the in-flight window for BATCHED appends. Chain
// linearity is not this consumer's job: the store's AppendChained
// serializes writers (Postgres advisory lock / SQLite single connection),
// so pods may hold disjoint batches concurrently and share the work.
func (b *Bus) AuditConsumer(ctx context.Context) (jetstream.Consumer, error) {
	return b.js.CreateOrUpdateConsumer(ctx, "STRAZA_AUDIT", jetstream.ConsumerConfig{
		Durable:       auditChainConsumer,
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		FilterSubject: "straza.audit.>",
		MaxAckPending: 128, // two 64-message batches in flight across pods
	})
}

// ConsumerStateUnreadable reports whether err is what NATS answers to the
// create of a durable consumer whose saved position it cannot read, for
// example after a full disk. It answers the same while it cannot write
// there. Such a consumer cannot be deleted through the API either. The code alone stands for every create that failed.
func ConsumerStateUnreadable(err error) bool {
	var answer *jetstream.APIError
	return errors.As(err, &answer) && answer.ErrorCode == jetstream.JSErrCodeConsumerCreate &&
		answer.Description == "error creating store for consumer"
}

// ConvergeConsumer returns an ephemeral consumer over the control-plane
// change subjects for multi-pod HA: policy activations, app/binding
// changes, identity changes. Ephemeral + DeliverNew: a pod loads current
// state from the store at boot, so it only needs changes made AFTER it came
// up. There is no history replay (unlike revocations, where replay rebuilds
// the denylist).
func (b *Bus) ConvergeConsumer(ctx context.Context) (jetstream.Consumer, error) {
	return b.js.CreateOrUpdateConsumer(ctx, "STRAZA_EVENTS", jetstream.ConsumerConfig{
		AckPolicy:      jetstream.AckNonePolicy,
		DeliverPolicy:  jetstream.DeliverNewPolicy,
		FilterSubjects: []string{"straza.policy.updated", "straza.apps.>", "straza.identity.>"},
	})
}

// RevocationConsumer returns an ephemeral consumer over straza.revocation.>
// (kill-switch fan-out). Ephemeral + DeliverAll: every gateway/pod gets
// its own cursor and, on (re)start, replays the full revocation history to
// rebuild its in-memory denylist, so the data plane stays stateless.
func (b *Bus) RevocationConsumer(ctx context.Context) (jetstream.Consumer, error) {
	return b.js.CreateOrUpdateConsumer(ctx, "STRAZA_EVENTS", jetstream.ConsumerConfig{
		AckPolicy:     jetstream.AckNonePolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		FilterSubject: "straza.revocation.>",
	})
}

// capturedSubjects carry the recorded prompts and replies.
var capturedSubjects = []string{"straza.audit.prompt", "straza.audit.reply"}

// Captured says whether the messages of subject carry recorded text.
func Captured(subject string) bool { return slices.Contains(capturedSubjects, subject) }

// ConversationConsumer returns (creating if needed) the durable pull
// consumer that mirrors capture events (spec/events rev 5) into the
// conversation_turns read model. Durable + explicit ack, dedupe in the
// consumer by CE id, the same at-least-once discipline as the audit chain.
func (b *Bus) ConversationConsumer(ctx context.Context) (jetstream.Consumer, error) {
	return b.js.CreateOrUpdateConsumer(ctx, "STRAZA_AUDIT", jetstream.ConsumerConfig{
		Durable:        "conversation-turns",
		AckPolicy:      jetstream.AckExplicitPolicy,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
		FilterSubjects: capturedSubjects,
		MaxAckPending:  128, // two batches in flight (batched inserts)
	})
}

// SentinelConsumer returns (creating if needed) the durable pull consumer
// the audit sentinel reads.
// Durable + explicit ack; DeliverNew, NOT DeliverAll: the durable persists
// the cursor across restarts, while a FRESH deployment starts at the stream
// tail; replaying history would re-alert on long-dead sessions. The filter
// deliberately excludes straza.audit.sentinel (its own output) and identity
// events: no feedback loop, no noise.
func (b *Bus) SentinelConsumer(ctx context.Context) (jetstream.Consumer, error) {
	return b.js.CreateOrUpdateConsumer(ctx, "STRAZA_AUDIT", jetstream.ConsumerConfig{
		Durable:       "sentinel",
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverNewPolicy,
		FilterSubjects: []string{
			"straza.audit.tool", "straza.audit.mcp",
			"straza.audit.prompt", "straza.audit.reply",
		},
		MaxAckPending: 64,
	})
}

// SinkConsumer returns (creating if needed) a durable pull consumer for one
// sink on one stream. Durable + explicit ack: a sink outage NAKs and
// redelivers, at-least-once, with no loss.
func (b *Bus) SinkConsumer(ctx context.Context, stream, durable string, filters []string) (jetstream.Consumer, error) {
	return b.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:        durable,
		AckPolicy:      jetstream.AckExplicitPolicy,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
		FilterSubjects: filters,
		MaxAckPending:  64,
	})
}

// StreamSubjects exposes the spine's stream → subject-space map so sink
// filters can be intersected per stream (a JetStream consumer lives on
// exactly one stream).
func StreamSubjects() map[string][]string {
	out := make(map[string][]string, len(streamDefs))
	for _, def := range streamDefs {
		out[def.Name] = append([]string(nil), def.Subjects...)
	}
	return out
}

// PublishCore publishes without JetStream ack (fire-and-forget core NATS),
// for the low-latency client push subject.
func (b *Bus) PublishCore(subject string, data []byte) error {
	return b.nc.Publish(subject, data)
}

// SubscribeCore subscribes to a core-NATS subject (no JetStream, no durable
// cursor): every connected pod's handler fires on each message, and nothing is
// replayed to a pod that was down. It is the notify-only fan-out lane: the
// approval-resolution broadcast (straza.approval.resolved.<id>) rides it so
// any pod's blocked gateway waiter or hook exemption reacts without cross-pod
// DB polling (a missed broadcast simply times the waiter out; fail closed).
// The returned func unsubscribes.
func (b *Bus) SubscribeCore(subject string, h func(subject string, data []byte)) (func(), error) {
	sub, err := b.nc.Subscribe(subject, func(m *nats.Msg) {
		h(m.Subject, m.Data)
	})
	if err != nil {
		return nil, fmt.Errorf("events: subscribe %s: %w", subject, err)
	}
	return func() { _ = sub.Unsubscribe() }, nil
}

// Ping verifies the bus is connected and JetStream answers.
func (b *Bus) Ping(ctx context.Context) error {
	if b.nc == nil || !b.nc.IsConnected() {
		return fmt.Errorf("events: nats not connected")
	}
	if _, err := b.js.Stream(ctx, "STRAZA_EVENTS"); err != nil {
		return fmt.Errorf("events: jetstream unavailable: %w", err)
	}
	return nil
}

// Close drains the client connection and stops the embedded server if any.
func (b *Bus) Close() {
	if b.nc != nil {
		b.nc.Close()
	}
	if b.srv != nil {
		b.srv.Shutdown()
		b.srv.WaitForShutdown()
	}
}
