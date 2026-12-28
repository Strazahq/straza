package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type approverRepo struct{ s *sqlStore }

// --- devices ---

const approverDeviceCols = "id, user_id, name, platform, key_alg, public_key, " +
	"key_security_level, attestation_kind, attestation_blob, created_at, last_seen_at, token_id, " +
	"app_version, app_build, prev_token_id, state"

func scanApproverDevice(row scanner) (ApproverDevice, error) {
	var d ApproverDevice
	var ca scanTime
	var ls scanTimePtr
	if err := row.Scan(&d.ID, &d.UserID, &d.Name, &d.Platform, &d.KeyAlg, &d.PublicKey,
		&d.KeySecurityLevel, &d.AttestationKind, &d.AttestationBlob, &ca, &ls, &d.TokenID,
		&d.AppVersion, &d.AppBuild, &d.PrevTokenID, &d.State); err != nil {
		return ApproverDevice{}, scanErr(err)
	}
	d.CreatedAt, d.LastSeenAt = ca.t, ls.t
	return d, nil
}

func (r approverRepo) InsertDevice(ctx context.Context, d ApproverDevice, events ...OutboxEvent) (ApproverDevice, error) {
	if d.ID == "" {
		d.ID = "apd_" + newID()
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now()
	}
	if d.AttestationKind == "" {
		d.AttestationKind = "none"
	}
	if d.State == "" {
		d.State = ApproverAllowed
	}
	_, err := r.s.changeRow(ctx, events, `INSERT INTO approver_devices
		(id, user_id, name, platform, key_alg, public_key, key_security_level,
		 attestation_kind, attestation_blob, created_at, last_seen_at, app_version, app_build, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		d.ID, d.UserID, d.Name, d.Platform, d.KeyAlg, d.PublicKey, d.KeySecurityLevel,
		d.AttestationKind, d.AttestationBlob, r.s.tArg(d.CreatedAt), r.s.tArgPtr(d.LastSeenAt),
		d.AppVersion, d.AppBuild, d.State)
	if err != nil {
		return ApproverDevice{}, err
	}
	return d, nil
}

func (r approverRepo) GetDevice(ctx context.Context, id string) (ApproverDevice, error) {
	return scanApproverDevice(r.s.queryRow(ctx,
		`SELECT `+approverDeviceCols+` FROM approver_devices WHERE id = $1`, id))
}

// ListDevices returns enrolled devices (optionally one user's) in enrolment
// order, each with its push-registration count. The count rides a scalar
// subquery rather than a JOIN + GROUP BY so the same SQL is unambiguous on
// both dialects; the table is phone-sized. Admin/control-plane surface only,
// never a request path.
func (r approverRepo) ListDevices(ctx context.Context, userID string) ([]ApproverDeviceInfo, error) {
	query := `SELECT ` + approverDeviceCols + `,
		(SELECT COUNT(*) FROM approver_push p WHERE p.device_id = approver_devices.id)
		FROM approver_devices`
	var args []any
	if userID != "" {
		query += ` WHERE user_id = $1`
		args = append(args, userID)
	}
	query += ` ORDER BY created_at`
	rows, err := r.s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ApproverDeviceInfo
	for rows.Next() {
		var info ApproverDeviceInfo
		var ca scanTime
		var ls scanTimePtr
		if err := rows.Scan(&info.ID, &info.UserID, &info.Name, &info.Platform, &info.KeyAlg,
			&info.PublicKey, &info.KeySecurityLevel, &info.AttestationKind, &info.AttestationBlob,
			&ca, &ls, &info.TokenID, &info.AppVersion, &info.AppBuild, &info.PrevTokenID, &info.State, &info.PushRoutes); err != nil {
			return nil, scanErr(err)
		}
		info.CreatedAt, info.LastSeenAt = ca.t, ls.t
		out = append(out, info)
	}
	return out, rows.Err()
}

func (r approverRepo) DeleteDevice(ctx context.Context, id string, events ...OutboxEvent) error {
	gone, err := r.s.changeRow(ctx, events, `DELETE FROM approver_devices WHERE id = $1`, id)
	if err == nil && !gone {
		return ErrNotFound
	}
	return err
}

func (r approverRepo) TouchDevice(ctx context.Context, id string, at time.Time) error {
	_, err := r.s.exec(ctx, `UPDATE approver_devices SET last_seen_at = $1 WHERE id = $2`,
		r.s.tArg(at), id)
	return err
}

func (r approverRepo) SetDeviceTokenID(ctx context.Context, id, tokenID, heldID string) error {
	if heldID == "" {
		return mustAffect(r.s.exec(ctx, `UPDATE approver_devices SET token_id = $1,
			prev_token_id = CASE WHEN prev_token_id = '' THEN token_id ELSE prev_token_id END
			WHERE id = $2`, tokenID, id))
	}
	// The guard is part of the write, so of two records held by one token
	// that cross, the one that runs second finds the first and records
	// nothing.
	err := mustAffect(r.s.exec(ctx, `UPDATE approver_devices SET token_id = $1, prev_token_id = $2
		WHERE id = $3 AND token_id IN ('', $4)`, tokenID, heldID, id, heldID))
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	// No row matched. The read only tells a gone device from the guard.
	var one int
	if err := r.s.queryRow(ctx, `SELECT 1 FROM approver_devices WHERE id = $1`, id).Scan(&one); err != nil {
		return scanErr(err)
	}
	return ErrTokenNotCurrent
}

func (r approverRepo) ClearDevicePrevToken(ctx context.Context, id, tokenID string) error {
	_, err := r.s.exec(ctx, `UPDATE approver_devices SET prev_token_id = ''
		WHERE id = $1 AND token_id = $2 AND prev_token_id <> ''`, id, tokenID)
	return err
}

func (r approverRepo) SetDeviceApp(ctx context.Context, id string, from int, version string, build int, events ...OutboxEvent) (bool, error) {
	return r.s.changeRow(ctx, events, `UPDATE approver_devices SET app_version = $1, app_build = $2
		WHERE id = $3 AND app_build = $4`, version, build, id, from)
}

func (r approverRepo) SetDeviceState(ctx context.Context, id, from, to string, events ...OutboxEvent) (bool, error) {
	return r.s.changeRow(ctx, events, `UPDATE approver_devices SET state = $1 WHERE id = $2 AND state = $3`, to, id, from)
}

// changeRow runs query, the insert, a guarded update or the delete of one
// row, and writes events in the same transaction when it changed the row. So
// a change stands with its records or not at all, and of two changes that
// cross only the one that changed the row writes any. The bool reports the
// change.
func (s *sqlStore) changeRow(ctx context.Context, events []OutboxEvent, query string, args ...any) (bool, error) {
	bounded := make([]OutboxEvent, len(events))
	for i, e := range events {
		e.CE = boundRecord(e.CE)
		bounded[i] = e
	}
	changed := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.q(query), args...)
		if err != nil {
			return s.mapErr(err)
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return err
		}
		changed = true
		for _, e := range bounded {
			if err := s.insertOutboxTx(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	return changed && err == nil, err
}

func (r approverRepo) ListWaitingDevices(ctx context.Context, userID string) ([]ApproverDevice, error) {
	return r.devices(ctx, `SELECT `+approverDeviceCols+` FROM approver_devices
		WHERE user_id = $1 AND state IN ('pending', 'ended') ORDER BY created_at DESC, id DESC`, userID)
}

func (r approverRepo) DeleteWaitingBefore(ctx context.Context, cutoff time.Time, record func(ApproverDevice) ([]OutboxEvent, error)) ([]ApproverDevice, error) {
	waiting, err := r.devices(ctx, `SELECT `+approverDeviceCols+` FROM approver_devices
		WHERE state IN ('pending', 'ended') AND created_at < $1 ORDER BY created_at, id`, r.s.tArg(cutoff))
	if err != nil {
		return nil, err
	}
	return r.deleteWaiting(ctx, waiting, record)
}

func (r approverRepo) DeleteWaitingOf(ctx context.Context, userID string, record func(ApproverDevice) ([]OutboxEvent, error)) ([]ApproverDevice, error) {
	waiting, err := r.ListWaitingDevices(ctx, userID)
	if err != nil {
		return nil, err
	}
	return r.deleteWaiting(ctx, waiting, record)
}

// deleteWaiting deletes each row of waiting with its events in a
// transaction of its own, so one row that fails holds no other back. record
// runs before the transaction opens, so it may read the store. The state is
// part of the delete, so a device that an answer moved since the read stays,
// and its events, which describe the state that was read, are not written.
func (r approverRepo) deleteWaiting(ctx context.Context, waiting []ApproverDevice, record func(ApproverDevice) ([]OutboxEvent, error)) ([]ApproverDevice, error) {
	var gone []ApproverDevice
	var failed []error
	for _, d := range waiting {
		events, err := record(d)
		won := false
		if err == nil {
			won, err = r.s.changeRow(ctx, events, `DELETE FROM approver_devices WHERE id = $1 AND state = $2`, d.ID, d.State)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("delete the approver device %s: %w", d.ID, err))
		}
		if won {
			gone = append(gone, d)
		}
	}
	return gone, errors.Join(failed...)
}

// devices reads the device rows that query answers.
func (r approverRepo) devices(ctx context.Context, query string, args ...any) ([]ApproverDevice, error) {
	rows, err := r.s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ApproverDevice
	for rows.Next() {
		d, err := scanApproverDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- enroll tokens ---

func (r approverRepo) InsertEnrollToken(ctx context.Context, t ApproverEnrollToken) (ApproverEnrollToken, error) {
	if t.ID == "" {
		t.ID = newID()
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now()
	}
	_, err := r.s.exec(ctx, `INSERT INTO approver_enroll_tokens
		(id, token_hash, user_id, channel, created_at, expires_at, used_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		t.ID, t.TokenHash, t.UserID, t.Channel, r.s.tArg(t.CreatedAt), r.s.tArg(t.ExpiresAt), r.s.tArgPtr(t.UsedAt))
	if err != nil {
		return ApproverEnrollToken{}, err
	}
	return t, nil
}

// ConsumeEnrollToken flips one unused, unexpired row to used and returns it.
// The guarded UPDATE is the one-time gate: only the caller whose UPDATE affects
// a row may enroll. When it affects none, a read of used_at tells a used token,
// ErrEnrollTokenUsed, from an unknown or expired unused one, ErrNotFound. The
// read only names the error and enrolls nothing. Two statements (write then
// read) are fine on the control plane.
func (r approverRepo) ConsumeEnrollToken(ctx context.Context, tokenHash string, at time.Time) (ApproverEnrollToken, error) {
	res, err := r.s.exec(ctx, `UPDATE approver_enroll_tokens SET used_at = $1
		WHERE token_hash = $2 AND used_at IS NULL AND expires_at > $3`,
		r.s.tArg(at), tokenHash, r.s.tArg(at))
	if err != nil {
		return ApproverEnrollToken{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		var used scanTimePtr
		if err := r.s.queryRow(ctx, `SELECT used_at FROM approver_enroll_tokens WHERE token_hash = $1`,
			tokenHash).Scan(&used); err != nil {
			return ApproverEnrollToken{}, scanErr(err)
		}
		if used.t != nil {
			return ApproverEnrollToken{}, ErrEnrollTokenUsed
		}
		return ApproverEnrollToken{}, ErrNotFound
	}
	return r.GetEnrollToken(ctx, tokenHash)
}

func (r approverRepo) GetEnrollToken(ctx context.Context, tokenHash string) (ApproverEnrollToken, error) {
	var t ApproverEnrollToken
	var ca, ea scanTime
	var ua scanTimePtr
	if err := r.s.queryRow(ctx,
		`SELECT id, token_hash, user_id, channel, created_at, expires_at, used_at
		 FROM approver_enroll_tokens WHERE token_hash = $1`, tokenHash).
		Scan(&t.ID, &t.TokenHash, &t.UserID, &t.Channel, &ca, &ea, &ua); err != nil {
		return ApproverEnrollToken{}, scanErr(err)
	}
	t.CreatedAt, t.ExpiresAt, t.UsedAt = ca.t, ea.t, ua.t
	return t, nil
}

func (r approverRepo) PurgeEnrollTokensBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := r.s.exec(ctx, `DELETE FROM approver_enroll_tokens WHERE expires_at < $1`, r.s.tArg(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- challenges ---

func (r approverRepo) InsertChallenge(ctx context.Context, c ApproverChallenge) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now()
	}
	_, err := r.s.exec(ctx, `INSERT INTO approver_challenges
		(challenge, device_id, approval_id, created_at, expires_at, used_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		c.Challenge, c.DeviceID, c.ApprovalID, r.s.tArg(c.CreatedAt), r.s.tArg(c.ExpiresAt), r.s.tArgPtr(c.UsedAt))
	return err
}

// ConsumeChallenge is the single-use freshness gate: the guarded UPDATE claims
// exactly one unused, unexpired row bound to (device, approval). A replay or a
// stale nonce affects zero rows → won=false.
func (r approverRepo) ConsumeChallenge(ctx context.Context, challenge, deviceID, approvalID string, at time.Time) (bool, error) {
	res, err := r.s.exec(ctx, `UPDATE approver_challenges SET used_at = $1
		WHERE challenge = $2 AND device_id = $3 AND approval_id = $4
		  AND used_at IS NULL AND expires_at > $5`,
		r.s.tArg(at), challenge, deviceID, approvalID, r.s.tArg(at))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (r approverRepo) PurgeChallengesBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := r.s.exec(ctx, `DELETE FROM approver_challenges WHERE expires_at < $1`, r.s.tArg(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- push ---

// UpsertPush inserts a registration; a dedupe-triple collision REFRESHES the
// row's registered_at instead of erroring. The refresh is load-bearing, not
// bookkeeping: the app re-PUTs on every launch and token rotation, so the
// timestamp means "the app last confirmed this token", and DeletePushBefore
// compares it against upstream invalidation horizons (the APNs 410 race).
func (r approverRepo) UpsertPush(ctx context.Context, p ApproverPush) error {
	if p.ID == "" {
		p.ID = newID()
	}
	if p.RegisteredAt.IsZero() {
		p.RegisteredAt = now()
	}
	_, err := r.s.exec(ctx, upsertPushSQL,
		p.ID, p.DeviceID, p.Kind, p.TokenOrEndpoint, r.s.tArg(p.RegisteredAt))
	return err
}

const upsertPushSQL = `INSERT INTO approver_push
		(id, device_id, kind, token_or_endpoint, created_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (device_id, kind, token_or_endpoint)
		DO UPDATE SET created_at = excluded.created_at`

// ReplacePush deletes the device's other rows of p.Kind and upserts p, in one
// transaction, so a failure leaves the old row and never zero rows. It takes
// no row lock: two registrations that race can leave two rows, as
// UpsertPush can, and the device's next registration removes the extra
// one. It returns how many rows it deleted.
func (r approverRepo) ReplacePush(ctx context.Context, p ApproverPush) (int64, error) {
	if p.ID == "" {
		p.ID = newID()
	}
	if p.RegisteredAt.IsZero() {
		p.RegisteredAt = now()
	}
	var removed int64
	err := r.s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, r.s.q(`DELETE FROM approver_push
			WHERE device_id = $1 AND kind = $2 AND token_or_endpoint <> $3`),
			p.DeviceID, p.Kind, p.TokenOrEndpoint)
		if err != nil {
			return r.s.mapErr(err)
		}
		if removed, err = res.RowsAffected(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, r.s.q(upsertPushSQL),
			p.ID, p.DeviceID, p.Kind, p.TokenOrEndpoint, r.s.tArg(p.RegisteredAt))
		return r.s.mapErr(err)
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// DeletePushBefore deletes ONE registration iff its registered_at is not newer
// than notAfter: the guarded prune for upstream invalidations that carry a
// timestamp horizon (APNs 410 Unregistered, and the send-attempt start for
// reasons without one). A device that re-confirmed the registration after the
// horizon survives; an unconditional prune would silently un-ring a
// re-registered phone forever. The bool reports whether a row was actually
// deleted, so the caller's log tells prune from guard-skip honestly.
func (r approverRepo) DeletePushBefore(ctx context.Context, deviceID, kind, tokenOrEndpoint string, notAfter time.Time) (bool, error) {
	res, err := r.s.exec(ctx, `DELETE FROM approver_push
		WHERE device_id = $1 AND kind = $2 AND token_or_endpoint = $3 AND created_at <= $4`,
		deviceID, kind, tokenOrEndpoint, r.s.tArg(notAfter))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r approverRepo) DeletePush(ctx context.Context, deviceID, kind, tokenOrEndpoint string) error {
	_, err := r.s.exec(ctx, `DELETE FROM approver_push
		WHERE device_id = $1 AND kind = $2 AND token_or_endpoint = $3`,
		deviceID, kind, tokenOrEndpoint)
	return err
}

// ListPushTargets joins every push registration to its owning user via the
// device row. The join is inner, so a registration whose device was revoked
// (row deleted) is silently excluded; the routing side never delivers to it.
// A device that waits to be allowed or stopped waiting is left out too.
func (r approverRepo) ListPushTargets(ctx context.Context) ([]ApproverPushTarget, error) {
	rows, err := r.s.query(ctx, `SELECT p.id, p.device_id, p.kind, p.token_or_endpoint, p.created_at, d.user_id
		FROM approver_push p JOIN approver_devices d ON d.id = p.device_id
		WHERE d.state = 'allowed'
		ORDER BY p.created_at`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ApproverPushTarget
	for rows.Next() {
		var t ApproverPushTarget
		var ca scanTime
		if err := rows.Scan(&t.ID, &t.DeviceID, &t.Kind, &t.TokenOrEndpoint, &ca, &t.UserID); err != nil {
			return nil, scanErr(err)
		}
		t.RegisteredAt = ca.t
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountDevices reports the number of enrolled approver devices that may
// approve.
func (r approverRepo) CountDevices(ctx context.Context) (int, error) {
	var n int
	if err := r.s.queryRow(ctx, `SELECT COUNT(*) FROM approver_devices WHERE state = 'allowed'`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}
