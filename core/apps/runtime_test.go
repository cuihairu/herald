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
	// EnableApp returns the namespace to the auth path (APP-M1-08: the
	// mirror half of the console enable face); unknown apps refuse.
	if err := r.EnableApp("seeded"); err != nil {
		t.Fatalf("EnableApp: %v", err)
	}
	if _, ok := r.Authenticate("seeded", "seed-secret"); !ok {
		t.Error("re-enabled app refuses to authenticate")
	}
	if err := r.EnableApp("her_missing"); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("EnableApp unknown app: expected ErrUnknownApp, got %v", err)
	}
}

// APP-M1-08: SyncTokens aligns a namespace's credentials with the store's
// active set — rotated keys join, revoked ones drop, and everything the
// app config API hung on the namespace survives the swap.
func TestSyncTokensAlignsToActiveSet(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_x"}, nil); err != nil {
		t.Fatal(err)
	}
	old1 := hashOf("her_sk_oldone000000000000000000000000000000")
	old2 := hashOf("her_sk_oldtwo000000000000000000000000000000")
	if err := r.AddToken("her_x", HashToken{SecretHash: old1, Scopes: scopesFor(t, "trigger")}); err != nil {
		t.Fatal(err)
	}
	if err := r.AddToken("her_x", HashToken{SecretHash: old2, Scopes: scopesFor(t, "query")}); err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterCategory("her_x", "alerts", "urgent"); err != nil {
		t.Fatalf("RegisterCategory: %v", err)
	}

	fresh := hashOf("her_sk_fresh0000000000000000000000000000000")
	// Active set after the store's rotate+revoke: old1 revoked, fresh minted.
	if err := r.SyncTokens("her_x", []HashToken{
		{SecretHash: old2, Scopes: scopesFor(t, "trigger", "query", "config")},
		{SecretHash: fresh, Scopes: scopesFor(t, "trigger", "query", "config")},
	}); err != nil {
		t.Fatalf("SyncTokens: %v", err)
	}
	if _, ok := r.Authenticate("her_x", "her_sk_oldone000000000000000000000000000000"); ok {
		t.Error("revoked key still authenticates after SyncTokens")
	}
	for _, plain := range []string{"her_sk_oldtwo000000000000000000000000000000", "her_sk_fresh0000000000000000000000000000000"} {
		if _, ok := r.Authenticate("her_x", plain); !ok {
			t.Errorf("surviving key %q lost authentication", plain[:16])
		}
	}
	if _, ok := r.CategoryUrgency("her_x", "alerts"); !ok {
		t.Error("category lost in the token swap")
	}

	// The reuse guard still applies to hashes joining from outside.
	if err := r.AddApp(RuntimeApp{Name: "her_y"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTokens("her_y", []HashToken{{SecretHash: fresh, Scopes: scopesFor(t, "trigger")}}); !errors.Is(err, ErrTokenReuse) {
		t.Errorf("foreign hash adopted: expected ErrTokenReuse, got %v", err)
	}
	// Unknown namespace refuses; nil list empties the tokens.
	if err := r.SyncTokens("her_missing", nil); !errors.Is(err, ErrUnknownApp) {
		t.Errorf("unknown app: expected ErrUnknownApp, got %v", err)
	}
	if err := r.SyncTokens("her_y", nil); err != nil {
		t.Fatalf("SyncTokens nil: %v", err)
	}
	if _, ok := r.Authenticate("her_y", "anything"); ok {
		t.Error("emptied namespace still authenticates")
	}
	if err := r.SyncTokens("her_y", []HashToken{{SecretHash: "", Scopes: scopesFor(t, "trigger")}}); err == nil {
		t.Error("empty hash accepted")
	}
}

// APP-M1-08: StoreBacked separates store-minted namespaces from config
// seeds, so the mirror never drives a seed's runtime face on a §2.3 name
// collision.
func TestStoreBackedDistinguishesSeedsFromMints(t *testing.T) {
	r, err := NewRegistry([]SeedApp{{
		Name:   "seeded",
		Tokens: []SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r.StoreBacked("seeded") {
		t.Error("config seed reported as store-backed")
	}
	if r.StoreBacked("her_missing") {
		t.Error("unknown namespace reported as store-backed")
	}
	plain := "her_sk_minted000000000000000000000000000000000"
	if err := r.AddApp(RuntimeApp{Name: "her_minted"}, []HashToken{
		{SecretHash: hashOf(plain), Scopes: scopesFor(t, "trigger")},
	}); err != nil {
		t.Fatal(err)
	}
	if !r.StoreBacked("her_minted") {
		t.Error("hash-backed namespace not reported as store-backed")
	}
	// A token-less namespace is store-shaped: seeds always carry at least
	// one plaintext token, so an empty namespace can only be a loaded
	// store app whose every secret was revoked.
	if err := r.AddApp(RuntimeApp{Name: "her_empty"}, nil); err != nil {
		t.Fatal(err)
	}
	if !r.StoreBacked("her_empty") {
		t.Error("token-less namespace not reported as store-backed")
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

// APP-M1-11: the store-authoritative auth face re-syncs on every request,
// so SyncTokens must treat an identical active set as a no-op — the
// steady state never rebuilds the token slice. A plaintext seed
// namespace never matches a hash fold, and any real drift (hash or
// scope) still swaps.
func TestSyncTokensSameSetIsNoop(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddApp(RuntimeApp{Name: "her_x"}, nil); err != nil {
		t.Fatal(err)
	}
	one := hashOf("her_sk_one00000000000000000000000000000000")
	two := hashOf("her_sk_two00000000000000000000000000000000")
	set := []HashToken{
		{SecretHash: one, Scopes: scopesFor(t, "trigger")},
		{SecretHash: two, Scopes: scopesFor(t, "query")},
	}
	if err := r.SyncTokens("her_x", set); err != nil {
		t.Fatalf("initial fold: %v", err)
	}
	// The identical set is accepted and leaves the namespace working.
	if err := r.SyncTokens("her_x", set); err != nil {
		t.Fatalf("same-set fold: %v", err)
	}
	if _, ok := r.Authenticate("her_x", "her_sk_one00000000000000000000000000000000"); !ok {
		t.Error("same-set fold disturbed authentication")
	}

	// Same hashes, drifted scopes: a real change, not a no-op.
	drifted := []HashToken{
		{SecretHash: one, Scopes: scopesFor(t, "trigger", "query", "config")},
		{SecretHash: two, Scopes: scopesFor(t, "query")},
	}
	if err := r.SyncTokens("her_x", drifted); err != nil {
		t.Fatalf("scope-drift fold: %v", err)
	}
	scopes, ok := r.Authenticate("her_x", "her_sk_one00000000000000000000000000000000")
	if !ok || !scopes.Allows(ScopeConfig) {
		t.Error("scope drift did not land")
	}

	// A plaintext seed namespace never reads as the same set — the fold
	// proceeds to a plain swap (the §2.3 seed guard lives in the mirror's
	// StoreBacked check, tested there), which is what makes the no-op
	// safe for store-backed namespaces only.
	seed, err := NewRegistry([]SeedApp{{
		Name:   "seeded",
		Tokens: []SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.SyncTokens("seeded", set); err != nil {
		t.Fatalf("fold onto a seed namespace: %v", err)
	}
	if _, ok := seed.Authenticate("seeded", "seed-secret"); ok {
		t.Error("seed plaintext still authenticates after the hash swap")
	}
	if _, ok := seed.Authenticate("seeded", "her_sk_one00000000000000000000000000000000"); !ok {
		t.Error("hash key refused after the seed swap")
	}
}

// APP-M1-11: the same-set comparator's refusal arms, exercised directly
// — the SyncTokens-level test only reaches the length arm, because a
// store fold can never carry a false-valued scope and a plaintext seed
// namespace trips the length gate before the per-token loop.
func TestTokensMatchLockedComparatorArms(t *testing.T) {
	one := hashOf("her_sk_cmp000000000000000000000000000000000")
	scopes := scopesFor(t, "trigger", "query")
	cur := []Token{{Secret: one, Hashed: true, Scopes: scopes}}
	if !tokensMatchLocked(cur, []HashToken{{SecretHash: one, Scopes: scopes}}) {
		t.Error("identical set refused")
	}
	if tokensMatchLocked(cur, nil) {
		t.Error("length mismatch passed")
	}
	// A plaintext seed namespace never matches a hash fold.
	plain := []Token{{Secret: "seed-secret", Scopes: scopes}}
	if tokensMatchLocked(plain, []HashToken{{SecretHash: one, Scopes: scopes}}) {
		t.Error("plaintext namespace matched a hash fold")
	}
	if tokensMatchLocked(cur, []HashToken{{SecretHash: hashOf("other"), Scopes: scopes}}) {
		t.Error("unknown hash matched")
	}
	// Equal length, different scope keys.
	if tokensMatchLocked(cur, []HashToken{{SecretHash: one, Scopes: scopesFor(t, "trigger", "config")}}) {
		t.Error("different scope keys matched")
	}
	// Same key set with a drifted value — only constructible directly,
	// NewScopes cannot produce a false entry.
	if scopesEqual(scopes, Scopes{ScopeTrigger: true, ScopeQuery: false}) {
		t.Error("false-valued scope compared equal")
	}
	if !scopesEqual(scopes, Scopes{ScopeQuery: true, ScopeTrigger: true}) {
		t.Error("reordered equal scopes compared unequal")
	}
}
