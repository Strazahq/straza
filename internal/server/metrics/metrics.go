// Package metrics holds strazad's Prometheus series (decision latency, gateway
// throttling, sink lanes, disk gauges) on a private registry served at /metrics.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Set exports the decision-plane telemetry, such as the decision latency
// histograms. Registered on a private registry so tests can
// run in isolation and multiple apps can coexist in one process.
type Set struct {
	registry        *prometheus.Registry
	latency         *prometheus.HistogramVec
	decisions       *prometheus.CounterVec
	throttled       *prometheus.CounterVec
	withheld        *prometheus.CounterVec
	catalogOver     prometheus.Counter
	unroutable      prometheus.Counter
	auditRefused    prometheus.Counter
	dropped         prometheus.CounterFunc
	lost            prometheus.CounterFunc
	resent          prometheus.Counter
	comparedAge     *ageGauge
	setAside        prometheus.Counter
	recordsLost     prometheus.Counter
	transcriptBytes prometheus.Gauge
	dataDiskFree    prometheus.Gauge
	sinkParked      *prometheus.CounterVec
	sinkDuplicates  *prometheus.CounterVec
	sinkReplayed    *prometheus.CounterVec
	httpErrors      *prometheus.CounterVec
	failClosed      *prometheus.CounterVec
	httpRequests    *prometheus.CounterVec
	httpLatency     *prometheus.HistogramVec
	memoryBudget    prometheus.Gauge
	memoryInFlight  prometheus.Gauge
	memoryRefused   *prometheus.CounterVec
}

// New builds the set on a private registry; auditDropped and auditLost are
// read on scrape.
func New(auditDropped, auditLost func() float64) *Set {
	reg := prometheus.NewRegistry()
	m := &Set{
		registry: reg,
		latency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "straza_pdp_decision_seconds",
			Help: "PDP decision latency (server /v1/decide).",
			// Buckets tuned to the decision latency budget (p99 < 100µs
			// in-proc; the HTTP path here adds token verify + JSON, so wider
			// tail).
			Buckets: []float64{20e-6, 50e-6, 100e-6, 250e-6, 500e-6, 1e-3, 5e-3, 25e-3, 100e-3},
		}, []string{"effect"}),
		decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_pdp_decisions_total",
			Help: "PDP decisions by effect. On /v1/decide the effect is the answer the client got, so a decision that the full audit queue refused under block counts as a deny. On /mcp it is the policy's verdict, before the approval, credential and audit queue checks that can still refuse the call.",
		}, []string{"effect"}),
		throttled: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_gateway_throttled_total",
			Help: "Gateway tools/call requests rejected by a rate limit of the server app: the limit of one session, or the limit all sessions of one user share. Each rejection also has a deny record on straza.audit.mcp.",
		}, []string{"app"}),
		withheld: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_gateway_replies_withheld_total",
			Help: "Gateway tools/call replies withheld because they held the credential Straza injects for the server, whole or in a full standard encoding. Each one is a server that echoes its credential, so this counter is an alert lane: each increment also has a deny record on straza.audit.mcp and a critical credentialEcho verdict on straza.audit.sentinel.",
		}, []string{"app"}),
		catalogOver: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "straza_gateway_catalog_oversize_total",
			Help: "Tier-1 catalog builds whose tool count exceeded apps.catalog.warnSize. A plain counter (no per-role label) to keep cardinality bounded; the accompanying warn log carries the role key.",
		}),
		unroutable: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "straza_approvals_unroutable_total",
			Help: "Approval requests denied at request time because their deciders resolved to nobody (no roles, no usable sponsor). Each one is a routing misconfiguration: the deny reason and the strazad warn log carry the cause, this counter is the alert lane.",
		}),
		auditRefused: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "straza_audit_refused_total",
			Help: "Client-spooled audit records that POST /v1/audit/batch refused because the session they name is not a UUID, is unknown, or belongs to another user or another device. The client deletes them once the upload is answered, so the audit log holds one audit.refused record for each session they name, and this counter is the alert lane.",
		}),
		dropped: prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "straza_audit_dropped_total",
			Help: "Audit records dropped because the queue was full: any record under drop-with-counter, and under block only the outcome record of a gateway call that already ran.",
		}, auditDropped),
		lost: prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "straza_audit_lost_total",
			Help: "Audit records strazad took in and could not confirm as written to the database, and records that never reached the audit log although strazad sent them three times. A write is not confirmed when every retry failed, an attempt ended without an answer, or strazad stopped first. Each one leaves one Error log record: its own line with its type and id, or a place in the count of the one line a stop logs. The counter starts at zero in each strazad process, so the log is the only trace of a loss at stop.",
		}, auditLost),
		resent: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "straza_audit_resent_total",
			Help: "Audit records that the event bus had confirmed and lost before they reached the audit log, and that strazad sent again from its database.",
		}),
		comparedAge: &ageGauge{desc: prometheus.NewDesc("straza_audit_compared_age_seconds",
			"Age of the point up to which strazad has compared the audit records it sent with the audit log. It normally stays under ten minutes. While it grows, the published records in events_outbox are kept and not deleted.", nil, nil)},
		setAside: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "straza_outbox_set_aside_total",
			Help: "Outbox rows the relay set aside because the event bus refused them as larger than its maximum message size, max_payload, 1 MiB by default. Such a row stays in events_outbox, unpublished, and its record never reaches the audit chain or the sinks, while every later row publishes. strazad cuts every record it writes to 256 KiB, so the likely cause is an external NATS server whose max_payload is below 256 KiB: raise it. Otherwise the row was written past strazad. Each one leaves one Error log record with the row's id, subject and size and the bus's max_payload.",
		}),
		recordsLost: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "straza_outbox_records_lost_total",
			Help: "Records that strazad writes to the outbox after the change they record, in a write of their own, and could not write even after one retry: the straza.audit.admin, straza.audit.identity, straza.audit.authn and straza.audit.approval records, the straza.identity events and the straza.revocation.user event of a user revoke. The change itself stands, but the record never reaches the audit chain, the sinks or the other servers. Each one leaves one Error log record that says which record was lost, so this counter is an alert lane: any increment is a gap in the audit chain to look into. It also counts once a device revoke whose answer was lost while the device's sessions could not be read, so their session.end records are missing. An approver token's refusal record is not counted, because the phone's next refused request writes it, records that go through the audit queue, such as decision records, count in straza_audit_lost_total instead, and a client's uploaded records stay in its spool until the server takes them.",
		}),
		transcriptBytes: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "straza_transcript_store_bytes",
			Help: "Bytes the transcript recording occupies, measured on the hourly retention-janitor cadence. Dialect-honest, not dialect-identical: Postgres = pg_total_relation_size(conversation_turns); SQLite = the whole database file (page math). Pair with governance.transcriptBytesWatermark: the janitor WARNs while this sits above it.",
		}),
		dataDiskFree: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "straza_data_disk_free_bytes",
			Help: "Free bytes on the filesystem holding server.dataDir, same janitor cadence. -1 = unknown (non-unix build, empty dataDir, or statfs failure); on enterprise the database disk is Postgres's, so watch that side too.",
		}),
		sinkParked: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_sink_deadletter_total",
			Help: "Sink deliveries parked in the dead-letter lane (the receiver refused the event deterministically, or a transient failure outlived its attempt budget). Parked events are preserved and replayable (strazactl sinks replay); a rising counter is an alert, the strazad warn log carries the reason.",
		}, []string{"sink"}),
		sinkDuplicates: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_sink_duplicates_total",
			Help: "Sink deliveries the receiver answered 409 to (already holds the event; acked as delivered under the by-id dedupe contract). Normal after a redelivery; a steady stream means the receiver is not deduping the way its pipeline claims.",
		}, []string{"sink"}),
		sinkReplayed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_sink_replayed_total",
			Help: "Parked sink events re-delivered by an operator replay and removed from the dead-letter lane.",
		}, []string{"sink"}),
		httpErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_http_errors_total",
			Help: "Server-side failures answered at the HTTP edge: 5xx answers, recovered panics and internal-class JSON-RPC errors on /mcp, by matched route pattern and status (an HTTP status, or rpc<code> for JSON-RPC errors that ride HTTP 200). Each increment has exactly one Error log record carrying the same correlation_id; 4xx answers are client mistakes and are not counted here.",
		}, []string{"route", "status"}),
		failClosed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_failclosed_total",
			Help: "Internal failures the PEP answered as a fail-closed deny or a tool-level error (approval service, fingerprint, classifier, or an audit record that the full audit queue refused under block), by lane (hook = /v1/decide, gateway = a call to an MCP server on /mcp, native = the built-in straza tools on /mcp, simulate = a classifier failure in the policy simulate what-if). Each increment has exactly one Error log record carrying the correlation_id of the request; policy denies, pending/expired/denied approvals and unroutable approvals are decisions and never count here.",
		}, []string{"lane"}),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_http_requests_total",
			Help: "Requests completed at the HTTP edge by matched route pattern and HTTP status, every answer 2xx included, on both listeners. The probes /healthz, /readyz and /metrics are excluded so they cannot dominate the series. straza_http_errors_total stays the 5xx and rpc-error lane with one Error log record each; this is the RED total.",
		}, []string{"route", "status"}),
		httpLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "straza_http_request_seconds",
			Help:    "HTTP edge request duration by matched route pattern, handler entry to completion (SSE and long-poll streams observe when they end). Same probe exclusion as straza_http_requests_total.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 10},
		}, []string{"route"}),
		memoryBudget: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "straza_memory_budget_bytes",
			Help: "Bytes of memory that requests in flight on the MCP gateway, /v1/decide, the drafts routes and the import of an OpenAPI file may hold together: half of Go's memory limit, or 214748364 bytes, which the log writes as 204 MiB, when strazad has none.",
		}),
		memoryInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "straza_memory_in_flight_bytes",
			Help: "Bytes of memory charged now to the requests in flight on the MCP gateway, /v1/decide and the drafts routes, by the bytes and the values of their bodies and at least 128 KiB each, and to the import of an OpenAPI file at 74 times its body plus about 2 MiB for JSON, and at 37 times its body plus 40 MiB for YAML. A body counts twice its length while it is read, and a gateway call three times its body once it is allowed and while it waits for a person. A server's answer to a gateway call counts while it is read, or for a server that runs as a command or in a container once it reaches its call, until it is written to the agent, by its bytes and by the length JSON prints for it.",
		}),
		memoryRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "straza_memory_refused_total",
			Help: "Requests refused and answers dropped because the memory budget for requests in flight was full, by door: gateway for the MCP gateway, decide for /v1/decide, drafts for the drafts routes, import for /v1/admin/apps/import/openapi, answer for a server's answer to a gateway call. The caller was told to retry or to send less. A refused request wrote no audit record, and a dropped answer wrote an outcome record with the errorClass memory_full. A Warn log line, at most once a minute, gives the refusals since the line before it.",
		}, []string{"door"}),
	}
	m.dataDiskFree.Set(-1)
	reg.MustRegister(m.latency, m.decisions, m.throttled, m.withheld, m.catalogOver, m.unroutable, m.auditRefused,
		m.dropped, m.lost, m.resent, m.comparedAge, m.setAside, m.recordsLost, m.transcriptBytes, m.dataDiskFree, m.sinkParked, m.sinkDuplicates, m.sinkReplayed, m.httpErrors,
		m.failClosed, m.httpRequests, m.httpLatency, m.memoryBudget, m.memoryInFlight, m.memoryRefused)
	return m
}

// WatchIdentityProvider adds the straza_identity_provider_ready gauge, which
// asks ready on scrape. A strazad without an external identity provider does
// not call it, so its scrape has no such series.
func (m *Set) WatchIdentityProvider(ready func() bool) {
	m.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "straza_identity_provider_ready",
		Help: "1 when strazad has read the sign-in settings of the identity provider that oidc.issuer names, 0 while it cannot reach it. Absent without oidc.issuer.",
	}, func() float64 {
		if ready() {
			return 1
		}
		return 0
	}))
}

// SetMemoryBudget sets the straza_memory_budget_bytes gauge.
func (m *Set) SetMemoryBudget(v float64) { m.memoryBudget.Set(v) }

// AddMemoryInFlight moves the straza_memory_in_flight_bytes gauge by delta.
func (m *Set) AddMemoryInFlight(delta float64) { m.memoryInFlight.Add(delta) }

// MemoryRefused counts one request refused at door, gateway, decide,
// drafts or import, or one answer dropped at the door answer, because the
// memory budget was full.
func (m *Set) MemoryRefused(door string) { m.memoryRefused.WithLabelValues(door).Inc() }

// HTTPRequest records one completed request at the edge: route is
// the matched mux pattern ("-" when none), status the exact HTTP status.
func (m *Set) HTTPRequest(route, status string, d time.Duration) {
	m.httpRequests.WithLabelValues(route, status).Inc()
	m.httpLatency.WithLabelValues(route).Observe(d.Seconds())
}

// OutboxSetAside counts one outbox row the relay set aside.
func (m *Set) OutboxSetAside() { m.setAside.Inc() }

// OutboxRecordLost counts one record that could not be written to the
// outbox after its retry.
func (m *Set) OutboxRecordLost() { m.recordsLost.Inc() }

// FailClosed counts one internal failure the PEP answered as a fail-closed
// deny or tool-level error on the given lane.
func (m *Set) FailClosed(lane string) { m.failClosed.WithLabelValues(lane).Inc() }

// HTTPError counts one server-side failure answered at the edge:
// route is the matched mux pattern, status the HTTP status or "rpc<code>".
func (m *Set) HTTPError(route, status string) { m.httpErrors.WithLabelValues(route, status).Inc() }

// SinkParked implements spine.SinkMetrics.
func (m *Set) SinkParked(sink string) { m.sinkParked.WithLabelValues(sink).Inc() }

// SinkDuplicate implements spine.SinkMetrics.
func (m *Set) SinkDuplicate(sink string) { m.sinkDuplicates.WithLabelValues(sink).Inc() }

// SinkReplayed implements spine.SinkMetrics.
func (m *Set) SinkReplayed(sink string) { m.sinkReplayed.WithLabelValues(sink).Inc() }

// UnroutableInc records one approval request denied unroutable (revision 14).
func (m *Set) UnroutableInc() { m.unroutable.Inc() }

// AuditRefused records n client-spooled audit records the batch route refused.
func (m *Set) AuditRefused(n int) { m.auditRefused.Add(float64(n)) }

// AuditResent counts n audit records that the event bus lost and strazad sent
// again.
func (m *Set) AuditResent(n int) { m.resent.Add(float64(n)) }

// AuditCompared sets the point whose age straza_audit_compared_age_seconds
// exports. The zero time takes the series off the scrape.
func (m *Set) AuditCompared(at time.Time) { m.comparedAge.at.Store(&at) }

// Observe records one PDP decision: latency by effect and the decision count.
func (m *Set) Observe(effect string, d time.Duration) {
	m.latency.WithLabelValues(effect).Observe(d.Seconds())
	m.decisions.WithLabelValues(effect).Inc()
}

// Throttle records one gateway tools/call rejected by a rate limit of the
// server app, the session's or the user's.
func (m *Set) Throttle(app string) { m.throttled.WithLabelValues(app).Inc() }

// ReplyWithheld records one gateway tools/call reply of the server app
// withheld because it held the credential Straza injects for that server.
func (m *Set) ReplyWithheld(app string) { m.withheld.WithLabelValues(app).Inc() }

// Oversize records one tier-1 catalog build that exceeded apps.catalog.warnSize.
func (m *Set) Oversize() { m.catalogOver.Inc() }

// Handler serves the private registry in the Prometheus text format.
func (m *Set) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// SetTranscriptBytes sets the straza_transcript_store_bytes gauge (retention janitor cadence).
func (m *Set) SetTranscriptBytes(v float64) { m.transcriptBytes.Set(v) }

// SetDataDiskFree sets the straza_data_disk_free_bytes gauge (-1 = unknown).
func (m *Set) SetDataDiskFree(v float64) { m.dataDiskFree.Set(v) }

// Registry exposes the private registry (tests gather from it directly).
func (m *Set) Registry() *prometheus.Registry { return m.registry }
