package store

import (
	"context"
	"time"
)

// AuditRepo is the append-only hash-chained audit mirror. ceID is the
// CloudEvent id, uniquely indexed so the consumer can dedupe at-least-once
// redeliveries. The store keys an id over 256 bytes by its hash.
type AuditRepo interface {
	Append(ctx context.Context, ceID, ce, prevHash, hash string) (AuditRecord, error)
	ExistsCE(ctx context.Context, ceID string) (bool, error)
	Last(ctx context.Context) (AuditRecord, error)
	// LastHash returns the newest chain row's seq and hash WITHOUT reading
	// the CE body, which Last() drags across the wire on every append.
	LastHash(ctx context.Context) (int64, string, error)
	// AppendChained appends a deduped batch to the chain in one transaction
	// under the store's single-writer guarantee (Postgres advisory
	// lock / SQLite single connection), the batching that lifts the chain
	// ceiling without giving up linearity. genesis and link come from
	// internal/audit.
	AppendChained(ctx context.Context, events []ChainEvent, genesis string, link func(prevHash, ce string) string) (int, error)
	List(ctx context.Context, afterSeq int64, limit int) ([]AuditRecord, error)
	// ListRecent returns the newest rows newest-first: the browsing seam
	// behind `strazactl audit tail`. Chain verification must NOT use it:
	// verify pages List ascending so the hash chain links check in order.
	ListRecent(ctx context.Context, limit int) ([]AuditRecord, error)
	// ListFiltered / ListRecentFiltered are List / ListRecent with an
	// AuditFilter applied in SQL before the limit, so a page is a page of
	// matches and the seq cursor walks matches. The console's audit search
	// uses them, and on this admin surface a scan bounded by LIMIT is an
	// accepted cost.
	ListFiltered(ctx context.Context, f AuditFilter, afterSeq int64, limit int) ([]AuditRecord, error)
	ListRecentFiltered(ctx context.Context, f AuditFilter, limit int) ([]AuditRecord, error)
	// ListSince pages rows written at or after since, ascending by seq: the
	// overview decision window. The caller filters the CE.
	ListSince(ctx context.Context, since time.Time, afterSeq int64, limit int) ([]AuditRecord, error)
	// FirstSeqSince answers the smallest seq written at or after since, 0
	// when there is none, so the decision window's walk starts there.
	FirstSeqSince(ctx context.Context, since time.Time) (int64, error)
	// FileTypes files every record whose ce_type is still NULL under
	// audit.TypeOf of its text, oldest first, one transaction per batch, and
	// answers how many it filed. With no such record it answers 0 without
	// the chain's lock. strazad calls it once at start.
	FileTypes(ctx context.Context) (int, error)
}

// AuditHourlyRepo keeps audit_hourly, the count of the audit trail per hour,
// and the cursor row of the job that counts it. The rows are derived from
// the trail. Every read takes the hours at or after since, and a read with
// an until the hours before it, unless until is zero.
type AuditHourlyRepo interface {
	// Cursor answers the cursor row, with Found false when there is none.
	Cursor(ctx context.Context) (HourlyCursor, error)
	// Position answers the cursor row as Cursor does, with Holds left
	// empty, so a reader that needs no holds does not read them.
	Position(ctx context.Context) (HourlyCursor, error)
	// Start writes the cursor row at seq with empty holds when there is
	// none, and leaves a row that exists as it is.
	Start(ctx context.Context, seq int64) error
	// Apply moves the cursor from from to to with holds and adds deltas to
	// the rows, in one transaction. It answers ErrHourlyCursorMoved, having
	// written nothing, when the cursor row is missing or not at from. It
	// removes NUL bytes from holds. It cleans the kind, app, tool and
	// outcome of every delta first and merges the deltas that then share a
	// key, so one odd name cannot fail every later try. A row keeps the
	// greater LastSeq. A new name of the kinds call, catalog, result and
	// approved, in an hour that holds HourlyNamesPerHour of them, is counted
	// in the kind's ".rest" row of the hour, which has no app and no tool.
	// Such a new name with N below zero goes to that row whatever the hour
	// holds, and with N zero it is dropped. A row of those kinds that ends
	// at zero in an hour the batch touched is deleted. Every call delta also
	// adds to the hour's total row of its outcome, and every catalog delta
	// to the hour's total row "catalog".
	Apply(ctx context.Context, from, to int64, deltas []HourlyDelta, holds string) error
	// Prune deletes the rows of the hours before before and answers how
	// many it deleted.
	Prune(ctx context.Context, before time.Time) (int64, error)
	// Totals answers the rows of kind total, by hour, then outcome.
	Totals(ctx context.Context, since time.Time) ([]HourlyRow, error)
	// Sums answers the sum of N per outcome of one kind.
	Sums(ctx context.Context, kind string, since, until time.Time) (map[string]int64, error)
	// Stopped answers the calls denied or held for approval, per app, tool
	// and outcome, with the greatest LastSeq of the rows of each whose N is
	// above zero, 0 when there is none. A group whose sum is not above zero
	// is left out. Groups come by sum, greatest first, then by app, tool
	// and outcome, at most limit of them.
	Stopped(ctx context.Context, since, until time.Time, limit int) ([]HourlyGroup, error)
	// Approved answers the requests a person approved, per app and tool, in
	// the order and with the bound of Stopped. Requests whose tool is not
	// known are left out.
	Approved(ctx context.Context, since, until time.Time, limit int) ([]HourlyGroup, error)
	// Servers answers per app its calls, its denied calls and its results
	// of outcome error, timeout or tool_error. An app with no calls above
	// zero is left out. Apps come by calls, most first, then by app, at
	// most limit of them.
	Servers(ctx context.Context, since, until time.Time, limit int) ([]HourlyServer, error)
	// NamesCut answers whether a row of a ".rest" kind exists, so a name
	// was counted without its own row.
	NamesCut(ctx context.Context, since, until time.Time) (bool, error)
}

// HourlyDelta is a change to one row of audit_hourly: N, which may be
// negative, is added to the row of Kind, Hour, App, Tool and Outcome, and
// LastSeq is the seq of the newest record counted in it. Hour is the start
// of an hour.
type HourlyDelta struct {
	Kind               string
	Hour               time.Time
	App, Tool, Outcome string
	N, LastSeq         int64
}

// HourlyCursor is the cursor row of the hourly count. Seq is the last
// record counted, and Holds are the approval holds open at it. Found is
// false when there is no row.
type HourlyCursor struct {
	Seq       int64
	Holds     string
	UpdatedAt time.Time
	Found     bool
}

// HourlyRow is one total row of audit_hourly.
type HourlyRow struct {
	Hour    time.Time
	Outcome string
	N       int64
}

// HourlyGroup is the count of one app, tool and outcome over a window, and
// the seq of the newest record counted in it.
type HourlyGroup struct {
	App, Tool, Outcome string
	N, LastSeq         int64
}

// HourlyServer is one app's count over a window: its calls, its denied
// calls and its results that failed.
type HourlyServer struct {
	App                   string
	Calls, Denied, Failed int64
}

// AuditFilter narrows chain reads server-side. Q is a case-insensitive
// substring over the raw CE text (LIKE metacharacters in the needle mean
// themselves); Effect narrows to records whose data.effect equals it
// ("allow"|"deny"), and records carrying no decision effect are excluded
// whenever it is set. The zero value narrows nothing.
type AuditFilter struct {
	Q      string
	Effect string
	// UserID and Username narrow the page to one principal's records: rows
	// whose data.user, data.userId or data.actorId equals UserID, or whose
	// data.user or data.actor equals Username, and those of
	// AuditTargetUserActions whose target is either. Both empty means no
	// filter.
	UserID   string
	Username string
	// Type narrows to the records filed under exactly this type. A record
	// that is not filed yet never matches.
	Type string
	// Types narrows to the records filed under any of these types. A record
	// that is not filed yet never matches. Empty means no filter.
	Types []string
}
