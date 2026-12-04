package appplatform

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-05 acceptance for the §2.3 merge: config seeds stay first-class,
// store apps load in (hash-backed) unless their key collides with a seed —
// those are refused and reported, never fatal, never overwriting config.

func hashOf(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func newTestRegistry(t *testing.T) *apps.Registry {
	t.Helper()
	r, err := apps.NewRegistry([]apps.SeedApp{{
		Name:   "seeded",
		Tokens: []apps.SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newTestStore(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/apps.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedStoreApp(t *testing.T, db *store.DB) (appID, plain string) {
	t.Helper()
	// The sqlite fallback does not enforce the users FK, so the fixture
	// leans on the public create face alone; owner rows arrive with the
	// M2 register face.
	created, err := db.CreateAppWithSecret("usr_loader", "Loader fixture")
	if err != nil {
		t.Fatal(err)
	}
	return created.Info.AppID, created.Secret
}

func TestLoadMergesStoreAppsIntoRegistry(t *testing.T) {
	reg := newTestRegistry(t)
	db := newTestStore(t)
	appID, plain := seedStoreApp(t, db)

	res, err := Load(reg, db)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Loaded != 1 || len(res.Skipped) != 0 {
		t.Fatalf("load result wrong: %+v", res)
	}

	// The store key (appid) authenticates with its birth secret.
	scopes, ok := reg.Authenticate(appID, plain)
	if !ok {
		t.Fatal("loaded store app refuses its own secret")
	}
	if !scopes.Allows(apps.ScopeTrigger) {
		t.Errorf("scopes %v lost the trigger grant", scopes.Strings())
	}
	// The config seed survives untouched.
	if _, ok := reg.Authenticate("seeded", "seed-secret"); !ok {
		t.Error("seed app broke after the merge")
	}
}

func TestLoadSkipsSeedNameCollisions(t *testing.T) {
	db := newTestStore(t)
	appID, _ := seedStoreApp(t, db)

	// A config seed that took the store app's key: config must win. The
	// seed is built with the store appid as its name, so the store row
	// collides by construction without any raw SQL fixture.
	reg, err := apps.NewRegistry([]apps.SeedApp{{
		Name:   appID,
		Tokens: []apps.SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatalf("seed registry with the store key: %v", err)
	}

	res, err := Load(reg, db)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Loaded != 0 || len(res.Skipped) != 1 || res.Skipped[0] != appID {
		t.Fatalf("load result wrong: %+v", res)
	}
	// The seed keeps its namespace and its own secret wins.
	if _, ok := reg.Authenticate(appID, "seed-secret"); !ok {
		t.Error("config seed lost its namespace to the store row")
	}
}

func TestLoadMarksDisabledApps(t *testing.T) {
	reg := newTestRegistry(t)
	db := newTestStore(t)
	created, err := db.CreateAppWithSecret("usr_loader", "To be disabled")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DisableApp(created.Info.AppID); err != nil {
		t.Fatalf("DisableApp (store): %v", err)
	}

	res, err := Load(reg, db)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Loaded != 1 {
		t.Fatalf("disabled app must still load: %+v", res)
	}
	if !reg.Exists(created.Info.AppID) {
		t.Error("disabled app vanished from the registry")
	}
	if _, ok := reg.Authenticate(created.Info.AppID, created.Secret); ok {
		t.Error("disabled app authenticates after load")
	}
}

func TestLoadOnFreshStore(t *testing.T) {
	reg := newTestRegistry(t)
	db := newTestStore(t)

	res, err := Load(reg, db)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Loaded != 0 || len(res.Skipped) != 0 {
		t.Fatalf("fresh store must load nothing: %+v", res)
	}
}
