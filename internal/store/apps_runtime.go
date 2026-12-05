// Store → registry feed (APP-M1-05): the read face the merged loader
// consumes at startup. One row per app with its active credentials as
// sha256 hex digests — the plaintexts do not exist anywhere to load.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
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
	appRows, err := db.query(`SELECT app_id, status FROM apps`)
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

	secretRows, err := db.query(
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

// RuntimeAppByID is the one-app shape of RuntimeApps: the same row view
// the startup loader folds, read live for the runtime mirror (APP-M1-08).
// An unknown app is ErrNotFound; a disabled app loads flagged; apps whose
// secrets are all revoked carry an empty secret list.
func (db *DB) RuntimeAppByID(appID string) (*RuntimeAppRow, error) {
	row := &RuntimeAppRow{AppID: appID}
	var status string
	err := db.queryRow(`SELECT status FROM apps WHERE app_id = ?`, appID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: runtime app by id: %w", err)
	}
	row.Disabled = status != "enabled"

	secretRows, err := db.query(
		`SELECT secret_hash, scopes FROM app_secrets WHERE app_id = ? AND status = 'active'`, appID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: runtime app by id: secrets: %w", err)
	}
	defer func() { _ = secretRows.Close() }()
	for secretRows.Next() {
		var (
			hash      string
			scopesRaw string
		)
		if err := secretRows.Scan(&hash, &scopesRaw); err != nil {
			return nil, fmt.Errorf("store: runtime app by id: scan secret: %w", err)
		}
		var scopes []string
		if err := json.Unmarshal([]byte(scopesRaw), &scopes); err != nil {
			return nil, fmt.Errorf("store: runtime app by id: scopes %q: %w", scopesRaw, err)
		}
		row.Secrets = append(row.Secrets, RuntimeSecret{SecretHash: hash, Scopes: scopes})
	}
	if err := secretRows.Err(); err != nil {
		return nil, fmt.Errorf("store: runtime app by id: secrets: %w", err)
	}
	return row, nil
}
