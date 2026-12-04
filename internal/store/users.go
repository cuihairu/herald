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

// User status values on the users table. "pending" accounts wait for an
// administrator approval (registration mode approval); "disabled" accounts
// were revoked.
const (
	UserStatusActive   = "active"
	UserStatusPending  = "pending"
	UserStatusDisabled = "disabled"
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
