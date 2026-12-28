package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/strazahq/straza/internal/audit"
	"github.com/strazahq/straza/internal/store"
)

// recordTypes are the record types this server writes into the audit chain.
var recordTypes = []string{
	"straza.audit.tool", "straza.audit.mcp", "straza.audit.authn", "straza.audit.admin", "straza.audit.approval",
	"straza.audit.identity", "straza.audit.prompt", "straza.audit.reply", "straza.audit.sentinel",
}

// storeType answers the audit list's type parameter v as the store's filter
// on type, which the store applies before the limit. v is the exact type
// when it is one of recordTypes. Any other v is a prefix: no type filter when
// it starts every record type, types are the record types it starts when it
// starts some, and none is true when it starts no record type, so no record
// can match. Only names from recordTypes reach the store.
func storeType(v string) (exact string, types []string, none bool) {
	if slices.Contains(recordTypes, v) {
		return v, nil, false
	}
	for _, t := range recordTypes {
		if strings.HasPrefix(t, v) {
			types = append(types, t)
		}
	}
	switch len(types) {
	case 0:
		return "", nil, true
	case len(recordTypes):
		return "", nil, false
	}
	return "", types, false
}

// retypedMsg answers the failure sentence of a record filed under a type
// other than ceType, the type its text says, and "" when the two agree or
// the record is not filed yet. Both inserts and the filing store the type
// of the text, so only a write from outside Straza makes them differ.
func retypedMsg(rec store.AuditRecord, ceType string) string {
	if rec.CEType == nil || *rec.CEType == ceType {
		return ""
	}
	return fmt.Sprintf("Audit record %d is filed under the type %q, but its text says %q. "+
		"Something outside Straza changed the audit_log table. Set ce_type of that record to NULL, "+
		"and Straza files it again with the next record it writes. Then run strazactl audit verify to check the chain.",
		rec.Seq, *rec.CEType, ceType)
}

// filingNoticeAfter is how long a filing runs before the log says what
// strazad is waiting for.
const filingNoticeAfter = 5 * time.Second

// fileAuditTypes files the audit records that have no type yet, those
// written before migration 51 or by an older pod, before the server takes
// requests, and logs how many when there were any. A failure stops the
// start, because typed reads would leave those records out.
func (a *App) fileAuditTypes(ctx context.Context) error {
	return a.fileAuditTypesNoticing(ctx, filingNoticeAfter)
}

// fileAuditTypesNoticing is fileAuditTypes with the wait before its notice,
// which a long filing logs once so the silent minutes of a start have a
// reason in the log: many records to file, as after an upgrade, or a wait
// for another process that holds the chain's lock.
func (a *App) fileAuditTypesNoticing(ctx context.Context, noticeAfter time.Duration) error {
	notice := time.AfterFunc(noticeAfter, func() {
		a.log.Info("Filing the existing audit records under their type, or waiting for another strazad process that is writing the audit trail. strazad listens when this is done.")
	})
	defer notice.Stop()
	start := time.Now()
	n, err := a.store.Audit().FileTypes(ctx)
	if err != nil && ctx.Err() != nil {
		return errors.New("filing the audit records under their type ended because strazad was stopped, so it did not start. " +
			"The next start files the records that are left")
	}
	if err != nil {
		return fmt.Errorf("filing the audit records under their type failed: %w, so strazad did not start. "+
			"Check that its database is reachable and that its user may update the audit_log table, then start strazad again", err)
	}
	if n > 0 {
		took := time.Since(start)
		a.log.Info(fmt.Sprintf("Filed %d audit records under their type in %s.", n, took.Round(time.Millisecond)),
			"count", n, "duration", took)
	}
	return nil
}

// auditListRow is the /v1/admin/audit response item: the chain-record
// envelope plus read-time name enrichments. decidedByUsername resolves an
// approval CE's data.decidedBy (a user ID) so the console ledger can say
// "approved by alice". about resolves an admin record's data.user, the user
// the change was about, when it is not the row's Who. Enrichment lives on
// the envelope, never in the CE: the chain hash covers CE bytes (verified by
// TestAuditListResolvesDecidedBy).
type auditListRow struct {
	audit.Record
	DecidedByUsername string `json:"decidedByUsername,omitempty"`
	About             string `json:"about,omitempty"`
	// At is when the tool call was made, for the calls of a conversation.
	At time.Time `json:"at,omitzero"`
}
