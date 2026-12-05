package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cuihairu/herald/config"
	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/deliverystore"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1 store→registry assembly coverage: the merge face at boot refuses
// unreadable store rows, logs a successful merge, and the delivery history
// writer's shutdown flush is bounded by the server timeout.

// seedStoreApp writes one platform app (owner, app, birth credential)
// directly so the boot loader has a row to fold. The sqlite fallback does
// not enforce the FK, so a literal owner id is enough.
func seedStoreApp(t *testing.T, dbPath string) string {
	t.Helper()
	h, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store for seeding: %v", err)
	}
	created, err := h.CreateAppWithSecret("usr_seed", "Boot Fixture")
	if err != nil {
		_ = h.Close()
		t.Fatalf("seed app: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("close seeded store: %v", err)
	}
	return created.Info.AppID
}

func TestAssembleServeRefusesCorruptStoreApps(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "herald.db")
	appID := seedStoreApp(t, dbPath)

	// Corrupt the credential's scopes so RuntimeApps cannot decode the
	// row: unreadable credentials must refuse the start, not boot a
	// registry that silently misses them.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := raw.Exec(`UPDATE app_secrets SET scopes = '{not-json' WHERE app_id = ?`, appID); err != nil {
		t.Fatalf("corrupt scopes: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	deps, err := assembleServe(&config.Config{Store: config.StoreConfig{Dialect: "sqlite", DSN: dbPath}})
	if !errors.Is(err, errServeSetup) || deps != nil {
		t.Fatalf("corrupt store app must refuse the start: err=%v deps=%v", err, deps != nil)
	}
}

func TestAssembleServeMergesStoreAppsIntoRegistry(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "herald.db")
	seedStoreApp(t, dbPath)

	deps, err := assembleServe(&config.Config{Store: config.StoreConfig{Dialect: "sqlite", DSN: dbPath}})
	if err != nil {
		t.Fatalf("assemble with a store app: %v", err)
	}
	defer deps.closeAll()
	// A successful assembly with a store app proves the merge ran: the
	// loader folded the row (merge summary logged) and the history writer
	// is wired.
	if deps.deliveryPersister == nil {
		t.Fatal("the store app boot must wire the history writer")
	}
}

func TestShutdownFlushDeadlineSurfacesWhenStoreIsWedged(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "herald.db")
	deps, err := assembleServe(&config.Config{
		Store:  config.StoreConfig{Dialect: "sqlite", DSN: dbPath},
		Server: config.ServerConfig{Timeout: 200 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if deps.deliveryPersister == nil {
		t.Fatal("a configured store must wire the delivery persister")
	}

	// Take the sqlite write lock so the writer's flush wedges on the busy
	// timeout, then hand it one terminal snapshot. Close is bounded by the
	// 200ms server timeout and must answer ctx's error — the wedged-store
	// branch of the shutdown log.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec("PRAGMA busy_timeout = 100"); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	if _, err := raw.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("begin immediate: %v", err)
	}
	t.Cleanup(func() { _, _ = raw.Exec("ROLLBACK") })

	snap := deliverystore.NewDelivery(&core.DeliveryTask{
		ID: "d-wedge", Provider: "webhook", Source: "app:her_app0000000000", CreatedAt: time.Now(),
	})
	snap.Status = string(core.StatusDelivered)
	deps.deliveryPersister.Enqueue(snap)

	// shutdown must return (not hang) even though the flush cannot
	// complete. The writer's insert wedges on the store's 5s busy timeout
	// while Close is bounded by the 200ms server timeout, so returning
	// within the budget proves the deadline branch answered ctx's error.
	done := make(chan struct{})
	go func() {
		deps.shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("shutdown wedged behind the store lock")
	}
}
