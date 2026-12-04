// Package store persists operator-managed credentials (dashboard API
// keys and rotated password hashes) in SQLite. Plain key material is
// never stored: keys carry a sha-256 hash plus a masked display prefix.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// APIKey is the stored (masked) view of an operator API key.
type APIKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Prefix    string    `json:"prefix"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

// CreatedKey pairs the masked record with the plain key, which the API
// returns exactly once at creation time.
type CreatedKey struct {
	Info  APIKey `json:"info"`
	Plain string `json:"key"`
}

// DB wraps the store handle on either dialect (APP-M1-01/02). The
// dialect drives query adaptation: postgres needs numbered placeholders,
// sqlite keeps the positional ?.
type DB struct {
	sql     *sql.DB
	dialect Dialect

	// mu guards the active-hash cache. Authentication sits on the hot
	// path: a per-request full-table SELECT over a single-connection pool
	// would serialize every auth call on the DB and grow with the key
	// table. The cache is populated lazily and invalidated by any write
	// (CreateAPIKey/RevokeAPIKey), so minting and revocation still take
	// effect on the next request.
	mu           sync.Mutex
	activeHashes map[string]bool
	hashesValid  bool
}

var ErrNotFound = errors.New("store: not found")

// sqliteDriver 是驱动名接缝：固定为 "sqlite"，测试换名以覆盖 Open 的
// 错误分支（真实程序里驱动名是编译期常量）。
var sqliteDriver = "sqlite"

// randRead 是熵源接缝；默认 crypto/rand。
var randRead = rand.Read

// Open moved to dialect.go (OpenDialect) as part of APP-M1-01; the legacy
// sqlite entry point now forwards through the dialect seam so the postgres
// leg shares one migration/pooling path. No local definition remains.
// Migrations moved to migrations.go as part of APP-M1-02 (per-dialect
// embedded scripts); the executor/migrateFunc seams moved with them.

// Close releases the store handle.
func (db *DB) Close() error {
	return db.sql.Close()
}

// q adapts a sqlite-style query to the active dialect: on postgres every
// positional ? becomes $n in order of appearance. No query literal in
// this package contains a question mark, so a linear scan is exact.
func (db *DB) q(query string) string {
	if db.dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	n := 0
	for _, c := range query {
		if c == '?' {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

// exec/query/queryRow are the call-site faces; every store read or write
// goes through them so the dialect rewrite is applied in exactly one
// place. Transaction statements pass through execTx/queryRowTx, which
// rewrite with the owning DB's dialect.
func (db *DB) exec(query string, args ...any) (sql.Result, error) {
	return db.sql.Exec(db.q(query), args...)
}

func (db *DB) query(query string, args ...any) (*sql.Rows, error) {
	return db.sql.Query(db.q(query), args...)
}

func (db *DB) queryRow(query string, args ...any) *sql.Row {
	return db.sql.QueryRow(db.q(query), args...)
}

func (db *DB) execTx(tx *sql.Tx, query string, args ...any) (sql.Result, error) {
	return tx.Exec(db.q(query), args...)
}

func (db *DB) queryRowTx(tx *sql.Tx, query string, args ...any) *sql.Row {
	return tx.QueryRow(db.q(query), args...)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// randomToken mints n bytes of cryptographic entropy, base64-encoded. It
// returns an error instead of falling back to a guessable clock value:
// a degraded entropy source must not produce an API key an attacker can
// predict from the creation timestamp.
func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := randRead(b); err != nil {
		return "", fmt.Errorf("store: entropy source unavailable: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateAPIKey mints a new key: the plain value is returned once, only
// the hash and a display prefix are stored.
func (db *DB) CreateAPIKey(name string) (*CreatedKey, error) {
	plainToken, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	plain := "wm_" + plainToken
	idToken, err := randomToken(12)
	if err != nil {
		return nil, err
	}
	id := idToken
	prefix := plain[:10]
	createdAt := time.Now().Unix()

	hash := sha256Hex(plain)
	if _, err := db.exec(
		`INSERT INTO api_keys (id, name, prefix, hash, created_at, revoked) VALUES (?, ?, ?, ?, ?, 0)`,
		id, name, prefix, hash, createdAt,
	); err != nil {
		return nil, fmt.Errorf("store: insert api key: %w", err)
	}
	db.invalidateActiveHashes()
	return &CreatedKey{
		Info: APIKey{
			ID:        id,
			Name:      name,
			Prefix:    prefix,
			CreatedAt: time.Unix(createdAt, 0),
		},
		Plain: plain,
	}, nil
}

// rowScanner 抽象 *sql.Rows 的迭代/扫描面：生产传 *sql.Rows，测试注入
// 失败桩以覆盖行级扫描与迭代错误分支（真实 sqlite 连接上无法确定性构造）。
type rowScanner interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

// ListAPIKeys returns the masked records, newest first.
func (db *DB) ListAPIKeys() ([]*APIKey, error) {
	rows, err := db.query(`SELECT id, name, prefix, created_at, revoked FROM api_keys ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("store: list api keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanAPIKeys(rows)
}

func scanAPIKeys(rows rowScanner) ([]*APIKey, error) {
	keys := []*APIKey{}
	for rows.Next() {
		var (
			k         APIKey
			createdAt int64
			revoked   int
		)
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &createdAt, &revoked); err != nil {
			return nil, fmt.Errorf("store: scan api key: %w", err)
		}
		k.CreatedAt = time.Unix(createdAt, 0)
		k.Revoked = revoked != 0
		keys = append(keys, &k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list api keys: %w", err)
	}
	return keys, nil
}

// RevokeAPIKey marks the key inactive. Unknown ids are an error.
func (db *DB) RevokeAPIKey(id string) error {
	res, err := db.exec(`UPDATE api_keys SET revoked = 1 WHERE id = ? AND revoked = 0`, id)
	if err != nil {
		return fmt.Errorf("store: revoke api key: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	db.invalidateActiveHashes()
	return nil
}

// ActiveKeyHashes returns the sha-256 hex hashes of all non-revoked keys.
func (db *DB) ActiveKeyHashes() (map[string]bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.hashesValid {
		return copyActiveHashes(db.activeHashes), nil
	}
	rows, err := db.query(`SELECT hash FROM api_keys WHERE revoked = 0`)
	if err != nil {
		return nil, fmt.Errorf("store: active hashes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hashes, err := scanActiveHashes(rows)
	if err != nil {
		return nil, err
	}
	db.activeHashes = hashes
	db.hashesValid = true
	return copyActiveHashes(hashes), nil
}

// copyActiveHashes returns a defensive copy so callers can never mutate
// the cached set and poison later reads.
func copyActiveHashes(src map[string]bool) map[string]bool {
	cp := make(map[string]bool, len(src))
	for h := range src {
		cp[h] = true
	}
	return cp
}

// invalidateActiveHashes drops the cache after any write to api_keys.
func (db *DB) invalidateActiveHashes() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.activeHashes = nil
	db.hashesValid = false
}

func scanActiveHashes(rows rowScanner) (map[string]bool, error) {
	hashes := map[string]bool{}
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, fmt.Errorf("store: scan hash: %w", err)
		}
		hashes[hash] = true
	}
	return hashes, rows.Err()
}

// SetPasswordHash stores (or replaces) the bcrypt hash for a user.
func (db *DB) SetPasswordHash(username, hash string) error {
	if _, err := db.exec(
		`INSERT INTO user_credentials (username, hash) VALUES (?, ?)
		 ON CONFLICT(username) DO UPDATE SET hash = excluded.hash`,
		username, hash,
	); err != nil {
		return fmt.Errorf("store: set password hash: %w", err)
	}
	return nil
}

// PasswordHash returns the persisted hash for the user.
func (db *DB) PasswordHash(username string) (string, bool, error) {
	var hash string
	err := db.queryRow(`SELECT hash FROM user_credentials WHERE username = ?`, username).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: password hash: %w", err)
	}
	return hash, true, nil
}
