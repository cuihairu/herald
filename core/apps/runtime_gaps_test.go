package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

// Registry guard arms the happy-path suite leaves dark: a credential hash
// claimed by another namespace, the empty-hash refusal, and revocation
// keeping sibling credentials alive.

func seedHash(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func TestAddAppRefusesHashClaimedByAnotherNamespace(t *testing.T) {
	r, err := NewRegistry([]SeedApp{
		{Name: "seeded", Tokens: []SeedToken{{Secret: "seed-plain", Scopes: []string{"trigger"}}}},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	scopes, err := NewScopes([]string{"trigger"})
	if err != nil {
		t.Fatalf("NewScopes: %v", err)
	}
	// A store app trying to register a credential string the seed already
	// holds must be refused — the credential belongs to the seed's
	// namespace.
	err = r.AddApp(RuntimeApp{Name: "impostor"}, []HashToken{{SecretHash: "seed-plain", Scopes: scopes}})
	if err == nil || errors.Is(err, ErrAppExists) {
		t.Fatalf("expected a credential-reuse refusal, got %v", err)
	}
	// A fresh credential lands fine, proving the refusal was about reuse.
	if err := r.AddApp(RuntimeApp{Name: "honest"}, []HashToken{{SecretHash: seedHash("honest-plain"), Scopes: scopes}}); err != nil {
		t.Fatalf("AddApp with a free hash: %v", err)
	}
}

func TestAddTokenRefusesEmptyHash(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	scopes, _ := NewScopes([]string{"trigger"})
	if err := r.AddApp(RuntimeApp{Name: "app"}, []HashToken{{SecretHash: seedHash("x"), Scopes: scopes}}); err != nil {
		t.Fatalf("AddApp: %v", err)
	}
	if err := r.AddToken("app", HashToken{SecretHash: "", Scopes: scopes}); err == nil {
		t.Fatal("an empty token hash must be refused, not registered as a wildcard")
	}
}

func TestRevokeTokenKeepsSiblingCredentials(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	scopes, _ := NewScopes([]string{"trigger"})
	two := []HashToken{
		{SecretHash: seedHash("key-one"), Scopes: scopes},
		{SecretHash: seedHash("key-two"), Scopes: scopes},
	}
	if err := r.AddApp(RuntimeApp{Name: "app"}, two); err != nil {
		t.Fatalf("AddApp: %v", err)
	}

	// Rotating away key-one must leave key-two authenticating — the
	// keep-while-revoking path of the sweep.
	r.RevokeToken("app", seedHash("key-one"))
	if _, ok := r.Authenticate("app", "key-one"); ok {
		t.Error("revoked key still authenticates")
	}
	if _, ok := r.Authenticate("app", "key-two"); !ok {
		t.Error("sibling key lost authentication when its neighbour was revoked")
	}
}
