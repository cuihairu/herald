package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-08 acceptance, sqlite leg (always runs; the PostgreSQL leg is
// handler_console_pg_test.go): console credential and app-state changes
// drive the real §13.1 app face over HTTP. Everything below rides the
// real mux — console CRUD, the app-token auth middleware, dispatch — and
// the registry the app face authenticates against is the one the console
// mirror folds into. The restart leg rebuilds the auth surface exactly
// like serve does (fresh registry + §2.3 loader pass) and re-checks every
// settled state.

// legacySeed is the config-seeded app the whole run must not disturb:
// config seeds stay first-class next to console-created apps (design §2.3).
var legacySeed = apps.SeedApp{
	Name:   "legacy-app",
	Tokens: []apps.SeedToken{{Secret: "legacy-plain-secret", Scopes: []string{"trigger", "query", "config"}}},
}

// consoleE2EOpts wires the dispatch face for the console e2e legs: alice
// holds an active email surface plus an alerts subscription, the §6
// policy grades "alerts" urgent, and the app registry is seeded with the
// config app. The built registry comes back so the restart leg can run
// the loader against it. Callers append their Console opt after these.
func consoleE2EOpts(t *testing.T) (*apps.Registry, []func(*Config)) {
	t.Helper()
	relations := audience.NewRegistry()
	surfaces := audience.NewSurfaceRegistry()
	if _, err := surfaces.Activate("alice", "email", "alice@example.com", "test"); err != nil {
		t.Fatalf("activate alice: %v", err)
	}
	if err := relations.Subscribe(audience.Relation{
		AudienceID: "alice", Category: "alerts", Channel: "email",
		Type: audience.RelationSubscription, Source: "test",
	}); err != nil {
		t.Fatalf("subscribe alice: %v", err)
	}
	policy, err := audience.NewDeliveryPolicy(map[string]string{"alerts": "urgent"}, nil, nil, false)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	reg, err := apps.NewRegistry([]apps.SeedApp{legacySeed})
	if err != nil {
		t.Fatalf("seed registry: %v", err)
	}
	return reg, []func(*Config){
		func(c *Config) {
			c.Apps = reg
			c.Delivery = policy
			c.Filter = audience.NewFilter(relations, surfaces)
			c.FeedRelations = relations
			c.FeedSurfaces = surfaces
		},
	}
}

// registerStubEmailProvider gives the dispatch leg a channel to land on.
func registerStubEmailProvider(t *testing.T, e *testEnv) {
	t.Helper()
	if err := e.runtime.RegisterProvider("email", &stubProvider{name: "email", pType: "email"}, true); err != nil {
		t.Fatalf("register provider: %v", err)
	}
}

// newConsoleE2E opens one sqlite store and boots the full env over it.
func newConsoleE2E(t *testing.T) (*store.DB, *testEnv) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SetPasswordHash("admin", "bcrypt-fixture"); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	_, opts := consoleE2EOpts(t)
	opts = append(opts, func(c *Config) { c.Console = db })
	env := newTestEnv(t, opts...)
	registerStubEmailProvider(t, env)
	return db, env
}

// appKey is the bearer header for one app credential.
func appKey(secret string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + secret}
}

// consoleCreate returns the appid and plaintext birth secret.
func consoleCreate(t *testing.T, env *testEnv, displayName string) (string, string) {
	t.Helper()
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps",
		fmt.Sprintf(`{"display_name":%q,"owner_username":"admin"}`, displayName), nil)
	if code != http.StatusOK {
		t.Fatalf("create app: expected 200, got %d (%v)", code, out)
	}
	data := dataOf(t, out)
	appID, _ := data["info"].(map[string]any)["app_id"].(string)
	secret, _ := data["secret"].(string)
	if appID == "" || secret == "" {
		t.Fatalf("create response malformed: %v", data)
	}
	return appID, secret
}

// consoleKeyID derives the secret row id from the plaintext exactly as the
// store does at mint time ("sec_" + sha256 hex prefix), so a specific key
// can be named in revoke calls without depending on list ordering.
func consoleKeyID(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return "sec_" + hex.EncodeToString(sum[:])[:16]
}

// appShow is the credential probe: GET /api/v1/apps/{app} with one bearer.
func appShow(t *testing.T, env *testEnv, appID, secret string) int {
	t.Helper()
	code, _ := env.do(t, http.MethodGet, "/api/v1/apps/"+appID, "", appKey(secret))
	return code
}

// mustAppShow asserts the probe lands on want.
func mustAppShow(t *testing.T, env *testEnv, appID, secret string, want int) {
	t.Helper()
	if code := appShow(t, env, appID, secret); code != want {
		t.Fatalf("app face for %q with a %d-char key: got %d, want %d", appID, len(secret), code, want)
	}
}

// appDispatchProbeSeq keeps every probe's content distinct so the §11
// dedup gate never folds one probe into a previous one.
var appDispatchProbeSeq atomic.Int64

// appDispatch drives the §13.3 trigger face and asserts the dispatch was
// accepted (one audience kept).
func appDispatch(t *testing.T, env *testEnv, appID, secret string) {
	t.Helper()
	body := fmt.Sprintf(`{"category":"alerts","audiences":["alice"],"title":"m1-08","body":"probe-%d"}`,
		appDispatchProbeSeq.Add(1))
	code, out := env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/dispatch", body, appKey(secret))
	if code != http.StatusOK {
		t.Fatalf("dispatch with a %d-char key: expected 200, got %d (%v)", len(secret), code, out)
	}
	dispatched, _ := dataOf(t, out)["dispatched"].([]any)
	if len(dispatched) != 1 {
		t.Fatalf("dispatch kept %d audiences, want 1 (%v)", len(dispatched), out)
	}
}

// activeSecretIDs reads the console detail view for the active key ids.
func activeSecretIDs(t *testing.T, env *testEnv, appID string) []string {
	t.Helper()
	code, out := env.do(t, http.MethodGet, "/api/v1/console/apps/"+appID, "", nil)
	if code != http.StatusOK {
		t.Fatalf("detail: expected 200, got %d (%v)", code, out)
	}
	raw, _ := dataOf(t, out)["secrets"].([]any)
	ids := []string{}
	for _, s := range raw {
		sm := s.(map[string]any)
		if sm["status"] == "active" {
			ids = append(ids, sm["id"].(string))
		}
	}
	return ids
}

// seedAppOK asserts the config-seeded app still authenticates.
func seedAppOK(t *testing.T, env *testEnv) {
	t.Helper()
	mustAppShow(t, env, "legacy-app", "legacy-plain-secret", http.StatusOK)
}

func TestConsoleCredentialChangesReachTheAppFace(t *testing.T) {
	_, env := newConsoleE2E(t)

	// 1. Creation: the minted key sends and queries immediately — the
	// very first app-face requests after the create response, no restart.
	appID, birth := consoleCreate(t, env, "Live App")
	mustAppShow(t, env, appID, birth, http.StatusOK)
	code, out := env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/categories",
		`{"name":"alerts","default_urgency":"urgent"}`, appKey(birth))
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("register category with the fresh key: %d (%v)", code, out)
	}
	appDispatch(t, env, appID, birth)
	code, out = env.do(t, http.MethodGet, "/api/v1/apps/"+appID+"/deliveries", "", appKey(birth))
	if code != http.StatusOK {
		t.Fatalf("delivery query with the fresh key: %d (%v)", code, out)
	}
	if _, ok := dataOf(t, out)["total"]; !ok {
		t.Errorf("delivery query lost its total field: %v", out)
	}
	seedAppOK(t, env)

	// 2. Rotation: the replacement mints while the predecessor keeps
	// authenticating — both keys dispatch (zero-downtime swap step 1).
	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/secrets", "", nil)
	if code != http.StatusOK {
		t.Fatalf("rotate: expected 200, got %d (%v)", code, out)
	}
	replacement, _ := dataOf(t, out)["secret"].(string)
	if replacement == "" || replacement == birth {
		t.Fatalf("rotation did not mint a new credential: %v", out)
	}
	appDispatch(t, env, appID, birth)
	appDispatch(t, env, appID, replacement)

	// 3. Revocation: the predecessor is refused on the very next request;
	// the surviving key rides on.
	if code, _ = env.do(t, http.MethodDelete,
		"/api/v1/console/apps/"+appID+"/secrets/"+consoleKeyID(birth), "", nil); code != http.StatusOK {
		t.Fatalf("revoke the birth key: %d", code)
	}
	mustAppShow(t, env, appID, birth, http.StatusUnauthorized)
	mustAppShow(t, env, appID, replacement, http.StatusOK)
	if ids := activeSecretIDs(t, env, appID); len(ids) != 1 {
		t.Fatalf("active rows after the revoke: %d, want 1", len(ids))
	}

	// 4. Disable/enable: the switch bites on the next request.
	if code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/disable", "", nil); code != http.StatusOK {
		t.Fatalf("disable: %d", code)
	}
	mustAppShow(t, env, appID, replacement, http.StatusUnauthorized)
	if code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/enable", "", nil); code != http.StatusOK {
		t.Fatalf("enable: %d", code)
	}
	mustAppShow(t, env, appID, replacement, http.StatusOK)

	// The config seed rode through the whole lifecycle untouched.
	seedAppOK(t, env)
}

func TestConsoleConcurrentRotationKeepsTwoActiveKeys(t *testing.T) {
	_, env := newConsoleE2E(t)

	appID, birth := consoleCreate(t, env, "Racer")

	// Five racing rotations against one active key: the store serializes
	// the mint transaction (sqlite on its single connection; postgres via
	// the apps row lock, exercised in the pg leg), so exactly one racer
	// wins, every loser gets the 409 conflict, and two keys stay active.
	const racers = 5
	type result struct {
		code   int
		secret string
	}
	results := make([]result, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, out := env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/secrets", "", nil)
			// A conflict answer carries no data payload; decode without
			// the fatal helper — this runs off the test goroutine.
			data, _ := out["data"].(map[string]any)
			secret, _ := data["secret"].(string)
			results[i] = result{code: code, secret: secret}
		}(i)
	}
	wg.Wait()

	winners := 0
	for i, r := range results {
		switch r.code {
		case http.StatusOK:
			winners++
		case http.StatusConflict:
			if r.secret != "" {
				t.Fatalf("loser %d came back with a secret", i)
			}
		default:
			t.Fatalf("racer %d answered %d, want 200 or 409", i, r.code)
		}
	}
	if winners != 1 {
		t.Fatalf("race outcome: %d winners, want exactly 1", winners)
	}

	// Both active keys — the birth key and the winner's — authenticate on
	// the app face, and the store agrees there are exactly two.
	mustAppShow(t, env, appID, birth, http.StatusOK)
	winnerSeen := 0
	for _, r := range results {
		if r.code == http.StatusOK {
			mustAppShow(t, env, appID, r.secret, http.StatusOK)
			winnerSeen++
		}
	}
	if winnerSeen != 1 {
		t.Fatalf("winner probes: %d, want 1", winnerSeen)
	}
	if ids := activeSecretIDs(t, env, appID); len(ids) != 2 {
		t.Fatalf("active rows after the race: %d, want 2", len(ids))
	}
	seedAppOK(t, env)
}

func TestConsoleRestartFoldsTheSameAuthSurface(t *testing.T) {
	db, env := newConsoleE2E(t)

	// Settle every state the restart must preserve: app A with its birth
	// key revoked and the replacement in service, app B left disabled.
	appA, birthA := consoleCreate(t, env, "Restart A")
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps/"+appA+"/secrets", "", nil)
	if code != http.StatusOK {
		t.Fatalf("rotate A: %d (%v)", code, out)
	}
	liveA, _ := dataOf(t, out)["secret"].(string)
	if code, _ = env.do(t, http.MethodDelete,
		"/api/v1/console/apps/"+appA+"/secrets/"+consoleKeyID(birthA), "", nil); code != http.StatusOK {
		t.Fatalf("revoke A: %d", code)
	}
	appB, birthB := consoleCreate(t, env, "Restart B")
	if code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appB+"/disable", "", nil); code != http.StatusOK {
		t.Fatalf("disable B: %d", code)
	}

	// Restart: a fresh registry through the §2.3 loader — exactly what
	// heraldd serve does at boot — over the same store, then a fresh HTTP
	// surface.
	reg2, restartOpts := consoleE2EOpts(t)
	if _, err := appplatform.Load(reg2, db); err != nil {
		t.Fatalf("restart loader pass: %v", err)
	}
	restartOpts = append(restartOpts, func(c *Config) { c.Console = db })
	env2 := newTestEnv(t, restartOpts...)
	registerStubEmailProvider(t, env2)

	mustAppShow(t, env2, appA, birthA, http.StatusUnauthorized) // revoked stays revoked
	mustAppShow(t, env2, appA, liveA, http.StatusOK)
	mustAppShow(t, env2, appB, birthB, http.StatusUnauthorized) // disabled stays shut
	seedAppOK(t, env2)

	// The surviving key keeps full trigger power after the restart. The
	// namespace's category registrations are registry-runtime state (the
	// loader carries credentials only, by design §2.3), so the category is
	// re-confirmed through the config face first — the same call an
	// integrator makes after a real restart.
	code, out = env2.do(t, http.MethodPost, "/api/v1/apps/"+appA+"/categories",
		`{"name":"alerts","default_urgency":"urgent"}`, appKey(liveA))
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("re-register category after restart: %d (%v)", code, out)
	}
	appDispatch(t, env2, appA, liveA)
}
