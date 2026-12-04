package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// APP-M2-02 acceptance for the approval mode: a pending account is refused
// at login with a message that names the reason, approval opens login, and
// row-less accounts (config-seeded admins, whose users row is minted lazily)
// stay unaffected.

func loginCall(a *Auth, username, password string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"username":"`+username+`","password":"`+password+`"}`))
	req.RemoteAddr = "10.6.6.6:1000"
	rec := httptest.NewRecorder()
	a.HandleLogin(rec, req)
	return rec
}

func TestLoginRefusesPendingUserUntilApproved(t *testing.T) {
	a, us := newRegisterAuth(t, RegistrationApproval)

	rec := registerCall(a, "10.6.6.1:1000", `{"username":"jane","password":"jane-password"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	rec = loginCall(a, "jane", "jane-password")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("pending login: expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "pending approval") {
		t.Errorf("pending login message should name the reason: %s", rec.Body.String())
	}

	// Approval opens login — no restart, no re-registration.
	us.setStatus(t, "jane", UserStatusActive)
	if rec = loginCall(a, "jane", "jane-password"); rec.Code != http.StatusOK {
		t.Fatalf("approved login: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestLoginRefusesDisabledUser(t *testing.T) {
	a, us := newRegisterAuth(t, RegistrationOpen)
	if rec := registerCall(a, "10.7.7.1:1000", `{"username":"joe","password":"joe-password"}`); rec.Code != http.StatusOK {
		t.Fatalf("register: %d", rec.Code)
	}
	us.setStatus(t, "joe", UserStatusDisabled)

	rec := loginCall(a, "joe", "joe-password")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled login: expected 403, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "disabled") {
		t.Errorf("disabled login message should name the reason: %s", rec.Body.String())
	}
}

func TestLoginAllowsRowlessUser(t *testing.T) {
	// Config-seeded admins have no users row until their first console
	// operation mints one; the gate must not lock them out.
	a, _ := newRegisterAuth(t, RegistrationOpen)
	if rec := loginCall(a, "admin", "admin-password"); rec.Code != http.StatusOK {
		t.Fatalf("rowless admin login: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
}
