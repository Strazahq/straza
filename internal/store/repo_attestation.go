package store

import "context"

type attestationRepo struct{ s *sqlStore }

const attestationCols = "id, artifact, harness, platform, hash, note, created_at"

func scanAttestationHash(row scanner) (AttestationHash, error) {
	var h AttestationHash
	var ca scanTime
	if err := row.Scan(&h.ID, &h.Artifact, &h.Harness, &h.Platform, &h.Hash, &h.Note, &ca); err != nil {
		return AttestationHash{}, scanErr(err)
	}
	h.CreatedAt = ca.t
	return h, nil
}

func (r attestationRepo) Create(ctx context.Context, h AttestationHash) (AttestationHash, error) {
	h.ID = newID()
	h.CreatedAt = now()
	// Every start registers the same hashes again. A plain insert would make
	// Postgres log each duplicate as an ERROR line, so the row is skipped and
	// the count of written rows tells the conflict.
	res, err := r.s.exec(ctx, `INSERT INTO attestation_hashes (id, artifact, harness, platform, hash, note, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (artifact, harness, platform, hash) DO NOTHING`,
		h.ID, h.Artifact, h.Harness, h.Platform, h.Hash, h.Note, r.s.tArg(h.CreatedAt))
	if err != nil {
		return AttestationHash{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return AttestationHash{}, err
	}
	if n == 0 {
		return AttestationHash{}, ErrConflict
	}
	return h, nil
}

func (r attestationRepo) List(ctx context.Context) ([]AttestationHash, error) {
	rows, err := r.s.query(ctx,
		`SELECT `+attestationCols+` FROM attestation_hashes ORDER BY artifact, created_at`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AttestationHash
	for rows.Next() {
		h, err := scanAttestationHash(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (r attestationRepo) Delete(ctx context.Context, id string) error {
	return mustAffect(r.s.exec(ctx, `DELETE FROM attestation_hashes WHERE id = $1`, id))
}
