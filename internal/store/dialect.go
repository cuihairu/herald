// Dialect-aware store opening: the seam that lets the same storage layer
// run on PostgreSQL (target, per design §3.0) or SQLite (embedded fallback)
// behind one code path.
//
// The legacy Open(path) signature stays as a thin compatibility wrapper so
// every existing call site and test keeps compiling while the rollout of the
// six app-platform tables (users/apps/app_secrets/app_events/app_deliveries/
// cleanup_state, design §3.2) proceeds. New code must call OpenDialect.
package store

import (
	"database/sql"
	"fmt"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib" // postgres driver via database/sql
	_ "modernc.org/sqlite"
)

// Dialect enumerates the supported storage backends.
type Dialect string

const (
	// DialectSQLite is the embedded fallback (zero-config single node).
	DialectSQLite Dialect = "sqlite"
	// DialectPostgres is the target backend (design §3.0: default and
	// recommended; the fleet-standard deployment runs PostgreSQL).
	DialectPostgres Dialect = "postgres"
)

// ParseDialect validates a config-supplied dialect string.
func ParseDialect(raw string) (Dialect, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(DialectSQLite):
		// Empty dialect keeps the legacy zero-config behaviour.
		return DialectSQLite, nil
	case string(DialectPostgres):
		return DialectPostgres, nil
	default:
		return "", fmt.Errorf("store: unknown dialect %q (want sqlite or postgres)", raw)
	}
}

// BackendSQL resolves the backend a config selects, centralising the
// precedence rules (APP-M1-07): the dialect decides the backend, and on
// sqlite the store.dsn path wins over legacyPath (the legacy
// auth.store_path). A dialect of "" or "sqlite" with neither path set is
// not a misconfiguration but "no credential store": the face then stays
// process-local and answers 503, which is the pre-M1 behaviour a
// zero-config deployment expects.
//
// The dialect string is canonicalised here so a config-level trim and the
// open-time parse never disagree. ok is false for a dialect that
// ParseDialect refuses, and for postgres without a DSN.
func BackendSQL(dialect, dsn, legacyPath string) (Dialect, string, bool) {
	d, err := ParseDialect(dialect)
	if err != nil {
		return "", "", false
	}
	if d == DialectPostgres {
		dsn = strings.TrimSpace(dsn)
		// A postgres backend without a DSN has nothing to connect to; the
		// dialect is reported empty too, so a caller cannot pass a
		// half-resolved pair straight into OpenDialect.
		if dsn == "" {
			return "", "", false
		}
		return d, dsn, true
	}
	path := strings.TrimSpace(dsn)
	if path == "" {
		path = strings.TrimSpace(legacyPath)
	}
	if path == "" {
		return "", "", false
	}
	return d, path, true
}

// pgDriver is the postgres driver-name seam (same rationale as sqliteDriver).
var pgDriver = "pgx"

// pgConnector builds the postgres handle. The seam exists so the
// APP-M1-08 concurrency test can open the dialect through a slowed
// driver wrapper and widen the mint transaction's statement window.
var pgConnector = func(dsn string) (*sql.DB, error) {
	return sql.Open(pgDriver, dsn)
}

// postgresDSNNormalize guards against a config dsn missing the pgx driver
// prefix expectations; pgx/stdlib accepts URLs (postgres://…) and keyword
// DSNs ("host=… user=…") alike, so this only rejects empty input.
func postgresDSNNormalize(dsn string) (string, error) {
	if strings.TrimSpace(dsn) == "" {
		return "", fmt.Errorf("store: postgres dialect requires a non-empty dsn")
	}
	return dsn, nil
}

// OpenDialect opens the store on the requested backend and runs the
// dialect-specific migrations.
//
//   - sqlite keeps the legacy tuning: single connection (modernc serializes
//     writes) plus busy_timeout and WAL so concurrent API traffic cannot trip
//     SQLITE_BUSY.
//   - postgres runs a small pool; pgx/stdlib handles pooling via database/sql
//     semantics, so only the pool cap is set here.
func OpenDialect(d Dialect, dsn string) (*DB, error) {
	switch d {
	case DialectSQLite:
		return openSQLite(dsn)
	case DialectPostgres:
		clean, err := postgresDSNNormalize(dsn)
		if err != nil {
			return nil, err
		}
		return openPostgres(clean)
	default:
		return nil, fmt.Errorf("store: unknown dialect %q", d)
	}
}

func openSQLite(path string) (*DB, error) {
	handle, err := sql.Open(sqliteDriver, path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// modernc/sqlite serializes writes per connection; a small pool plus
	// a busy timeout keeps concurrent API traffic from tripping SQLITE_BUSY.
	handle.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
	} {
		if _, err := handle.Exec(pragma); err != nil {
			_ = handle.Close()
			return nil, fmt.Errorf("store: pragma: %w", err)
		}
	}
	db := &DB{sql: handle, dialect: DialectSQLite}
	if err := migrateFunc(DialectSQLite, handle); err != nil {
		_ = handle.Close()
		return nil, err
	}
	return db, nil
}

func openPostgres(dsn string) (*DB, error) {
	handle, err := pgConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open postgres: %w", err)
	}
	// A modest cap: pgx/stdlib pools connections; the gateway's write path
	// is serialized by the app layer (single writer goroutine per store
	// face), so a small pool avoids exhausting Postgres max_connections
	// when several heraldd processes share one cluster.
	handle.SetMaxOpenConns(10)
	db := &DB{sql: handle, dialect: DialectPostgres}
	if err := migrateFunc(DialectPostgres, handle); err != nil {
		_ = handle.Close()
		return nil, err
	}
	return db, nil
}

// SetMaxOpenConns overrides the connection-pool cap after opening. Only a
// positive value applies: zero or negative keeps the dialect defaults
// (sqlite's single serialized writer, postgres' small shared-cluster cap).
func (db *DB) SetMaxOpenConns(n int) {
	if n > 0 {
		db.sql.SetMaxOpenConns(n)
	}
}

// Open is the legacy sqlite entry point kept for existing call sites
// (cmd/heraldd/serve.go and the test suite). It forwards to OpenDialect so
// behaviour stays byte-identical with the pre-split implementation.
func Open(path string) (*DB, error) {
	return OpenDialect(DialectSQLite, path)
}
