// Package appplatform wires the app-platform store rows into the runtime
// registry (APP-M1-05): the §2.3 seed ∪ DB merge. Config seeds stay the
// first-class tenants — a store app whose key collides with a seed name is
// refused (config 优先, DB 拒绝重名) and reported, not loaded and not fatal.
//
// This package exists so core/apps stays free of a store import: the
// registry exposes the pure mutation face, the loader does the reading.
package appplatform

import (
	"errors"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/internal/store"
)

// LoadResult summarizes one merge pass.
type LoadResult struct {
	// Loaded counts store apps that entered the registry.
	Loaded int
	// Skipped lists store apps refused for colliding with an existing
	// registry name (config seed wins, design §2.3).
	Skipped []string
}

// Load merges every store app into the registry. Safe to call on a store
// with no app rows (fresh deployments): the result is a zero LoadResult.
func Load(reg *apps.Registry, db *store.DB) (LoadResult, error) {
	rows, err := db.RuntimeApps()
	if err != nil {
		return LoadResult{}, err
	}
	res := LoadResult{}
	for _, row := range rows {
		tokens := make([]apps.HashToken, 0, len(row.Secrets))
		for _, s := range row.Secrets {
			scopes, err := apps.NewScopes(s.Scopes)
			if err != nil {
				return res, err
			}
			tokens = append(tokens, apps.HashToken{SecretHash: s.SecretHash, Scopes: scopes})
		}
		if err := reg.AddApp(apps.RuntimeApp{Name: row.AppID, Disabled: row.Disabled}, tokens); err != nil {
			if errors.Is(err, apps.ErrAppExists) {
				res.Skipped = append(res.Skipped, row.AppID)
				continue
			}
			return res, err
		}
		res.Loaded++
	}
	return res, nil
}
