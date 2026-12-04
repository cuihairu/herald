// Store → registry feed (APP-M1-05): the read face the merged loader
// consumes at startup. One row per app with its active credentials as
// sha256 hex digests — the plaintexts do not exist anywhere to load.
package store

import (
	"encoding/json"
	"fmt"
)

// RuntimeSecret is one active credential of an app, hash-only.
type RuntimeSecret struct {
	SecretHash string   `json:"secret_hash"` // sha256 hex of the bearer secret
	Scopes     []string `json:"scopes"`
}

// RuntimeAppRow is one app plus its active credentials, in the shape the
// registry merge loader expects. Disabled apps load too (flagged), so the
// console keeps seeing them while authentication refuses.
type RuntimeAppRow struct {
	AppID    string          `json:"app_id"` // registry key for DB apps
	Disabled bool            `json:"disabled"`
	Secrets  []RuntimeSecret `json:"secrets"`
}

// RuntimeApps lists every app with its active credentials. Disabled apps
// carry their flag; apps whose secrets are all revoked load with an empty
// list (they authenticate nothing until a new key is minted).
func (db *DB) RuntimeApps() ([]*RuntimeAppRow, error) {
	appRows, err := db.sql.Query(`SELECT app_id, status FROM apps`)
	if err != nil {
		return nil, fmt.Errorf("store: runtime apps: %w", err)
	}
	appsByID := map[string]*RuntimeAppRow{}
	order := []string{}
	for appRows.Next() {
		var (
			id     string
			status string
		)
		if err := appRows.Scan(&id, &status); err != nil {
			_ = appRows.Close()
			return nil, fmt.Errorf("store: runtime apps: scan: %w", err)
		}
		appsByID[id] = &RuntimeAppRow{AppID: id, Disabled: status != "enabled"}
		order = append(order, id)
	}
	if err := appRows.Err(); err != nil {
		_ = appRows.Close()
		return nil, fmt.Errorf("store: runtime apps: %w", err)
	}
	_ = appRows.Close()

	secretRows, err := db.sql.Query(
		`SELECT app_id, secret_hash, scopes FROM app_secrets WHERE status = 'active'`,
	)
	if err != nil {
		return nil, fmt.Errorf("store: runtime apps: secrets: %w", err)
	}
	defer func() { _ = secretRows.Close() }()
	for secretRows.Next() {
		var (
			appID     string
			hash      string
			scopesRaw string
		)
		if err := secretRows.Scan(&appID, &hash, &scopesRaw); err != nil {
			return nil, fmt.Errorf("store: runtime apps: scan secret: %w", err)
		}
		app, ok := appsByID[appID]
		if !ok {
			// FK guarantees this on postgres; the sqlite fallback does
			// not enforce it, so an orphan row is data corruption — say
			// so instead of silently dropping the credential.
			return nil, fmt.Errorf("store: runtime apps: secret %s references unknown app %s", hash[:12], appID)
		}
		var scopes []string
		if err := json.Unmarshal([]byte(scopesRaw), &scopes); err != nil {
			return nil, fmt.Errorf("store: runtime apps: scopes %q: %w", scopesRaw, err)
		}
		app.Secrets = append(app.Secrets, RuntimeSecret{SecretHash: hash, Scopes: scopes})
	}
	if err := secretRows.Err(); err != nil {
		return nil, fmt.Errorf("store: runtime apps: secrets: %w", err)
	}

	out := make([]*RuntimeAppRow, 0, len(order))
	for _, id := range order {
		out = append(out, appsByID[id])
	}
	return out, nil
}
