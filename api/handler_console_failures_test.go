package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// Failure-face coverage for the console CRUD handlers: method guards, the
// 503/closed-store arms, storage-fault propagation as 500 (via a genuinely
// closed store and via a held sqlite write lock), and the mirror failure
// that must degrade to a log line, never a 5xx after a committed write.

// openConsoleFixture boots a console handler over one sqlite store and
// hands back the db file path for the raw-handles probes below.
func openConsoleFixture(t *testing.T) (*Handler, *store.DB, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "herald.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := NewHandler(nil, nil, nil)
	h.SetConsoleStore(db)
	return h, db, dbPath
}

// consoleRequestAs is consoleRequest with an authenticated identity riding
// the context, exactly what the auth middleware injects in production.
func consoleRequestAs(t *testing.T, h *Handler, id *auth.Identity, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if id != nil {
		req = req.WithContext(auth.WithIdentity(req.Context(), id))
	}
	// Direct handler calls bypass the ServeMux, so the {id}/{sid}/{username}
	// path values the real route patterns would inject are set by hand here.
	if rest := strings.TrimPrefix(path, "/api/v1/console/apps/"); rest != path && rest != "" {
		segs := strings.Split(rest, "/")
		req.SetPathValue("id", segs[0])
		if len(segs) >= 3 && segs[1] == "secrets" {
			req.SetPathValue("sid", segs[2])
		}
	}
	if rest := strings.TrimPrefix(path, "/api/v1/console/users/"); rest != path && rest != "" {
		req.SetPathValue("username", strings.TrimSuffix(rest, "/approve"))
	}
	w := httptest.NewRecorder()
	switch {
	case path == "/api/v1/console/apps" || strings.HasPrefix(path, "/api/v1/console/apps?"):
		h.HandleConsoleApps(w, req)
	case strings.HasPrefix(path, "/api/v1/console/users"):
		if strings.HasSuffix(path, "/approve") {
			h.HandleConsoleUserApprove(w, req)
		} else {
			h.HandleConsoleUsers(w, req)
		}
	case strings.HasSuffix(path, "/disable") || strings.HasSuffix(path, "/enable"):
		h.HandleConsoleAppStatus(w, req)
	case strings.HasSuffix(path, "/secrets"):
		h.HandleConsoleAppSecrets(w, req)
	case strings.Contains(path, "/secrets/"):
		h.HandleConsoleAppSecretByID(w, req)
	case strings.Contains(path, "/stats"):
		h.HandleConsoleAppStats(w, req)
	case strings.HasSuffix(path, "/brief/preview"):
		h.HandleConsoleAppBriefPreview(w, req)
	case strings.HasSuffix(path, "/brief"):
		h.HandleConsoleAppBrief(w, req)
	default:
		h.HandleConsoleAppByID(w, req)
	}
	return w
}

var consoleAdminID = &auth.Identity{UserID: "usr_admin", Username: "admin", Role: auth.RoleAdmin}

// consoleCreateApp drives one successful create as the admin and returns
// the appid.
func consoleCreateApp(t *testing.T, h *Handler, displayName string) string {
	t.Helper()
	w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"`+displayName+`","owner_username":"admin"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("setup create %q: %d (%s)", displayName, w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	return dataOf(t, out)["info"].(map[string]any)["app_id"].(string)
}

// consoleKeyIDFromDetail lists the first active secret id through the
// console detail face.
func consoleKeyIDFromDetail(t *testing.T, h *Handler, appID string) string {
	t.Helper()
	w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps/"+appID, "")
	if w.Code != http.StatusOK {
		t.Fatalf("detail: %d (%s)", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode detail response: %v", err)
	}
	raw, _ := dataOf(t, out)["secrets"].([]any)
	for _, s := range raw {
		sm := s.(map[string]any)
		if sm["status"] == "active" {
			return sm["id"].(string)
		}
	}
	t.Fatal("no active secret in the detail view")
	return ""
}

func TestConsoleListWithoutStoreOwnsNothing(t *testing.T) {
	// The collection handler 503s without a store, but the list face is
	// also reachable with a nil store through the owner-scoping helper: a
	// caller that cannot be anchored to a users row owns nothing.
	h := NewHandler(nil, nil, nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/console/apps", nil)
	h.consoleListApps(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list without store: expected an empty 200, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"count":0`) {
		t.Fatalf("unanchored caller must own nothing: %s", w.Body.String())
	}
}

func TestConsoleCallerUnknownUserDenied(t *testing.T) {
	h, _, _ := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")
	appID := consoleCreateApp(t, h, "Ghosted")
	// A regular identity whose username has no users row: the app exists,
	// but the caller has no owner anchor, so the detail face answers the
	// same 404 an unknown app id gets — foreign ids disclose nothing.
	w := consoleRequestAs(t, h, &auth.Identity{Username: "ghost@example.test"}, http.MethodGet,
		"/api/v1/console/apps/"+appID, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unanchored caller detail: expected 404, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestConsoleMethodNotAllowedArms(t *testing.T) {
	h, _, _ := openConsoleFixture(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/v1/console/apps"},
		{http.MethodPost, "/api/v1/console/apps/her_app0000000000"},
		{http.MethodGet, "/api/v1/console/apps/her_app0000000000/secrets"},
		{http.MethodPost, "/api/v1/console/apps/her_app0000000000/secrets/sec_1"},
		{http.MethodDelete, "/api/v1/console/apps/her_app0000000000/disable"},
	} {
		if w := consoleRequestAs(t, h, consoleAdminID, tc.method, tc.path, ""); w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: expected 405, got %d", tc.method, tc.path, w.Code)
		}
	}
}

func TestConsoleUserFacesWithoutStoreAre503(t *testing.T) {
	h := NewHandler(nil, nil, nil)
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/users", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("users without store: expected 503, got %d", w.Code)
	}
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/users/alice/approve", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("approve without store: expected 503, got %d", w.Code)
	}
}

func TestConsoleApproveRequiresUsername(t *testing.T) {
	h, _, _ := openConsoleFixture(t)
	// A route miss (no path value): the empty username is a 400, not a
	// silent no-op against an empty key.
	w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/users//approve", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty username: expected 400, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestConsoleClosedStoreFailuresAre500(t *testing.T) {
	h, db, _ := openConsoleFixture(t)
	seedConsoleAdmin(t, db, "admin")
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// The approval queue has no existence pre-check: the closed store
	// fails the pending read outright.
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/users", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("pending users on a closed store: expected 500, got %d", w.Code)
	}
	// Same for approval: username present, store dead.
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/users/alice/approve", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("approve on a closed store: expected 500, got %d", w.Code)
	}
	// An admin caller anchors without touching the store, so the list
	// read itself is what fails.
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("list on a closed store: expected 500, got %d", w.Code)
	}
	// Owner resolution rides a dead store: the generic ensure failure is
	// a 500, distinct from the unknown-owner 422.
	w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps", `{"display_name":"Ops","owner_username":"admin"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("create on a closed store: expected 500, got %d (%s)", w.Code, w.Body.String())
	}
	// Detail on a closed store: the load failure is not a 404 (which is
	// reserved for a definitive unknown id).
	w = consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps/her_app0000000000", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("detail on a closed store: expected 500, got %d", w.Code)
	}
}

// holdSQLiteWrite opens a second, raw sqlite handle on the store's file and
// takes the write lock. WAL keeps readers (the handler's pre-checks)
// unimpeded while the store's own writes block on its busy timeout and
// surface as generic storage faults — the deterministic way to reach the
// 500 arms behind a successful in-request existence check.
func holdSQLiteWrite(t *testing.T, path string) func() {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := raw.Exec("PRAGMA busy_timeout = 200"); err != nil {
		t.Fatalf("pragma on raw handle: %v", err)
	}
	if _, err := raw.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("begin immediate: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO apps (app_id, owner_user_id, display_name, created_at)
		VALUES ('her_lockholder0000', 'usr_admin', 'lock', 1700000000)`); err != nil {
		_, _ = raw.Exec("ROLLBACK")
		_ = raw.Close()
		t.Fatalf("take write lock: %v", err)
	}
	return func() {
		_, _ = raw.Exec("ROLLBACK")
		_ = raw.Close()
	}
}

func TestConsoleWriteContentionSurfacesAs500(t *testing.T) {
	h, _, dbPath := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")

	// Settle the state before the lock: one app with its birth key, and
	// the admin's users row so creates skip the ensure insert.
	appID := consoleCreateApp(t, h, "Holder")
	secretID := consoleKeyIDFromDetail(t, h, appID)

	release := holdSQLiteWrite(t, dbPath)
	defer release()

	// Each write now blocks on the store's busy timeout and reports the
	// generic storage fault: rotate, revoke, disable and a second create.
	w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps/"+appID+"/secrets", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("rotate under contention: expected 500, got %d (%s)", w.Code, w.Body.String())
	}
	w = consoleRequestAs(t, h, consoleAdminID, http.MethodDelete, "/api/v1/console/apps/"+appID+"/secrets/"+secretID, "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("revoke under contention: expected 500, got %d", w.Code)
	}
	w = consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps/"+appID+"/disable", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("disable under contention: expected 500, got %d", w.Code)
	}
	w = consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps", `{"display_name":"Blocked","owner_username":"admin"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("create under contention: expected 500, got %d", w.Code)
	}
}

func TestConsoleDetailOnCorruptScopesIs500(t *testing.T) {
	h, _, dbPath := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")
	appID := consoleCreateApp(t, h, "Corrupt")

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`UPDATE app_secrets SET scopes = '{not-json' WHERE app_id = ?`, appID); err != nil {
		t.Fatalf("corrupt scopes: %v", err)
	}

	// The masked list face must refuse a row it cannot decode, not serve a
	// credential list with dropped scopes.
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps/"+appID, ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("detail with corrupt scopes: expected 500, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestConsoleStatusReloadFailureIs500(t *testing.T) {
	h, _, dbPath := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")
	appID := consoleCreateApp(t, h, "Reload")

	// sqlite type affinity keeps a non-numeric string in the INTEGER
	// column; the status flip itself only writes `status`, so it succeeds
	// and the reload's timestamp scan is what fails.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`UPDATE apps SET created_at = 'not-a-number' WHERE app_id = ?`, appID); err != nil {
		t.Fatalf("corrupt created_at: %v", err)
	}

	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps/"+appID+"/disable", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("status flip with unreadable row: expected 500, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestConsoleMirrorSyncFailureKeepsTheWrite(t *testing.T) {
	h, db, _ := openConsoleFixture(t)
	seedConsoleAdmin(t, db, "admin")
	reg, err := apps.NewRegistry(nil)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	// A mirror without its store cannot fold anything; the handler must
	// still answer 200 — the store write is the contract, the mirror is
	// self-healing on the next restart.
	h.SetAppPlatform(appplatform.NewMirror(reg, nil))

	w := consoleRequestAs(t, h, consoleAdminID, http.MethodPost, "/api/v1/console/apps", `{"display_name":"Unmirrored","owner_username":"admin"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create with a broken mirror: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	appID := dataOf(t, decodeOf(t, w))["info"].(map[string]any)["app_id"].(string)
	if _, err := db.AppByAppID(appID); err != nil {
		t.Fatalf("store write lost under a broken mirror: %v", err)
	}
}

// APP-M4-02 acceptance: the opt-in stats_window summary rides the list
// face — the window echoes its aligned bounds (§4), per-app rows carry
// counts plus the terminal-only rate (§6: an in-flight row counts in
// total but not in the denominator; zero terminal rows answer null), an
// app without history answers the empty shape, and without the parameter
// the rows are exactly the M1-06 wire shape.
func TestConsoleAppStatsWindow(t *testing.T) {
	h, db, _ := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")
	appID := consoleCreateApp(t, h, "Stats")

	// Two delivered, one failed, one dead (the failure side), one still
	// in flight — five rows inside any plausible 24h window.
	anchor := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	batch := []*store.AppDelivery{}
	for i, st := range []string{"delivered", "delivered", "failed", "dead", "delivering"} {
		batch = append(batch, &store.AppDelivery{
			ID: fmt.Sprintf("st-%d", i), AppID: appID, Provider: "email", Status: st,
			Source: "app:" + appID, CreatedAt: anchor, UpdatedAt: anchor,
		})
	}
	if err := db.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed stats rows: %v", err)
	}
	// A second app with no history at all: the empty-data state.
	emptyID := consoleCreateApp(t, h, "Empty")

	w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps?stats_window=24h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("stats window list: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	data := dataOf(t, decodeOf(t, w))
	meta, ok := data["stats_window"].(map[string]any)
	if !ok {
		t.Fatalf("stats_window meta missing: %v", data)
	}
	if meta["window"] != "24h" {
		t.Fatalf("window label: %v", meta["window"])
	}
	since, err := time.Parse(time.RFC3339, meta["since"].(string))
	if err != nil {
		t.Fatalf("since %v: %v", meta["since"], err)
	}
	until, err := time.Parse(time.RFC3339, meta["until"].(string))
	if err != nil {
		t.Fatalf("until %v: %v", meta["until"], err)
	}
	if until.Sub(since) != 24*time.Hour {
		t.Fatalf("window span: %v -> %v", since, until)
	}
	// §4 alignment: the end sits on a whole-hour edge in the zone.
	if until.Minute() != 0 || until.Second() != 0 || until.Nanosecond() != 0 {
		t.Fatalf("until must be an hour edge: %v", until)
	}

	rows, _ := data["apps"].([]any)
	if len(rows) != 2 {
		t.Fatalf("want both apps, got %d", len(rows))
	}
	statsByID := map[string]map[string]any{}
	for _, r := range rows {
		m := r.(map[string]any)
		st, ok := m["stats"].(map[string]any)
		if !ok {
			t.Fatalf("row %v carries no stats", m["app_id"])
		}
		statsByID[m["app_id"].(string)] = st
	}
	st := statsByID[appID]
	if st["total"].(float64) != 5 || st["delivered"].(float64) != 2 || st["failed"].(float64) != 2 {
		t.Fatalf("counts: %+v", st)
	}
	// §6: 2 delivered over 4 terminal rows; the in-flight row is excluded.
	if rate, _ := st["success_rate"].(float64); math.Abs(rate-0.5) > 1e-9 {
		t.Fatalf("success rate: want 0.5, got %v", st["success_rate"])
	}
	empty := statsByID[emptyID]
	if empty["total"].(float64) != 0 || empty["success_rate"] != nil {
		t.Fatalf("empty app must answer zero counts and a null rate: %+v", empty)
	}

	// Without the parameter the face is byte-compatible with M1-06: no
	// stats key on the rows, no window meta.
	w = consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps", "")
	if w.Code != http.StatusOK {
		t.Fatalf("plain list: %d", w.Code)
	}
	data = dataOf(t, decodeOf(t, w))
	if _, has := data["stats_window"]; has {
		t.Fatalf("plain list must omit stats_window: %v", data)
	}
	for _, r := range data["apps"].([]any) {
		if _, has := r.(map[string]any)["stats"]; has {
			t.Fatalf("plain list must omit stats: %v", r)
		}
	}

	// An unknown window name is a 400, not a silent fallback.
	if w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps?stats_window=48h", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown window: expected 400, got %d (%s)", w.Code, w.Body.String())
	}

	// The 7d window aligns its end to the configured zone's midnight: in
	// Shanghai the end reads 00:00 local, whatever the absolute clock.
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	h.SetStatsLocation(sh)
	w = consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps?stats_window=7d", "")
	if w.Code != http.StatusOK {
		t.Fatalf("7d list: %d (%s)", w.Code, w.Body.String())
	}
	meta = dataOf(t, decodeOf(t, w))["stats_window"].(map[string]any)
	until, err = time.Parse(time.RFC3339, meta["until"].(string))
	if err != nil {
		t.Fatalf("7d until %v: %v", meta["until"], err)
	}
	if until.Sub(since) == 24*time.Hour {
		t.Fatalf("7d window must span 7 days: %v -> %v", meta["since"], meta["until"])
	}
	local := until.In(sh)
	if local.Hour() != 0 || local.Minute() != 0 || local.Second() != 0 {
		t.Fatalf("7d end must sit on the zone's midnight: %v", local)
	}

	// Owner scoping rides the summary too: alice's list holds only her app.
	seedConsoleAdmin(t, h.consoleDB, "alice")
	alice := &auth.Identity{UserID: "usr_alice", Username: "alice", Role: auth.RoleUser}
	w = consoleRequestAs(t, h, alice, http.MethodPost, "/api/v1/console/apps", `{"display_name":"Alice Only"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("alice create: %d (%s)", w.Code, w.Body.String())
	}
	aliceApp := dataOf(t, decodeOf(t, w))["info"].(map[string]any)["app_id"].(string)
	w = consoleRequestAs(t, h, alice, http.MethodGet, "/api/v1/console/apps?stats_window=24h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("alice stats list: %d (%s)", w.Code, w.Body.String())
	}
	data = dataOf(t, decodeOf(t, w))
	rows = data["apps"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["app_id"] != aliceApp {
		t.Fatalf("alice must see only her app: %v", rows)
	}
}

// A stats read that fails storage takes the whole summary down with a
// 500 — the rows are gone, so a silently stat-less list would lie. The
// fault must land on the stats query only: app_deliveries is rebuilt
// keeping just app_id, the one column the list's COUNT subquery needs,
// so the list succeeds and the status/created_at reads are what break.
func TestConsoleAppStatsReadFailureIs500(t *testing.T) {
	h, _, dbPath := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")
	consoleCreateApp(t, h, "Doomed")

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`DROP TABLE app_deliveries; CREATE TABLE app_deliveries (app_id TEXT)`); err != nil {
		t.Fatalf("gut history table: %v", err)
	}

	w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet, "/api/v1/console/apps?stats_window=24h", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("stats on a broken history store: expected 500, got %d (%s)", w.Code, w.Body.String())
	}
}

// decodeOf decodes one recorder body into the response envelope map.
func decodeOf(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return out
}

// APP-M4-03: a stats read that fails storage takes the detail face down
// with one 500 — a half-answered aggregation (current without the
// comparison window, or trend without the ranking) would misstate the
// numbers it does show. The gutted table keeps app_id, so the app loads
// and the gate passes; the aggregation queries are what break.
func TestConsoleAppStatsFaceReadFailureIs500(t *testing.T) {
	h, _, dbPath := openConsoleFixture(t)
	seedConsoleAdmin(t, h.consoleDB, "admin")
	appID := consoleCreateApp(t, h, "Doomed")

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`DROP TABLE app_deliveries; CREATE TABLE app_deliveries (app_id TEXT)`); err != nil {
		t.Fatalf("gut history table: %v", err)
	}

	w := consoleRequestAs(t, h, consoleAdminID, http.MethodGet,
		"/api/v1/console/apps/"+appID+"/stats?window=24h", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("stats on a broken history store: expected 500, got %d (%s)", w.Code, w.Body.String())
	}
}
