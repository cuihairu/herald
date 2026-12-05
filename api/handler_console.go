// Console app CRUD (APP-M1-06): /api/v1/console/apps for operators.
// Every endpoint rides the dashboard auth gate (the owner-facing
// authorization until the M2-03 JWT owner-isolation middleware lands);
// creation reuses an existing dashboard admin username as the owner —
// no parallel identity registry, and an unknown username is a 422.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/core/brief"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/logger"
	"github.com/cuihairu/herald/internal/store"
)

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

// SetAppPlatform wires the runtime mirror (APP-M1-08): after every
// console write the same store rows fold into the running registry the
// §13.1 app face authenticates against, so credential and state changes
// bite immediately instead of at the next restart. Nil keeps the console
// store-only (the registry face then only advances at startup).
func (h *Handler) SetAppPlatform(m *appplatform.Mirror) {
	h.appPlatform = m
}

// syncAppPlatform folds one app's store state into the runtime registry.
// Callers invoke it after the store write succeeded — the response is
// committed to that write — so a mirror failure is logged, never converted
// into a misleading 5xx that would invite a duplicate create. The drift
// self-heals: the next restart folds the same rows through the loader.
func (h *Handler) syncAppPlatform(appID string) {
	if h.appPlatform == nil {
		return
	}
	if err := h.appPlatform.SyncApp(appID); err != nil {
		logger.Error("app platform mirror sync failed", "app", appID, "error", err)
	}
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

	// The windowed summary is opt-in (APP-M4-02): without the parameter the
	// face answers exactly the M1-06 rows, so existing callers are unmoved.
	winParam := r.URL.Query().Get("stats_window")
	var (
		window, bucket time.Duration
		since, until   time.Time
	)
	if winParam != "" {
		var known bool
		window, bucket, known = consoleStatsWindowShape(winParam)
		if !known {
			h.respondError(w, http.StatusBadRequest, "invalid stats_window: use 24h or 7d")
			return
		}
		since, until = store.AlignStatsWindow(time.Now(), window, bucket, h.statsLoc)
	}

	views := make([]*consoleAppView, 0, len(apps))
	for _, app := range apps {
		view := &consoleAppView{ConsoleApp: app}
		if winParam != "" {
			st, err := h.consoleDB.AppDeliveryStats(&store.AppDeliveryStatsQuery{
				AppID: app.AppID, Since: since, Until: until, Bucket: bucket,
			})
			if err != nil {
				h.respondError(w, http.StatusInternalServerError, "failed to build app stats")
				return
			}
			view.Stats = &consoleAppStats{
				Total:       st.Total,
				Delivered:   st.ByStatus["delivered"],
				Failed:      st.ByStatus["failed"] + st.ByStatus["dead"],
				SuccessRate: st.SuccessRate,
			}
		}
		views = append(views, view)
	}

	data := map[string]interface{}{"apps": views, "count": len(views)}
	if winParam != "" {
		// The window bounds ride the response so the UI labels the range
		// from the server's own rendering instead of recomputing it.
		data["stats_window"] = &consoleStatsWindowMeta{
			Window: winParam,
			Since:  since.UTC().Format(time.RFC3339),
			Until:  until.UTC().Format(time.RFC3339),
		}
	}
	h.respondJSON(w, &Response{
		Code:    0,
		Message: "ok",
		Data:    data,
	})
}

// consoleStatsWindowShape maps the summary window parameter (APP-M4-02)
// to its §4 window/bucket pair: 24h aligns to whole hours, 7d to the
// configured zone's midnight.
func consoleStatsWindowShape(name string) (window, bucket time.Duration, known bool) {
	switch name {
	case "24h":
		return 24 * time.Hour, time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, 24 * time.Hour, true
	default:
		return 0, 0, false
	}
}

// consoleAppStats is one app's windowed summary (APP-M4-02): the counts
// and the terminal-only success rate (§6 — nil when the window holds no
// terminal rows, JSON null, not 0%).
type consoleAppStats struct {
	Total       int      `json:"total"`
	Delivered   int      `json:"delivered"`
	Failed      int      `json:"failed"`
	SuccessRate *float64 `json:"success_rate"`
}

// consoleAppView pairs the M1-06 list row with its optional windowed
// summary; the embedded row keeps the original wire shape untouched.
type consoleAppView struct {
	*store.ConsoleApp
	Stats *consoleAppStats `json:"stats,omitempty"`
}

// consoleStatsWindowMeta echoes the window the summaries were computed
// over, in RFC3339, so the UI can label the range as the server saw it.
type consoleStatsWindowMeta struct {
	Window string `json:"window"`
	Since  string `json:"since"`
	Until  string `json:"until"`
}

// SetStatsLocation resolves the zone the stats windows align to (the
// digest flip zone per M3-00 拍板 4). Nil keeps the UTC fallback.
func (h *Handler) SetStatsLocation(loc *time.Location) {
	h.statsLoc = loc
}

// SetBriefLocation resolves the zone the briefing schedule and its
// rendered window times live in (APP-M5-03). Nil keeps the preview on
// the stats zone — the same zone the sender falls back to at assembly.
func (h *Handler) SetBriefLocation(loc *time.Location) {
	h.briefLoc = loc
}

// consoleFailureTopN is the detail page's 失败 TOP depth (APP-M4-03).
const consoleFailureTopN = 5

// consoleAppStatsFace is the detail-page aggregation answer (APP-M4-03):
// the §4.1 aggregation over the chosen window and — for 24h only, per
// the M3-00 拍板 that the 7d view is trend-only — the preceding window's
// aggregation, plus the per-channel stacked series and the failure
// ranking. The window bounds ride the response in RFC3339 UTC so the UI
// renders the server's own range instead of recomputing it.
type consoleAppStatsFace struct {
	AppID      string                   `json:"app_id"`
	Window     string                   `json:"window"`
	Since      string                   `json:"since"`
	Until      string                   `json:"until"`
	Bucket     string                   `json:"bucket"`
	Current    *store.AppDeliveryStats  `json:"current"`
	Previous   *store.AppDeliveryStats  `json:"previous"`
	PrevSince  string                   `json:"prev_since,omitempty"`
	PrevUntil  string                   `json:"prev_until,omitempty"`
	Trend      *store.AppProviderSeries `json:"trend"`
	FailureTop []store.AppFailureCount  `json:"failure_top"`
}

// HandleConsoleAppStats is the §4.1 console stats face (APP-M4-03): one
// owner's app behind the M2-03 gate answering the detail page's 24h/7d
// aggregation. Registered without a method qualifier so this handler
// owns its 405 — a mux-qualified route would answer it itself and the
// branch below would never run (the APP-M3-04 lesson). An absent window
// parameter defaults to 24h; an unknown one is a 400. Any aggregation
// failure takes the whole face down with one 500 — a half-answered
// detail page would misstate the numbers it does show.
func (h *Handler) HandleConsoleAppStats(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodGet {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	appID := r.PathValue("id")
	if _, ok := h.consoleAppForCaller(w, r, appID); !ok {
		return
	}
	winParam := r.URL.Query().Get("window")
	if winParam == "" {
		winParam = "24h"
	}
	window, bucket, known := consoleStatsWindowShape(winParam)
	if !known {
		h.respondError(w, http.StatusBadRequest, "invalid window: use 24h or 7d")
		return
	}
	since, until := store.AlignStatsWindow(time.Now(), window, bucket, h.statsLoc)
	q := &store.AppDeliveryStatsQuery{AppID: appID, Since: since, Until: until, Bucket: bucket}
	cur, curErr := h.consoleDB.AppDeliveryStats(q)
	var prev *store.AppDeliveryStats
	var prevErr error
	if window == 24*time.Hour {
		prev, prevErr = h.consoleDB.AppDeliveryStats(&store.AppDeliveryStatsQuery{
			AppID: appID, Since: since.Add(-window), Until: since, Bucket: bucket})
	}
	trend, trendErr := h.consoleDB.AppDeliveryProviderSeries(q)
	top, topErr := h.consoleDB.AppDeliveryFailureTop(q, consoleFailureTopN)
	if curErr != nil || prevErr != nil || trendErr != nil || topErr != nil {
		logger.Error("console app stats failed", "app", appID,
			"error", errors.Join(curErr, prevErr, trendErr, topErr))
		h.respondError(w, http.StatusInternalServerError, "failed to build app stats")
		return
	}
	bucketName := "hour"
	if bucket >= 24*time.Hour {
		bucketName = "day"
	}
	face := &consoleAppStatsFace{
		AppID:  appID,
		Window: winParam,
		Since:  since.UTC().Format(time.RFC3339),
		Until:  until.UTC().Format(time.RFC3339),
		Bucket: bucketName, Current: cur, Previous: prev,
		Trend: trend, FailureTop: top,
	}
	if prev != nil {
		face.PrevSince = since.Add(-window).UTC().Format(time.RFC3339)
		face.PrevUntil = since.UTC().Format(time.RFC3339)
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: face})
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
	// The birth key authenticates on the app face immediately (APP-M1-08),
	// not after a restart.
	h.syncAppPlatform(created.Info.AppID)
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
	// Zero-downtime swap step 1 (APP-M1-08): the replacement joins the
	// registry at once while the predecessor keeps authenticating.
	h.syncAppPlatform(r.PathValue("id"))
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
	if err := h.consoleDB.RevokeAppSecret(r.PathValue("id"), r.PathValue("sid")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "secret not found: "+r.PathValue("sid"))
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to revoke app secret")
		return
	}
	// Step 2 of the swap (APP-M1-08): dropping the row from the active set
	// drops the digest from the registry, so the very next request 401s.
	h.syncAppPlatform(r.PathValue("id"))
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
	if strings.HasSuffix(r.URL.Path, "/disable") {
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
	// The switch bites on the next request (APP-M1-08): the registry flag
	// follows the row, so Authenticate refuses a disabled app at once.
	h.syncAppPlatform(r.PathValue("id"))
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

// APP-M5-02 briefing faces: the per-app switch and the render-only
// preview, both behind the M2-03 console gate (owner or admin; a
// foreign app id 404s like an unknown one).

// consoleBriefToggle is the switch answer: the state the row now holds.
type consoleBriefToggle struct {
	AppID   string `json:"app_id"`
	Enabled bool   `json:"enabled"`
}

// HandleConsoleAppBrief flips the per-app briefing switch
// (POST /api/v1/console/apps/{id}/brief, body {"enabled":bool}). The
// engine reads the column on its next BriefApps pass, so the switch
// bites on the following cycle without a runtime registry.
func (h *Handler) HandleConsoleAppBrief(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodPost {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	appID := r.PathValue("id")
	if _, ok := h.consoleAppForCaller(w, r, appID); !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled == nil {
		h.respondError(w, http.StatusBadRequest, "enabled must be a boolean")
		return
	}
	if err := h.consoleDB.SetAppBriefEnabled(appID, *body.Enabled); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "app not found: "+appID)
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to set brief switch")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok",
		Data: consoleBriefToggle{AppID: appID, Enabled: *body.Enabled}})
}

// consoleBriefFace is the preview answer: the rendered §5.2 block, the
// window it covers (RFC3339 UTC), the owner's bound channels and —
// when nothing is bound or the registry is not wired — the diagnosis.
type consoleBriefFace struct {
	AppID     string   `json:"app_id"`
	Enabled   bool     `json:"enabled"`
	Mode      string   `json:"mode"`
	Since     string   `json:"since"`
	Until     string   `json:"until"`
	Text      string   `json:"text"`
	Channels  []string `json:"channels"`
	Diagnosis string   `json:"diagnosis,omitempty"`
}

// HandleConsoleAppBriefPreview renders the app's latest closed briefing
// window without sending or claiming it (GET
// /api/v1/console/apps/{id}/brief/preview). `mode` defaults to daily;
// `time` is the schedule ("HH:MM", weekly also "Weekday HH:MM"), default
// 09:00 in the stats zone. The owner's audience binding is resolved so
// the answer diagnoses an unbound owner instead of a silent no-op.
func (h *Handler) HandleConsoleAppBriefPreview(w http.ResponseWriter, r *http.Request) {
	if h.consoleDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "console app store is not configured")
		return
	}
	if r.Method != http.MethodGet {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	appID := r.PathValue("id")
	if _, ok := h.consoleAppForCaller(w, r, appID); !ok {
		return
	}
	ref, enabled, err := h.consoleDB.AppBriefRef(appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "app not found: "+appID)
			return
		}
		h.respondError(w, http.StatusInternalServerError, "failed to load app")
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = string(brief.Daily)
	}
	clock := r.URL.Query().Get("time")
	if clock == "" {
		clock = "09:00"
	}
	// The preview renders in the sender's zone (APP-M5-03): what the
	// dashboard sees is exactly what the loop would deliver. nil keeps
	// the stats zone, whose nil in turn falls back to UTC.
	loc := h.briefLoc
	if loc == nil {
		loc = h.statsLoc
	}
	if loc == nil {
		loc = time.UTC
	}
	var spec brief.Spec
	switch mode {
	case string(brief.Daily):
		spec, err = brief.ParseDaily(clock, loc)
	case string(brief.Weekly):
		spec, err = brief.ParseWeekly(clock, loc)
	default:
		err = fmt.Errorf("unknown mode %q", mode)
	}
	if err != nil {
		h.respondError(w, http.StatusBadRequest, "bad schedule: "+err.Error())
		return
	}
	since, until := spec.Window(time.Now())
	length := until.Sub(since)
	prev := &brief.Window{Since: since.Add(-length), Until: since}
	snap, err := (store.StoreCollector{DB: h.consoleDB}).Collect(ref, brief.Window{Since: since, Until: until}, prev)
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "failed to collect briefing")
		return
	}
	snap.Mode = spec.Mode
	face := consoleBriefFace{
		AppID:   appID,
		Enabled: enabled,
		Mode:    mode,
		Since:   since.UTC().Format(time.RFC3339),
		Until:   until.UTC().Format(time.RFC3339),
		Text:    brief.Render(snap, loc),
	}
	if h.audiencesManager == nil {
		face.Diagnosis = "audience registry not wired"
	} else if eps, ok := h.audiencesManager.ExpandUser(ref.Owner); ok && len(eps) > 0 {
		face.Channels = make([]string, 0, len(eps))
		for _, ep := range eps {
			face.Channels = append(face.Channels, ep.Type+":"+ep.Target)
		}
	} else {
		face.Diagnosis = fmt.Sprintf("owner %q binds no notification channel", ref.Owner)
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: face})
}
