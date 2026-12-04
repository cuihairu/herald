// Request identity (APP-M2-03): the authenticated principal behind a
// request, injected by Middleware and read by handlers that enforce
// owner-scoped or admin-only access. Roles ride in the JWT claims (config
// admins mint "admin" tokens, self-registered users "user"); API-key and
// dashboard-key callers are operators and carry the admin role. When auth
// is disabled nothing is injected and nil means operator mode.
package auth

import (
	"context"
	"net/http"
)

// Roles carried in JWT claims.
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

// Identity is the authenticated principal behind a request.
type Identity struct {
	UserID   string
	Username string
	Role     string
}

// IsAdmin reports whether the caller may act across owners. A nil identity
// means auth is disabled (the middleware never injected one) — every
// existing dashboard surface behaved as an operator in that mode, so nil
// stays operator for compatibility.
func (id *Identity) IsAdmin() bool {
	return id == nil || id.Role == RoleAdmin
}

type identityKey struct{}

// WithIdentity attaches the authenticated identity to a context.
func WithIdentity(ctx context.Context, id *Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// IdentityFrom returns the identity Middleware injected, or nil when the
// request was not JWT/API-key authenticated (auth disabled).
func IdentityFrom(r *http.Request) *Identity {
	id, _ := r.Context().Value(identityKey{}).(*Identity)
	return id
}
