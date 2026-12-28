package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/store"
)

// lockText is accessText for a call whose approver can decide it no longer.
const lockText = "Straza: your access changed during the upload (the person who approved the call may not decide it any more), so files did not get the whole request. Tell the user."

// staticTail gives the server files of a rig one shared secret.
const staticTail = "  credential:\n    kind: static\n    inject: {as: header, name: Authorization, template: \"Bearer {{secret}}\"}\n"

// uploadChange is something that changes while the last file of an upload is
// on its way.
type uploadChange struct {
	name string
	// pool is who the rule of a call with an approval asks.
	pool   string
	change func(t *testing.T, r *fileRig)
	// held is what the agent reads of a call that runs on an approval, and
	// free of one that needs none. "stored" is an upload that runs.
	held, free string
}

// rolePool and sponsorPool ask ann of a fileRig: she holds file-approvers,
// and eachUploadChange makes her the sponsor of the person who calls.
const rolePool, sponsorPool = "roles: [file-approvers]", "deciders: [sponsor]"

// setSponsor names name the sponsor of the person of r.
func (r *fileRig) setSponsor(t *testing.T, name string) {
	t.Helper()
	if _, err := r.app.store.Users().UpdateFields(context.Background(), r.user.ID, store.UserFields{Sponsor: &name}, nil); err != nil {
		t.Error(err)
	}
}

// eachUploadChange runs every change during an upload of one file and of two,
// with an approval and without one, on both databases. The change comes
// before the end of the last file, so the approval is used by then when there
// are two. The API never gets the end of that file from a call that is broken
// off, and an approval that no file used stays.
func eachUploadChange(t *testing.T, changes []uploadChange) {
	for _, driver := range []string{config.DriverSQLite, config.DriverPostgres} {
		t.Run(driver, func(t *testing.T) {
			t.Parallel()
			onUploadChange(t, driver, changes)
		})
	}
}

func onUploadChange(t *testing.T, driver string, changes []uploadChange) {
	for _, tc := range changes {
		for _, sizes := range [][]int{{90_000}, {90_000, 90_000}} {
			for _, held := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %d files, approval %v", tc.name, len(sizes), held), func(t *testing.T) {
					t.Parallel()
					db := func(*config.Config) {}
					if driver == config.DriverPostgres {
						dsn := freshPostgresDSN(t)
						db = func(cfg *config.Config) { cfg.Store = config.Store{Driver: driver, DSN: dsn} }
					}
					r, c, last := newFileRig(t, manyTool+staticTail, nil, db), many(sizes...), len(sizes)-1
					if _, err := r.app.broker.Set(t.Context(), r.row.ID, "", store.CredStatic, "not-a-real-secret"); err != nil {
						t.Fatal(err)
					}
					want, id := tc.free, ""
					if held {
						r.setSponsor(t, r.approver.Username)
						rules := swapped(t, "{allow: [hold_up]}", "{allow: [hold_up, many_up]}")
						r.republish(t, strings.Replace(rules, "{"+rolePool+", timeoutSeconds: 60", "{"+tc.pool+", timeoutSeconds: 60", 1))
						want, id = tc.held, r.approved(t, c.msg)
					} else {
						r.republish(t, swapped(t, "[raw_up, json_up, form_up]", "[raw_up, json_up, form_up, many_up]"))
					}
					g, open := gated(c.files[last].content, 100)
					go func() {
						<-g.reached
						defer close(g.resume)
						r.moving(t, 1)
						if held && last > 0 {
							waitFor(t, "the first file to use the approval", func() bool { return r.used(t, id) })
						}
						tc.change(t, r)
					}()
					ans, err := r.carry(c.msg, c.objs, c.opened(last, open)).do(t.Context(), t)
					if err != nil || ans.status != http.StatusOK || ans.text+ans.message != want {
						t.Errorf("the upload answered %d %s %v\nwant %q", ans.status, ans.raw, err, want)
					}
					r.idle(t)
					if got := r.api.take(t); slices.Contains(c.ends(got), last) != (want == "stored") {
						t.Errorf("the API got the ends of the files %v", c.ends(got))
					}
					if used := want == "stored" || last > 0; held && r.used(t, id) != used {
						t.Errorf("the approval is used = %v, want %v", !used, used)
					}
					if want == "stored" {
						checkEnd(t, r.records(t, ofTool("many_up")), c.fields, "ok", "", 200)
						return
					}
					checkEnd(t, r.records(t, ofTool("many_up")), c.fields, "error", "access_changed", 0)
				})
			}
		}
	}
}

// TestFileUploadMeetsAChangedApprover pins an upload whose approver is
// locked or disabled, or whose sponsor is another person, before its last
// file is whole. No file goes out any more on the word of a person who may
// not decide the call, also when an earlier file used the approval. A call
// that needed no approval goes on, because it runs on nobody's word.
func TestFileUploadMeetsAChangedApprover(t *testing.T) {
	t.Parallel()
	status := func(status string) func(*testing.T, *fileRig) {
		return func(t *testing.T, r *fileRig) {
			if _, err := r.app.store.Users().UpdateFields(context.Background(), r.approver.ID, store.UserFields{Status: &status}, nil); err != nil {
				t.Error(err)
			}
		}
	}
	lock := func(_ *testing.T, r *fileRig) {
		r.app.userRevokedCtx(context.Background(), r.approver.ID, "a stolen phone", store.RevocationOriginAdmin)
	}
	eachUploadChange(t, []uploadChange{
		{"the approver is locked", rolePool, lock, lockText, "stored"},
		{"the approver is disabled", rolePool, status(store.UserDisabled), lockText, "stored"},
		{"the sponsor who approved is locked", sponsorPool, lock, lockText, "stored"},
		{"the sponsor is replaced", sponsorPool, func(t *testing.T, r *fileRig) {
			if _, err := r.app.store.Users().Create(context.Background(), store.User{Username: "ben"}); err != nil {
				t.Error(err)
			}
			r.setSponsor(t, "ben")
		}, lockText, "stored"},
		{"the sponsor is replaced under a rule that asks a role", rolePool, func(t *testing.T, r *fileRig) { r.setSponsor(t, "ben") }, "stored", "stored"},
	})
}

// TestFileUploadAfterItsApproverIsLocked pins the time between the two
// requests of a call: once its approver is locked, the approval does not
// count for the request with the file, no byte of it goes to the API, and
// the approval stays unused.
func TestFileUploadAfterItsApproverIsLocked(t *testing.T) {
	t.Parallel()
	r := newFileRig(t, "", nil)
	for _, tool := range []string{"hold_up", "ticket_up"} {
		t.Run(tool, func(t *testing.T) {
			f := zipFile(1000)
			msg := message("files__"+tool, `{"body":%f1}`, f.object(1))
			var id string
			if tool == "hold_up" {
				id = r.approved(t, msg)
			} else {
				r.describe(t, msg)
				rows := r.approvals(t)
				id = rows[len(rows)-1].ID
				r.approve(t, id)
			}
			r.app.userRevokedCtx(context.Background(), r.approver.ID, "a stolen phone", store.RevocationOriginAdmin)
			defer r.app.denylist.allowUser(r.approver.ID)
			if ans := r.upload(t, "files__"+tool, f); !ans.isError || ans.text != unusedText || r.used(t, id) || len(r.api.take(t)) != 0 {
				t.Errorf("the file answered %s, and the approval is used = %v", ans.raw, r.used(t, id))
			}
		})
	}
}
