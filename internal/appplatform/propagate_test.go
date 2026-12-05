package appplatform

import (
	"errors"
	"testing"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-08 acceptance for the runtime mirror: a SyncApp fold after each
// console-shaped store write lands the same registry state a restart's
// loader pass would fold — immediately, without a restart.

func TestMirrorSyncsTheWholeCredentialLifecycle(t *testing.T) {
	reg := newTestRegistry(t)
	db := newTestStore(t)
	m := NewMirror(reg, db)

	// Create: the birth key authenticates right after the fold.
	created, err := db.CreateAppWithSecret("usr_mirror", "Mirror fixture")
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync after create: %v", err)
	}
	scopes, ok := reg.Authenticate(created.Info.AppID, created.Secret)
	if !ok {
		t.Fatal("minted key refuses to authenticate after the fold")
	}
	if !scopes.Allows(apps.ScopeTrigger) || !scopes.Allows(apps.ScopeQuery) || !scopes.Allows(apps.ScopeConfig) {
		t.Errorf("scopes %v lost grants", scopes.Strings())
	}
	// The config seed survives the fold untouched.
	if _, ok := reg.Authenticate("seeded", "seed-secret"); !ok {
		t.Error("seed app broke after a mirror fold")
	}

	// Rotate: both keys live at once (zero-downtime swap step 1).
	rotated, err := db.CreateAppSecret(created.Info.AppID)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync after rotate: %v", err)
	}
	if _, ok := reg.Authenticate(created.Info.AppID, created.Secret); !ok {
		t.Error("predecessor key lost authentication during rotation")
	}
	if _, ok := reg.Authenticate(created.Info.AppID, rotated.Secret); !ok {
		t.Error("replacement key does not authenticate after rotation")
	}

	// Revoke: the predecessor is out on the next check.
	secrets, err := db.ListAppSecrets(created.Info.AppID)
	if err != nil {
		t.Fatalf("list secrets: %v", err)
	}
	var birthID string
	for _, s := range secrets {
		if s.Status == "active" && s.ID != rotated.ID {
			birthID = s.ID
		}
	}
	if birthID == "" {
		t.Fatal("birth key row not found")
	}
	if err := db.RevokeAppSecret(created.Info.AppID, birthID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync after revoke: %v", err)
	}
	if _, ok := reg.Authenticate(created.Info.AppID, created.Secret); ok {
		t.Error("revoked key still authenticates after the fold")
	}
	if _, ok := reg.Authenticate(created.Info.AppID, rotated.Secret); !ok {
		t.Error("surviving key lost authentication after the fold")
	}

	// Disable/enable: the switch flips the registry flag, nothing else.
	if err := db.DisableApp(created.Info.AppID); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync after disable: %v", err)
	}
	if !reg.Exists(created.Info.AppID) {
		t.Error("disabled app vanished from the registry")
	}
	if _, ok := reg.Authenticate(created.Info.AppID, rotated.Secret); ok {
		t.Error("disabled app still authenticates")
	}
	if err := db.EnableApp(created.Info.AppID); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync after enable: %v", err)
	}
	if _, ok := reg.Authenticate(created.Info.AppID, rotated.Secret); !ok {
		t.Error("re-enabled app refuses to authenticate")
	}
}

func TestMirrorFoldMatchesTheRestartFold(t *testing.T) {
	reg := newTestRegistry(t)
	db := newTestStore(t)
	m := NewMirror(reg, db)

	created, err := db.CreateAppWithSecret("usr_mirror", "Parity fixture")
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	rotated, err := db.CreateAppSecret(created.Info.AppID)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("live fold: %v", err)
	}

	// A fresh registry through the loader — exactly what a restart does.
	restart, err := apps.NewRegistry([]apps.SeedApp{{
		Name:   "seeded",
		Tokens: []apps.SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(restart, db); err != nil {
		t.Fatalf("restart fold: %v", err)
	}
	for _, plain := range []string{created.Secret, rotated.Secret} {
		live, liveOK := reg.Authenticate(created.Info.AppID, plain)
		up, upOK := restart.Authenticate(created.Info.AppID, plain)
		if liveOK != upOK {
			t.Errorf("live and restart folds disagree for %q...: %v vs %v", plain[:16], liveOK, upOK)
		}
		if liveOK && live.Strings()[0] != up.Strings()[0] {
			t.Errorf("scopes disagree: %v vs %v", live.Strings(), up.Strings())
		}
	}
}

func TestMirrorLeavesSeedNameCollisionsAlone(t *testing.T) {
	db := newTestStore(t)
	created, err := db.CreateAppWithSecret("usr_mirror", "Collision fixture")
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	// The config seed took the store app's key (design §2.3: config wins).
	reg, err := apps.NewRegistry([]apps.SeedApp{{
		Name:   created.Info.AppID,
		Tokens: []apps.SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatalf("seed the collision: %v", err)
	}
	m := NewMirror(reg, db)

	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync must not fail on a collision: %v", err)
	}
	if _, ok := reg.Authenticate(created.Info.AppID, "seed-secret"); !ok {
		t.Error("the seed lost its namespace to the mirror")
	}
	if _, ok := reg.Authenticate(created.Info.AppID, created.Secret); ok {
		t.Error("the store row's secret leaked into the seed namespace")
	}
	// And the flag stays config-owned: disabling the store row must not
	// disable the seed.
	if err := db.DisableApp(created.Info.AppID); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync after disable: %v", err)
	}
	if _, ok := reg.Authenticate(created.Info.AppID, "seed-secret"); !ok {
		t.Error("the store row's disable flipped the config seed")
	}
}

func TestMirrorRefusesUnusableInputs(t *testing.T) {
	reg := newTestRegistry(t)
	db := newTestStore(t)
	m := NewMirror(reg, db)
	if _, err := db.CreateAppWithSecret("usr_mirror", "Missing fixture"); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncApp("her_nosuchapp000000"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown app: expected ErrNotFound, got %v", err)
	}
	// A namespace holding a revoked-only secret list syncs to token-less.
	created, err := db.CreateAppWithSecret("usr_mirror", "Drain fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatal(err)
	}
	secrets, err := db.ListAppSecrets(created.Info.AppID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if err := db.RevokeAppSecret(created.Info.AppID, s.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("sync an all-revoked app: %v", err)
	}
	if _, ok := reg.Authenticate(created.Info.AppID, "anything"); ok {
		t.Error("all-revoked app still authenticates something")
	}
	// An unwired mirror refuses rather than panicking.
	if err := (*Mirror)(nil).SyncApp("her_x"); err == nil {
		t.Error("nil mirror accepted")
	}
	if err := NewMirror(nil, db).SyncApp("her_x"); err == nil {
		t.Error("mirror without a registry accepted")
	}
}

// APP-M1-11: two API replicas share one store and each keeps its own
// registry. Replica A folds console writes as they land; replica B's
// auth gate folds per request (sync-before-auth), so a mint, rotation,
// revocation or disable/enable that landed at A is honored at B on the
// very next request — without either replica restarting.
func TestStoreAuthoritativeAuthAcrossReplicas(t *testing.T) {
	db := newTestStore(t)
	regA := newTestRegistry(t)
	regB := newTestRegistry(t)
	// A is the console replica; B only ever folds through its auth gate.
	mA := NewMirror(regA, db)
	mB := NewMirror(regB, db)

	created, err := db.CreateAppWithSecret("usr_mirror", "Two replicas")
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	if err := mA.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("A fold after create: %v", err)
	}
	// B has never folded the app; its gate sync picks the row up and the
	// birth key authenticates at once.
	if err := mB.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("B fold after create: %v", err)
	}
	if _, ok := regB.Authenticate(created.Info.AppID, created.Secret); !ok {
		t.Fatal("B refuses a key minted at A after its own fold")
	}

	// Rotate at A; B's next fold admits the replacement and keeps the
	// predecessor until it is revoked.
	rotated, err := db.CreateAppSecret(created.Info.AppID)
	if err != nil {
		t.Fatalf("rotate at A: %v", err)
	}
	if err := mA.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("A fold after rotate: %v", err)
	}
	if err := mB.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("B fold after rotate: %v", err)
	}
	if _, ok := regB.Authenticate(created.Info.AppID, created.Secret); !ok {
		t.Error("B dropped the predecessor mid-rotation")
	}
	if _, ok := regB.Authenticate(created.Info.AppID, rotated.Secret); !ok {
		t.Error("B refuses the replacement key minted at A")
	}

	// Revoke at A; B refuses the dead key on the next request.
	secrets, err := db.ListAppSecrets(created.Info.AppID)
	if err != nil {
		t.Fatalf("list secrets: %v", err)
	}
	for _, s := range secrets {
		if s.Status == "active" && s.ID != rotated.ID {
			if err := db.RevokeAppSecret(created.Info.AppID, s.ID); err != nil {
				t.Fatalf("revoke at A: %v", err)
			}
		}
	}
	if err := mA.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("A fold after revoke: %v", err)
	}
	if err := mB.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("B fold after revoke: %v", err)
	}
	if _, ok := regB.Authenticate(created.Info.AppID, created.Secret); ok {
		t.Error("B still authenticates a key revoked at A")
	}

	// Disable at A; B refuses everything for the app until A re-enables.
	if err := db.DisableApp(created.Info.AppID); err != nil {
		t.Fatalf("disable at A: %v", err)
	}
	if err := mB.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("B fold after disable: %v", err)
	}
	if _, ok := regB.Authenticate(created.Info.AppID, rotated.Secret); ok {
		t.Error("B authenticates a disabled app")
	}
	if err := db.EnableApp(created.Info.AppID); err != nil {
		t.Fatalf("enable at A: %v", err)
	}
	if err := mB.SyncApp(created.Info.AppID); err != nil {
		t.Fatalf("B fold after enable: %v", err)
	}
	if _, ok := regB.Authenticate(created.Info.AppID, rotated.Secret); !ok {
		t.Error("B refuses a re-enabled app")
	}

	// The seed stays registry-only on both replicas: no store row exists,
	// the fold answers ErrNotFound, and the seed credential keeps working.
	if err := mB.SyncApp("seeded"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("seed fold: want ErrNotFound, got %v", err)
	}
	if _, ok := regB.Authenticate("seeded", "seed-secret"); !ok {
		t.Error("B lost its seed credential")
	}
	if _, ok := regB.Authenticate("her_nosuch00000000", "x"); ok {
		t.Error("B authenticated an unknown app")
	}
}
