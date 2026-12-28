package store

import (
	"context"
	"time"
)

// LeaseRepo hands out named leases, so a background job that must run on
// one replica at a time runs on the replica that holds its lease.
type LeaseRepo interface {
	// Acquire gives the lease name to holder until the time until, and
	// answers whether holder holds it now. It succeeds when nobody holds
	// the lease, when holder already holds it, which renews it, or when the
	// last holder's time is before now. A lease is no fence: a holder that
	// runs past its time may overlap the next one, so the job's deadline
	// must be shorter than the lease.
	Acquire(ctx context.Context, name, holder string, now, until time.Time) (bool, error)
	// Release gives the lease name up when holder holds it, and does
	// nothing otherwise.
	Release(ctx context.Context, name, holder string) error
	// SetWhileHeld writes the setting key while holder is the last one that
	// acquired the lease name and did not release it, and answers whether it
	// wrote. A job that was frozen past its lease so cannot write over what
	// the next holder stored.
	SetWhileHeld(ctx context.Context, name, holder, key, value string) (bool, error)
}

type leaseRepo struct{ s *sqlStore }

// Leases answers the lease repo over the same sqlStore.
func (s *sqlStore) Leases() LeaseRepo { return leaseRepo{s} }

func (r leaseRepo) Acquire(ctx context.Context, name, holder string, now, until time.Time) (bool, error) {
	res, err := r.s.exec(ctx, `INSERT INTO leases (name, holder, until) VALUES ($1, $2, $3)
		ON CONFLICT (name) DO UPDATE SET holder = excluded.holder, until = excluded.until
		WHERE leases.holder = excluded.holder OR leases.holder = '' OR leases.until IS NULL
			OR `+r.s.timeAfter("$4", "leases.until"),
		name, holder, r.s.tArg(until), r.s.tArg(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r leaseRepo) Release(ctx context.Context, name, holder string) error {
	_, err := r.s.exec(ctx, `UPDATE leases SET holder = '', until = NULL WHERE name = $1 AND holder = $2`, name, holder)
	return err
}

func (r leaseRepo) SetWhileHeld(ctx context.Context, name, holder, key, value string) (bool, error) {
	lock := ``
	if r.s.d == dialectPostgres {
		// An Acquire of another replica waits for this statement, so what it
		// reads after it is what this one wrote.
		lock = ` FOR UPDATE`
	}
	res, err := r.s.exec(ctx, `INSERT INTO settings (key, value, updated_at)
		SELECT $1, $2, $3 FROM leases WHERE name = $4 AND holder = $5`+lock+`
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, r.s.tArg(now()), name, holder)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
