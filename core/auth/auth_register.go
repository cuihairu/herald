// Self-registration face (APP-M2-01): POST /api/v1/auth/register creates
// a platform user account from a username/password pair. The design (§6/§7)
// fixes the registration mode (open | approval) in the app_platform config
// section and demands a dedicated IP-dimension rate limit so registration
// floods cannot ride the login limiter's budget (or vice versa).
package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cuihairu/herald/core/user"
)

// Registration modes. "open" activates accounts immediately; "approval"
// lands them pending until an administrator approves (APP-M2-02 owns the
// approval face and the pending-login refusal text).
const (
	RegistrationOpen     = "open"
	RegistrationApproval = "approval"
)

// users-table registration statuses. Defined here as the canonical
// spelling; internal/store aliases them so both layers compare the same
// literals. "pending" accounts wait for administrator approval, "disabled"
// accounts were revoked.
const (
	UserStatusActive   = "active"
	UserStatusPending  = "pending"
	UserStatusDisabled = "disabled"
)

// UserStore persists self-registered platform users (the users table from
// design §3.2). Implemented by internal/store; the seam keeps core/auth
// free of the store dependency, same rationale as PasswordStore.
type UserStore interface {
	// CreateUser inserts the account. It must return an error matching
	// ErrUsernameTaken when the username already exists (UNIQUE enforcement
	// is the authority — the in-memory check alone cannot cover restarts).
	CreateUser(username, passwordHash, status string) error
	// UserStatus returns the registration status of the username; ok is
	// false when no users row exists (config-seeded admins get their row
	// lazily on their first console operation). The login gate consults
	// this before running bcrypt so pending accounts are refused cheaply.
	UserStatus(username string) (status string, ok bool, err error)
	// UserIDByUsername resolves the platform user id for JWT claims.
	// The store-backed login fallback (APP-M1-07) needs it: registered
	// accounts live only here after a process restart, so their identity
	// cannot come from the in-memory manager.
	UserIDByUsername(username string) (userID string, ok bool, err error)
}

// ErrUsernameTaken reports a duplicate registration. Defined here so both
// the handler and the store implementation share one sentinel without an
// import cycle (store imports core, never the reverse).
var ErrUsernameTaken = errors.New("username already taken")

// RegisterRequest is a self-registration request.
type RegisterRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// SetRegistration wires the registration face: mode ("" keeps the design
// default "open") plus the platform-user store. A nil store keeps the
// endpoint answering 503 — self-service accounts must survive a restart,
// so memory-only registration is refused instead of being silently lossy.
// Call during startup wiring, before serving (same contract as
// SetPasswordStore).
func (a *Auth) SetRegistration(mode string, us UserStore) {
	switch mode {
	case RegistrationApproval:
	case "", RegistrationOpen:
		mode = RegistrationOpen
	default:
		mode = RegistrationOpen
	}
	a.registration = mode
	a.userStore = us
}

// HandleRegister handles self-registration requests.
//
// Policy (no precedent existed: config-seeded admins carry no password
// rules, but a public endpoint needs one): usernames are 1-64 characters
// of letters/digits/dot/underscore/hyphen; passwords 8-72 bytes (bcrypt's
// input limit caps the upper bound).
func (a *Auth) HandleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a.userStore == nil {
		a.respondError(w, http.StatusServiceUnavailable, "registration is not available")
		return
	}

	var req RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		a.respondError(w, http.StatusBadRequest, "invalid request")
		return
	}

	// Rate limit by client IP alone (§7). The login limiter keys on
	// IP|username because a single victim account must stay loggable from
	// other addresses; registration has no victim account, so keying on
	// the username would hand a rotating-username attacker a fresh bucket
	// per attempt and make the limit meaningless.
	if !a.registerLimits.allow(clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		a.respondError(w, http.StatusTooManyRequests, "too many registration attempts, retry later")
		return
	}

	username := strings.TrimSpace(req.Username)
	if !validUsername(username) {
		a.respondError(w, http.StatusBadRequest, "username must be 1-64 characters of letters, digits, dot, underscore or hyphen")
		return
	}
	if len(req.Password) < 8 || len(req.Password) > 72 {
		a.respondError(w, http.StatusBadRequest, "password must be 8-72 characters")
		return
	}

	// In-process names (config-seeded admins, earlier registrations) are
	// refused before any write — otherwise a request for an admin whose
	// users row is not yet mirrored would mint that row with an attacker
	// chosen password hash.
	if _, err := a.userManager.GetUser(username); err == nil {
		a.respondError(w, http.StatusConflict, "username already taken")
		return
	}

	hash, err := user.HashPassword(req.Password)
	if err != nil {
		a.respondError(w, http.StatusBadRequest, "password not accepted")
		return
	}

	status := "active"
	if a.registration == RegistrationApproval {
		status = "pending"
	}

	if err := a.userStore.CreateUser(username, hash, status); err != nil {
		if errors.Is(err, ErrUsernameTaken) {
			a.respondError(w, http.StatusConflict, "username already taken")
			return
		}
		a.respondError(w, http.StatusInternalServerError, "failed to register")
		return
	}

	// Bring the account live in this process so login works without a
	// restart, then persist the login credential alongside the users row
	// (login reads user_credentials on startup).
	if err := a.userManager.CreateUserWithHash(username, hash, RoleUser); err != nil {
		// Only a concurrent registration of the same name gets here (the
		// store insert already won UNIQUE); the store row is the authority.
		a.respondError(w, http.StatusConflict, "username already taken")
		return
	}
	if a.passwordStore != nil {
		if err := a.passwordStore.SetPasswordHash(username, hash); err != nil {
			a.respondError(w, http.StatusInternalServerError, "failed to persist credential")
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"code":    0,
		"message": "ok",
		"status":  status,
	})
}

// validUsername enforces the registration username charset.
func validUsername(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
