package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// APP-M1-05 acceptance for the runtime mutation face: hash-backed
// namespaces authenticate exactly like seed ones, duplicates refuse, a
// revoked or disabled namespace stops authenticating immediately, and
// concurrent readers never observe a torn map (race detector run).

func hashOf(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func scopesFor(t *testing.T, raw ...string) Scopes {
	t.Helper()
	s, err := NewScopes(raw)
	if err != nil {
		t.Fatalf("NewScopes: %v", err)
	}
	return s
}

func TestAddAppAuthenticatesHashToken(t *testing.T) {
	r, err := NewRegistry([]SeedApp{{
		Name:   "seeded",
		Tokens: []SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	plain := "her_sk_zerodowntime0000000000000000000000000000"
	err = r.AddApp(RuntimeApp{Name: "her_consoleapp00001"}, []HashToken{
		{SecretHash: hashOf(plain), Scopes: scopesFor(t, "trigger", "query")},
	})
	if err != nil {
		t.Fatalf("AddApp: %v", err)
	}

	scopes, ok := r.Authenticate("her_consoleapp00001", plain)
	if !ok {
		t.Fatal("hash-backed credential failed to authenticate")
	}
	if !scopes.Allows(ScopeQuery) {
		t.Errorf("scopes %v lost the query grant", scopes.Strings())
	}
	// Same app, wrong secret: uniform refusal.
	if _, ok := r.Authenticate("her_consoleapp00001", "wrong"); ok {
		t.Error("wrong secret authenticated")
	}
	// The seed app keeps working untouched.
	if _, ok := r.Authenticate("seeded", "seed-secret"); !ok {
		t.Error("seed app broke after a runtime AddApp")
	}
}

func TestAddAppRefusesDuplicates(t *testing.T) {
	r, err := NewRegistry([]SeedApp{{
		Name:   "seeded",
		Tokens: []SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddApp(RuntimeApp{Name: "seeded"}, nil); !errors.Is(err, ErrAppExists) {
		t.Errorf("collision with a config seed: expected ErrAppExists, got %v", err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_x"}, nil); err != nil {
		t.Fatalf("first runtime add: %v", err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_x"}, nil); !errors.Is(err, ErrAppExists) {
		t.Errorf("second runtime add: expected ErrAppExists, got %v", err)
	}
	if err := r.AddApp(RuntimeApp{Name: "bad name!"}, nil); err == nil {
		t.Error("invalid charset accepted")
	}
}

func TestAddTokenExtendsAndRefusesReuse(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_a"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_b"}, nil); err != nil {
		t.Fatal(err)
	}

	first := hashOf("her_sk_first000000000000000000000000000000")
	if err := r.AddToken("her_a", HashToken{SecretHash: first, Scopes: scopesFor(t, "trigger")}); err != nil {
		t.Fatalf("AddToken: %v", err)
	}
	if _, ok := r.Authenticate("her_a", "her_sk_first000000000000000000000000000000"); !ok {
		t.Error("added token does not authenticate")
	}
	if err := r.AddToken("her_a", HashToken{SecretHash: first, Scopes: scopesFor(t, "trigger")}); !errors.Is(err, ErrTokenReuse) {
		t.Errorf("duplicate hash in same app: expected ErrTokenReuse, got %v", err)
	}
	if err := r.AddToken("her_b", HashToken{SecretHash: first, Scopes: scopesFor(t, "trigger")}); !errors.Is(err, ErrTokenReuse) {
		t.Errorf("hash reused across apps: expected ErrTokenReuse, got %v", err)
	}
	if err := r.AddToken("her_missing", HashToken{SecretHash: "aa"}); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("unknown app: expected ErrUnknownApp, got %v", err)
	}
}

func TestRevokeTokenDropsAuthentication(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_a"}, nil); err != nil {
		t.Fatal(err)
	}
	plain := "her_sk_revoke00000000000000000000000000000000"
	if err := r.AddToken("her_a", HashToken{SecretHash: hashOf(plain), Scopes: scopesFor(t, "trigger")}); err != nil {
		t.Fatal(err)
	}
	r.RevokeToken("her_a", hashOf(plain))
	if _, ok := r.Authenticate("her_a", plain); ok {
		t.Error("revoked token still authenticates: revocation must be immediate")
	}
	// Revoking an unknown app or hash is a no-op, not a panic or error.
	r.RevokeToken("her_missing", hashOf("x"))
	r.RevokeToken("her_a", hashOf("never-added"))
	if !r.Exists("her_a") {
		t.Error("revoke must not remove the namespace itself")
	}
}

func TestDisableAppStopsAuthenticationOnly(t *testing.T) {
	r, err := NewRegistry([]SeedApp{{
		Name:   "seeded",
		Tokens: []SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	plain := "her_sk_disabled0000000000000000000000000000000"
	if err := r.AddApp(RuntimeApp{Name: "her_d", Disabled: true}, []HashToken{
		{SecretHash: hashOf(plain), Scopes: scopesFor(t, "trigger")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Authenticate("her_d", plain); ok {
		t.Error("disabled app authenticated at registration")
	}
	if err := r.DisableApp("seeded"); err != nil {
		t.Fatalf("DisableApp: %v", err)
	}
	if _, ok := r.Authenticate("seeded", "seed-secret"); ok {
		t.Error("disabled seed app still authenticates")
	}
	if !r.Exists("seeded") {
		t.Error("disabled app must stay visible to Exists")
	}
	found := false
	for _, n := range r.Names() {
		if n == "seeded" {
			found = true
		}
	}
	if !found {
		t.Error("disabled app must stay visible to Names")
	}
	if err := r.DisableApp("her_missing"); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("unknown app: expected ErrUnknownApp, got %v", err)
	}
}

// TestRuntimeConcurrentReadWrite hammers readers against every mutation
// face; correctness is the race detector staying silent and readers never
// seeing a namespace vanish mid-request.
func TestRuntimeConcurrentReadWrite(t *testing.T) {
	r, err := NewRegistry([]SeedApp{{
		Name:   "seeded",
		Tokens: []SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	const apps = 8
	for i := 0; i < apps; i++ {
		if err := r.AddApp(RuntimeApp{Name: RuntimeTestAppID(i)}, nil); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				r.Authenticate("seeded", "seed-secret")
				r.Names()
				r.Exists("her_0")
			}
		}()
	}
	for i := 0; i < apps; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := RuntimeTestAppID(i)
			hash := hashOf(name + "-secret")
			if err := r.AddToken(name, HashToken{SecretHash: hash, Scopes: scopesFor(t, "query")}); err != nil {
				t.Errorf("AddToken %s: %v", name, err)
				return
			}
			r.Authenticate(name, name+"-secret")
			r.RevokeToken(name, hash)
			if err := r.DisableApp(name); err != nil {
				t.Errorf("DisableApp %s: %v", name, err)
			}
		}(i)
	}
	for i := 0; i < apps; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Duplicate adds must refuse, never corrupt the map.
			_ = r.AddApp(RuntimeApp{Name: RuntimeTestAppID(i)}, nil)
		}(i)
	}
	close(stop)
	wg.Wait()
}

// RuntimeTestAppID builds a charset-valid stand-in appid for tests.
func RuntimeTestAppID(i int) string {
	return fmt.Sprintf("her_%016d", i)
}

// EnableApp returns a disabled namespace to the authentication path
// (APP-M1-08 console enable fold); unknown apps stay an error.
func TestEnableAppRestoresAuthentication(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	plain := "her_sk_enable00000000000000000000000000000000"
	if err := r.AddApp(RuntimeApp{Name: "her_e", Disabled: true}, []HashToken{
		{SecretHash: hashOf(plain), Scopes: scopesFor(t, "trigger")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Authenticate("her_e", plain); ok {
		t.Fatal("disabled app authenticated before enable")
	}
	if err := r.EnableApp("her_e"); err != nil {
		t.Fatalf("EnableApp: %v", err)
	}
	if _, ok := r.Authenticate("her_e", plain); !ok {
		t.Error("enabled app refuses its credential")
	}
	// Re-enable is a no-op, and the unknown name is an error like
	// DisableApp's.
	if err := r.EnableApp("her_e"); err != nil {
		t.Errorf("re-enable: %v", err)
	}
	if err := r.EnableApp("her_missing"); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("unknown app: expected ErrUnknownApp, got %v", err)
	}
}
