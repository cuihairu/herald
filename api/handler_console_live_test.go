package api

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-08 acceptance (sqlite leg): console credential and state changes
// fold into the live registry, so the very next App API request sees them
// — new credentials authenticate, rotation runs both keys in parallel,
// revocation and disable bite without a restart, and the seed app the
// registry was built with stays untouched by console churn.
func TestConsoleMutationLivePropagation(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = db.Close() }()

	reg, err := apps.NewRegistry([]apps.SeedApp{{
		Name:   "seed-app",
		Tokens: []apps.SeedToken{{Secret: "seed-secret", Scopes: []string{"trigger", "query", "config"}}},
	}})
	if err != nil {
		t.Fatalf("seed registry: %v", err)
	}

	var a *auth.Auth
	env := newTestEnv(t, func(c *Config) {
		c.Console = db
		c.Apps = reg
		a = auth.New(&auth.Config{
			Enabled:   true,
			SecretKey: "live-secret",
			AdminUser: map[string]string{"admin": "admin-password"},
		})
		c.Auth = a
	})
	a.SetRegistration(auth.RegistrationOpen, db)
	a.SetPasswordStore(db)
	// Mirror the config admin credential into the store exactly like
	// serve does (APP-M1-07), so the owner resolution resolves "admin".
	if err := a.SeedAdminPasswordStore(db); err != nil {
		t.Fatalf("seed admin credential: %v", err)
	}

	admin := loginTokenViaEnv(t, env, "admin", "admin-password")
	dash := map[string]string{"Authorization": "Bearer " + admin}
	appAuth := func(secret string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + secret}
	}

	show := func(app, secret string) (int, map[string]any) {
		return env.do(t, http.MethodGet, "/api/v1/apps/"+app, "", appAuth(secret))
	}

	// Baseline: the seed app answers through the same registry face.
	if code, out := show("seed-app", "seed-secret"); code != http.StatusOK {
		t.Fatalf("seed app baseline: %d (%v)", code, out)
	}

	// 1. Create: the birth secret authenticates on the next request.
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Live App","owner_username":"admin"}`, dash)
	if code != http.StatusOK {
		t.Fatalf("create: %d (%v)", code, out)
	}
	created := dataOf(t, out)
	appID := created["info"].(map[string]any)["app_id"].(string)
	birth := created["secret"].(string)

	code, out = show(appID, birth)
	if code != http.StatusOK {
		t.Fatalf("birth secret live auth: %d (%v)", code, out)
	}
	if scopes, _ := out["data"].(map[string]any)["scopes"].([]any); len(scopes) != 3 {
		t.Fatalf("birth scopes: %v, want the default three", out["data"])
	}

	// 2. Rotation: the replacement key authenticates immediately and the
	// birth key stays valid until revoked (zero-downtime window).
	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/secrets", "", dash)
	if code != http.StatusOK {
		t.Fatalf("rotate: %d (%v)", code, out)
	}
	minted := dataOf(t, out)
	replacement := minted["secret"].(string)
	if code, _ := show(appID, replacement); code != http.StatusOK {
		t.Fatalf("replacement secret live auth: %d", code)
	}
	if code, _ := show(appID, birth); code != http.StatusOK {
		t.Fatalf("birth secret dropped before revocation: %d", code)
	}

	// 3. Revocation: the birth key is refused on the very next request;
	// the query and delivery faces keep answering for the survivor.
	birthID := ""
	code, out = env.do(t, http.MethodGet, "/api/v1/console/apps/"+appID, "", dash)
	if code != http.StatusOK {
		t.Fatalf("app detail: %d (%v)", code, out)
	}
	for _, s := range dataOf(t, out)["secrets"].([]any) {
		sec := s.(map[string]any)
		if sec["status"] == "active" && sec["summary"] == birth[:8] {
			birthID = sec["id"].(string)
		}
	}
	if birthID == "" {
		t.Fatalf("birth secret not found in detail: %v", out)
	}
	if code, _ := env.do(t, http.MethodDelete,
		"/api/v1/console/apps/"+appID+"/secrets/"+birthID, "", dash); code != http.StatusOK {
		t.Fatalf("revoke birth: %d", code)
	}
	if code, _ := show(appID, birth); code != http.StatusUnauthorized {
		t.Fatalf("revoked birth secret: %d, want 401", code)
	}
	if code, _ := show(appID, replacement); code != http.StatusOK {
		t.Fatalf("survivor after revocation: %d", code)
	}
	if code, out := env.do(t, http.MethodGet, "/api/v1/apps/"+appID+"/deliveries", "", appAuth(replacement)); code != http.StatusOK {
		t.Fatalf("delivery query with survivor: %d (%v)", code, out)
	}

	// 4. Disable/enable: the namespace switch bites on the next request.
	if code, _ := env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/disable", "", dash); code != http.StatusOK {
		t.Fatalf("disable: %d", code)
	}
	if code, _ := show(appID, replacement); code != http.StatusUnauthorized {
		t.Fatalf("disabled app still authenticates: %d, want 401", code)
	}
	if code, _ := env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/enable", "", dash); code != http.StatusOK {
		t.Fatalf("enable: %d", code)
	}
	if code, _ := show(appID, replacement); code != http.StatusOK {
		t.Fatalf("re-enabled app refuses its credential: %d", code)
	}

	// 5. The trigger face separates credentials from configuration:
	// an authenticated caller reaches the dispatch pipeline (which then
	// refuses on missing delivery policy), a wrong secret is a 401.
	evBody := `{"kind":"build.finished","target":"app-x","severity":"info"}`
	if code, _ := env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/events", evBody, appAuth(replacement)); code == http.StatusUnauthorized || code == http.StatusForbidden {
		t.Fatalf("valid secret refused at auth: %d", code)
	}
	if code, _ := env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/events", evBody, appAuth("her_sk_wrongwrongwrongwrongwrongwrongwr")); code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d, want 401", code)
	}

	// 6. Seed compatibility: console churn never touched the config seed.
	if code, out := show("seed-app", "seed-secret"); code != http.StatusOK {
		t.Fatalf("seed app after console churn: %d (%v)", code, out)
	}
	if !reg.Exists("seed-app") || !strings.Contains(reg.Names()[0], "seed-app") && !strings.Contains(reg.Names()[1], "seed-app") {
		t.Fatalf("registry names: %v", reg.Names())
	}
}
