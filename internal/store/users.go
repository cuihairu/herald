// Platform user face (APP-M2-01): the users-table writes the registration
// endpoint goes through, plus the status read the approval flow (M2-02)
// and the login-side pending gate build on. Identity convention matches
// EnsureAdminUser: usr_ + 9 random bytes hex.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cuihairu/herald/core/auth"
)

// User status values on the users table. The canonical spelling lives on
// core/auth (the login gate compares these); the aliases keep this
// package's call sites reading naturally.
const (
	UserStatusActive   = auth.UserStatusActive
	UserStatusPending  = auth.UserStatusPending
	UserStatusDisabled = auth.UserStatusDisabled
)

// CreateUser inserts a self-registered platform user. The password hash is
// stored as given (bcrypt output from the auth layer); the username UNIQUE
// constraint is the duplicate authority and maps to auth.ErrUsernameTaken.
func (db *DB) CreateUser(username, passwordHash, status string) error {
	raw := make([]byte, 9)
	if _, err := randRead(raw); err != nil {
		return fmt.Errorf("store: create user: %w", err)
	}
	userID := fmt.Sprintf("usr_%x", raw)
	_, err := db.exec(
		`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES (?, ?, ?, ?, ?)`,
		userID, username, passwordHash, status, time.Now().Unix(),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("store: create user %s: %w", username, auth.ErrUsernameTaken)
		}
		return fmt.Errorf("store: create user: %w", err)
	}
	return nil
}

// UserStatus returns the registration status of a username; ok is false
// when no users row exists (config-seeded admins only get their row when
// they first own an app or register through EnsureAdminUser).
func (db *DB) UserStatus(username string) (status string, ok bool, err error) {
	err = db.queryRow(`SELECT status FROM users WHERE username = ?`, username).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: user status: %w", err)
	}
	return status, true, nil
}

// PendingUsers lists usernames waiting for administrator approval, oldest
// first — the queue the console approval face (APP-M2-02) shows.
func (db *DB) PendingUsers() ([]string, error) {
	rows, err := db.query(
		`SELECT username FROM users WHERE status = ? ORDER BY created_at, username`, UserStatusPending,
	)
	if err != nil {
		return nil, fmt.Errorf("store: pending users: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var username string
		if err := rows.Scan(&username); err != nil {
			return nil, fmt.Errorf("store: pending users: scan: %w", err)
		}
		out = append(out, username)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: pending users: %w", err)
	}
	return out, nil
}

// SetUserStatus moves a user between registration statuses (the approval
// face activates pending accounts). An unknown username is ErrNotFound.
func (db *DB) SetUserStatus(username, status string) error {
	res, err := db.exec(`UPDATE users SET status = ? WHERE username = ?`, status, username)
	if err != nil {
		return fmt.Errorf("store: set user status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UserIDByUsername resolves a username to its users-row id — the owner
// anchor for the console's owner-scoped authorization (APP-M2-03). ok is
// false when the username has no row.
func (db *DB) UserIDByUsername(username string) (userID string, ok bool, err error) {
	err = db.queryRow(`SELECT user_id FROM users WHERE username = ?`, username).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: user id by name: %w", err)
	}
	return userID, true, nil
}
