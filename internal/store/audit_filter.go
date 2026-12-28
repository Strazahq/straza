package store

import (
	"cmp"
	"strings"
)

// AuditTargetUserActions are the actions of the straza.audit.admin records
// that name their user as data.target alone, a lock and an unlock by id and a
// bulk end of sessions as the caller spelled it. The target of any other
// record is no person.
var AuditTargetUserActions = []string{"user.lock", "user.unlock", "sessions.bulk-revoke"}

// targetSQL renders the term of filterSQL that finds the records of
// AuditTargetUserActions whose target is the person of f, by id or by
// username. A half of the pair that f leaves empty takes the other, because
// a bulk end of listed sessions carries an empty target.
func targetSQL(f AuditFilter, field func(path string) string, ph func(v any) string) string {
	return field("data,action") + ` IN ('` + strings.Join(AuditTargetUserActions, `', '`) + `')` +
		` AND ` + field("data,target") + ` IN (` + ph(cmp.Or(f.UserID, f.Username)) + `, ` + ph(cmp.Or(f.Username, f.UserID)) + `)`
}
