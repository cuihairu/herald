package api

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M5-02 console faces: the per-app briefing switch and the
// render-only preview, behind the M2-03 owner gate. The env legs walk
// the real mux (routes + identity); the direct-call legs cover the
// arms the mux would otherwise eat (503 without a store, 405).

// newBriefEnv wires a console env whose audience registry knows only
// alice (bound to one email endpoint) — bob stays unbound so the
// preview's diagnosis arm is reachable.
func newBriefEnv(t *testing.T) (*testEnv, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mgr, err := audience.NewManager(nil,
		map[string]audience.Audience{"alice": {Recipients: []string{"alice"}}},
		map[string]audience.Recipient{"alice": {Endpoints: []audience.Endpoint{
			{Type: "email", Target: "alice@example.com"},
		}}})
	if err != nil {
		t.Fatalf("audience manager: %v", err)
	}
	env := newTestEnv(t, func(c *Config) {
		c.Console = db
		c.Auth = auth.New(&auth.Config{
			Enabled:   true,
			SecretKey: "brief-secret",
			AdminUser: map[string]string{"admin": "admin-password"},
		})
		c.Users = mgr
	})
	env.server.handler.SetAudiencesManager(mgr)
	env.auth.SetRegistration(auth.RegistrationOpen, db)
	env.auth.SetPasswordStore(db)
	return env, db
}

func briefRegisterToken(t *testing.T, env *testEnv, username string) string {
	t.Helper()
	code, out := env.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"username":"`+username+`","password":"`+username+`-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("register %s: %d (%v)", username, code, out)
	}
	return loginTokenViaEnv(t, env, username, username+"-password")
}

func briefRegisterAndCreate(t *testing.T, env *testEnv, username string) string {
	t.Helper()
	token := briefRegisterToken(t, env, username)
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"订单服务"}`, map[string]string{"Authorization": "Bearer " + token})
	if code != http.StatusOK {
		t.Fatalf("create app for %s: %d (%v)", username, code, out)
	}
	return dataOf(t, out)["info"].(map[string]any)["app_id"].(string)
}

func TestConsoleBriefToggleAndPreview(t *testing.T) {
	env, db := newBriefEnv(t)
	aliceApp := briefRegisterAndCreate(t, env, "alice")
	bearer := map[string]string{"Authorization": "Bearer " + loginTokenViaEnv(t, env, "alice", "alice-password")}

	// Toggle off: the engine's target list drops the app.
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps/"+aliceApp+"/brief",
		`{"enabled":false}`, bearer)
	if code != http.StatusOK {
		t.Fatalf("toggle off: %d (%v)", code, out)
	}
	if got := dataOf(t, out)["enabled"].(bool); got {
		t.Fatalf("toggle off answered enabled=true: %v", out)
	}
	apps, err := db.BriefApps()
	if err != nil || len(apps) != 0 {
		t.Fatalf("engine targets after off: %+v %v", apps, err)
	}

	// Preview renders for the disabled app too, bound channels listed,
	// and never sends: the fresh app renders the empty-window block.
	code, out = env.do(t, http.MethodGet,
		"/api/v1/console/apps/"+aliceApp+"/brief/preview?mode=weekly&time=Mon%2009:00", "", bearer)
	if code != http.StatusOK {
		t.Fatalf("preview: %d (%v)", code, out)
	}
	face := dataOf(t, out)
	if face["mode"] != "weekly" || face["enabled"] != false {
		t.Fatalf("preview meta: %v", face)
	}
	text, _ := face["text"].(string)
	if !strings.Contains(text, "[Herald 周报] app=订单服务 ("+aliceApp+")") ||
		!strings.Contains(text, "发送 0（窗口内无投递）") {
		t.Fatalf("preview text: %q", text)
	}
	chans, _ := face["channels"].([]any)
	if len(chans) != 1 || chans[0] != "email:alice@example.com" {
		t.Fatalf("preview channels: %v", face["channels"])
	}
	if _, has := face["diagnosis"]; has {
		t.Fatalf("bound owner must not diagnose: %v", face)
	}

	// Toggle back on: the engine picks the app up again.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+aliceApp+"/brief",
		`{"enabled":true}`, bearer)
	if code != http.StatusOK {
		t.Fatalf("toggle on: %d", code)
	}
	if apps, err := db.BriefApps(); err != nil || len(apps) != 1 {
		t.Fatalf("engine targets after on: %+v %v", apps, err)
	}
}

// The unbound-owner preview diagnoses instead of listing channels.
func TestConsoleBriefPreviewUnboundDiagnosis(t *testing.T) {
	env, _ := newBriefEnv(t)
	bobApp := briefRegisterAndCreate(t, env, "bob")
	bearer := map[string]string{"Authorization": "Bearer " + loginTokenViaEnv(t, env, "bob", "bob-password")}

	code, out := env.do(t, http.MethodGet,
		"/api/v1/console/apps/"+bobApp+"/brief/preview", "", bearer)
	if code != http.StatusOK {
		t.Fatalf("preview: %d (%v)", code, out)
	}
	face := dataOf(t, out)
	if diag, _ := face["diagnosis"].(string); !strings.Contains(diag, "bob") {
		t.Fatalf("diagnosis: %v", face["diagnosis"])
	}
	if chans, _ := face["channels"].([]any); len(chans) != 0 {
		t.Fatalf("unbound owner has channels: %v", face["channels"])
	}
}

// Auth and input arms: foreign app 404s, unknown id 404s, bad bodies
// and schedules 400, no token 401.
func TestConsoleBriefArms(t *testing.T) {
	env, _ := newBriefEnv(t)
	aliceApp := briefRegisterAndCreate(t, env, "alice")
	alice := loginTokenViaEnv(t, env, "alice", "alice-password")
	bobToken := briefRegisterToken(t, env, "bob")
	aliceBearer := map[string]string{"Authorization": "Bearer " + alice}
	bobBearer := map[string]string{"Authorization": "Bearer " + bobToken}

	// No token at all: the console gate answers before anything else.
	code, _ := env.do(t, http.MethodGet, "/api/v1/console/apps/"+aliceApp+"/brief/preview", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}

	// Bob's token on alice's app: 404 on both faces, like an unknown id.
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/console/apps/" + aliceApp + "/brief", `{"enabled":false}`},
		{http.MethodGet, "/api/v1/console/apps/" + aliceApp + "/brief/preview", ""},
	} {
		code, _ = env.do(t, req.method, req.path, req.body, bobBearer)
		if code != http.StatusNotFound {
			t.Fatalf("foreign %s %s: expected 404, got %d", req.method, req.path, code)
		}
	}

	// Unknown app id: same 404 for the owner.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/her_none00000000/brief",
		`{"enabled":false}`, aliceBearer)
	if code != http.StatusNotFound {
		t.Fatalf("unknown toggle: %d", code)
	}
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/her_none00000000/brief/preview", "", aliceBearer)
	if code != http.StatusNotFound {
		t.Fatalf("unknown preview: %d", code)
	}

	// Bad bodies and schedules.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+aliceApp+"/brief",
		`{"enabled":"yes"}`, aliceBearer)
	if code != http.StatusBadRequest {
		t.Fatalf("bad enabled type: %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+aliceApp+"/brief",
		`{}`, aliceBearer)
	if code != http.StatusBadRequest {
		t.Fatalf("missing enabled: %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+aliceApp+"/brief",
		`not-json`, aliceBearer)
	if code != http.StatusBadRequest {
		t.Fatalf("not json: %d", code)
	}
	code, _ = env.do(t, http.MethodGet,
		"/api/v1/console/apps/"+aliceApp+"/brief/preview?mode=hourly", "", aliceBearer)
	if code != http.StatusBadRequest {
		t.Fatalf("bad mode: %d", code)
	}
	code, _ = env.do(t, http.MethodGet,
		"/api/v1/console/apps/"+aliceApp+"/brief/preview?mode=daily&time=25:00", "", aliceBearer)
	if code != http.StatusBadRequest {
		t.Fatalf("bad daily time: %d", code)
	}
	code, _ = env.do(t, http.MethodGet,
		"/api/v1/console/apps/"+aliceApp+"/brief/preview?mode=weekly&time=Funday%2009:00", "", aliceBearer)
	if code != http.StatusBadRequest {
		t.Fatalf("bad weekly time: %d", code)
	}
}

// The arms the mux would otherwise eat, straight on the handler: 503
// without a console store, and the handlers' own 405 on a real app.
// Direct calls carry no identity, which consoleCaller reads as admin
// (the auth-off semantics) — enough to reach the method arms.
func TestConsoleBriefDirectArms(t *testing.T) {
	h := NewHandler(nil, nil, nil)
	w := httptest.NewRecorder()
	h.HandleConsoleAppBrief(w, httptest.NewRequest(http.MethodPost, "/api/v1/console/apps/her_x/brief", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("toggle without store: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.HandleConsoleAppBriefPreview(w, httptest.NewRequest(http.MethodGet, "/api/v1/console/apps/her_x/brief/preview", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("preview without store: %d", w.Code)
	}

	_, db := newConsoleHandler(t)
	h2 := NewHandler(nil, nil, nil)
	h2.SetConsoleStore(db)
	seedConsoleAdmin(t, db, "admin")
	if err := db.CreateUser("admin", "hash", "active"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	ownerID, ok, err := db.UserIDByUsername("admin")
	if err != nil || !ok {
		t.Fatalf("owner id: %v %v", ok, err)
	}
	created, err := db.CreateAppWithSecret(ownerID, "订单服务")
	if err != nil {
		t.Fatalf("seed app: %v", err)
	}
	appID := created.Info.AppID

	w = httptest.NewRecorder()
	h2.HandleConsoleAppBrief(w, httptest.NewRequest(http.MethodGet,
		"/api/v1/console/apps/"+appID+"/brief", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("toggle 405: %d (%s)", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h2.HandleConsoleAppBriefPreview(w, httptest.NewRequest(http.MethodPost,
		"/api/v1/console/apps/"+appID+"/brief/preview", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("preview 405: %d (%s)", w.Code, w.Body.String())
	}

	// Direct calls carry no identity — admin by the nil-IsAdmin
	// semantics — and h2 has no audience registry wired: the preview
	// answers with the wiring diagnosis instead of channels.
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/console/apps/"+appID+"/brief/preview", nil)
	req.SetPathValue("id", appID)
	w = httptest.NewRecorder()
	h2.HandleConsoleAppBriefPreview(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("preview without registry: %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "audience registry not wired") {
		t.Fatalf("wiring diagnosis missing: %s", w.Body.String())
	}
}

// APP-M5-02 fault arms: a storage fault behind the switch or the preview
// must 500, not silently pass. Each fault aims at the one table the
// target read needs — the gate's AppByAppID reads only apps, so the
// identity gate still passes and the aimed read is what breaks (same
// idiom as the stats-face 500 legs).
func TestConsoleBriefStorageFaultsAre500(t *testing.T) {
	drop := func(t *testing.T, dbPath, table string) {
		t.Helper()
		raw, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
		}
		defer func() { _ = raw.Close() }()
		if _, err := raw.Exec("DROP TABLE " + table); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}

	t.Run("toggle on a broken brief column", func(t *testing.T) {
		h, db, dbPath := openConsoleFixture(t)
		seedConsoleAdmin(t, db, "admin")
		appID := consoleCreateApp(t, h, "Doomed")
		// The switch writes apps.brief_enabled; the gate's SELECT names
		// six other columns — rebuild the table without the one the
		// UPDATE needs, carrying the row over, so the fault lands on the
		// switch and the gate still sees its app.
		raw, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
		}
		_, err = raw.Exec(`CREATE TABLE apps_gutted (
			app_id TEXT PRIMARY KEY, owner_user_id TEXT NOT NULL,
			display_name TEXT NOT NULL, environment TEXT NOT NULL DEFAULT 'default',
			signature_enabled INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'enabled', created_at INTEGER NOT NULL);
			INSERT INTO apps_gutted (app_id, owner_user_id, display_name, environment, signature_enabled, status, created_at)
				SELECT app_id, owner_user_id, display_name, environment, signature_enabled, status, created_at FROM apps;
			DROP TABLE apps; ALTER TABLE apps_gutted RENAME TO apps`)
		_ = raw.Close()
		if err != nil {
			t.Fatalf("gut apps table: %v", err)
		}
		w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost,
			"/api/v1/console/apps/"+appID+"/brief", `{"enabled":true}`)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("toggle on a broken brief column: 500 expected, got %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("preview on a broken users table", func(t *testing.T) {
		h, db, dbPath := openConsoleFixture(t)
		seedConsoleAdmin(t, db, "admin")
		appID := consoleCreateApp(t, h, "Doomed")
		// users is what AppBriefRef joins and the gate's AppByAppID
		// never reads — the drop lands on the ref read, not the gate.
		drop(t, dbPath, "users")
		w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet,
			"/api/v1/console/apps/"+appID+"/brief/preview", "")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("preview on a broken users table: 500 expected, got %d (%s)", w.Code, w.Body.String())
		}
	})

	t.Run("preview on a broken history table", func(t *testing.T) {
		h, db, dbPath := openConsoleFixture(t)
		seedConsoleAdmin(t, db, "admin")
		appID := consoleCreateApp(t, h, "Doomed")
		drop(t, dbPath, "app_deliveries")
		w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet,
			"/api/v1/console/apps/"+appID+"/brief/preview", "")
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("preview on a broken history table: 500 expected, got %d (%s)", w.Code, w.Body.String())
		}
	})
}

// SetBriefLocation hands the preview the schedule's zone (APP-M5-03):
// the loop renders its text in the configured zone, so the preview face
// must show the owner the same window edges, not the stats zone or UTC.
// Only the shape is asserted — the window moves with the wall clock.
func TestConsoleBriefPreviewUsesBriefZone(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetBriefLocation(time.FixedZone("JST", 9*3600))
	if err := db.CreateUser("alice", "hash", "active"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	ownerID, ok, err := db.UserIDByUsername("alice")
	if err != nil || !ok {
		t.Fatalf("owner id: %v %v", ok, err)
	}
	created, err := db.CreateAppWithSecret(ownerID, "订单服务")
	if err != nil {
		t.Fatalf("seed app: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/console/apps/"+created.Info.AppID+"/brief/preview", nil)
	req.SetPathValue("id", created.Info.AppID)
	w := httptest.NewRecorder()
	h.HandleConsoleAppBriefPreview(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("preview with brief zone: %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "时间窗") {
		t.Fatalf("rendered block missing: %s", w.Body.String())
	}
}
