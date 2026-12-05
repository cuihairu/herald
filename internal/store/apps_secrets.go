// App secret lifecycle (APP-M1-04): the two-active-key rotation face over
// app_secrets. Design §2.1 follows the Novu zero-downtime swap: a fresh
// credential is minted while the predecessor stays valid, and the old key
// is revoked only after the client confirms. Verification is a live read
// (no cache), so a revoke takes effect on the very next request.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// maxActiveAppSecrets is the per-app ceiling from design §2.1 ("每 app 至多
// 2 把 active secret"): one key in service while its replacement is being
// adopted, never a third.
const maxActiveAppSecrets = 2

// ErrSecretLimit is returned when minting would exceed the two-active-key
// ceiling. Callers surface it as a 409-style conflict, not a server fault.
var ErrSecretLimit = errors.New("store: app already holds 2 active secrets")

// AppSecret is the masked view of one app credential: summary and state
// only, never the secret itself.
type AppSecret struct {
	ID         string     `json:"id"`
	AppID      string     `json:"app_id"`
	Summary    string     `json:"summary"`
	Scopes     []string   `json:"scopes"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// CreatedAppSecret carries the plaintext exactly once, at mint time.
type CreatedAppSecret struct {
	ID      string   `json:"id"`
	Summary string   `json:"summary"`
	Scopes  []string `json:"scopes"`
	Secret  string   `json:"secret"`
}

// CreateAppSecret mints an additional credential for the app, enforcing
// the two-active ceiling inside the same transaction that inserts the row
// so concurrent mints cannot race past the limit. Rotation (§2.1) is this
// plus a later explicit revoke: the new key authenticates immediately and
// the old one keeps working until the client confirms the swap.
func (db *DB) CreateAppSecret(appID string) (*CreatedAppSecret, error) {
	plain, err := GenerateAppSecret()
	if err != nil {
		return nil, err
	}
	hash := sha256Hex(plain)
	// Row id derived from the hash: unique with it, no third entropy draw,
	// and it carries nothing the stored hash does not.
	id := "sec_" + hash[:16]
	summary := plain[:8]
	now := time.Now().Unix()

	tx, err := db.sql.Begin()
	if err != nil {
		return nil, fmt.Errorf("store: mint app secret: begin: %w", err)
	}
	// The existence check lives here rather than trusting the FK: the
	// sqlite fallback does not enforce foreign keys. On postgres the read
	// takes the apps row lock (APP-M1-08 concurrency acceptance): a second
	// mint for the same app blocks here until the first commits, then
	// re-counts and refuses at the ceiling instead of racing past it —
	// READ COMMITTED gives the count a fresh snapshot, so the two-active
	// limit holds under concurrent rotations. sqlite needs no help: its
	// single-connection pool serializes the whole transaction.
	existsQuery := `SELECT 1 FROM apps WHERE app_id = ?`
	if db.dialect == DialectPostgres {
		existsQuery += ` FOR UPDATE`
	}
	var one int
	if err := db.queryRowTx(tx, existsQuery, appID).Scan(&one); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: mint app secret: %w", err)
	}
	var active int
	if err := db.queryRowTx(tx,
		`SELECT COUNT(*) FROM app_secrets WHERE app_id = ? AND status = 'active'`, appID,
	).Scan(&active); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("store: mint app secret: count: %w", err)
	}
	if active >= maxActiveAppSecrets {
		_ = tx.Rollback()
		return nil, ErrSecretLimit
	}
	if _, err := db.execTx(tx,
		`INSERT INTO app_secrets (id, app_id, secret_hash, summary, scopes, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, appID, hash, summary, defaultScopesJSON, now,
	); err != nil {
		_ = tx.Rollback()
		// A hash clash means the same secret was minted twice: broken
		// entropy. Never reuse or silently accept it.
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: mint app secret: duplicate secret hash, entropy source is suspect: %w", err)
		}
		return nil, fmt.Errorf("store: mint app secret: insert: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: mint app secret: commit: %w", err)
	}
	return &CreatedAppSecret{
		ID:      id,
		Summary: summary,
		Scopes:  []string{"trigger", "query", "config"},
		Secret:  plain,
	}, nil
}

// RotateAppSecret is the rotation-facing name for minting a replacement
// credential: the old key stays authenticated until RevokeAppSecret lands
// (step 2 of the zero-downtime swap). Same ceiling, same plaintext-once
// contract as CreateAppSecret.
func (db *DB) RotateAppSecret(appID string) (*CreatedAppSecret, error) {
	return db.CreateAppSecret(appID)
}

// VerifyAppSecret answers whether this app+credential pair authenticates
// right now. It reads live (no cache): a revoked key or a disabled app
// fails on the very next call, which is what turns revoke/disable into an
// immediate 401 at the API layer. Store failure fails closed.
func (db *DB) VerifyAppSecret(appID, plain string) (bool, error) {
	hash := sha256Hex(plain)
	var one int
	err := db.queryRow(
		`SELECT 1 FROM app_secrets s JOIN apps a ON a.app_id = s.app_id
		 WHERE s.app_id = ? AND s.secret_hash = ? AND s.status = 'active' AND a.status = 'enabled'`,
		appID, hash,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: verify app secret: %w", err)
	}
	if _, err := db.exec(
		`UPDATE app_secrets SET last_used_at = ? WHERE app_id = ? AND secret_hash = ?`,
		time.Now().Unix(), appID, hash,
	); err != nil {
		return false, fmt.Errorf("store: verify app secret: touch: %w", err)
	}
	return true, nil
}

// RevokeAppSecret retires one credential immediately. Revoking an unknown
// id, or one already revoked, is ErrNotFound rather than a silent success.
func (db *DB) RevokeAppSecret(appID, secretID string) error {
	res, err := db.exec(
		`UPDATE app_secrets SET status = 'revoked', revoked_at = ?
		 WHERE app_id = ? AND id = ? AND status = 'active'`,
		time.Now().Unix(), appID, secretID,
	)
	if err != nil {
		return fmt.Errorf("store: revoke app secret: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListAppSecrets returns the masked credentials of an app, oldest first.
func (db *DB) ListAppSecrets(appID string) ([]*AppSecret, error) {
	rows, err := db.query(
		`SELECT id, app_id, summary, scopes, status, created_at, revoked_at, last_used_at
		 FROM app_secrets WHERE app_id = ? ORDER BY created_at, id`, appID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list app secrets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	secrets := []*AppSecret{}
	for rows.Next() {
		var (
			s                      AppSecret
			scopesRaw              string
			created, revoked, used sql.NullInt64
		)
		if err := rows.Scan(&s.ID, &s.AppID, &s.Summary, &scopesRaw, &s.Status, &created, &revoked, &used); err != nil {
			return nil, fmt.Errorf("store: scan app secret: %w", err)
		}
		if err := json.Unmarshal([]byte(scopesRaw), &s.Scopes); err != nil {
			return nil, fmt.Errorf("store: list app secrets: scopes %q: %w", scopesRaw, err)
		}
		s.CreatedAt = time.Unix(created.Int64, 0)
		if revoked.Valid {
			t := time.Unix(revoked.Int64, 0)
			s.RevokedAt = &t
		}
		if used.Valid {
			t := time.Unix(used.Int64, 0)
			s.LastUsedAt = &t
		}
		secrets = append(secrets, &s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list app secrets: %w", err)
	}
	return secrets, nil
}
