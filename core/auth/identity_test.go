package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// APP-M2-03 acceptance for the identity seam: Middleware injects the
// JWT principal (role included), API keys carry the admin role, and
// with auth disabled nothing is injected (operator mode).

// identityProbe captures the injected identity for one request.
func identityProbe(a *Auth, remoteAddr, token, apiKey string) *Identity {
	var id *Identity
	probe := a.Middleware(func(w http.ResponseWriter, r *http.Request) {
		id = IdentityFrom(r)
	})
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.RemoteAddr = remoteAddr
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	probe.ServeHTTP(httptest.NewRecorder(), req)
	return id
}

// loginToken (the shared helper in auth_password_test.go) drives
// HandleLogin and returns the minted JWT.

func TestMiddlewareInjectsJWTIdentity(t *testing.T) {
	a := New(&Config{
		Enabled:   true,
		SecretKey: "identity-secret",
		AdminUser: map[string]string{"admin": "admin-password"},
	})
	us := newMemUserStore()
	a.SetRegistration(RegistrationOpen, us)
	a.SetPasswordStore(us)

	if rec := registerCall(a, "10.10.10.1:1000", `{"username":"user1","password":"user1-password"}`); rec.Code != http.StatusOK {
		t.Fatalf("register: %d", rec.Code)
	}

	adminToken := loginToken(t, a, "admin", "admin-password")
	userToken := loginToken(t, a, "user1", "user1-password")

	admin := identityProbe(a, "10.10.10.10:1000", adminToken, "")
	if admin == nil {
		t.Fatal("admin identity not injected")
	}
	if admin.Username != "admin" || admin.Role != RoleAdmin {
		t.Fatalf("admin identity: got %+v", admin)
	}

	user := identityProbe(a, "10.10.10.10:1000", userToken, "")
	if user == nil {
		t.Fatal("user identity not injected")
	}
	if user.Username != "user1" || user.Role != RoleUser {
		t.Fatalf("user identity: got %+v (want role %s)", user, RoleUser)
	}
}

func TestMiddlewareAPIKeyCarriesAdminRole(t *testing.T) {
	a := New(&Config{
		Enabled:   true,
		SecretKey: "identity-secret",
		APIKeys:   map[string]string{"her_key": "dashboard key"},
	})
	id := identityProbe(a, "10.10.10.10:1000", "", "her_key")
	if id == nil {
		t.Fatal("api key identity not injected")
	}
	if !id.IsAdmin() {
		t.Fatalf("api key identity should be admin, got %+v", id)
	}
}

func TestMiddlewareDisabledLeavesNoIdentity(t *testing.T) {
	// Auth disabled (or unset): withAuth passes through and the nil
	// identity keeps the operator-mode behavior of every existing
	// dashboard surface.
	id := identityProbe(New(&Config{}), "10.10.10.10:1000", "", "")
	if id != nil {
		t.Fatalf("disabled auth should inject nothing, got %+v", id)
	}
	if !id.IsAdmin() {
		t.Fatal("nil identity must read as operator (admin)")
	}
}

func TestRegularUserCannotReachAdminFace(t *testing.T) {
	// The withAdmin gate is one line over IdentityFrom: regular JWTs
	// (role user) fail it, nil and admin pass. Exercised through the
	// same expression.
	for _, tc := range []struct {
		role string
		want bool
	}{
		{RoleAdmin, true},
		{RoleUser, false},
		{"", true}, // nil identity = operator mode
	} {
		got := (&Identity{Role: tc.role}).IsAdmin()
		if tc.role == "" {
			got = (*Identity)(nil).IsAdmin()
		}
		if got != tc.want {
			t.Errorf("role %q: IsAdmin=%v, want %v", tc.role, got, tc.want)
		}
	}
}
