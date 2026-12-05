// App identity minting (APP-M1-03): appid generation per design §2.1
// (her_ + 16 crockford base32 chars, 80 bits of CSPRNG entropy) and app
// secret generation (her_sk_ + 32 bytes base64url, 43 chars). Secrets are
// hashed with sha256_hex on the way to disk exactly like dashboard API
// keys; the plaintext leaves the store exactly once, in CreatedApp.
//
// Rotation/revocation (two active keys per app, zero-downtime swap) is
// APP-M1-04; this file owns only the create path.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	appIDPrefix     = "her_"
	appIDBodyLen    = 16
	appSecretPrefix = "her_sk_"
	appSecretBytes  = 32

	// appIDAttempts bounds the insert-retry loop for a colliding appid.
	// 80 bits of entropy makes a collision astronomically unlikely, so this
	// is belt-and-braces against a degenerate entropy source, not a hot path.
	appIDAttempts = 5
)

// crockfordAlphabet is the Crockford base32 set (no I, L, O, U). Its size
// (32) exactly divides the byte range, so masking a random byte with 31 is
// unbiased.
const crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// defaultScopesJSON is the seed app credential scope set (design §2.1:
// "scopes 沿用现有三值不动"). defaultScopes is its structured twin for
// the runtime fold; a test pins the two together so they cannot drift.
const defaultScopesJSON = `["trigger","query","config"]`

var defaultScopes = []string{"trigger", "query", "config"}

// App is the stored view of a registered app.
type App struct {
	AppID       string    `json:"app_id"`
	OwnerUserID string    `json:"owner_user_id"`
	DisplayName string    `json:"display_name"`
	Environment string    `json:"environment"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

// CreatedApp pairs the app view with the plaintext secret, which the API
// returns exactly once at creation time. Hash and SecretScopes are the
// runtime-fold inputs (APP-M1-08): the console handler registers the new
// namespace and its birth credential in the live registry without
// re-deriving them. They are not part of the JSON response face.
type CreatedApp struct {
	Info         App      `json:"info"`
	Secret       string   `json:"secret"`
	Hash         string   `json:"-"`
	SecretScopes []string `json:"-"`
}

// GenerateAppID mints a public app identifier: "her_" plus 16 crockford
// base32 characters (80 bits from the CSPRNG seam). Uniqueness is enforced
// at insert time; a generated id is only a candidate until the row lands.
func GenerateAppID() (string, error) {
	raw := make([]byte, appIDBodyLen)
	if _, err := randRead(raw); err != nil {
		return "", fmt.Errorf("store: entropy source unavailable: %w", err)
	}
	body := make([]byte, appIDBodyLen)
	for i, b := range raw {
		body[i] = crockfordAlphabet[b&31]
	}
	return appIDPrefix + string(body), nil
}

// GenerateAppSecret mints a 32-byte secret, base64url-encoded behind the
// "her_sk_" prefix. The full string (prefix included) is the bearer
// credential, so callers must hash this exact value before persisting.
func GenerateAppSecret() (string, error) {
	body, err := randomToken(appSecretBytes)
	if err != nil {
		return "", err
	}
	return appSecretPrefix + body, nil
}

// CreateAppWithSecret registers an app plus its first secret in one
// transaction and returns the plaintext secret exactly once. The app row
// and the app_secrets row are written atomically; a generated appid that
// already exists is retried with a fresh candidate.
func (db *DB) CreateAppWithSecret(ownerUserID, displayName string) (*CreatedApp, error) {
	if strings.TrimSpace(ownerUserID) == "" {
		return nil, fmt.Errorf("store: create app: owner user id is required")
	}
	if strings.TrimSpace(displayName) == "" {
		return nil, fmt.Errorf("store: create app: display name is required")
	}

	plainSecret, err := GenerateAppSecret()
	if err != nil {
		return nil, err
	}
	secretHash := sha256Hex(plainSecret)
	// The row id derives from the hash instead of a third entropy draw:
	// it is unique with it, and carries no information beyond the hash
	// that is already stored.
	secretID := "sec_" + secretHash[:16]
	// Design §2.1: summary is the first 8 display characters, never the
	// full credential.
	summary := plainSecret[:8]
	createdAt := time.Now().Unix()

	for attempt := 0; attempt < appIDAttempts; attempt++ {
		appID, err := GenerateAppID()
		if err != nil {
			return nil, err
		}

		tx, err := db.sql.Begin()
		if err != nil {
			return nil, fmt.Errorf("store: create app: begin: %w", err)
		}
		if _, err := db.execTx(tx,
			`INSERT INTO apps (app_id, owner_user_id, display_name, created_at) VALUES (?, ?, ?, ?)`,
			appID, ownerUserID, displayName, createdAt,
		); err != nil {
			_ = tx.Rollback()
			if isUniqueViolation(err) {
				continue // appid already taken: fresh candidate
			}
			return nil, fmt.Errorf("store: create app: %w", err)
		}
		if _, err := db.execTx(tx,
			`INSERT INTO app_secrets (id, app_id, secret_hash, summary, scopes, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			secretID, appID, secretHash, summary, defaultScopesJSON, createdAt,
		); err != nil {
			_ = tx.Rollback()
			// A hash clash means the same secret was minted twice: a
			// broken entropy source. Never reuse or silently accept it.
			if isUniqueViolation(err) {
				return nil, fmt.Errorf("store: create app: duplicate secret hash, entropy source is suspect: %w", err)
			}
			return nil, fmt.Errorf("store: create app: insert secret: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("store: create app: commit: %w", err)
		}

		return &CreatedApp{
			Info: App{
				AppID:       appID,
				OwnerUserID: ownerUserID,
				DisplayName: displayName,
				// Column defaults (environment 'default', status
				// 'enabled') keep this insert free of dialect booleans.
				Environment: "default",
				Status:      "enabled",
				CreatedAt:   time.Unix(createdAt, 0),
			},
			Secret:       plainSecret,
			Hash:         secretHash,
			SecretScopes: defaultScopes,
		}, nil
	}
	return nil, fmt.Errorf("store: create app: no unique appid after %d attempts", appIDAttempts)
}

// AppByAppID loads a registered app by its public identifier.
func (db *DB) AppByAppID(appID string) (*App, error) {
	var (
		app     App
		created int64
	)
	err := db.queryRow(
		`SELECT app_id, owner_user_id, display_name, environment, status, created_at
		 FROM apps WHERE app_id = ?`, appID,
	).Scan(&app.AppID, &app.OwnerUserID, &app.DisplayName, &app.Environment, &app.Status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: app by id: %w", err)
	}
	app.CreatedAt = time.Unix(created, 0)
	return &app, nil
}

// DisableApp flips the app row out of the authentication path; its rows
// stay for audit and re-enablement. Unknown apps are ErrNotFound.
func (db *DB) DisableApp(appID string) error {
	return db.setAppStatus(appID, "disabled")
}

// EnableApp flips a disabled app back into service.
func (db *DB) EnableApp(appID string) error {
	return db.setAppStatus(appID, "enabled")
}

func (db *DB) setAppStatus(appID, status string) error {
	res, err := db.exec(`UPDATE apps SET status = ? WHERE app_id = ?`, status, appID)
	if err != nil {
		return fmt.Errorf("store: set app status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// isUniqueViolation recognises a uniqueness clash across the two dialects
// the store scripts target (modernc sqlite says "UNIQUE constraint failed",
// pgx says "duplicate key value violates unique constraint").
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key value violates unique constraint")
}
