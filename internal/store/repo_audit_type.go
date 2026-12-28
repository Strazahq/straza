package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/audit"
)

// auditFileBatch is how many records one transaction of FileTypes files.
const auditFileBatch = 1000

// auditAppendFile is how many unfiled records one AppendChained files
// before its own insert.
const auditAppendFile = 500

// auditUnfiledSQL reads the oldest records that are not filed yet. Every row
// it answers holds a NULL ce_type, so ordering by ce_type first is seq order,
// and it lets the planner read idx_audit_type_seq. Ordering by seq alone
// lets Postgres walk the primary key and test each record, which once all
// are filed is every record in the table, on every chain append.
const auditUnfiledSQL = `SELECT seq, ce FROM audit_log WHERE ce_type IS NULL ORDER BY ce_type, seq LIMIT $1`

// auditFirstSeqSQL answers the smallest seq written at or after $1. It takes
// the MIN of seq + 0, not of seq. For MIN(seq) Postgres may walk the primary
// key from the oldest record and test each created_at, a plan it costs as
// cheap because it takes the window's records to be spread through the
// table, when they are the newest. The expression has no index, so the
// planner reads the window from idx_audit_created_seq instead.
const auditFirstSeqSQL = `SELECT COALESCE(MIN(seq + 0), 0) FROM audit_log WHERE created_at >= $1`

func (r auditRepo) FirstSeqSince(ctx context.Context, since time.Time) (int64, error) {
	var seq int64
	if err := r.s.queryRow(ctx, auditFirstSeqSQL, r.s.sinceArg(since)).Scan(&seq); err != nil {
		return 0, r.s.mapErr(err)
	}
	return seq, nil
}

func (r auditRepo) FileTypes(ctx context.Context) (int, error) {
	// A start takes the chain's lock only when there is a record to file. It
	// would wait for whoever holds the lock before it listens, and that can
	// be the session of a pod whose node died.
	var seq int64
	var ce string
	err := r.s.queryRow(ctx, auditUnfiledSQL, 1).Scan(&seq, &ce)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, r.s.mapErr(err)
	}
	total := 0
	for {
		n := 0
		err := r.s.tx(ctx, func(tx *sql.Tx) error {
			// The chain's lock keeps this batch and another pod's append,
			// which files the same records, from locking rows in turn.
			if err := r.s.lockChain(ctx, tx); err != nil {
				return err
			}
			var err error
			n, err = fileUnfiled(ctx, tx, r.s, auditFileBatch)
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < auditFileBatch {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// fileUnfiled files up to limit of the oldest unfiled records inside tx
// under audit.TypeOf of their text, one UPDATE per type, and answers how
// many it filed. It reads them all before it writes, because sqlite runs
// the transaction on its one connection.
func fileUnfiled(ctx context.Context, tx *sql.Tx, s *sqlStore, limit int) (int, error) {
	rows, err := tx.QueryContext(ctx, s.q(auditUnfiledSQL), limit)
	if err != nil {
		return 0, s.mapErr(err)
	}
	seqs := map[string][]any{}
	var types []string
	n := 0
	for rows.Next() {
		var seq int64
		var ce string
		if err := rows.Scan(&seq, &ce); err != nil {
			_ = rows.Close()
			return 0, err
		}
		t := audit.TypeOf(ce)
		if _, ok := seqs[t]; !ok {
			types = append(types, t)
		}
		seqs[t] = append(seqs[t], seq)
		n++
	}
	err = rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	for _, t := range types {
		ph := make([]string, len(seqs[t]))
		for i := range ph {
			ph[i] = "$" + strconv.Itoa(i+2)
		}
		if _, err := tx.ExecContext(ctx, s.q(`UPDATE audit_log SET ce_type = $1 WHERE seq IN (`+strings.Join(ph, ", ")+`)`),
			append([]any{t}, seqs[t]...)...); err != nil {
			return 0, s.mapErr(err)
		}
	}
	return n, nil
}

// lockChain takes the chain's advisory lock inside tx on Postgres through
// lockTx, so the appends and the filing of every pod run one at a time.
// sqlite's single connection serializes them already.
func (s *sqlStore) lockChain(ctx context.Context, tx *sql.Tx) error {
	return s.lockTx(ctx, tx, auditChainLockKey)
}
