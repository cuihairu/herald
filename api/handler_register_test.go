package api

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M2-01 acceptance (the M2 loop): a self-registered user can log in and
// the issued JWT drives console app creation through the real mux. The
// console routes are withAuth-guarded by default (no auth.Config passed to
// the closure below), so reaching them with the user's own token proves the
// register → login → create-app loop closes.
func TestRegisterToAppLoop(t *testing.T) {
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
			SecretKey: "register-loop-secret",
			AdminUser: map[string]string{"admin": "admin-password"},
		})
		c.Auth = a
	})
	a.SetRegistration(auth.RegistrationOpen, db)
	a.SetPasswordStore(db)

	// 1. Register.
	code, out := env.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"username":"alice","password":"alice-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d (%v)", code, out)
	}
	if out["status"] != "active" {
		t.Fatalf("register status: got %v, want active", out["status"])
	}

	// 2. Log in with the registered credentials (no restart in between).
	code, out = env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"alice","password":"alice-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("login: expected 200, got %d (%v)", code, out)
	}
	token, ok := out["token"].(string)
	if !ok || token == "" {
		t.Fatalf("login token missing: %v", out)
	}

	// 3. The JWT authorizes console app creation for the new user's owner
	// row (EnsureAdminUser resolves alice — the register write minted it).
	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Loop App","owner_username":"alice"}`,
		map[string]string{"Authorization": "Bearer " + token})
	if code != http.StatusOK {
		t.Fatalf("create app: expected 200, got %d (%v)", code, out)
	}
	if data := dataOf(t, out); data["app_id"] == "" || data["secret"] == "" {
		t.Fatalf("create app response malformed: %v", data)
	}

	// 4. A duplicate registration is a 409 even from a different address.
	code, out = env.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"username":"alice","password":"alice-password"}`, nil)
	if code != http.StatusConflict {
		t.Fatalf("duplicate register: expected 409, got %d (%v)", code, out)
	}
}
