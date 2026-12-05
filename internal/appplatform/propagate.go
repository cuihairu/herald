// Runtime mirror (APP-M1-08): the live half of the §2.3 store → registry
// fold. Console credential and app-state writes land rows in the store;
// this face folds the same rows into the running registry immediately, so
// a minted key dispatches on its very next request, a rotated predecessor
// keeps authenticating until it is revoked, and a revocation or a
// disable/enable takes effect without waiting for a restart. The restart
// path stays the loader — SyncApp reads the same row view through
// RuntimeAppByID, so a live fold and a restart fold cannot disagree.
package appplatform

import (
	"errors"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/internal/store"
)

// Mirror propagates one app's store state into the runtime registry.
// The store stays the truth: the mirror never invents credentials, it
// re-reads the active-secret rows (hash-only — plaintexts do not exist
// past the mint response) through the same face a restart uses.
type Mirror struct {
	reg *apps.Registry
	db  *store.DB
}

// NewMirror wires the registry the app face authenticates against with
// the store the console writes. Both parts are required.
func NewMirror(reg *apps.Registry, db *store.DB) *Mirror {
	return &Mirror{reg: reg, db: db}
}

// SyncApp makes the registry's picture of one store app match the store's
// rows: namespace created if missing, credentials aligned to the active
// set, the disabled flag carried over. Console handlers call it after
// every store write (create, rotate, revoke, disable, enable).
//
// A store app whose name a config seed owns is left alone (design §2.3:
// config 优先 — the loader refused that row at startup and the namespace
// is the seed's, proven here by its plaintext-shaped tokens). Sync returns
// success for it: the store write stands, only its registry face is
// config-owned.
func (m *Mirror) SyncApp(appID string) error {
	if m == nil || m.reg == nil || m.db == nil {
		return errors.New("appplatform: mirror is not wired")
	}
	row, err := m.db.RuntimeAppByID(appID)
	if err != nil {
		return err
	}
	tokens, err := runtimeTokens(row.Secrets)
	if err != nil {
		return err
	}
	if !m.reg.Exists(appID) {
		return m.reg.AddApp(apps.RuntimeApp{Name: appID, Disabled: row.Disabled}, tokens)
	}
	if !m.reg.StoreBacked(appID) {
		return nil
	}
	if err := m.reg.SyncTokens(appID, tokens); err != nil {
		return err
	}
	if row.Disabled {
		return m.reg.DisableApp(appID)
	}
	return m.reg.EnableApp(appID)
}

// runtimeTokens converts the store's active-secret rows into registry
// tokens, the same conversion the loader applies (loader.go).
func runtimeTokens(secrets []store.RuntimeSecret) ([]apps.HashToken, error) {
	tokens := make([]apps.HashToken, 0, len(secrets))
	for _, s := range secrets {
		scopes, err := apps.NewScopes(s.Scopes)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, apps.HashToken{SecretHash: s.SecretHash, Scopes: scopes})
	}
	return tokens, nil
}
