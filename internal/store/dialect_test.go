package store

import (
	"path/filepath"
	"testing"
)

// APP-M1-01: the dialect seam must keep the legacy sqlite behaviour
// byte-identical (every existing test in this package exercises that path
// through Open → OpenDialect) and must open the postgres leg far enough to
// prove wiring: wrong DSN → clean error, not a panic or a hang.

func TestParseDialect(t *testing.T) {
	cases := []struct {
		in   string
		want Dialect
		err  bool
	}{
		{"", DialectSQLite, false},
		{"sqlite", DialectSQLite, false},
		{"SQLite", DialectSQLite, false}, // case-insensitive
		{" postgres ", DialectPostgres, false},
		{"postgres", DialectPostgres, false},
		{"mysql", "", true},
		{"bogus", "", true},
	}
	for _, tc := range cases {
		got, err := ParseDialect(tc.in)
		if tc.err && err == nil {
			t.Errorf("ParseDialect(%q): expected an error, got dialect %q", tc.in, got)
		}
		if !tc.err {
			if err != nil {
				t.Errorf("ParseDialect(%q): unexpected error %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("ParseDialect(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	}
}

func TestOpenDialectSQLiteLegacyParity(t *testing.T) {
	// The compatibility wrapper and the explicit dialect call must produce
	// equally usable stores (migrations ran: api_keys table exists).
	path := filepath.Join(t.TempDir(), "parity.db")
	viaLegacy, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = viaLegacy.Close() }()
	if _, err := viaLegacy.CreateAPIKey("parity-legacy"); err != nil {
		t.Fatalf("CreateAPIKey via legacy Open: %v", err)
	}

	viaDialect, err := OpenDialect(DialectSQLite, filepath.Join(t.TempDir(), "dialect.db"))
	if err != nil {
		t.Fatalf("OpenDialect(sqlite): %v", err)
	}
	defer func() { _ = viaDialect.Close() }()
	if _, err := viaDialect.CreateAPIKey("parity-dialect"); err != nil {
		t.Fatalf("CreateAPIKey via OpenDialect: %v", err)
	}
}

func TestOpenDialectPostgresRejectsEmptyDSN(t *testing.T) {
	if _, err := OpenDialect(DialectPostgres, "   "); err == nil {
		t.Fatal("expected an error for an empty postgres dsn")
	}
}

func TestOpenDialectPostgresRejectsUnknownDriver(t *testing.T) {
	restore := pgDriver
	pgDriver = "bogus-pg-driver"
	defer func() { pgDriver = restore }()

	if _, err := OpenDialect(DialectPostgres, "postgres://localhost:1/nope"); err == nil {
		t.Fatal("expected an error for an unknown postgres driver")
	}
}

func TestOpenDialectUnknown(t *testing.T) {
	if _, err := OpenDialect(Dialect("mysql"), "anything"); err == nil {
		t.Fatal("expected an error for an unsupported dialect")
	}
}
