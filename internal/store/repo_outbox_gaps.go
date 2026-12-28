package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/strazahq/straza/internal/audit"
)

// OutboxMark is a place in the order (created_at, id) of events_outbox.
type OutboxMark struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

// UnchainedRow is a published audit row of events_outbox whose record is not
// in audit_log. ID is the row's id and not the record's, and Subject is also
// the type of the record.
type UnchainedRow struct {
	ID, Subject string
	CreatedAt   time.Time
}

// UnchainedPage is what one read of UnchainedAfter found. Last is the place
// of the last row it read, missing or not, and the mark it started from when
// it read none. More is true when it ended at its limit of rows or at
// auditPageBytes, or when the rows changed while it read, so that rows may
// follow Last.
type UnchainedPage struct {
	Rows []UnchainedRow
	Last OutboxMark
	More bool
}

// OutboxGapRepo finds the audit records that the event bus confirmed and
// lost before they reached audit_log, and hands them back to the relay. A
// record is compared by its id alone, because the chain keeps a recorded
// prompt without its text. A row whose text has no id cannot be compared
// and counts as chained.
type OutboxGapRepo interface {
	// UnchainedAfter reads the next published audit rows after the mark
	// after and created at or before until, in the order of the mark, and
	// answers those that are not in audit_log. It reads at most limit rows,
	// and none after the one with which their texts reach auditPageBytes.
	UnchainedAfter(ctx context.Context, after OutboxMark, until time.Time, limit int) (UnchainedPage, error)
	// Unchained answers which of the rows ids are published audit rows that
	// are not in audit_log, in no order.
	Unchained(ctx context.Context, ids []string) ([]UnchainedRow, error)
	// MarkUnpublished makes the published ones of the rows ids unpublished,
	// so that the relay sends them again, and answers how many. It leaves
	// attempts, and with it a row that was set aside.
	MarkUnpublished(ctx context.Context, ids []string) (int, error)
	// OldestWaitingAudit answers the created_at of the oldest audit row that
	// a drain still claims, and the zero time when there is none.
	OldestWaitingAudit(ctx context.Context) (time.Time, error)
}

// unchainedRows names created_at in a condition of its own before the one
// with the id, because only a plain range bounds the walk of the index
// (published, created_at).
const unchainedRows = ` FROM events_outbox
	WHERE published = TRUE AND created_at >= $1 AND (created_at > $2 OR id > $3) AND created_at <= $4
		AND subject LIKE 'straza.audit.%'
	ORDER BY created_at, id LIMIT $5`

const (
	unchainedAfterSQL = `SELECT id, subject, ce, created_at` + unchainedRows
	unchainedSizesSQL = `SELECT id, created_at, octet_length(ce)` + unchainedRows
)

// auditPageBytes is how much text UnchainedAfter reads for one page. A row
// holds up to 256 KiB, so a page of 1,000 rows could hold 250 MiB, and SQLite
// has one connection, on which everything else would wait for it. A var so
// tests can shrink it.
var auditPageBytes = 4 << 20

const oldestWaitingAuditSQL = `SELECT created_at FROM events_outbox
	WHERE published = FALSE AND attempts >= 0 AND subject LIKE 'straza.audit.%'
	ORDER BY created_at LIMIT 1`

// appendedNearSQL walks audit_log in the order in which it was written, so
// the ids of a busy minute lie on a few pages that follow each other. The
// index on ce_id has each of them on a page of its own, because ids are
// random, and once that index is larger than the memory of the database each
// lookup is a read from the disk.
const appendedNearSQL = `SELECT ce_id FROM audit_log WHERE created_at >= $1 AND created_at <= $2 ORDER BY created_at, seq LIMIT $3`

// chainLag is how long after its row a record is normally in audit_log at
// the latest: the relay publishes once a second, and the chain consumer
// waits up to two seconds for a batch to fill.
const chainLag = 5 * time.Second

// auditWindowIDs is the most ids that appendedNear reads for one batch, so
// a burst in audit_log costs a batch no more than about the time of its own
// lookups. It holds chainLag at 3,800 records a second. A var so tests can
// shrink it.
var auditWindowIDs = 20_000

// keyedRow is a row of events_outbox with the key of its record in audit_log.
type keyedRow struct {
	UnchainedRow
	key string
}

func (r outboxRepo) UnchainedAfter(ctx context.Context, after OutboxMark, until time.Time, limit int) (UnchainedPage, error) {
	at, to := r.s.tArg(after.At), r.s.tArg(until)
	n, sized, more, err := r.pageRows(ctx, limit, at, at, after.ID, to, limit)
	if err != nil {
		return UnchainedPage{}, err
	}
	rows, last, err := r.readKeys(ctx, unchainedAfterSQL, at, at, after.ID, to, n)
	if err != nil {
		return UnchainedPage{}, err
	}
	// A row that was published between the two reads takes the place of the
	// last one that was sized, which this page then did not read.
	page := UnchainedPage{Last: after, More: more || last.ID != sized.ID || !last.At.Equal(sized.At)}
	if !last.At.IsZero() { // zero when it read no row
		page.Last = last
	}
	chained, err := r.appendedNear(ctx, rows)
	if err != nil {
		return UnchainedPage{}, err
	}
	page.Rows, err = r.missing(ctx, rows, chained)
	return page, err
}

func (r outboxRepo) Unchained(ctx context.Context, ids []string) ([]UnchainedRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var b binder
	rows, _, err := r.readKeys(ctx, `SELECT id, subject, ce, created_at FROM events_outbox
		WHERE id IN `+in(&b, ids)+` AND published = TRUE AND subject LIKE 'straza.audit.%'`, b.args...)
	if err != nil {
		return nil, err
	}
	return r.missing(ctx, rows, nil)
}

// pageRows answers how many of the next rows, at most limit, make a page of
// auditPageBytes, the place of the last of them, and whether rows may follow
// it. It reads the sizes first, which costs neither database the texts,
// because Postgres sends every row that a query asked for, also to a reader
// that stops early.
func (r outboxRepo) pageRows(ctx context.Context, limit int, args ...any) (n int, last OutboxMark, more bool, err error) {
	rows, err := r.s.query(ctx, unchainedSizesSQL, args...)
	if err != nil {
		return 0, last, false, err
	}
	defer func() { _ = rows.Close() }()
	for read := 0; rows.Next(); {
		if read >= auditPageBytes {
			return n, last, true, nil
		}
		var size int
		var at scanTime
		if err := rows.Scan(&last.ID, &at, &size); err != nil {
			return 0, last, false, err
		}
		last.At = at.t
		read += size
		n++
	}
	return n, last, n == limit, rows.Err()
}

// readKeys runs query, which answers id, subject, ce and created_at of rows
// of events_outbox. It answers the rows whose text has an id, and the place
// of the last row it read. It holds the text of one row at a time and keeps
// only the key.
func (r outboxRepo) readKeys(ctx context.Context, query string, args ...any) (keyed []keyedRow, last OutboxMark, err error) {
	rows, err := r.s.query(ctx, query, args...)
	if err != nil {
		return nil, last, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row keyedRow
		var ce string
		var at scanTime
		if err := rows.Scan(&row.ID, &row.Subject, &ce, &at); err != nil {
			return nil, last, err
		}
		row.CreatedAt = at.t
		last = OutboxMark{At: row.CreatedAt, ID: row.ID}
		if id := audit.IDOf([]byte(ce)); id != "" {
			row.key = ceIDKey(id)
			keyed = append(keyed, row)
		}
	}
	return keyed, last, rows.Err()
}

// appendedNear answers which keys of rows, a batch in the order of
// created_at, it finds among the records appended from the time of the first
// row to chainLag after the last. A key it does not answer says nothing: the
// chain may have been behind, the window may hold more than auditWindowIDs,
// and the two times may come from replicas whose clocks differ. The caller
// looks such a key up by itself, so each of these costs time and none of
// them makes a record missing.
func (r outboxRepo) appendedNear(ctx context.Context, rows []keyedRow) (map[string]bool, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	wanted, found := make(map[string]bool, len(rows)), make(map[string]bool, len(rows))
	for _, row := range rows {
		wanted[row.key] = true
	}
	from, to := rows[0].CreatedAt, rows[len(rows)-1].CreatedAt.Add(chainLag)
	ids, err := r.s.query(ctx, appendedNearSQL, r.s.sinceArg(from), r.s.tArg(to), auditWindowIDs)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ids.Close() }()
	for ids.Next() {
		var key string
		if err := ids.Scan(&key); err != nil {
			return nil, err
		}
		if wanted[key] {
			found[key] = true
		}
	}
	return found, ids.Err()
}

// missing answers the rows whose key is not in chained and not in audit_log.
func (r outboxRepo) missing(ctx context.Context, rows []keyedRow, chained map[string]bool) ([]UnchainedRow, error) {
	var left []keyedRow
	var ids []ChainEvent
	for _, row := range rows {
		if !chained[row.key] {
			// A key is its own key, so the lookup may key it again.
			left, ids = append(left, row), append(ids, ChainEvent{CEID: row.key})
		}
	}
	known, err := existingCEIDs(ctx, r.s.db, r.s, ids)
	if err != nil {
		return nil, err
	}
	var out []UnchainedRow
	for _, row := range left {
		if !known[row.key] {
			out = append(out, row.UnchainedRow)
		}
	}
	return out, nil
}

func (r outboxRepo) MarkUnpublished(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var b binder
	res, err := r.s.exec(ctx, `UPDATE events_outbox SET published = FALSE WHERE id IN `+in(&b, ids)+` AND published = TRUE`, b.args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (r outboxRepo) OldestWaitingAudit(ctx context.Context) (time.Time, error) {
	var at scanTime
	err := r.s.queryRow(ctx, oldestWaitingAuditSQL).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return at.t, err
}
