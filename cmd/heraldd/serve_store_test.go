package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cuihairu/herald/config"
)

// APP-M1-07: the storage backend the shipped binary runs on is chosen by
// store.dialect / store.dsn, with the legacy auth.store_path as the sqlite
// fallback. The cases run the real assembly so the wiring (not just the
// resolver) is covered: the backend is opened, migrated, and handed to the
// auth face — which the delivery persister being present reports.

func assembleServeStore(t *testing.T, cfg *config.Config) (*serveDeps, error) {
	t.Helper()
	deps, err := assembleServe(cfg)
	if deps == nil {
		return nil, err
	}
	t.Cleanup(deps.closeAll)
	return deps, nil
}

// TestAssembleServeStoreBackend gives every subtest its own TempDir: the
// file-existence assertions compare against fresh paths, so an earlier
// case's sqlite file can never satisfy a later case's mustNotExist.
func TestAssembleServeStoreBackend(t *testing.T) {
	noListen := "postgres://postgres:postgres@127.0.0.1:59999/postgres?connect_timeout=1&sslmode=disable"

	for _, tc := range []struct {
		name    string
		cfg     func(dir string) *config.Config
		wantErr bool
		// wantStore is whether the delivery persister should be wired,
		// which only happens when a credential store opened.
		wantStore bool
		// mustExist / mustNotExist name the sqlite files ("store" for the
		// store.dsn path, "legacy" for auth.store_path) the case proves
		// the backend opened (or refused to open).
		mustExist    string
		mustNotExist string
	}{
		{
			name:      "legacy auth.store_path keeps working",
			cfg:       func(dir string) *config.Config { return &config.Config{Auth: config.AuthConfig{StorePath: filepath.Join(dir, "legacy.db")}} },
			wantStore: true,
			mustExist: "legacy",
		},
		{
			name:      "store.dsn selects the sqlite path",
			cfg:       func(dir string) *config.Config { return &config.Config{Store: config.StoreConfig{DSN: filepath.Join(dir, "store.db")}} },
			wantStore: true,
			mustExist: "store",
		},
		{
			name: "store.dsn wins over auth.store_path",
			cfg: func(dir string) *config.Config {
				return &config.Config{
					Auth:  config.AuthConfig{StorePath: filepath.Join(dir, "legacy.db")},
					Store: config.StoreConfig{Dialect: "sqlite", DSN: filepath.Join(dir, "store.db")},
				}
			},
			wantStore:    true,
			mustExist:    "store",
			mustNotExist: "legacy",
		},
		{
			name:         "postgres is refused when the DSN is unreachable",
			cfg:          func(dir string) *config.Config { return &config.Config{Store: config.StoreConfig{Dialect: "postgres", DSN: noListen}} },
			wantErr:      true,
			mustNotExist: "legacy",
		},
		{
			name:         "no store configured stays process-local",
			cfg:          func(dir string) *config.Config { return &config.Config{} },
			mustNotExist: "legacy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{
				"store":  filepath.Join(dir, "store.db"),
				"legacy": filepath.Join(dir, "legacy.db"),
			}
			deps, err := assembleServeStore(t, tc.cfg(dir))
			if tc.wantErr {
				if err == nil || !errors.Is(err, errServeSetup) {
					t.Fatalf("expected errServeSetup, got err=%v deps=%v", err, deps != nil)
				}
			} else if err != nil {
				t.Fatalf("assembleServe: %v", err)
			}
			if got := deps != nil && deps.deliveryPersister != nil; got != tc.wantStore {
				t.Errorf("store wired = %v, want %v", got, tc.wantStore)
			}
			if tc.mustExist != "" {
				if _, statErr := os.Stat(files[tc.mustExist]); statErr != nil {
					t.Errorf("expected %s to have been created: %v", files[tc.mustExist], statErr)
				}
			}
			if tc.mustNotExist != "" {
				if _, statErr := os.Stat(files[tc.mustNotExist]); !os.IsNotExist(statErr) {
					t.Errorf("did not expect %s to exist", files[tc.mustNotExist])
				}
			}
		})
	}
}
