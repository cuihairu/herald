// Console app CRUD (APP-M1-06): /api/v1/console/apps for operators.
// Every endpoint rides the dashboard auth gate (the owner-facing
// authorization until the M2-03 JWT owner-isolation middleware lands);
// creation reuses an existing dashboard admin username as the owner —
// no parallel identity registry, and an unknown username is a 422.
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// Runtime fold (APP-M1-08): every console mutation below also lands in
// the running §13.1 registry so the change takes effect on the next App
// API request, no restart. All folds are best-effort: the store write
// already committed and the response must reflect it — a nil registry
// (app auth face off) and ErrUnknownApp/ErrAppExists (pre-restart store
// rows the loader skipped, seed-collision names) are expected no-ops,
// and the startup loader fold remains the authority for everything else.

func (h *Handler) foldNewApp(created *store.CreatedApp) {
	if h.appRegistry == nil {
		return
	}
	scopes, err := apps.NewScopes(created.SecretScopes)
	if err != nil {
		return
	}
	_ = h.appRegistry.AddApp(apps.RuntimeApp{Name: created.Info.AppID},
		[]apps.HashToken{{SecretHash: created.Hash, Scopes: scopes}})
}

func (h *Handler) foldAppSecret(appID string, minted *store.CreatedAppSecret) {
	if h.appRegistry == nil {
		return
	}
	scopes, err := apps.NewScopes(minted.SecretScopes)
	if err != nil {
		return
	}
	_ = h.appRegistry.AddToken(appID, apps.HashToken{SecretHash: minted.Hash, Scopes: scopes})
}

func (h *Handler) foldAppRevoke(appID, secretHash string) {
	if h.appRegistry == nil {
		return
	}
	h.appRegistry.RevokeToken(appID, secretHash)
}

func (h *Handler) foldAppStatus(appID string, disabled bool) {
	if h.appRegistry == nil {
		return
	}
	if disabled {
		_ = h.appRegistry.DisableApp(appID)
		return
	}
	_ = h.appRegistry.EnableApp(appID)
}

// consoleCaller resolves the caller of an owner-scoped face. admin=true
// covers admin JWTs, API keys, and the auth-disabled operator mode (the
// middleware injects no identity then). A regular caller is anchored to
// its users-row id; a missing row denies — nothing can own anything.
func (h *Handler) consoleCaller(r *http.Request) (admin bool, userID string, ok bool) {
	if h.consoleDB == nil {
		return false, "", false
	}
	id := auth.IdentityFrom(r)
	if id.IsAdmin() {
		return true, "", true
	}
	uid, found, err := h.consoleDB.UserIDByUsername(id.Username)
	if err != nil || !found {
		return false, "", false
	}
	return false, uid, true
}

// consoleAppForCaller loads one app and enforces owner scoping: a regular
// caller requesting somebody else's app gets the same 404 an unknown id
// gets, so foreign app ids disclose nothing.
func (h *Handler) consoleAppForCaller(w http.ResponseWriter, r *http.Request, appID string) (*store.App, bool) {
	app, err := h.consoleDB.AppByAppID(appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "app not found: "+appID)
		} else {
			h.respondError(w, http.StatusInternalServerError, "failed to load app")
		}
		return nil, false
	}
	admin, userID, ok := h.consoleCaller(r)
	if !ok || (!admin && app.OwnerUserID != userID) {
		h.respondError(w, http.StatusNotFound, "app not found: "+appID)
		return nil, false
	}
	return app, true
}

// SetConsoleStore wires the store behind the console app face. Nil (the
// zero state) keeps the face closed with 503s.
func (h *Handler) SetConsoleStore(db *store.DB) {
	h.consoleDB = db
}

// HandleConsoleApps handles the collection face (GET/POST /api/v1/console/apps).
func (h *Handler) HandleConsoleApps(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.consoleListApps(w, r)
	case http.MethodPost:
		h.consoleCreateApp(w, r)
	default:
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) consoleListApps(w http.ResponseWriter, r *http.Request) {
	// Owner scoping (APP-M2-03): regular users list only their own apps;
	// admins and the auth-disabled mode see everything.
	admin, userID, ok := h.consoleCaller(r)
	var apps []*store.ConsoleApp
	if !ok {
		// A regular caller without a users row owns nothing.
		apps = []*store.ConsoleApp{}
	} else {
		var err error
		if admin {
			apps, err = h.consoleDB.ConsoleApps()
		} else {
			apps, err = h.consoleDB.ConsoleAppsForOwner(userID)
		}
		if err != nil {
			h.respondError(w, http.StatusInternalServerError, "failed to list apps")
			return
		}
	}
	h.respondJSON(w, &Response{
		Code:    0,
		Message: "ok",
		Data:    map[string]interface{}{"apps": apps, "count": len(apps)},
	})
}

func (h *Handler) consoleCreateApp(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DisplayName   string `json:"display_name"`
		OwnerUsername string `json:"owner_username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if strings.TrimSpace(req.DisplayName) == "" {
		h.respondError(w, http.StatusBadRequest, "display_name is required")
		return
	}

	// Owner resolution (APP-M2-03): a regular user owns what it creates —
	// the owner comes from the login identity and naming somebody else is
	// refused. Admins (and API keys) keep the explicit owner_username
	// face: operators provision apps for dashboard accounts.
	id := auth.IdentityFrom(r)
	if !id.IsAdmin() {
		if req.OwnerUsername != "" && req.OwnerUsername != id.Username {
			h.respondError(w, http.StatusForbidden, "owner_username must be the authenticated user")
			return
		}
		req.OwnerUsername = id.Username
	}
	if strings.TrimSpace(req.OwnerUsername) == "" {
		h.respondError(w, http.StatusBadRequest, "owner_username is required")
		return
	}

	// admin_username 复用校验: the owner must already be a dashboard
	// credential; apps cannot mint owners that cannot log in.
	userID, err := h.consoleDB.EnsureAdminUser(req.OwnerUsername)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusUnprocessableEntity,
				"owner_username is not an existing dashboard admin: "+req.OwnerUsername)
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to resolve owner")
		return
	}
	created, err := h.consoleDB.CreateAppWithSecret(userID, req.DisplayName)
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "failed to create app")
		return
	}
	h.foldNewApp(created)
	h.respondJSON(w, &Response{
		Code:    0,
		Message: "ok",
		// The plaintext secret leaves exactly once, here.
		Data: created,
	})
}

// HandleConsoleAppByID handles the detail face (GET /api/v1/console/apps/{id}).
func (h *Handler) HandleConsoleAppByID(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodGet {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	appID := r.PathValue("id")
	app, ok := h.consoleAppForCaller(w, r, appID)
	if !ok {
		return
	}
	secrets, err := h.consoleDB.ListAppSecrets(app.AppID)
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "failed to list app secrets")
		return
	}
	h.respondJSON(w, &Response{
		Code:    0,
		Message: "ok",
		Data:    map[string]interface{}{"app": app, "secrets": secrets},
	})
}

// HandleConsoleAppSecrets mints a replacement credential
// (POST /api/v1/console/apps/{id}/secrets): the rotation step that keeps
// the predecessor valid until it is revoked explicitly.
func (h *Handler) HandleConsoleAppSecrets(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodPost {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := h.consoleAppForCaller(w, r, r.PathValue("id")); !ok {
		return
	}
	created, err := h.consoleDB.RotateAppSecret(r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrSecretLimit) {
			h.respondError(w, http.StatusConflict, "app already holds 2 active secrets: revoke one first")
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "app not found: "+r.PathValue("id"))
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to rotate app secret")
		return
	}
	h.foldAppSecret(r.PathValue("id"), created)
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: created})
}

// HandleConsoleAppSecretByID revokes one credential
// (DELETE /api/v1/console/apps/{id}/secrets/{sid}); the live read in the
// store makes the revocation effective on the next request.
func (h *Handler) HandleConsoleAppSecretByID(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodDelete {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := h.consoleAppForCaller(w, r, r.PathValue("id")); !ok {
		return
	}
	appID, sid := r.PathValue("id"), r.PathValue("sid")
	// The registry keys tokens by digest and the masked list face carries
	// none, so read the hash before the store flip. A missing row lets
	// the revoke answer 404 below; a stale fold is harmless because the
	// store read stays the authority on every request.
	secretHash, herr := h.consoleDB.AppSecretHash(appID, sid)
	if herr != nil && !errors.Is(herr, store.ErrNotFound) {
		h.respondError(w, http.StatusInternalServerError, "failed to read app secret")
		return
	}
	if err := h.consoleDB.RevokeAppSecret(appID, sid); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "secret not found: "+r.PathValue("sid"))
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to revoke app secret")
		return
	}
	if herr == nil {
		h.foldAppRevoke(appID, secretHash)
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok"})
}

// HandleConsoleAppStatus flips the namespace switch
// (POST /api/v1/console/apps/{id}/disable|enable). A disabled app stops
// authenticating on the next request; its rows stay for audit.
func (h *Handler) HandleConsoleAppStatus(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodPost {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := h.consoleAppForCaller(w, r, r.PathValue("id")); !ok {
		return
	}
	var err error
	disabling := strings.HasSuffix(r.URL.Path, "/disable")
	if disabling {
		err = h.consoleDB.DisableApp(r.PathValue("id"))
	} else {
		err = h.consoleDB.EnableApp(r.PathValue("id"))
	}
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "app not found: "+r.PathValue("id"))
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to set app status")
		return
	}
	h.foldAppStatus(r.PathValue("id"), disabling)
	app, err := h.consoleDB.AppByAppID(r.PathValue("id"))
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "failed to load app")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: app})
}

// HandleConsoleUsers lists the registration-approval queue (GET
// /api/v1/console/users): every pending user, oldest first (APP-M2-02).
func (h *Handler) HandleConsoleUsers(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	pending, err := h.consoleDB.PendingUsers()
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "failed to list pending users")
		return
	}
	h.respondJSON(w, &Response{
		Code:    0,
		Message: "ok",
		Data:    map[string]interface{}{"users": pending, "count": len(pending)},
	})
}

// HandleConsoleUserApprove approves a pending registration (POST
// /api/v1/console/users/{username}/approve): the users row moves to
// active and login opens (idempotent — approving an active user is a
// no-op 200; an unknown username is 404).
func (h *Handler) HandleConsoleUserApprove(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	username := r.PathValue("username")
	if username == "" {
		h.respondError(w, http.StatusBadRequest, "username is required")
		return
	}
	if err := h.consoleDB.SetUserStatus(username, store.UserStatusActive); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "unknown user: "+username)
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to approve user")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok"})
}
