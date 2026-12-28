package scim

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// errLostAnswer is a write whose answer the connection lost.
var errLostAnswer = errors.New("unexpected EOF")

// lostAnswerStore is a store whose next attribute write of a user ends as
// next says. A nil next writes as the store does. unreadable fails every
// read of a user by id once that write ended.
type lostAnswerStore struct {
	store.Store
	next       func(ctx context.Context, users store.UserRepo, row store.User) (store.User, []string, error)
	unreadable bool
	ended      bool
}

func (s *lostAnswerStore) Users() store.UserRepo { return lostAnswerUsers{s.Store.Users(), s} }

type lostAnswerUsers struct {
	store.UserRepo
	s *lostAnswerStore
}

func (u lostAnswerUsers) UpdateRenaming(ctx context.Context, row store.User) (store.User, []string, error) {
	next := u.s.next
	if next == nil {
		return u.UserRepo.UpdateRenaming(ctx, row)
	}
	u.s.next = nil
	defer func() { u.s.ended = true }()
	return next(ctx, u.UserRepo, row)
}

func (u lostAnswerUsers) GetByID(ctx context.Context, id string) (store.User, error) {
	if u.s.ended && u.s.unreadable {
		return store.User{}, errLostAnswer
	}
	return u.UserRepo.GetByID(ctx, id)
}

// TestUserWriteThatLostItsAnswer pins a PUT and a PATCH whose attribute
// write ended with an error. One that was stored all the same is answered as
// stored, with one update of the user, one identity event and one update for
// each agent a rename moved. One that stored nothing answers 500 and reports
// nothing, also when another request stored the same values meanwhile. The
// request sent again always lands, and adds no second report of a change.
func TestUserWriteThatLostItsAnswer(t *testing.T) {
	type write = func(ctx context.Context, users store.UserRepo, row store.User) (store.User, []string, error)
	lost := func(ctx context.Context, users store.UserRepo, row store.User) (store.User, []string, error) {
		written, moved, err := users.UpdateRenaming(ctx, row)
		return written, moved, errors.Join(err, errLostAnswer)
	}
	for _, tc := range []struct {
		name       string
		write      func(leave context.CancelFunc) write
		unreadable bool
		code       int
		// first and all are the times the change is reported by the first
		// request, and by it and the same request sent again.
		first, all int
	}{
		{"the write is stored and its answer lost", func(context.CancelFunc) write { return lost }, false, http.StatusOK, 1, 1},
		{"the client leaves as the write is stored", func(leave context.CancelFunc) write {
			return func(ctx context.Context, users store.UserRepo, row store.User) (store.User, []string, error) {
				written, moved, err := users.UpdateRenaming(ctx, row)
				leave()
				return written, moved, errors.Join(err, ctx.Err())
			}
		}, false, http.StatusOK, 1, 1},
		{"nothing is stored", func(context.CancelFunc) write {
			return func(context.Context, store.UserRepo, store.User) (store.User, []string, error) {
				return store.User{}, nil, errLostAnswer
			}
		}, false, http.StatusInternalServerError, 0, 1},
		{"nothing is stored and another request stores the same", func(context.CancelFunc) write {
			return func(ctx context.Context, users store.UserRepo, row store.User) (store.User, []string, error) {
				_, _, err := users.UpdateRenaming(ctx, row)
				return store.User{}, nil, errors.Join(err, errLostAnswer)
			}
		}, false, http.StatusInternalServerError, 0, 0},
		{"the commit fails and another request stores the same", func(context.CancelFunc) write {
			return func(ctx context.Context, users store.UserRepo, row store.User) (store.User, []string, error) {
				written, moved, err := users.UpdateRenaming(ctx, row)
				written.UpdatedAt = written.UpdatedAt.Add(-1000)
				return written, moved, errors.Join(err, errLostAnswer)
			}
		}, false, http.StatusInternalServerError, 0, 0},
		{"the row cannot be read again", func(context.CancelFunc) write { return lost }, true, http.StatusInternalServerError, 0, 0},
	} {
		for _, method := range []string{http.MethodPatch, http.MethodPut} {
			t.Run(tc.name+", "+method, func(t *testing.T) {
				bg := context.Background()
				st := &lostAnswerStore{Store: newPlanesTestStore(t)}
				var reports, events []string
				s := New(Deps{
					Store:        st,
					Authenticate: func(r *http.Request, _ string) (context.Context, int, string) { return r.Context(), 0, "" },
					Deactivate:   deactivateIn(st),
					Reactivate:   func(context.Context, string) {},
					Deprovision:  deprovisionNothing,
					IdentityChanged: func(_ context.Context, subject, id string) {
						events = append(events, subject+" "+id)
					},
					UserWritten: func(_ context.Context, action string, u store.User, changed []string) {
						reports = append(reports, action+" "+u.ID+" "+u.Username+" "+strings.Join(changed, "+"))
					},
					Log: slog.New(slog.DiscardHandler),
				})
				mux := http.NewServeMux()
				s.Routes(mux)
				ada := seedSCIMUser(t, st, "ada")
				agent, err := st.Users().Create(bg, store.User{Username: "ada-agent", UserType: store.UserTypeAgent, Sponsor: "ada"})
				if err != nil {
					t.Fatal(err)
				}
				body := `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` +
					`{"op":"replace","path":"userName","value":"ada.new"},{"op":"replace","path":"title","value":"Lead"}]}`
				if method == http.MethodPut {
					body = `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"ada.new","externalId":"` + ada.ExternalID +
						`","displayName":"Ada","title":"Lead","emails":[{"value":"` + ada.Email + `","primary":true}],"active":true}`
				}
				send := func(ctx context.Context) int {
					req := httptest.NewRequest(method, "/scim/v2/Users/"+ada.ID, strings.NewReader(body)).WithContext(ctx)
					req.Header.Set("Authorization", "Bearer t")
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, req)
					if rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), `"ada.new"`) {
						t.Errorf("the answer %s does not carry the row as stored", rec.Body)
					}
					return rec.Code
				}
				change := []string{UserUpdated + " " + ada.ID + " ada.new username+title", UserUpdated + " " + agent.ID + " ada-agent sponsor"}
				moved := []string{"straza.identity.updated " + ada.ID, "straza.identity.updated " + agent.ID}

				ctx, leave := context.WithCancel(bg)
				defer leave()
				st.next, st.unreadable = tc.write(leave), tc.unreadable
				if code := send(ctx); code != tc.code {
					t.Errorf("%s = %d, want %d", method, code, tc.code)
				}
				if want := slices.Repeat(change, tc.first); !slices.Equal(reports, want) {
					t.Errorf("the request reported %q, want %q", reports, want)
				}
				if want := slices.Repeat(moved, tc.first); !slices.Equal(events, want) {
					t.Errorf("the request wrote the events %q, want %q", events, want)
				}

				st.unreadable = false
				if code := send(bg); code != http.StatusOK {
					t.Errorf("the request sent again = %d, want 200", code)
				}
				if want := slices.Repeat(change, tc.all); !slices.Equal(reports, want) {
					t.Errorf("both requests reported %q, want %q", reports, want)
				}
				if u, err := st.Users().GetByID(bg, ada.ID); err != nil || u.Username != "ada.new" || u.Title != "Lead" {
					t.Errorf("ada reads %+v, %v, want the new name and title", u, err)
				}
			})
		}
	}
}
