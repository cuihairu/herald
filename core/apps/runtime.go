// Runtime registry mutation face (APP-M1-05): the write half of the §2.3
// seed ∪ DB merge. Config seeds keep plaintext tokens; apps and secrets
// created through the console live in the store as sha256 hashes only, so
// runtime credentials are hash-backed. Authentication needs no change:
// constantTimeEqual compares sha256(secret) values, and comparing two hex
// digests through it is exactly comparing the underlying secrets.
package apps

import (
	"errors"
	"fmt"
)

// ErrAppExists is returned when a runtime registration hits a name that is
// already registered — from config seeds or an earlier runtime add. Config
// wins (design §2.3: config 优先), so the loader refuses the store row.
var ErrAppExists = errors.New("app already registered")

// ErrTokenReuse is returned when a credential hash is already held by any
// app, mirroring the seed rule that refuses a secret shared across apps.
var ErrTokenReuse = errors.New("token already registered")

// RuntimeApp is one store-backed namespace for the runtime face. The name
// is the registry key: the appid (her_…) for console-created apps, while
// config seeds keep their config names.
type RuntimeApp struct {
	Name     string
	Disabled bool
}

// HashToken is one store-backed credential: the sha256 hex digest of the
// bearer secret plus the permission set. The plaintext never reaches the
// registry — only the digest the store already holds.
type HashToken struct {
	SecretHash string
	Scopes     Scopes
}

// AddApp registers a runtime namespace with its active credentials. The
// name must pass the seed charset and must be free; token-less apps are
// accepted (a freshly minted namespace authenticates nothing until its
// first secret lands, and the store remains the truth).
func (r *Registry) AddApp(app RuntimeApp, tokens []HashToken) error {
	if !appPattern.MatchString(app.Name) {
		return fmt.Errorf("invalid app name: %s", app.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.apps[app.Name]; ok {
		return fmt.Errorf("%w: %s", ErrAppExists, app.Name)
	}
	seen := make(map[string]string, len(tokens)) // hash -> app name
	for _, t := range tokens {
		if err := r.checkTokenFreeLocked(t.SecretHash, app.Name); err != nil {
			return err
		}
		seen[t.SecretHash] = app.Name
	}
	a := &App{Name: app.Name, disabled: app.Disabled}
	for _, t := range tokens {
		a.tokens = append(a.tokens, Token{Secret: t.SecretHash, Scopes: t.Scopes, Hashed: true})
	}
	r.apps[app.Name] = a
	return nil
}

// AddToken attaches one store-backed credential to an existing namespace:
// the in-memory half of mintAppSecret's write. Unknown namespaces refuse;
// a hash that is already registered anywhere refuses, matching seeds.
func (r *Registry) AddToken(app string, t HashToken) error {
	if t.SecretHash == "" {
		return errors.New("empty token hash")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.apps[app]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownApp, app)
	}
	if err := r.checkTokenFreeLocked(t.SecretHash, app); err != nil {
		return err
	}
	a.tokens = append(a.tokens, Token{Secret: t.SecretHash, Scopes: t.Scopes, Hashed: true})
	return nil
}

// RevokeToken drops one credential from the namespace. The store is the
// truth; this face only invalidates the mirror, so an unknown hash is a
// no-op (the revoke already happened there) rather than an error.
func (r *Registry) RevokeToken(app, secretHash string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.apps[app]
	if !ok {
		return
	}
	kept := a.tokens[:0]
	for _, t := range a.tokens {
		if t.Secret != secretHash {
			kept = append(kept, t)
		}
	}
	a.tokens = kept
}

// DisableApp takes a namespace out of the authentication path without
// forgetting it: Exists and Names keep answering, Authenticate refuses.
// Re-disabling an already disabled app is a no-op.
func (r *Registry) DisableApp(app string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.apps[app]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownApp, app)
	}
	a.disabled = true
	return nil
}

// EnableApp returns a disabled namespace to the authentication path.
// Unknown apps are an error; enabling an active app is a no-op.
func (r *Registry) EnableApp(app string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.apps[app]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownApp, app)
	}
	a.disabled = false
	return nil
}

// checkTokenFreeLocked refuses a hash that any registered app already
// holds. Callers hold r.mu for writing.
func (r *Registry) checkTokenFreeLocked(secretHash, app string) error {
	for name, a := range r.apps {
		for _, t := range a.tokens {
			if t.Secret == secretHash {
				return fmt.Errorf("%w: %s holds it (%s and %s)", ErrTokenReuse, name, name, app)
			}
		}
	}
	return nil
}
