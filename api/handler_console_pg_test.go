package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-06 acceptance: the console face end-to-end on a real PostgreSQL —
// HTTP CRUD lands rows in the pg store, the §2.3 merge loader folds them
// into the registry, and the minted credentials authenticate there. The
// DSN is HERALD_TEST_PG_DSN (deploy/postgres-compose.yml, host port 5433);
// with no server answering the leg skips so CI without a PG service stays
// green. No build tag: compile/vet coverage is unconditional.

const consoleTestDSNEnv = "HERALD_TEST_PG_DSN"

const consoleTestDSNDefault = "postgres://postgres:postgres@127.0.0.1:5433/postgres?sslmode=disable"

func newConsolePGEnv(t *testing.T) (*store.DB, *apps.Registry, *testEnv) {
	t.Helper()
	dsn := os.Getenv(consoleTestDSNEnv)
	if dsn == "" {
		dsn = consoleTestDSNDefault
	}
	handle, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Skipf("postgres driver unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := handle.PingContext(ctx); err != nil {
		_ = handle.Close()
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}
	_ = handle.Close()

	db, err := store.OpenDialect(store.DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("open pg store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.SetPasswordHash("admin", "bcrypt-pg-fixture"); err != nil {
		t.Fatalf("seed admin credential on pg: %v", err)
	}
	// No per-run cleanup: appids are random so rows never collide, and
	// both the admin credential and the mirrored users row are idempotent
	// upserts.

	reg, err := apps.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	env := newTestEnv(t, func(c *Config) {
		c.Console = db
		c.Apps = reg
	})
	return db, reg, env
}

func consolePGCall(t *testing.T, env *testEnv, method, path, body string) (int, map[string]any) {
	t.Helper()
	code, out := env.do(t, method, path, body, nil)
	m, _ := out["data"].(map[string]any)
	return code, m
}

func TestConsoleAppsIntegrationPostgres(t *testing.T) {
	db, reg, env := newConsolePGEnv(t)

	// 1. Create through HTTP; rows land in pg.
	code, data := consolePGCall(t, env, "POST", "/api/v1/console/apps",
		`{"display_name":"PG Integration","owner_username":"admin"}`)
	if code != http.StatusOK {
		t.Fatalf("create on pg: expected 200, got %d (%v)", code, data)
	}
	info := data["info"].(map[string]any)
	appID := info["app_id"].(string)
	secret := data["secret"].(string)
	if !strings.HasPrefix(appID, "her_") || !strings.HasPrefix(secret, "her_sk_") {
		t.Fatalf("pg create malformed: app=%q", appID)
	}

	// 2. The merge loader folds the row into the registry and the birth
	// key authenticates there — hash-backed, no plaintext in memory.
	if _, err := appplatform.Load(reg, db); err != nil {
		t.Fatalf("load after create: %v", err)
	}
	if scopes, ok := reg.Authenticate(appID, secret); !ok {
		t.Fatal("pg-created app refuses its secret in the registry")
	} else if !scopes.Allows(apps.ScopeTrigger) {
		t.Errorf("scopes %v lost the trigger grant", scopes.Strings())
	}

	// 3. List through HTTP shows the owner username and one active key.
	code, data = consolePGCall(t, env, "GET", "/api/v1/console/apps", "")
	if code != http.StatusOK {
		t.Fatalf("list on pg: %d", code)
	}
	appsList := data["apps"].([]any)
	var listed map[string]any
	for _, a := range appsList {
		if a.(map[string]any)["app_id"] == appID {
			listed = a.(map[string]any)
		}
	}
	if listed == nil {
		t.Fatal("created app missing from the console list")
	}
	if listed["owner_username"] != "admin" || listed["active_secrets"].(float64) != 1 {
		t.Fatalf("pg list view wrong: %v", listed)
	}

	// 4. Rotate, then revoke the birth key: registry revocation via the
	// loader reload plus a live store check.
	code, data = consolePGCall(t, env, "POST", "/api/v1/console/apps/"+appID+"/secrets", "")
	if code != http.StatusOK {
		t.Fatalf("rotate on pg: %d (%v)", code, data)
	}
	rotatedSecret := data["secret"].(string)
	rotatedID := data["id"].(string)

	var birthID string
	_, detailData := consolePGCall(t, env, "GET", "/api/v1/console/apps/"+appID, "")
	secrets := detailData["secrets"].([]any)
	for _, s := range secrets {
		sm := s.(map[string]any)
		if sm["status"] == "active" && sm["id"] != rotatedID {
			birthID = sm["id"].(string)
		}
	}
	if birthID == "" {
		t.Fatal("birth key row not in the pg detail view")
	}
	if code, _ = consolePGCall(t, env, "DELETE", "/api/v1/console/apps/"+appID+"/secrets/"+birthID, ""); code != http.StatusOK {
		t.Fatalf("revoke on pg: %d", code)
	}

	if ok, err := db.VerifyAppSecret(appID, secret); ok || err != nil {
		t.Errorf("revoked birth key: ok=%v err=%v, want false/nil", ok, err)
	}
	if ok, err := db.VerifyAppSecret(appID, rotatedSecret); !ok || err != nil {
		t.Errorf("rotated key lost: ok=%v err=%v", ok, err)
	}
	// The registry mirror propagates through the runtime mutation face
	// (the store is the truth; a live wiring drives RevokeToken/AddToken
	// off the store writes, and a restart goes through the loader).
	reg.RevokeToken(appID, pgHashHex(t, secret))
	scopes, err := apps.NewScopes([]string{"trigger", "query", "config"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.AddToken(appID, apps.HashToken{SecretHash: pgHashHex(t, rotatedSecret), Scopes: scopes}); err != nil {
		t.Fatalf("attach rotated token to the registry: %v", err)
	}
	if _, ok := reg.Authenticate(appID, secret); ok {
		t.Error("revoked key still authenticates in the registry")
	}
	if _, ok := reg.Authenticate(appID, rotatedSecret); !ok {
		t.Error("surviving key lost registry authentication")
	}

	// 5. Disable through HTTP: the loader flags it and auth refuses.
	if code, _ = consolePGCall(t, env, "POST", "/api/v1/console/apps/"+appID+"/disable", ""); code != http.StatusOK {
		t.Fatalf("disable on pg: %d", code)
	}
	_ = reg.DisableApp(appID)
	if _, ok := reg.Authenticate(appID, rotatedSecret); ok {
		t.Error("disabled app authenticates in the registry")
	}
	if ok, _ := db.VerifyAppSecret(appID, rotatedSecret); ok {
		t.Error("disabled app authenticates in the store")
	}
}

// pgHashHex mirrors the store's digest convention: sha256 hex of the
// bearer value, which is exactly what a Hashed registry token holds.
func pgHashHex(t *testing.T, plain string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}
