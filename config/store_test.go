package config

import (
	"testing"

	"github.com/cuihairu/herald/internal/store"
)

// validStoreConfig is the Validate() baseline the store checks are added to:
// Default() plus the loopback binds and credentials TestValidate uses, so a
// store failure cannot be shadowed by an unrelated refusal.
func validStoreConfig(t *testing.T) *Config {
	t.Helper()
	cfg := Default()
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.WebSocket.Addr = "127.0.0.1:8081"
	cfg.Auth.Enabled = true
	cfg.Auth.APIKeys["admin"] = "secret"
	return cfg
}

// APP-M1-07: store.dialect / store.dsn are validated at config load, so a
// typo or a half-configured backend answers before the process has built
// its providers rather than after.
func TestValidateStoreDialect(t *testing.T) {
	t.Run("zero value keeps the legacy sqlite backend", func(t *testing.T) {
		cfg := validStoreConfig(t)
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("sqlite is accepted with and without a dsn", func(t *testing.T) {
		for _, dsn := range []string{"", "/tmp/creds.db"} {
			cfg := validStoreConfig(t)
			cfg.Store = StoreConfig{Dialect: "sqlite", DSN: dsn}
			if err := cfg.Validate(); err != nil {
				t.Errorf("dsn %q: expected no error, got %v", dsn, err)
			}
		}
	})

	t.Run("postgres requires a dsn", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.Store = StoreConfig{Dialect: "postgres"}
		err := cfg.Validate()
		if err == nil {
			t.Fatal("expected an error for postgres without store.dsn")
		}
		if got := err.Error(); !containsFold(got, "requires store.dsn") {
			t.Errorf("unexpected message: %v", err)
		}
	})

	t.Run("postgres with a dsn is accepted", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.Store = StoreConfig{
			Dialect: "postgres",
			DSN:     "postgres://postgres:postgres@127.0.0.1:5433/postgres",
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("unknown dialect is refused", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.Store = StoreConfig{Dialect: "mysql", DSN: "mysql://x"}
		err := cfg.Validate()
		if err == nil {
			t.Fatal("expected an error for an unknown dialect")
		}
		if got := err.Error(); !containsFold(got, "store.dialect") {
			t.Errorf("unexpected message: %v", err)
		}
	})

	t.Run("an unresolved dsn reference is refused", func(t *testing.T) {
		t.Setenv("HERALD_STORE_DSN", "")
		cfg := validStoreConfig(t)
		cfg.Store = StoreConfig{Dialect: "postgres", DSN: "$HERALD_STORE_DSN"}
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected an error for an unresolved store.dsn")
		}
	})
}

func TestExpandEnvStoreDSN(t *testing.T) {
	t.Setenv("HERALD_STORE_DSN", "postgres://postgres:postgres@127.0.0.1:5433/postgres")
	cfg := validStoreConfig(t)
	cfg.Store = StoreConfig{Dialect: "postgres", DSN: "$HERALD_STORE_DSN"}
	cfg.ExpandEnv()
	if cfg.Store.DSN != "postgres://postgres:postgres@127.0.0.1:5433/postgres" {
		t.Fatalf("store.dsn not expanded: %q", cfg.Store.DSN)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("expanded config should validate, got %v", err)
	}
}

// The shipped store backend stays the sqlite fallback, so a deployment that
// never sets store.* is unchanged by the new section.
func TestDefaultStoreSectionIsEmpty(t *testing.T) {
	cfg := Default()
	if cfg.Store != (StoreConfig{}) {
		t.Errorf("Default() store section = %+v, want the zero value", cfg.Store)
	}
	if _, _, ok := store.BackendSQL(cfg.Store.Dialect, cfg.Store.DSN, "creds.db"); !ok {
		t.Error("Default() plus auth.store_path should still resolve to a store")
	}
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(s) > 0 && foldEqual(s, sub))
}

func foldEqual(s, sub string) bool {
	if len(s) < len(sub) {
		return false
	}
	for i := 0; i <= len(s)-len(sub); i++ {
		if eqFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

func eqFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
