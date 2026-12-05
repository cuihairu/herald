package auth

import (
	"encoding/json"
	"errors"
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

// meCall drives HandleMe with a bearer token.
func meCall(a *Auth, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.HandleMe(w, req)
	return w
}

// Storage faults in the credential store must refuse the seed, not boot a
// half-mirrored admin set.
func TestSeedAdminPasswordStoreFaultArms(t *testing.T) {
	a := New(&Config{
		Enabled:    true,
		SecretKey:  "seed-secret",
		AdminUser:  map[string]string{"root": "root-password"},
		LoginBurst: 1000,
	})

	read := &failingPasswordStore{hashErr: errors.New("credential store unreadable")}
	if err := a.SeedAdminPasswordStore(read); err == nil {
		t.Fatal("a failing credential read must refuse the seed")
	}
	write := &failingPasswordStore{}
	if err := a.SeedAdminPasswordStore(write); err == nil {
		t.Fatal("a failing credential write must refuse the seed")
	}
}

// An admin username with no in-memory credential is skipped, not minted:
// the mirror only persists hashes the config actually holds.
func TestSeedAdminPasswordStoreSkipsUnseededAdmin(t *testing.T) {
	a := New(&Config{
		Enabled:    true,
		SecretKey:  "seed-secret",
		AdminUser:  map[string]string{"root": "root-password"},
		LoginBurst: 1000,
	})
	a.adminUsers = append(a.adminUsers, "ghost")

	us := newMemUserStore()
	if err := a.SeedAdminPasswordStore(us); err != nil {
		t.Fatalf("seed with an unseeded admin: %v", err)
	}
	if _, ok, _ := us.PasswordHash("ghost"); ok {
		t.Fatal("an admin without an in-memory credential must not be minted")
	}
}

// The store-login fallback refuses instead of authenticating when the
// credential read fails, the username is unknown, the identity row is
// missing, or the identity lookup errors.
func TestStoreLoginFallbackRefusals(t *testing.T) {
	a1, us := newRegisterAuth(t, RegistrationOpen)
	rec := registerCall(a1, "10.0.0.11", `{"username":"resident","password":"resident-pass"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %q", rec.Code, rec.Body.String())
	}

	a2 := restartedAuth(t, us)
	if code, _ := loginBody(t, loginCall(a2, "nobody", "whatever")); code != http.StatusUnauthorized {
		t.Fatalf("unknown username: %d, want 401", code)
	}

	// Dead credential store: the fallback fails closed.
	a3 := restartedAuth(t, us)
	a3.SetPasswordStore(&failingPasswordStore{hashErr: errors.New("credential store unreadable")})
	if code, _ := loginBody(t, loginCall(a3, "resident", "resident-pass")); code != http.StatusUnauthorized {
		t.Fatalf("failing credential read: %d, want 401", code)
	}

	// Credential without a users row: the fallback cannot mint an
	// identity it cannot resolve.
	us.mu.Lock()
	delete(us.ids, "resident")
	us.mu.Unlock()
	if code, _ := loginBody(t, loginCall(a2, "resident", "resident-pass")); code != http.StatusUnauthorized {
		t.Fatalf("missing users row: %d, want 401", code)
	}

	// Dead identity store: same refusal, different arm.
	a4 := restartedAuth(t, us)
	stub := &stubUserStore{idErr: errors.New("identity store unreadable")}
	stub.hashes = us.hashes
	stub.status = us.status
	stub.ids = us.ids
	a4.SetRegistration(RegistrationOpen, stub)
	a4.SetPasswordStore(stub)
	if code, _ := loginBody(t, loginCall(a4, "resident", "resident-pass")); code != http.StatusUnauthorized {
		t.Fatalf("failing identity lookup: %d, want 401", code)
	}
}

// A store-only account answers /me from its validated claims while the
// users row says active; pending and disabled rows are refused exactly
// like the login gate, from the same row.
func TestStoreOnlyAccountMeFallback(t *testing.T) {
	a1, us := newRegisterAuth(t, RegistrationOpen)
	rec := registerCall(a1, "10.0.0.12", `{"username":"stranger","password":"stranger-pass"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %q", rec.Code, rec.Body.String())
	}

	a2 := restartedAuth(t, us)
	code, out := loginBody(t, loginCall(a2, "stranger", "stranger-pass"))
	if code != http.StatusOK || out.Token == "" {
		t.Fatalf("login: %d %q", code, rec.Body.String())
	}
	token := out.Token

	if me := meCall(a2, token); me.Code != http.StatusOK {
		t.Fatalf("active store account /me: %d %q", me.Code, me.Body.String())
	}

	us.setStatus(t, "stranger", UserStatusPending)
	if me := meCall(a2, token); me.Code != http.StatusForbidden {
		t.Fatalf("pending store account /me: %d %q", me.Code, me.Body.String())
	}

	us.setStatus(t, "stranger", UserStatusDisabled)
	if me := meCall(a2, token); me.Code != http.StatusForbidden {
		t.Fatalf("disabled store account /me: %d %q", me.Code, me.Body.String())
	}
}
