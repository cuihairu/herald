package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// APP-M2-01 acceptance for the auth layer: registration creates the
// account (active under open, pending under approval), the login loop
// closes without a restart, duplicates are refused, and the register
// limiter is keyed by client IP alone.

// memUserStore is an in-memory UserStore/PasswordStore double for the
// registration tests. Duplicate detection mirrors the store's UNIQUE
// authority by returning (a wrapped) ErrUsernameTaken.
type memUserStore struct {
	mu     sync.Mutex
	hashes map[string]string // username -> password hash
	status map[string]string // username -> registration status
	ids    map[string]string // username -> platform user id
}

func newMemUserStore() *memUserStore {
	return &memUserStore{
		hashes: make(map[string]string),
		status: make(map[string]string),
		ids:    make(map[string]string),
	}
}

func (m *memUserStore) CreateUser(username, hash, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.hashes[username]; ok {
		return errors.Join(ErrUsernameTaken, errors.New("mem: duplicate"))
	}
	m.hashes[username] = hash
	m.status[username] = status
	m.ids[username] = "usr_mem_" + username
	return nil
}

func (m *memUserStore) SetPasswordHash(username, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hashes[username] = hash
	return nil
}

func (m *memUserStore) PasswordHash(username string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.hashes[username]
	return h, ok, nil
}

// UserStatus reads the registration status (the login gate seam).
func (m *memUserStore) UserStatus(username string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.status[username]
	return s, ok, nil
}

// UserIDByUsername resolves a stored id (the store-login fallback seam).
func (m *memUserStore) UserIDByUsername(username string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.ids[username]
	return id, ok, nil
}

// setStatus moves a registration status (the approval double).
func (m *memUserStore) setStatus(t *testing.T, username, status string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status[username] = status
}

func newRegisterAuth(t *testing.T, mode string) (*Auth, *memUserStore) {
	t.Helper()
	a := New(&Config{
		Enabled:    true,
		SecretKey:  "register-test-secret",
		AdminUser:  map[string]string{"admin": "admin-password"},
		LoginBurst: 1000,
	})
	us := newMemUserStore()
	a.SetRegistration(mode, us)
	a.SetPasswordStore(us)
	return a, us
}

func registerCall(a *Auth, remoteAddr, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(body))
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	a.HandleRegister(rec, req)
	return rec
}

func TestRegisterOpenCreatesActiveUser(t *testing.T) {
	a, us := newRegisterAuth(t, RegistrationOpen)

	rec := registerCall(a, "10.1.1.1:1000", `{"username":"alice","password":"alice-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response not json: %v", err)
	}
	if out["status"] != "active" {
		t.Fatalf("open mode status: got %v, want active", out["status"])
	}
	if got := us.status["alice"]; got != "active" {
		t.Fatalf("store status: got %q, want active", got)
	}

	// The in-memory manager got the account too, so login closes without
	// a restart (the register→login loop of the M2 acceptance).
	loginBody := `{"username":"alice","password":"alice-password"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(loginBody))
	req.RemoteAddr = "10.1.1.1:1000"
	rec = httptest.NewRecorder()
	a.HandleLogin(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login after register: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestRegisterApprovalMarksPending(t *testing.T) {
	a, us := newRegisterAuth(t, RegistrationApproval)

	rec := registerCall(a, "10.1.1.1:1000", `{"username":"bob","password":"bob-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("response not json: %v", err)
	}
	if out["status"] != "pending" {
		t.Fatalf("approval mode status: got %v, want pending", out["status"])
	}
	if got := us.status["bob"]; got != "pending" {
		t.Fatalf("store status: got %q, want pending", got)
	}
}

func TestRegisterDefaultModeIsOpen(t *testing.T) {
	// SetRegistration("") keeps the design default: open.
	a, us := newRegisterAuth(t, "")
	if a.registration != RegistrationOpen {
		t.Fatalf("empty mode: got %q, want open", a.registration)
	}
	rec := registerCall(a, "10.1.1.1:1000", `{"username":"carol","password":"carol-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d", rec.Code)
	}
	if us.status["carol"] != "active" {
		t.Fatalf("default mode status: got %q, want active", us.status["carol"])
	}
}

func TestRegisterDuplicateRefused(t *testing.T) {
	a, _ := newRegisterAuth(t, RegistrationOpen)

	body := `{"username":"dave","password":"dave-password"}`
	if rec := registerCall(a, "10.1.1.1:1000", body); rec.Code != http.StatusOK {
		t.Fatalf("first register: %d", rec.Code)
	}
	rec := registerCall(a, "10.1.1.2:1000", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate register: expected 409, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Config-seeded admin names are refused before any store write.
	rec = registerCall(a, "10.1.1.3:1000", `{"username":"admin","password":"attacker-password"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("admin name register: expected 409, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestRegisterValidationRefuses(t *testing.T) {
	a, us := newRegisterAuth(t, RegistrationOpen)

	cases := []struct {
		name string
		body string
	}{
		{"empty username", `{"username":"","password":"good-password"}`},
		{"username with space", `{"username":"bad name","password":"good-password"}`},
		{"username too long", `{"username":"` + strings.Repeat("a", 65) + `","password":"good-password"}`},
		{"short password", `{"username":"eve","password":"short"}`},
		{"empty password", `{"username":"eve","password":""}`},
		{"not json", `not-json`},
	}
	for _, tc := range cases {
		rec := registerCall(a, "10.2.2.2:1000", tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
	if len(us.hashes) != 0 {
		t.Errorf("rejected requests wrote store rows: %v", us.hashes)
	}
}

func TestRegisterRateLimitedByIP(t *testing.T) {
	a, _ := newRegisterAuth(t, RegistrationOpen)
	a.registerLimits = newLoginRateLimiter(1.0/60.0, 1) // one attempt, then dry

	body := `{"username":"frank","password":"frank-password"}`
	if rec := registerCall(a, "10.3.3.3:1000", body); rec.Code != http.StatusOK {
		t.Fatalf("first register: %d", rec.Code)
	}
	// Second attempt from the same IP is limited even with a fresh
	// username — the key is the address alone.
	rec := registerCall(a, "10.3.3.3:1000", `{"username":"grace","password":"grace-password"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same-IP register: expected 429, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("expected a Retry-After hint on the 429 response")
	}
	// A different address is not collateral damage.
	rec = registerCall(a, "10.3.3.4:1000", `{"username":"grace","password":"grace-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("other-IP register: expected 200, got %d", rec.Code)
	}
}

func TestRegisterWithoutStoreUnavailable(t *testing.T) {
	a := New(&Config{Enabled: true, AdminUser: map[string]string{"admin": "pw"}})
	// No SetRegistration: no user store wired.
	rec := registerCall(a, "10.4.4.4:1000", `{"username":"henry","password":"henry-password"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("register without store: expected 503, got %d", rec.Code)
	}
}

func TestRegisterUsesHashedCredentials(t *testing.T) {
	a, us := newRegisterAuth(t, RegistrationOpen)
	rec := registerCall(a, "10.5.5.5:1000", `{"username":"ivan","password":"ivan-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d", rec.Code)
	}
	hash := us.hashes["ivan"]
	if hash == "" || hash == "ivan-password" || !strings.HasPrefix(hash, "$2") {
		t.Fatalf("stored credential is not a bcrypt hash: %q", hash)
	}
	// The same digest verifies as a bcrypt hash of the password.
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("ivan-password")); err != nil {
		t.Fatalf("stored hash does not verify: %v", err)
	}
}
