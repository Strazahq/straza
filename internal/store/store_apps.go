package store

import (
	"context"
	"errors"
)

// ErrOwnerNotActive marks a put of a person's own credential row that
// stored nothing, because no active account has the owner's id.
var ErrOwnerNotActive = errors.New("store: the account of the credential's owner is not active")

// AppRepo manages MCP app records. Apps are soft-deleted.
type AppRepo interface {
	Create(ctx context.Context, a App) (App, error)
	GetByID(ctx context.Context, id string) (App, error)
	GetByName(ctx context.Context, name string) (App, error)
	List(ctx context.Context) ([]App, error)
	Update(ctx context.Context, a App) (App, error)
	// SetStatus writes the row's runtime status and updated_at and no other
	// column. It answers ErrNotFound when no live row has the id.
	SetStatus(ctx context.Context, id, status string) error
	SoftDelete(ctx context.Context, id string) error
	// Revive brings the soft-deleted row of the same name back with the
	// given manifest and status, keeping its id (apps.name is UNIQUE, so
	// a removed app's name is reinstalled through its old row). It answers
	// ErrNotFound when no soft-deleted row of that name exists.
	Revive(ctx context.Context, a App) (App, error)
	// ListByAdminRoles answers the live rows whose admin role is one of
	// roleIDs; an empty list of ids answers nothing.
	ListByAdminRoles(ctx context.Context, roleIDs []string) ([]App, error)
	// BackfillAdminRoles mints a role for every live app whose admin role
	// is empty or names a role that no longer exists, and answers the rows
	// it changed with their new role id.
	BackfillAdminRoles(ctx context.Context) ([]App, error)
}

// ToolBindingRepo manages role↔app tool exposure rows.
type ToolBindingRepo interface {
	Create(ctx context.Context, b ToolBinding) (ToolBinding, error)
	List(ctx context.Context) ([]ToolBinding, error)
	ListByRole(ctx context.Context, roleID string) ([]ToolBinding, error)
	Delete(ctx context.Context, id string) error
}

// CredentialRepo stores ciphertext only.
type CredentialRepo interface {
	Create(ctx context.Context, c Credential) (Credential, error)
	// Put writes the one row of c's app, scope and owner in one statement:
	// it inserts the row, or replaces the kind, payload and meta of the
	// row the owner holds and sets its rotation time, keeping its id and
	// creation time. It answers the stored row. A row of scope user is
	// stored only while an active account has the owner's id, judged in the
	// statement that writes it, and answers ErrOwnerNotActive otherwise.
	Put(ctx context.Context, c Credential) (Credential, error)
	GetByID(ctx context.Context, id string) (Credential, error)
	ListByApp(ctx context.Context, appID string) ([]Credential, error)
	// ListByOwner returns every row of one scope held by one owner id,
	// oldest first: a user's grants across apps, or a role's statics.
	ListByOwner(ctx context.Context, scope, ownerID string) ([]Credential, error)
	// Update writes the payload and meta of next over the row was was read
	// as, and answers the row it wrote. It writes only while the row still
	// is that row, with the same id, kind, payload and meta. A row that was
	// changed, replaced or removed since then is left as it is and answers
	// ErrNotFound.
	Update(ctx context.Context, was, next Credential) (Credential, error)
	Delete(ctx context.Context, id string) error
	// DeleteByOwner removes every row of one scope held by one owner id in
	// one statement and answers the rows it removed, oldest first, none
	// when the owner holds none.
	DeleteByOwner(ctx context.Context, scope, ownerID string) ([]Credential, error)
}
