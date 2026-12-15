package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/store"
)

// handleAuditList returns hash-chained audit records after a sequence number.
// `strazactl audit tail` and `verify` consume this.
// Records are enriched with the resolved username (envelope field, never the
// CE, since the chain hash covers CE bytes). ?q=<substring, case-insensitive
// over the raw CE text> and ?effect=allow|deny are applied in the STORE
// before the limit, so a page is a page of matches and the cursor walks
// matches, which a post-fetch filter could not do past the fetched window.
// ?user=<id or username> lands in the
// store the same way, so a quiet user's records stay in the newest window.
// ?type= does too, as storeType expands it over the record types this server
// writes. ?session=<id> matches within the page read. This is the admin
// plane, where store reads are allowed.
func (a *App) handleAuditList(w http.ResponseWriter, r *http.Request) {
	after := int64(0)
	if v := r.URL.Query().Get("after"); v != "" {
		after, _ = strconv.ParseInt(v, 10, 64)
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	userFilter := r.URL.Query().Get("user")
	typeFilter := r.URL.Query().Get("type")
	sessionFilter := r.URL.Query().Get("session")
	effect := r.URL.Query().Get("effect")
	switch effect {
	case "", "allow", "deny":
	default:
		apiError(w, http.StatusBadRequest, "effect must be allow or deny")
		return
	}
	// A value that starts no record type matches no record, so none skips the read.
	exact, types, none := storeType(typeFilter)
	filter := store.AuditFilter{Q: strings.TrimSpace(r.URL.Query().Get("q")), Effect: effect, Type: exact, Types: types}
	if userFilter != "" && !none {
		// The value is an id or a username. Both spellings go to the store,
		// the typed one as is and the other resolved when the user exists,
		// so decision rows keyed by id and admin rows keyed by actor name
		// both match.
		filter.UserID, filter.Username = userFilter, userFilter
		if u, err := a.store.Users().GetByUsername(r.Context(), userFilter); err == nil {
			filter.UserID = u.ID
		} else if u, err := a.store.Users().GetByID(r.Context(), userFilter); err == nil {
			filter.Username = u.Username
		}
	}
	var records []store.AuditRecord
	var err error
	// order=desc serves the newest page (`audit tail`); it is a window,
	// not a cursor walk, so combining it with an explicit after= is
	// ambiguous and refused rather than silently reinterpreted.
	switch r.URL.Query().Get("order") {
	case "", "asc":
		if !none {
			records, err = a.store.Audit().ListFiltered(r.Context(), filter, after, limit)
		}
	case "desc":
		if r.URL.Query().Get("after") != "" {
			apiError(w, http.StatusBadRequest, "order=desc does not combine with after")
			return
		}
		if !none {
			records, err = a.store.Audit().ListRecentFiltered(r.Context(), filter, limit)
		}
	default:
		apiError(w, http.StatusBadRequest, "order must be asc or desc")
		return
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "list audit failed", err)
		return
	}
	usernames := map[string]string{} // user id -> username, memoized per request
	resolve := func(id string) string {
		if id == "" {
			return ""
		}
		if name, ok := usernames[id]; ok {
			return name
		}
		name := ""
		if u, err := a.store.Users().GetByID(r.Context(), id); err == nil {
			name = u.Username
		}
		usernames[id] = name
		return name
	}
	out := make([]auditListRow, 0, len(records))
	held := 0
	for _, rec := range records {
		held += len(rec.CE)
		m := ceMeta(rec.CE)
		if msg := retypedMsg(rec, m.ceType); msg != "" {
			a.fail(w, r, http.StatusInternalServerError, msg, nil)
			return
		}
		// Who on an admin record is the actor the server stamped (spec/events
		// rev 18), so a role midpoint assigned to alice reads midpoint, not
		// alice. Only this type is read actor first: an uploaded client
		// record is never straza.audit.admin, and one uploaded before
		// normalizeClientCE removed the actor fields may still carry a forged
		// actor.
		username := ""
		if m.ceType == "straza.audit.admin" {
			username = m.actor
		}
		// Authn records carry the id under data.userId and the janitor's
		// session ends carry nothing else, while decision records carry the
		// id under data.user, so both are tried in that order. An admin
		// record with no actor, such as one the Entra sync wrote, names its
		// user here too.
		if username == "" {
			username = resolve(m.userID)
		}
		if username == "" {
			username = resolve(m.user)
		}
		// A record whose user does not resolve falls back to its actor field.
		if username == "" {
			username = m.actor
		}
		if sessionFilter != "" && sessionFilter != m.session {
			continue
		}
		// About is the user an admin record was about, through the same
		// memoized lookup, when that user still resolves and is not Who.
		about := ""
		if m.ceType == "straza.audit.admin" {
			if about = resolve(m.user); about == username {
				about = ""
			}
		}
		out = append(out, auditListRow{
			Record: audit.Record{
				Seq: rec.Seq, CE: rec.CE, PrevHash: rec.PrevHash, Hash: rec.Hash,
				Username: username,
			},
			DecidedByUsername: resolve(m.decidedBy),
			About:             about,
		})
	}
	// The store ended the page at its byte bound, so more records may
	// follow the last one although the page is shorter than the limit.
	if held >= store.AuditPageBytes {
		w.Header().Set("X-Straza-Page-Cut", "true")
	}
	writeJSON(w, http.StatusOK, out)
}

// ceFields are the parts of a CloudEvent the list enrichment reads: the
// type, data.user (a user id on decision records, a username on authn
// records), data.userId (the id authn records carry, spec/events rev 21),
// data.session, the admin actor (rev 18) and data.decidedBy (approval
// resolutions).
type ceFields struct {
	ceType, user, userID, session, actor, decidedBy string
}

// ceMeta extracts ceFields from a CloudEvent without trusting its shape. It
// takes each field by its exact key, as the store's filter and the console
// do, because decoding into a struct would also take a key that differs by
// case or by a Unicode fold, which a stored upload may carry. Of duplicate
// keys the last counts. A field that is missing or not a string reads as "",
// and an unparseable event yields zero fields.
func ceMeta(ce string) ceFields {
	var top, data map[string]json.RawMessage
	if json.Unmarshal([]byte(ce), &top) != nil {
		return ceFields{}
	}
	_ = json.Unmarshal(top["data"], &data)
	str := func(m map[string]json.RawMessage, key string) string {
		var s string
		_ = json.Unmarshal(m[key], &s)
		return s
	}
	return ceFields{ceType: audit.TypeOf(ce), user: str(data, "user"), userID: str(data, "userId"), session: str(data, "session"),
		actor: str(data, "actor"), decidedBy: str(data, "decidedBy")}
}

// maxAuditBatch caps a single straza spool upload.
const maxAuditBatch = 4 << 20

// maxBatchEvents is the most records one upload may carry. It is
// drainChunkRecords in internal/agentguard/spool, the most a straza client
// has sent in one upload since its uploads were first chunked, before the
// first public release.
const maxBatchEvents = 1000

// errTooManyEvents is the decode error of an upload of more than
// maxBatchEvents records.
var errTooManyEvents = errors.New("the upload holds more than 1000 records")

// tooManyEventsMsg answers an upload of more than maxBatchEvents records.
const tooManyEventsMsg = "Straza: this audit upload holds more than 1000 records, the most one upload may carry, " +
	"so none of its records were stored. Send them again in uploads of at most 1000 records. " +
	"The straza client never sends more, so check what sent this upload."

// batchRequest is the straza spool-drain body: a list of already-
// formed CloudEvents to ingest through the same outbox → chain pipeline.
type batchRequest struct {
	Events batchEvents `json:"events"`
}

// batchEvents is the events array of an upload. Its decode stops at the
// record past maxBatchEvents with errTooManyEvents, so refusing an upload
// of a million tiny records costs no more than decoding a thousand.
type batchEvents []json.RawMessage

// UnmarshalJSON decodes the array b one record at a time. null holds no
// records, and any other value that is not an array is an error.
func (e *batchEvents) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	t, err := dec.Token()
	if err != nil || t == nil {
		return err
	}
	if t != json.Delim('[') {
		return errors.New("events is not an array")
	}
	*e = (*e)[:0]
	for dec.More() {
		if len(*e) == maxBatchEvents {
			return errTooManyEvents
		}
		var ev json.RawMessage
		if err := dec.Decode(&ev); err != nil {
			return err
		}
		*e = append(*e, ev)
	}
	return nil
}

// handleAuditBatch ingests a batch of client-spooled audit events into the
// outbox (so they flow through the relay → hash chain like server events).
// Auth: any valid session token off the denylist; a client may only submit
// its own audit. A record keeps the session it names only when that session
// is the uploader's user and device, and any other record is refused and
// counted in the answer's `refused`.
func (a *App) handleAuditBatch(w http.ResponseWriter, r *http.Request) {
	raw, scheme := sessionCredential(r)
	claims, err := a.verifySessionToken(w, r, raw, scheme)
	if errors.Is(err, errAnswered) {
		return
	}
	if err != nil || claims.Session == "" {
		apiError(w, http.StatusUnauthorized, "session token rejected")
		return
	}
	if a.denylist.blocked(claims) {
		// A revoked principal writes nothing to the chain but the record of
		// its refusal, the login failure the refresh lane writes for the same
		// revocation, queued so it reads no store. The client keeps the batch
		// parked in its spool, as it does for every final refusal.
		a.log.Warn("revoked session refused on the audit batch route", "user", claims.Subject, "session", claims.Session)
		f := authnFields{Via: "session-token", UserID: claims.Subject, Session: claims.Session, Harness: claims.Harness,
			Reason: a.denylist.revokedMsg(claims, "session is no longer active", "device or user revoked")}
		ev, err := a.cloudEvent(r.Context(), "straza.audit.authn", authnPayload("login", "failure", f, r))
		if err == nil {
			err = a.audit.submit(r.Context(), ev)
		}
		if err != nil {
			a.log.Warn("the record of a refused audit upload could not be queued, so this refusal has no audit record. "+
				"Check that the database is reachable and takes audit records", "user", claims.Subject, "session", claims.Session, "err", err)
		}
		apiError(w, http.StatusForbidden, a.denylist.revokedMsg(claims,
			"Straza: this session has been revoked, so its audit events are refused and stay in the spool. Start a new session: its check-in uses this device's existing enrollment, and the spool uploads under it",
			"Straza: this device or user has been revoked, so its audit events are refused. Contact your administrator"))
		return
	}
	// Ingest backpressure. A 429 loses nothing: the client spool
	// keeps its records and retries on its own cadence; the server just
	// stops absorbing faster than the relay drains.
	if !a.ingestLimiter.Allow("audit:"+claims.Session, a.cfg.Governance.AuditIngestPerSessionRPS) {
		w.Header().Set("Retry-After", "30")
		apiError(w, http.StatusTooManyRequests, "audit ingest rate limited; the spool retries")
		return
	}
	// The relay holding audit records back for its byte budget counts as a
	// full backlog, so uploads wait in the spools and not in the outbox.
	if a.relay.Held() || a.auditBacklogOver(r.Context()) {
		w.Header().Set("Retry-After", "30")
		apiError(w, http.StatusTooManyRequests, "audit backlog at capacity; the spool retries")
		return
	}
	// Past every refusal that reads no body, the body gets the bulk window.
	extendBodyRead(w, r, bulkBodyReadTimeout)
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAuditBatch))
	if err != nil {
		apiError(w, http.StatusBadRequest, "could not read body")
		return
	}
	var req batchRequest
	if err := json.Unmarshal(body, &req); errors.Is(err, errTooManyEvents) {
		a.log.Warn("audit batch: an upload of more than 1000 records was refused with 413, and none of its records were stored. "+
			"A straza client never sends more than 1000 records in one upload, so find out what sent this one.",
			"session", claims.Session, "user", claims.Subject)
		apiError(w, http.StatusRequestEntityTooLarge, tooManyEventsMsg)
		return
	} else if err != nil {
		apiError(w, http.StatusBadRequest, "malformed batch")
		return
	}
	events := make([]store.OutboxEvent, 0, len(req.Events))
	// A spooled record names the session it was decided under, an earlier
	// one when the client uploads after a new check-in. A refused record is
	// counted and the batch still answers 200, because the spool deletes its
	// file on any 2xx and a 4xx would resend the batch forever. verdicts holds
	// one verdict per named session, so a batch reads each session row once,
	// and at most maxBatchEvents rows in all. A refused session collects the
	// records that name it.
	verdicts := map[string]*namedVerdict{claims.Session: {}}
	var refused []*namedVerdict
	// Decoding costs time for every JSON value, so one upload decodes at most
	// store.MaxRecordValues values in full, what one record may hold. A
	// record past that budget gets its data omitted without being decoded,
	// as the store omits a record it cannot cut, and is stored all the same.
	// An upload of a straza client holds a few dozen values per record.
	budget, omitted := store.MaxRecordValues, 0
	for _, ev := range req.Events {
		reduced := false
		if n := store.CountValues(string(ev)); n <= budget {
			budget -= n
		} else {
			ev, reduced = json.RawMessage(store.OmitCE(string(ev))), true
		}
		m := decodeClientCE(ev)
		session := claims.Session
		if named := namedSession(m); named != "" {
			id, _ := m["id"].(string)
			v, known := verdicts[named]
			if !known {
				why, rerr := a.spooledSessionRefusal(r.Context(), named, claims)
				if rerr != nil {
					w.Header().Set("Retry-After", "30")
					a.fail(w, r, http.StatusServiceUnavailable, "audit store unavailable; the spool retries", fmt.Errorf("audit batch session read: %w", rerr))
					return
				}
				v = &namedVerdict{why: why}
				verdicts[named] = v
				if why != nil {
					refused = append(refused, v)
				}
			}
			if v.why != nil {
				v.add(named, id)
				continue
			}
			session = named
		}
		subject, ce := normalizeClientCE(m, session, claims.Subject)
		events = append(events, store.OutboxEvent{Subject: subject, CE: ce})
		if reduced {
			omitted++
		}
	}
	// ONE transaction for the whole batch, because per-event autocommit
	// inserts drag checkin p99 into seconds at ingest saturation.
	// All-or-nothing on purpose: the client spool deletes its records on any
	// 2xx without reading `accepted`, so a per-event skip could silently lose
	// events under a store fault; a loud 503 keeps them spooled and retrying
	// instead.
	accepted, err := a.store.Outbox().InsertBatch(r.Context(), events)
	if err != nil {
		w.Header().Set("Retry-After", "30")
		a.fail(w, r, http.StatusServiceUnavailable, "audit store unavailable; the spool retries", fmt.Errorf("audit batch insert (events=%d): %w", len(events), err))
		return
	}
	a.relay.Nudge()
	if omitted > 0 {
		a.log.Warn(fmt.Sprintf("audit batch: %d spooled records were stored with their data omitted, because their upload holds more than %d JSON values. "+
			"Each keeps its envelope, its identity and outcome fields, and dataOmitted with its size and SHA-256. "+
			"A straza client's upload holds far fewer, so find out what sent this one.", omitted, store.MaxRecordValues),
			"count", omitted, "session", claims.Session, "user", claims.Subject)
	}
	// Refusals are logged and counted only now that the batch is stored, so
	// a batch answered 503 and retried reports each refusal once.
	writeJSON(w, http.StatusOK, map[string]int{"accepted": accepted, "refused": a.reportSpoolRefusals(claims, refused)})
}

// spoolRefusal is why the batch route refused the spooled records that name
// one session and what an operator can do next, two parts of their Warn line.
type spoolRefusal struct{ why, next string }

// The refusals a named session can earn, in the order spooledSessionRefusal
// judges them. Each why completes the sentence "that session ...".
var (
	refusedMalformed = &spoolRefusal{
		"is not a session id, which this server always issues as a UUID",
		"A straza client writes only the session ids this server gave it, so check this client's version and whether its spool files were edited."}
	refusedUnknown = &spoolRefusal{
		"is not known to this server",
		"Check whether this client was pointed at another Straza server, or whether this server's database was restored from a backup older than that session."}
	refusedOtherUser = &spoolRefusal{
		"belongs to another user",
		"Read the uploader's session in the audit chain, and check whether several users share one STRAZA_HOME, which is the usual cause."}
	refusedNoDevice = &spoolRefusal{
		"was opened without a device, such as a console session, and this upload comes from an enrolled device",
		"Read the uploader's session in the audit chain, and check whether this STRAZA_HOME is shared with a client of the same user that signs in without a device."}
	refusedOtherDevice = &spoolRefusal{
		"was opened on another device of the same user",
		"Read the uploader's session in the audit chain, and check whether this STRAZA_HOME was copied from another machine, which is the usual cause."}
)

// namedVerdict is the verdict on one session a batch names: why it is
// refused (nil keeps its records), and the records it refused, counted, with
// the first record's id.
type namedVerdict struct {
	why          *spoolRefusal
	named, first string
	count        int
}

// add counts one refused record, keeping the first one's session and id.
func (v *namedVerdict) add(named, id string) {
	if v.count == 0 {
		v.named, v.first = named, id
	}
	v.count++
}

// spooledSessionRefusal judges the session a spooled record names and
// returns why the uploader may not file the record under it, nil when it
// may: the session's user and device must be the token's, and a headless
// agent has no device on either side. A value that is not a UUID is refused
// without a read. A store fault is an error, never a refusal, since a
// refusal answers 200 and the spool deletes what a 200 answers.
func (a *App) spooledSessionRefusal(ctx context.Context, id string, c authn.Claims) (*spoolRefusal, error) {
	if len(id) != 36 || uuid.Validate(id) != nil {
		return refusedMalformed, nil
	}
	ses, err := a.store.Sessions().GetByID(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return refusedUnknown, nil
	case err != nil:
		return nil, err
	case ses.UserID != c.Subject:
		return refusedOtherUser, nil
	case ses.DeviceID == c.Device:
		return nil, nil
	case ses.DeviceID == "":
		return refusedNoDevice, nil
	}
	return refusedOtherDevice, nil
}

// reportSpoolRefusals writes one Warn line per refused named session, with
// the count of records it covers, counts every refused record in
// straza_audit_refused_total, and returns that count. The first record's id
// and the named session are client-chosen, so each is cut to 64 bytes.
func (a *App) reportSpoolRefusals(c authn.Claims, refused []*namedVerdict) int {
	total := 0
	for _, v := range refused {
		total += v.count
		a.log.Warn("audit batch: spooled records that name one session were refused because that session "+v.why.why+
			". The client has already deleted them, because the upload was answered 200, so this line is their only trace, and count says how many it covers. "+v.why.next,
			"count", v.count, "record", logCut(v.first), "session", c.Session, "user", c.Subject, "named_session", logCut(v.named))
	}
	a.metrics.AuditRefused(total)
	return total
}

// logCut keeps at most 64 bytes of a client-chosen value for a log line and
// marks a cut with "...".
func logCut(s string) string {
	if len(s) <= 64 {
		return s
	}
	return s[:64] + "..."
}

// auditBacklogOver reports whether the outbox backlog exceeds the ingest
// gate, cached for 2 s so 100k clients cost one bounded count every 2 s, not
// one per request. A failed count fails OPEN: refusing all ingest on a
// transient read error only delays spools that would retry anyway, while the
// records stay safe client-side either way.
func (a *App) auditBacklogOver(ctx context.Context) bool {
	limit := a.cfg.Governance.AuditIngestBacklogLimit
	if limit <= 0 {
		return false
	}
	g := &a.backlogGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.at) < 2*time.Second {
		return g.over
	}
	n, err := a.store.Outbox().CountUnpublished(ctx, limit)
	if err != nil {
		a.log.Warn("audit ingest: backlog count", "err", err)
		return false
	}
	g.at, g.over = time.Now(), n >= limit
	return g.over
}

// clientCETypes is the allowlist of CE types a CLIENT may submit through
// /v1/audit/batch: tool decisions plus capture turns (spec/events rev 5).
// Anything else is coerced to straza.audit.tool: a client must never mint
// server-side subjects (admin/authn/identity) into the chain. That includes
// straza.audit.sentinel: verdicts are the server-side sentinel's output (the
// judge), so a client-submitted "verdict" is a forgery attempt, not audit.
var clientCETypes = map[string]bool{
	"straza.audit.tool":   true,
	"straza.audit.prompt": true,
	"straza.audit.reply":  true,
}

// decodeClientCE parses one client audit event. An unparseable event decodes
// to an empty map, which normalizeClientCE still stamps and binds.
func decodeClientCE(ev json.RawMessage) map[string]any {
	var m map[string]any
	if json.Unmarshal(ev, &m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

// namedSession returns the session id a decoded client event names in
// data.session, "" when it names none or the value is not a string.
func namedSession(m map[string]any) string {
	data, _ := m["data"].(map[string]any)
	s, _ := data["session"].(string)
	return s
}

// normalizeClientCE stamps a decoded client audit event with a server-side id
// (if absent, empty or not a string) and binds it to the given session and
// the authenticated user, so a client cannot forge another principal's audit
// trail. It removes userId, actor, actorId and actorVia, which no straza
// client writes and which the audit list and its user filter read as who a
// record names. Go's JSON decoding into a struct matches a key that differs
// only by case or by a Unicode fold, such as U+017F for s, and takes the
// last one, so every such variant of those keys, of user and session and of
// the envelope keys the server owns is removed too. The caller picks the
// session: the uploader's, or the earlier session the record names when
// spooledSessionRefusal accepts it. Returns the outbox subject (== the
// normalized CE type) and the CE JSON.
func normalizeClientCE(m map[string]any, session, user string) (string, string) {
	dropFolded(m, true, "specversion", "id", "type", "source", "time", "data")
	if id, ok := m["id"].(string); !ok || id == "" {
		m["id"] = uuid.NewString()
	}
	ceType, _ := m["type"].(string)
	if !clientCETypes[ceType] {
		ceType = "straza.audit.tool"
	}
	m["specversion"] = "1.0"
	m["type"] = ceType
	m["source"] = "straza"
	data, _ := m["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	data["session"] = session
	data["user"] = user
	dropFolded(data, true, "session", "user")
	dropFolded(data, false, "userId", "actor", "actorId", "actorVia")
	m["data"] = data
	out, _ := json.Marshal(m)
	return ceType, string(out)
}

// dropFolded deletes from m every key that equals one of keys under
// strings.EqualFold. With keepExact a key spelled exactly as listed stays.
func dropFolded(m map[string]any, keepExact bool, keys ...string) {
	for k := range m {
		for _, key := range keys {
			if strings.EqualFold(k, key) && (!keepExact || k != key) {
				delete(m, k)
				break
			}
		}
	}
}
