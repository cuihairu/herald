package store

import (
	"errors"
	"testing"
)

// APP-M1-04 acceptance: the two-active-key rotation face. The ledger names
// the behaviours to prove: after a rotate the old key still authenticates,
// and a revoke bites on the very next verification (the store-level source
// of an immediate 401).

// mustCreateApp registers an app and hands back its identifier plus the
// plaintext of the birth credential (the key the app was created with,
// which counts as active slot 1 of the 2-key ceiling).
func mustCreateApp(t *testing.T, db *DB) (string, string) {
	t.Helper()
	owner := seedUser(t, db)
	created, err := db.CreateAppWithSecret(owner, "Rotation fixture")
	if err != nil {
		t.Fatalf("CreateAppWithSecret: %v", err)
	}
	return created.Info.AppID, created.Secret
}

func TestCreateAppSecretAddsSecondActiveKey(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, firstSecret := mustCreateApp(t, db)

	second, err := db.CreateAppSecret(appID)
	if err != nil {
		t.Fatalf("CreateAppSecret: %v", err)
	}
	if len(second.Secret) != len(appSecretPrefix)+43 || second.Summary != second.Secret[:8] {
		t.Errorf("minted credential malformed: len=%d summary=%q", len(second.Secret), second.Summary)
	}

	// Both keys authenticate right now: the birth key and the minted one.
	okFirst, err := db.VerifyAppSecret(appID, firstSecret)
	if err != nil {
		t.Fatalf("verify first key: %v", err)
	}
	okSecond, err := db.VerifyAppSecret(appID, second.Secret)
	if err != nil {
		t.Fatalf("verify second key: %v", err)
	}
	if !okFirst || !okSecond {
		t.Errorf("after second mint: first=%v second=%v, want both true", okFirst, okSecond)
	}

	list, err := db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 secrets after the second mint, got %d", len(list))
	}
	for _, s := range list {
		if s.Status != "active" {
			t.Errorf("secret %s status %q, want active", s.ID, s.Status)
		}
	}
}

func TestRotateKeepsOldKeyAuthenticated(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, firstSecret := mustCreateApp(t, db)

	// The birth key holds slot 1, so rotate mints the replacement into
	// slot 2 and the predecessor must keep authenticating.
	rotated, err := db.RotateAppSecret(appID)
	if err != nil {
		t.Fatalf("RotateAppSecret: %v", err)
	}

	okOld, err := db.VerifyAppSecret(appID, firstSecret)
	if err != nil {
		t.Fatalf("verify old key: %v", err)
	}
	okNew, err := db.VerifyAppSecret(appID, rotated.Secret)
	if err != nil {
		t.Fatalf("verify new key: %v", err)
	}
	if !okOld || !okNew {
		t.Errorf("after rotate: old=%v new=%v, want both true (zero-downtime swap)", okOld, okNew)
	}
	list, err := db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	if len(list) != 2 {
		t.Errorf("expected exactly 2 rows after rotate, got %d", len(list))
	}
}

func TestCreateAppSecretEnforcesTwoActiveLimit(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, _ := mustCreateApp(t, db)

	if _, err := db.CreateAppSecret(appID); err != nil {
		t.Fatalf("second mint: %v", err)
	}
	if _, err := db.CreateAppSecret(appID); !errors.Is(err, ErrSecretLimit) {
		t.Fatalf("third mint: expected ErrSecretLimit, got %v", err)
	}
	// Revoking one reopens the slot.
	list, err := db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	if err := db.RevokeAppSecret(appID, list[0].ID); err != nil {
		t.Fatalf("RevokeAppSecret: %v", err)
	}
	if _, err := db.CreateAppSecret(appID); err != nil {
		t.Fatalf("mint after revoke: %v", err)
	}
}

func TestRevokeTakesEffectImmediately(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, firstSecret := mustCreateApp(t, db)

	// Rotate mints the replacement while the birth key stays valid, then
	// the birth key (slot 1) is revoked by id.
	rotated, err := db.RotateAppSecret(appID)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	list, err := db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	var birthID string
	for _, s := range list {
		if s.Summary == firstSecret[:8] {
			birthID = s.ID
		}
	}
	if birthID == "" {
		t.Fatal("could not locate the birth key row to revoke")
	}

	if err := db.RevokeAppSecret(appID, birthID); err != nil {
		t.Fatalf("RevokeAppSecret: %v", err)
	}

	// The revoked key fails on the very next live read; the replacement
	// keeps authenticating.
	okOld, err := db.VerifyAppSecret(appID, firstSecret)
	if err != nil {
		t.Fatalf("verify revoked key: %v", err)
	}
	if okOld {
		t.Error("revoked key still authenticates: revocation must be a live read")
	}
	okNew, err := db.VerifyAppSecret(appID, rotated.Secret)
	if err != nil {
		t.Fatalf("verify surviving key: %v", err)
	}
	if !okNew {
		t.Error("surviving key lost authentication after revoking its neighbour")
	}

	list, err = db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	for _, s := range list {
		if s.ID == birthID {
			if s.Status != "revoked" || s.RevokedAt == nil {
				t.Errorf("revoked secret row wrong: status=%q revoked_at=%v", s.Status, s.RevokedAt)
			}
		}
	}
}

func TestRevokeUnknownOrTwiceReturnsNotFound(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, _ := mustCreateApp(t, db)

	if err := db.RevokeAppSecret(appID, "sec_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: expected ErrNotFound, got %v", err)
	}
	first, err := db.CreateAppSecret(appID)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if err := db.RevokeAppSecret(appID, first.ID); err != nil {
		t.Fatalf("first revoke: %v", err)
	}
	if err := db.RevokeAppSecret(appID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second revoke: expected ErrNotFound, got %v", err)
	}
}

func TestVerifyAppSecretUnknownInputs(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, _ := mustCreateApp(t, db)

	// Uniform negative answers: unknown app, wrong secret, and cross-app
	// use all answer false with no error, so the API layer can emit one
	// indistinguishable 401.
	for _, tc := range []struct {
		name string
		app  string
		sec  string
	}{{"unknown app", "her_nope", "her_sk_x"}, {"wrong secret", appID, "her_sk_wrongwrongwrong"}} {
		ok, err := db.VerifyAppSecret(tc.app, tc.sec)
		if err != nil {
			t.Errorf("%s: unexpected error %v", tc.name, err)
		}
		if ok {
			t.Errorf("%s: expected false", tc.name)
		}
	}
}

func TestCreateAppSecretUnknownAppReturnsNotFound(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	// The sqlite fallback does not enforce the FK, so the mint path must
	// check app existence itself.
	if _, err := db.CreateAppSecret("her_missingapp000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for an unknown app, got %v", err)
	}
}

func TestVerifyTouchesLastUsedAt(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	appID, _ := mustCreateApp(t, db)

	first, err := db.CreateAppSecret(appID)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if _, err := db.VerifyAppSecret(appID, first.Secret); err != nil {
		t.Fatalf("verify: %v", err)
	}
	list, err := db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	var touched *AppSecret
	for _, s := range list {
		if s.ID == first.ID {
			touched = s
		}
	}
	if touched == nil || touched.LastUsedAt == nil {
		t.Fatalf("last_used_at not stamped after a successful verification: %+v", touched)
	}
	if touched.LastUsedAt.Before(touched.CreatedAt) {
		t.Errorf("last_used_at %v predates created_at %v", touched.LastUsedAt, touched.CreatedAt)
	}
}
