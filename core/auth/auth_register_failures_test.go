package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Failure-face coverage for the registration endpoint: mode fallbacks, the
// method guard, the store-error mapping (409 vs 500), the in-memory/lost
// registration race, and a failing credential persist.

// stubUserStore is a memUserStore whose CreateUser result is scripted, so
// the store-level UNIQUE authority (which the real store reports from the
// insert, after the in-memory check passed) is testable in isolation.
type stubUserStore struct {
	memUserStore

	mu        sync.Mutex
	createErr error
	statusErr error
	idErr     error
	onCreate  func(username string)
}

func (s *stubUserStore) CreateUser(username, hash, status string) error {
	s.mu.Lock()
	onCreate := s.onCreate
	err := s.createErr
	s.mu.Unlock()
	if onCreate != nil {
		onCreate(username)
	}
	if err != nil {
		return err
	}
	return s.memUserStore.CreateUser(username, hash, status)
}

// UserStatus delegates to the memory table unless a status failure is
// scripted (the login gate's dead-store arm).
func (s *stubUserStore) UserStatus(username string) (string, bool, error) {
	s.mu.Lock()
	err := s.statusErr
	s.mu.Unlock()
	if err != nil {
		return "", false, err
	}
	return s.memUserStore.UserStatus(username)
}

// UserIDByUsername delegates to the memory table unless an id failure is
// scripted (the store-login fallback's dead-store arm).
func (s *stubUserStore) UserIDByUsername(username string) (string, bool, error) {
	s.mu.Lock()
	err := s.idErr
	s.mu.Unlock()
	if err != nil {
		return "", false, err
	}
	return s.memUserStore.UserIDByUsername(username)
}

// failingPasswordStore accepts the hash in memory but refuses to persist;
// hashErr scripts a read failure on top (the store-login fallback's dead
// store arm).
type failingPasswordStore struct {
	memUserStore

	hashErr error
}

func (f *failingPasswordStore) PasswordHash(username string) (string, bool, error) {
	if f.hashErr != nil {
		return "", false, f.hashErr
	}
	return f.memUserStore.PasswordHash(username)
}

func (f *failingPasswordStore) SetPasswordHash(username, hash string) error {
	return errors.New("credential disk unwritable")
}

func TestSetRegistrationUnknownModeFallsBackToOpen(t *testing.T) {
	a, _ := newRegisterAuth(t, RegistrationOpen)
	// The design fixes two modes; anything else is configuration drift and
	// must not flip the endpoint into a third behaviour.
	a.SetRegistration("bogus-mode", newMemUserStore())
	if a.registration != RegistrationOpen {
		t.Fatalf("unknown mode: got %q, want the open default", a.registration)
	}
}

func TestRegisterRejectsNonPost(t *testing.T) {
	a, _ := newRegisterAuth(t, RegistrationOpen)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/register", strings.NewReader(""))
	rec := httptest.NewRecorder()
	a.HandleRegister(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET register: expected 405, got %d", rec.Code)
	}
}

func TestRegisterStoreErrorMapping(t *testing.T) {
	t.Run("store-level username clash answers 409", func(t *testing.T) {
		// The store's UNIQUE authority fires after the in-memory check
		// passed (a duplicate that only exists across restarts); it must
		// surface as the same 409 an in-process clash gets.
		us := &stubUserStore{createErr: errors.Join(ErrUsernameTaken, errors.New("mem: unique"))}
		a := New(&Config{Enabled: true, SecretKey: "register-test-secret", AdminUser: map[string]string{"admin": "pw"}, LoginBurst: 1000})
		a.SetRegistration(RegistrationOpen, us)
		a.SetPasswordStore(us)

		if rec := registerCall(a, "10.9.0.1:1000", `{"username":"zoe","password":"zoe-password"}`); rec.Code != http.StatusConflict {
			t.Fatalf("store clash: expected 409, got %d (%s)", rec.Code, rec.Body.String())
		}
	})
	t.Run("generic store failure answers 500", func(t *testing.T) {
		us := &stubUserStore{createErr: errors.New("disk on fire")}
		a := New(&Config{Enabled: true, SecretKey: "register-test-secret", AdminUser: map[string]string{"admin": "pw"}, LoginBurst: 1000})
		a.SetRegistration(RegistrationOpen, us)
		a.SetPasswordStore(us)

		if rec := registerCall(a, "10.9.0.2:1000", `{"username":"yara","password":"yara-password"}`); rec.Code != http.StatusInternalServerError {
			t.Fatalf("store failure: expected 500, got %d (%s)", rec.Code, rec.Body.String())
		}
	})
}

func TestRegisterLosesInMemoryRaceTo409(t *testing.T) {
	// A concurrent registration of the same name wins between the store
	// insert and the in-memory create; the loser answers 409 and the store
	// row (the authority) stays the winner's. The stub simulates the
	// concurrent winner by seeding the manager mid-request.
	a := New(&Config{Enabled: true, SecretKey: "register-test-secret", AdminUser: map[string]string{"admin": "pw"}, LoginBurst: 1000})
	stub := &stubUserStore{memUserStore: *newMemUserStore()}
	stub.onCreate = func(username string) {
		if err := a.userManager.CreateUserWithHash(username, "$2$racer", RoleAdmin); err != nil {
			t.Errorf("seed concurrent winner: %v", err)
		}
	}
	a.SetRegistration(RegistrationOpen, stub)
	a.SetPasswordStore(stub)

	if rec := registerCall(a, "10.9.1.1:1000", `{"username":"xena","password":"xena-password"}`); rec.Code != http.StatusConflict {
		t.Fatalf("lost race: expected 409, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestRegisterCredentialPersistFailureIs500(t *testing.T) {
	a, _ := newRegisterAuth(t, RegistrationOpen)
	a.SetPasswordStore(&failingPasswordStore{memUserStore: *newMemUserStore()})

	rec := registerCall(a, "10.9.2.1:1000", `{"username":"wren","password":"wren-password"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("persist failure: expected 500, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestLoginWithFailingUserStatusIsUnavailable(t *testing.T) {
	// The login gate reads the registration status before bcrypt; a store
	// that cannot answer must fail the login as unavailable rather than
	// guess the account state.
	a := New(&Config{Enabled: true, SecretKey: "register-test-secret", AdminUser: map[string]string{"admin": "pw"}, LoginBurst: 1000})
	us := &stubUserStore{memUserStore: *newMemUserStore()}
	us.mu.Lock()
	us.statusErr = errors.New("status store down")
	us.mu.Unlock()
	a.SetRegistration(RegistrationOpen, us)

	if err := a.userManager.CreateUser("vena", "$2$hash", RoleUser); err != nil {
		t.Fatalf("seed in-memory account: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"vena","password":"whatever"}`))
	req.RemoteAddr = "10.9.3.1:1000"
	rec := httptest.NewRecorder()
	a.HandleLogin(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("login with a dead status store: expected 500, got %d (%s)", rec.Code, rec.Body.String())
	}
}
