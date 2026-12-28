package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
)

// RemovedSecret is one stored secret a publish deleted with its role or its
// server. App is the name of the server it was for. Role is the name of the
// role a role's secret was for, or that role's id when no role has the id
// any more, and it is empty for a secret of the server itself. Scope is
// app, role or listing. The value is never read.
type RemovedSecret struct{ App, Role, Scope string }

// deleteSecrets deletes the credential rows where answers and answers what
// the delete itself returned: each stored secret, in the order of server,
// role and scope, and the number of people's own connections, which a
// server can have thousands of. A caller deletes them before the roles and
// the server they name, so that both names can still be read.
func (p *publishTx) deleteSecrets(ctx context.Context, where string, args ...any) (gone []RemovedSecret, connections int, err error) {
	rows, err := p.tx.QueryContext(ctx, p.r.s.q(`DELETE FROM credentials WHERE `+where+` RETURNING scope, owner_id,
		(SELECT name FROM apps WHERE apps.id = credentials.app_id),
		(SELECT name FROM roles WHERE roles.id = credentials.owner_id)`), args...)
	if err != nil {
		return nil, 0, p.r.s.mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var scope, owner, app string
		var role sql.NullString
		if err := rows.Scan(&scope, &owner, &app, &role); err != nil {
			return nil, 0, err
		}
		switch {
		case scope == CredScopeUser:
			connections++
		case scope == CredScopeRole && role.Valid:
			gone = append(gone, RemovedSecret{App: app, Role: role.String, Scope: scope})
		case scope == CredScopeRole:
			gone = append(gone, RemovedSecret{App: app, Role: owner, Scope: scope})
		default:
			gone = append(gone, RemovedSecret{App: app, Scope: scope})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, p.r.s.mapErr(err)
	}
	// The statement answers the rows in no set order.
	slices.SortFunc(gone, func(a, b RemovedSecret) int {
		return cmp.Or(cmp.Compare(a.App, b.App), cmp.Compare(a.Role, b.Role), cmp.Compare(a.Scope, b.Scope))
	})
	return gone, connections, nil
}
