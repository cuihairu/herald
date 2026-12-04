package api

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M2-02 acceptance (approval loop): a registration under approval mode
// is refused at login until an operator approves it through the console
// face; the approval queue lists exactly the pending users.
func TestApproveFlow(t *testing.T) {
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
			SecretKey: "approve-flow-secret",
			AdminUser: map[string]string{"admin": "admin-password"},
		})
		c.Auth = a
	})
	a.SetRegistration(auth.RegistrationApproval, db)
	a.SetPasswordStore(db)

	// Register under approval mode.
	code, _ := env.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"username":"jane","password":"jane-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d", code)
	}

	// Pending login is refused with a reason-named message.
	code, out := env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"jane","password":"jane-password"}`, nil)
	if code != http.StatusForbidden {
		t.Fatalf("pending login: expected 403, got %d (%v)", code, out)
	}

	// The operator queue lists her.
	code, out = env.do(t, http.MethodGet, "/api/v1/console/users", "", map[string]string{
		"Authorization": "Bearer " + adminToken(t, env, a),
	})
	if code != http.StatusOK {
		t.Fatalf("list pending: %d (%v)", code, out)
	}
	users, ok := out["data"].(map[string]any)["users"].([]any)
	if !ok || len(users) != 1 || users[0] != "jane" {
		t.Fatalf("pending queue: got %v (%T)", out["data"], out["data"])
	}

	// Approval opens login.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/users/jane/approve", "", map[string]string{
		"Authorization": "Bearer " + adminToken(t, env, a),
	})
	if code != http.StatusOK {
		t.Fatalf("approve: %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"jane","password":"jane-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("approved login: expected 200, got %d", code)
	}

	// A repeated approval is a no-op success (idempotent), not a 404.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/users/jane/approve", "", map[string]string{
		"Authorization": "Bearer " + adminToken(t, env, a),
	})
	if code != http.StatusOK {
		t.Fatalf("re-approve: expected 200, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"jane","password":"jane-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("login after re-approve: expected 200, got %d", code)
	}

	// Approving an unknown user is a 404, not a silent success.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/users/ghost/approve", "", map[string]string{
		"Authorization": "Bearer " + adminToken(t, env, a),
	})
	if code != http.StatusNotFound {
		t.Fatalf("approve unknown: expected 404, got %d", code)
	}
}

// adminToken logs the config-seeded admin in. Its users row is minted
// lazily by the first console operation, so the approval face exercises
// that path too.
func adminToken(t *testing.T, env *testEnv, a *auth.Auth) string {
	t.Helper()
	_, out := env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"admin","password":"admin-password"}`, nil)
	token, _ := out["token"].(string)
	return token
}
