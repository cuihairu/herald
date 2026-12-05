package store

import (
	"testing"
)

// APP-M1-07: the precedence between store.dialect, store.dsn and the
// legacy auth.store_path lives in BackendSQL, so the table test pins it
// rather than leaving it as prose in serve.go.
func TestBackendSQLPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		dialect     string
		dsn         string
		legacyPath  string
		wantDialect Dialect
		wantDSN     string
		wantOK      bool
	}{
		{
			name:    "empty config keeps the legacy sqlite path",
			dialect: "", dsn: "", legacyPath: "creds.db",
			wantDialect: DialectSQLite, wantDSN: "creds.db", wantOK: true,
		},
		{
			name:    "explicit sqlite still honours store.dsn",
			dialect: "sqlite", dsn: "store.db", legacyPath: "creds.db",
			wantDialect: DialectSQLite, wantDSN: "store.db", wantOK: true,
		},
		{
			name:    "store.dsn wins over auth.store_path",
			dialect: "", dsn: "store.db", legacyPath: "creds.db",
			wantDialect: DialectSQLite, wantDSN: "store.db", wantOK: true,
		},
		{
			name:    "neither path is a misconfiguration but no store",
			dialect: "", dsn: "", legacyPath: "",
			wantDialect: "", wantDSN: "", wantOK: false,
		},
		{
			name:    "postgres uses the DSN as given",
			dialect: "postgres", dsn: "postgres://postgres:postgres@127.0.0.1:5433/postgres", legacyPath: "creds.db",
			wantDialect: DialectPostgres, wantDSN: "postgres://postgres:postgres@127.0.0.1:5433/postgres", wantOK: true,
		},
		{
			name:    "postgres without a DSN is refused",
			dialect: "postgres", dsn: "", legacyPath: "creds.db",
			wantDialect: "", wantDSN: "", wantOK: false,
		},
		{
			name:    "postgres refuses to borrow the sqlite path",
			dialect: "postgres", dsn: "   ", legacyPath: "creds.db",
			wantDialect: "", wantDSN: "", wantOK: false,
		},
		{
			name:    "unknown dialect is refused",
			dialect: "mysql", dsn: "x", legacyPath: "creds.db",
			wantDialect: "", wantDSN: "", wantOK: false,
		},
		{
			name:    "the dialect is trimmed and case-insensitive",
			dialect: "  POSTGRES ", dsn: "postgres://x", legacyPath: "",
			wantDialect: DialectPostgres, wantDSN: "postgres://x", wantOK: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dsn, ok := BackendSQL(tc.dialect, tc.dsn, tc.legacyPath)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if d != tc.wantDialect || dsn != tc.wantDSN {
				t.Fatalf("got (%q, %q), want (%q, %q)", d, dsn, tc.wantDialect, tc.wantDSN)
			}
		})
	}
}

// SetMaxOpenConns only applies a positive cap: 0 and negative values keep
// the dialect's own default pool behaviour.
func TestSetMaxOpenConnsOnlyAppliesPositiveCaps(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	db.SetMaxOpenConns(3)
	if got := db.sql.Stats().MaxOpenConnections; got != 3 {
		t.Fatalf("MaxOpenConns = %d after SetMaxOpenConns(3), want 3", got)
	}
	for _, n := range []int{0, -2} {
		db.SetMaxOpenConns(n)
		if got := db.sql.Stats().MaxOpenConnections; got != 3 {
			t.Fatalf("MaxOpenConns = %d after SetMaxOpenConns(%d), want the previous 3", got, n)
		}
	}
}
