package api

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M2-03 acceptance: admin vs regular users on the console face. Two
// registered users each own their apps; the matrix covers approval (admin
// only), listing, detail, creation, rotation, revocation, disable/enable —
// cross-owner reads answer 404 so foreign ids disclose nothing. App token
// scope auth is untouched (asserted last through the registry).
func TestConsoleOwnerIsolation(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = db.Close() }()

	var a *auth.Auth
	env := newTestEnv(t, func(c *Config) {
		c.Console = db
		a = auth.New(&auth.Config{
			Enabled:   true,
			SecretKey: "isolation-secret",
			AdminUser: map[string]string{"admin": "admin-password"},
		})
		c.Auth = a
	})
	a.SetRegistration(auth.RegistrationOpen, db)
	a.SetPasswordStore(db)

	registerAndLogin := func(username string) string {
		code, out := env.do(t, http.MethodPost, "/api/v1/auth/register",
			`{"username":"`+username+`","password":"`+username+`-password"}`, nil)
		if code != http.StatusOK {
			t.Fatalf("register %s: %d (%v)", username, code, out)
		}
		code, out = env.do(t, http.MethodPost, "/api/v1/auth/login",
			`{"username":"`+username+`","password":"`+username+`-password"}`, nil)
		if code != http.StatusOK {
			t.Fatalf("login %s: %d", username, code)
		}
		token, _ := out["token"].(string)
		if token == "" {
			t.Fatalf("login %s: no token", username)
		}
		return token
	}

	admin := loginTokenViaEnv(t, env, "admin", "admin-password")
	alice := registerAndLogin("alice")
	bob := registerAndLogin("bob")

	bearer := func(token string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + token}
	}

	// 1. Creation: alice's owner comes from her login identity; naming
	// somebody else is a 403; the body may omit owner_username entirely.
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Alice App"}`, bearer(alice))
	if code != http.StatusOK {
		t.Fatalf("alice create: %d (%v)", code, out)
	}
	aliceApp := dataOf(t, out)["info"].(map[string]any)["app_id"].(string)

	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Evil","owner_username":"bob"}`, bearer(alice))
	if code != http.StatusForbidden {
		t.Fatalf("alice create for bob: expected 403, got %d (%v)", code, out)
	}

	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Bob App","owner_username":"bob"}`, bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob create: %d (%v)", code, out)
	}
	bobApp := dataOf(t, out)["info"].(map[string]any)["app_id"].(string)
	bobSecret := dataOf(t, out)["secret"].(string)

	// 2. Listing: each regular user sees only their own; admin sees both.
	listAppIDs := func(token string) []string {
		code, out := env.do(t, http.MethodGet, "/api/v1/console/apps", "", bearer(token))
		if code != http.StatusOK {
			t.Fatalf("list: %d (%v)", code, out)
		}
		appsList := dataOf(t, out)["apps"].([]any)
		ids := []string{}
		for _, app := range appsList {
			ids = append(ids, app.(map[string]any)["app_id"].(string))
		}
		return ids
	}
	if got := listAppIDs(alice); len(got) != 1 || got[0] != aliceApp {
		t.Fatalf("alice's list: %v", got)
	}
	if got := listAppIDs(bob); len(got) != 1 || got[0] != bobApp {
		t.Fatalf("bob's list: %v", got)
	}
	if got := listAppIDs(admin); len(got) != 2 {
		t.Fatalf("admin's list should see both: %v", got)
	}

	// 3. Detail: cross-owner read answers 404 (indistinguishable from an
	// unknown id).
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice reads bob's detail: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob reads own detail: %d", code)
	}
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(admin))
	if code != http.StatusOK {
		t.Fatalf("admin reads bob's detail: %d", code)
	}

	// 4. Rotate: alice cannot rotate bob's key; bob can.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/secrets", "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice rotates bob's key: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/secrets", "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob rotates own key: %d", code)
	}

	// 4b. App tokens keep their scope auth: bob's birth credential (still
	// valid — the revocation comes next) drives the registry through the
	// merge loader, untouched by console roles. Asserted before the
	// revocation because same-second created_at ties make the listed
	// order of the two keys arbitrary.
	reg, err := apps.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appplatform.Load(reg, db); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	scopes, ok := reg.Authenticate(bobApp, bobSecret)
	if !ok {
		t.Fatal("bob's birth secret lost registry authentication after the isolation change")
	}
	if !scopes.Allows(apps.ScopeTrigger) {
		t.Errorf("trigger scope lost: %v", scopes.Strings())
	}

	// 5. Revoke: alice cannot revoke bob's key; bob can. The target is
	// whichever key is listed (the birth credential's validity was
	// already proven in 4b).
	code, out = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob detail for secrets: %d", code)
	}
	secrets := dataOf(t, out)["secrets"].([]any)
	var keyID string
	for _, s := range secrets {
		sm := s.(map[string]any)
		if sm["status"] == "active" {
			keyID = sm["id"].(string)
		}
	}
	if keyID == "" {
		t.Fatal("no active secret in bob's detail view")
	}
	code, _ = env.do(t, http.MethodDelete, "/api/v1/console/apps/"+bobApp+"/secrets/"+keyID, "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice revokes bob's key: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodDelete, "/api/v1/console/apps/"+bobApp+"/secrets/"+keyID, "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob revokes own key: %d", code)
	}

	// 6. Disable/enable: alice cannot flip bob's app; admin can.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/disable", "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice disables bob's app: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/disable", "", bearer(admin))
	if code != http.StatusOK {
		t.Fatalf("admin disables bob's app: %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/enable", "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob re-enables own app: %d", code)
	}

	// 7. Global management faces are admin-only: regular users get 403.
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/users", "", bearer(alice))
	if code != http.StatusForbidden {
		t.Fatalf("alice lists approval queue: expected 403, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/users/bob/approve", "", bearer(alice))
	if code != http.StatusForbidden {
		t.Fatalf("alice approves: expected 403, got %d", code)
	}
	// ...and the admin face still works for the admin.
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/users", "", bearer(admin))
	if code != http.StatusOK {
		t.Fatalf("admin lists approval queue: %d", code)
	}

}

// loginTokenViaEnv drives the login endpoint through the real mux.
func loginTokenViaEnv(t *testing.T, env *testEnv, username, password string) string {
	t.Helper()
	_, out := env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"`+username+`","password":"`+password+`"}`, nil)
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatalf("login %s: no token (%v)", username, out)
	}
	return token
}
