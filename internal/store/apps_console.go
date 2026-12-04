// Console app face (APP-M1-06): the read/aggregate queries behind
// /api/v1/console/apps plus the admin-username reuse check. Apps are owned
// by a dashboard admin identity until the M2 register face introduces
// standalone users; EnsureAdminUser mirrors that identity into the users
// table so the apps FK holds on both dialects.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ConsoleApp is one row of the console list: the app view, its owner as a
// dashboard username, and the §4.2 stat summary.
type ConsoleApp struct {
	AppID         string    `json:"app_id"`
	OwnerUsername string    `json:"owner_username"`
	DisplayName   string    `json:"display_name"`
	Environment   string    `json:"environment"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
	ActiveSecrets int       `json:"active_secrets"`
	Deliveries    int       `json:"deliveries"`
	Events        int       `json:"events"`
}

// EnsureAdminUser resolves a dashboard admin username to a platform user
// id, creating the users row on first use. The credential must already
// exist in user_credentials (the reuse check): an unknown username is
// ErrNotFound, which the API turns into a 422 rather than silently
// minting owners that cannot log in.
func (db *DB) EnsureAdminUser(username string) (string, error) {
	hash, ok, err := db.PasswordHash(username)
	if err != nil {
		return "", fmt.Errorf("store: ensure admin user: %w", err)
	}
	if !ok {
		return "", ErrNotFound
	}
	var userID string
	err = db.queryRow(`SELECT user_id FROM users WHERE username = ?`, username).Scan(&userID)
	if err == nil {
		return userID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: ensure admin user: %w", err)
	}
	raw := make([]byte, 9)
	if _, err := randRead(raw); err != nil {
		return "", fmt.Errorf("store: ensure admin user: %w", err)
	}
	userID = fmt.Sprintf("usr_%x", raw)
	_, err = db.exec(
		`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES (?, ?, ?, 'active', ?)`,
		userID, username, hash, time.Now().Unix(),
	)
	if err != nil {
		// A concurrent ensure for the same username lost the race; the
		// UNIQUE(username) winner's id is the correct answer.
		if isUniqueViolation(err) {
			err2 := db.queryRow(`SELECT user_id FROM users WHERE username = ?`, username).Scan(&userID)
			if err2 == nil {
				return userID, nil
			}
		}
		return "", fmt.Errorf("store: ensure admin user: %w", err)
	}
	return userID, nil
}

// ConsoleApps lists every app for the console, newest first, with the
// per-app stat summary (active secrets, lifetime deliveries, lifetime
// events). Owner comes through the users join; an owner without a users
// row (possible only on the FK-lax sqlite fallback) shows empty.
func (db *DB) ConsoleApps() ([]*ConsoleApp, error) {
	return db.consoleApps("", nil)
}

// ConsoleAppsForOwner is the regular-user list view (APP-M2-03): the same
// summary rows narrowed to one owner, so a non-admin caller never sees
// somebody else's app.
func (db *DB) ConsoleAppsForOwner(ownerUserID string) ([]*ConsoleApp, error) {
	return db.consoleApps(" WHERE a.owner_user_id = ?", []any{ownerUserID})
}

func (db *DB) consoleApps(where string, args []any) ([]*ConsoleApp, error) {
	rows, err := db.query(
		`SELECT a.app_id, u.username, a.display_name, a.environment, a.status, a.created_at,
			(SELECT COUNT(*) FROM app_secrets s WHERE s.app_id = a.app_id AND s.status = 'active'),
			(SELECT COUNT(*) FROM app_deliveries d WHERE d.app_id = a.app_id),
			(SELECT COUNT(*) FROM app_events e WHERE e.app_id = a.app_id)
		 FROM apps a LEFT JOIN users u ON u.user_id = a.owner_user_id`+where+`
		 ORDER BY a.created_at DESC, a.app_id`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("store: console apps: %w", err)
	}
	defer func() { _ = rows.Close() }()

	apps := []*ConsoleApp{}
	for rows.Next() {
		var (
			a         ConsoleApp
			owner     sql.NullString
			createdAt int64
		)
		if err := rows.Scan(&a.AppID, &owner, &a.DisplayName, &a.Environment, &a.Status, &createdAt,
			&a.ActiveSecrets, &a.Deliveries, &a.Events); err != nil {
			return nil, fmt.Errorf("store: console apps: scan: %w", err)
		}
		a.OwnerUsername = owner.String
		a.CreatedAt = time.Unix(createdAt, 0)
		apps = append(apps, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: console apps: %w", err)
	}
	return apps, nil
}
