package store

import (
	"context"
	"strconv"
	"strings"
)

// SessionStarters reads the devices and the settings of a page's users in
// one query, so a list never asks per row. The device conditions are the
// ones a check-in holds a device to: a device without a key and one that
// strazactl enrolled open no session, and a revoked one has no row.
func (r userRepo) SessionStarters(ctx context.Context, ids []string, keyPrefix string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, 1+2*len(ids))
	args = append(args, DeviceClientHuman)
	list := func(prefix string) string {
		ph := make([]string, len(ids))
		for i, id := range ids {
			args = append(args, prefix+id)
			ph[i] = "$" + strconv.Itoa(len(args))
		}
		return strings.Join(ph, ", ")
	}
	devices := list("")
	keys := list(keyPrefix)
	rows, err := r.s.query(ctx, `SELECT user_id FROM devices
		WHERE status = 'active' AND key_thumbprint <> '' AND client_kind <> $1 AND user_id IN (`+devices+`)
		UNION SELECT key FROM settings WHERE key IN (`+keys+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(id, keyPrefix)] = true
	}
	return out, rows.Err()
}
