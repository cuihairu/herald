package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// APP-M1-05 acceptance for the registry feed: one row per app, active
// secrets as sha256 hex, revoked secrets excluded, disabled flagged.

func TestRuntimeAppsFeedsRegistryLoader(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	owner := seedUser(t, db)

	created, err := db.CreateAppWithSecret(owner, "Feed fixture")
	if err != nil {
		t.Fatalf("CreateAppWithSecret: %v", err)
	}
	second, err := db.CreateAppSecret(created.Info.AppID)
	if err != nil {
		t.Fatalf("CreateAppSecret: %v", err)
	}

	rows, err := db.RuntimeApps()
	if err != nil {
		t.Fatalf("RuntimeApps: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 app row, got %d", len(rows))
	}
	row := rows[0]
	if row.AppID != created.Info.AppID || row.Disabled {
		t.Errorf("row head wrong: %+v", row.AppID)
	}
	if len(row.Secrets) != 2 {
		t.Fatalf("expected 2 active secrets, got %d", len(row.Secrets))
	}
	hashes := map[string]bool{}
	for _, s := range row.Secrets {
		hashes[s.SecretHash] = true
		if len(s.Scopes) != 3 {
			t.Errorf("secret %s carries %d scopes, want 3", s.SecretHash[:8], len(s.Scopes))
		}
	}
	if !hashes[sha256Hex(created.Secret)] || !hashes[sha256Hex(second.Secret)] {
		t.Error("active secrets not both present as sha256 hex")
	}
	if hashes[sha256Hex(created.Secret)] && len(hashes) != 2 {
		t.Errorf("unexpected extra hashes: %d distinct", len(hashes))
	}

	// A revoked secret drops out of the feed.
	if err := db.RevokeAppSecret(created.Info.AppID, second.ID); err != nil {
		t.Fatalf("RevokeAppSecret: %v", err)
	}
	rows, err = db.RuntimeApps()
	if err != nil {
		t.Fatalf("RuntimeApps: %v", err)
	}
	if len(rows[0].Secrets) != 1 {
		t.Errorf("revoked secret still in the feed: %d secrets", len(rows[0].Secrets))
	}

	// A disabled app keeps loading, flagged.
	if err := db.DisableApp(created.Info.AppID); err != nil {
		t.Fatalf("DisableApp: %v", err)
	}
	rows, err = db.RuntimeApps()
	if err != nil {
		t.Fatalf("RuntimeApps: %v", err)
	}
	if !rows[0].Disabled {
		t.Error("disabled flag lost in the feed")
	}
}

func TestRuntimeAppsFreshStore(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	rows, err := db.RuntimeApps()
	if err != nil {
		t.Fatalf("RuntimeApps: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("fresh store must feed zero apps, got %d", len(rows))
	}
}

func TestDisableAppMarksRow(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	owner := seedUser(t, db)
	created, err := db.CreateAppWithSecret(owner, "Disable fixture")
	if err != nil {
		t.Fatalf("CreateAppWithSecret: %v", err)
	}

	if err := db.DisableApp(created.Info.AppID); err != nil {
		t.Fatalf("DisableApp: %v", err)
	}
	app, err := db.AppByAppID(created.Info.AppID)
	if err != nil {
		t.Fatalf("AppByAppID: %v", err)
	}
	if app.Status != "disabled" {
		t.Errorf("app status %q after disable, want disabled", app.Status)
	}

	// Authentication through the store face refuses a disabled app.
	ok, err := db.VerifyAppSecret(created.Info.AppID, created.Secret)
	if err != nil {
		t.Fatalf("VerifyAppSecret: %v", err)
	}
	if ok {
		t.Error("disabled app still verifies against the store")
	}

	if err := db.EnableApp(created.Info.AppID); err != nil {
		t.Fatalf("EnableApp: %v", err)
	}
	app, err = db.AppByAppID(created.Info.AppID)
	if err != nil {
		t.Fatalf("AppByAppID: %v", err)
	}
	if app.Status != "enabled" {
		t.Errorf("app status %q after enable, want enabled", app.Status)
	}
	if err := db.DisableApp("her_missingapp000000"); err == nil {
		t.Error("disable of an unknown app must fail")
	}
}

// APP-M1-08 store faces: CreatedApp/CreatedAppSecret carry the runtime
// fold inputs (hash + scopes) off the JSON face, and AppSecretHash reads
// the digest the registry keys revocations by.
func TestCreatedAppCarriesRuntimeFoldInputs(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	// defaultScopes must stay the exact JSON twin of defaultScopesJSON.
	pinned, err := json.Marshal(defaultScopes)
	if err != nil {
		t.Fatal(err)
	}
	if string(pinned) != defaultScopesJSON {
		t.Fatalf("defaultScopes %s drifted from defaultScopesJSON %s", pinned, defaultScopesJSON)
	}

	created, err := db.CreateAppWithSecret("usr_fold", "Fold App")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Hash != sha256Hex(created.Secret) {
		t.Errorf("CreatedApp.Hash is not sha256(secret)")
	}
	if len(created.SecretScopes) != 3 {
		t.Errorf("birth secret scopes: %v, want the default three", created.SecretScopes)
	}

	minted, err := db.CreateAppSecret(created.Info.AppID)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if minted.Hash != sha256Hex(minted.Secret) {
		t.Errorf("CreatedAppSecret.Hash is not sha256(secret)")
	}

	hash, err := db.AppSecretHash(created.Info.AppID, minted.ID)
	if err != nil {
		t.Fatalf("AppSecretHash: %v", err)
	}
	if hash != sha256Hex(minted.Secret) {
		t.Errorf("AppSecretHash mismatch: %q", hash[:8])
	}
	if _, err := db.AppSecretHash(created.Info.AppID, "sec_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing secret: expected ErrNotFound, got %v", err)
	}

	// The fold inputs never appear in the JSON response face.
	raw, err := json.Marshal(minted)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), minted.Hash) {
		t.Errorf("hash leaked into the JSON face: %s", raw)
	}
}
