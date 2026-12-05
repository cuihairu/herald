package appplatform

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/internal/store"
)

// Failure arms of the boot merge and the live mirror: unreadable store
// state refuses the merge, a credential hash claimed by a seed refuses the
// row, and the mirror reports store corruption instead of guessing.

func gapsRegistry(t *testing.T) (*apps.Registry, *store.DB, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "herald.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reg, err := apps.NewRegistry(nil)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	return reg, db, dbPath
}

func gapsRaw(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return raw
}

func TestLoadRefusesUnreadableStore(t *testing.T) {
	reg, db, _ := gapsRegistry(t)
	seedGapsApp(t, db, "Unreadable")
	_ = db.Close() // the reader must fail closed, not serve a partial merge
	if _, err := Load(reg, db); err == nil {
		t.Fatal("a dead store must fail the merge, not load an empty registry")
	}
}

func TestLoadRefusesUnconvertibleCredential(t *testing.T) {
	reg, db, dbPath := gapsRegistry(t)
	appID := seedGapsApp(t, db, "Scoped")
	// A scope outside the design vocabulary: the credential cannot become
	// a registry token, so the boot merge refuses instead of loading an
	// app that authenticates nothing it should.
	if _, err := gapsRaw(t, dbPath).Exec(
		`UPDATE app_secrets SET scopes = '["sudo"]' WHERE app_id = ?`, appID,
	); err != nil {
		t.Fatalf("corrupt scopes: %v", err)
	}
	if _, err := Load(reg, db); err == nil {
		t.Fatal("an unconvertible credential must fail the merge")
	}
}

func TestLoadRefusesSeedClaimedHash(t *testing.T) {
	_, db, dbPath := gapsRegistry(t)
	// Seed the registry with one app, then point the store row's
	// credential at the seed's credential: the row cannot enter the
	// registry under another name carrying somebody else's credential.
	reg, err := apps.NewRegistry([]apps.SeedApp{
		{Name: "seeded", Tokens: []apps.SeedToken{{Secret: "seed-plain-secret", Scopes: []string{"trigger"}}}},
	})
	if err != nil {
		t.Fatalf("seed registry: %v", err)
	}
	appID := seedGapsApp(t, db, "Impostor")
	if _, err := gapsRaw(t, dbPath).Exec(
		`UPDATE app_secrets SET secret_hash = 'seed-plain-secret' WHERE app_id = ?`, appID,
	); err != nil {
		t.Fatalf("corrupt hash: %v", err)
	}

	// The seed holds that credential string, so the row's fold is refused
	// as a reuse (a distinct error from the same-name skip) and the merge
	// aborts.
	_, err = Load(reg, db)
	if err == nil || errors.Is(err, apps.ErrAppExists) {
		t.Fatalf("expected a credential-reuse refusal (not a skip), got %v", err)
	}
}

func TestSyncAppReportsStoreCorruption(t *testing.T) {
	t.Run("dead store", func(t *testing.T) {
		reg, db, _ := gapsRegistry(t)
		seedGapsApp(t, db, "Mirror")
		m := NewMirror(reg, db)
		appID := seedGapsApp(t, db, "Second")
		_ = db.Close()
		if err := m.SyncApp(appID); err == nil {
			t.Fatal("the mirror must fail on a dead store, not guess the state")
		}
	})
	t.Run("empty credential hash", func(t *testing.T) {
		reg, db, dbPath := gapsRegistry(t)
		appID := seedGapsApp(t, db, "Empty")
		m := NewMirror(reg, db)
		if err := m.SyncApp(appID); err != nil {
			t.Fatalf("initial sync: %v", err)
		}
		// A second row with an empty hash: the token set cannot sync, the
		// mirror must refuse rather than drop the credential silently.
		if _, err := gapsRaw(t, dbPath).Exec(
			`INSERT INTO app_secrets (id, app_id, secret_hash, summary, scopes, created_at)
			 VALUES ('sec_empty', ?, '', 'her_sk_', '["trigger"]', 1700000000)`, appID,
		); err != nil {
			t.Fatalf("insert empty-hash row: %v", err)
		}
		if err := m.SyncApp(appID); err == nil {
			t.Fatal("an empty credential hash must fail the token sync")
		}
	})
	t.Run("unknown scope vocabulary", func(t *testing.T) {
		reg, db, dbPath := gapsRegistry(t)
		appID := seedGapsApp(t, db, "Scoped")
		m := NewMirror(reg, db)
		if _, err := gapsRaw(t, dbPath).Exec(
			`UPDATE app_secrets SET scopes = '["sudo"]' WHERE app_id = ?`, appID,
		); err != nil {
			t.Fatalf("corrupt scopes: %v", err)
		}
		if err := m.SyncApp(appID); err == nil {
			t.Fatal("a scope outside the vocabulary must fail the token conversion")
		}
	})
}

// seedGapsApp creates one platform app through the store face.
func seedGapsApp(t *testing.T, db *store.DB, name string) string {
	t.Helper()
	created, err := db.CreateAppWithSecret("usr_gaps", name)
	if err != nil {
		t.Fatalf("seed app: %v", err)
	}
	return created.Info.AppID
}
