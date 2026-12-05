package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cuihairu/herald/core/user"
)

// APP-M1-07: accounts that live only in the persistent store keep working
// across a process restart. The in-memory manager is empty on the "new
// process"; login, rotation and /me must fall back to the store credential
// and the users row.

func loginBody(t *testing.T, rec *httptest.ResponseRecorder) (int, *LoginResponse) {
	t.Helper()
	var out LoginResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("login body: %v %q", err, rec.Body.String())
	}
	return rec.Code, &out
}

func restartedAuth(t *testing.T, us *memUserStore) *Auth {
	t.Helper()
	a := New(&Config{
		Enabled:    true,
		SecretKey:  "register-test-secret",
		AdminUser:  map[string]string{"admin": "admin-password"},
		LoginBurst: 1000,
	})
	a.SetRegistration(RegistrationOpen, us)
	a.SetPasswordStore(us)
	return a
}

func TestStoreLoginSurvivesRestart(t *testing.T) {
	a1, us := newRegisterAuth(t, RegistrationOpen)
	rec := registerCall(a1, "10.0.0.9", `{"username":"walker","password":"walker-pass"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %q", rec.Code, rec.Body.String())
	}

	// New process: same store, empty in-memory manager.
	a2 := restartedAuth(t, us)

	code, out := loginBody(t, loginCall(a2, "walker", "walker-pass"))
	if code != http.StatusOK || out.Token == "" || out.User == nil || out.User.Role != RoleUser {
		t.Fatalf("store login after restart: %d %q (user %+v)", code, rec.Body.String(), out.User)
	}

	// Rotation works for the store-only account and the new password
	// immediately authenticates through the same fallback.
	if err := a2.ChangePassword("walker", "walker-pass", "walker-new"); err != nil {
		t.Fatalf("store rotation: %v", err)
	}
	if code, _ := loginBody(t, loginCall(a2, "walker", "walker-new")); code != http.StatusOK {
		t.Fatalf("login after rotation: %d", code)
	}
	if code, _ := loginBody(t, loginCall(a2, "walker", "walker-pass")); code != http.StatusUnauthorized {
		t.Fatalf("old password still valid: %d, want 401", code)
	}
}

// The fallback must not bypass the registration gate: a pending account
// with a valid password is refused exactly like the in-memory path.
func TestStoreLoginRespectsPendingGate(t *testing.T) {
	a1, us := newRegisterAuth(t, RegistrationApproval)
	rec := registerCall(a1, "10.0.0.10", `{"username":"waiter","password":"waiter-pass"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %q", rec.Code, rec.Body.String())
	}

	a2 := restartedAuth(t, us)

	if code, _ := loginBody(t, loginCall(a2, "waiter", "waiter-pass")); code != http.StatusForbidden {
		t.Fatalf("pending store login: %d, want 403", code)
	}
	us.setStatus(t, "waiter", UserStatusDisabled)
	if code, _ := loginBody(t, loginCall(a2, "waiter", "waiter-pass")); code != http.StatusForbidden {
		t.Fatalf("disabled store login: %d, want 403", code)
	}
}

func TestSeedAdminPasswordStore(t *testing.T) {
	a := New(&Config{
		Enabled:    true,
		SecretKey:  "seed-secret",
		AdminUser:  map[string]string{"root": "root-password"},
		LoginBurst: 1000,
	})
	us := newMemUserStore()

	// First boot: the config credential is mirrored into the store so
	// owner resolution resolves it before any rotation or registration.
	if err := a.SeedAdminPasswordStore(us); err != nil {
		t.Fatalf("seed: %v", err)
	}
	hash, ok, err := us.PasswordHash("root")
	if err != nil || !ok {
		t.Fatalf("seeded hash missing: ok=%v err=%v", ok, err)
	}
	if !user.VerifyPassword(hash, "root-password") {
		t.Fatalf("seeded hash does not verify the config password")
	}

	// Re-seeding is a no-op: the store hash is never clobbered.
	if err := us.SetPasswordHash("root", "$2$rotated-marker"); err != nil {
		t.Fatal(err)
	}
	if err := a.SeedAdminPasswordStore(us); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	if hash, _, _ := us.PasswordHash("root"); hash != "$2$rotated-marker" {
		t.Fatalf("re-seed clobbered the rotated hash: %q", hash)
	}

	// No store wired: a no-op, not an error.
	if err := a.SeedAdminPasswordStore(nil); err != nil {
		t.Fatalf("nil store seed: %v", err)
	}
}
