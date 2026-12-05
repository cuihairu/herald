package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-06 handler coverage (sqlite leg): the console CRUD face — 503
// when not configured, admin-username reuse check, create returns the
// plaintext secret exactly once, rotate/revoke/disable behave like the
// store face underneath.

func newConsoleHandler(t *testing.T) (*Handler, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := NewHandler(nil, nil, nil)
	h.SetConsoleStore(db)
	return h, db
}

func consoleRequest(t *testing.T, h *Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	// Direct handler calls bypass the ServeMux, so the {id}/{sid} path
	// values the real route patterns would inject are set by hand here.
	if rest := strings.TrimPrefix(path, "/api/v1/console/apps/"); rest != path && rest != "" {
		segs := strings.Split(rest, "/")
		req.SetPathValue("id", segs[0])
		if len(segs) >= 3 && segs[1] == "secrets" {
			req.SetPathValue("sid", segs[2])
		}
	}
	w := httptest.NewRecorder()
	switch {
	case path == "/api/v1/console/apps":
		h.HandleConsoleApps(w, req)
	case strings.HasSuffix(path, "/disable") || strings.HasSuffix(path, "/enable"):
		h.HandleConsoleAppStatus(w, req)
	case strings.HasSuffix(path, "/secrets"):
		h.HandleConsoleAppSecrets(w, req)
	case strings.Contains(path, "/secrets/"):
		h.HandleConsoleAppSecretByID(w, req)
	case strings.Contains(path, "/stats"):
		h.HandleConsoleAppStats(w, req)
	default:
		h.HandleConsoleAppByID(w, req)
	}
	return w
}

func TestHandleConsoleWithoutStoreIs503(t *testing.T) {
	h := NewHandler(nil, nil, nil)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/console/apps"},
		{"POST", "/api/v1/console/apps"},
		{"GET", "/api/v1/console/apps/her_x"},
		{"GET", "/api/v1/console/apps/her_x/stats"},
		{"POST", "/api/v1/console/apps/her_x/secrets"},
		{"DELETE", "/api/v1/console/apps/her_x/secrets/sec_x"},
		{"POST", "/api/v1/console/apps/her_x/disable"},
		{"POST", "/api/v1/console/apps/her_x/enable"},
	} {
		w := consoleRequest(t, h, tc.method, tc.path, "")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s without store: expected 503, got %d", tc.method, tc.path, w.Code)
		}
	}
}

func seedConsoleAdmin(t *testing.T, db *store.DB, username string) {
	t.Helper()
	if err := db.SetPasswordHash(username, "bcrypt-fixture"); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
}

func TestConsoleCreateAppReusesAdminUsername(t *testing.T) {
	h, db := newConsoleHandler(t)
	seedConsoleAdmin(t, db, "admin")

	w := consoleRequest(t, h, "POST", "/api/v1/console/apps",
		`{"display_name":"Ops","owner_username":"admin"}`)
	if w.Code != http.StatusCreated && w.Code != http.StatusOK {
		t.Fatalf("create: expected 2xx, got %d (%s)", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Info struct {
				AppID string `json:"app_id"`
			} `json:"info"`
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if !strings.HasPrefix(resp.Data.Info.AppID, "her_") || !strings.HasPrefix(resp.Data.Secret, "her_sk_") {
		t.Fatalf("create response malformed: app=%q secret-len=%d", resp.Data.Info.AppID, len(resp.Data.Secret))
	}
	// The birth key authenticates through the store face right away.
	ok, err := db.VerifyAppSecret(resp.Data.Info.AppID, resp.Data.Secret)
	if err != nil || !ok {
		t.Fatalf("birth key does not authenticate: ok=%v err=%v", ok, err)
	}

	// Unknown owner username: the reuse check refuses with 422.
	w = consoleRequest(t, h, "POST", "/api/v1/console/apps",
		`{"display_name":"Ops","owner_username":"ghost"}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown owner: expected 422, got %d", w.Code)
	}
	// Missing fields: 400.
	for _, body := range []string{
		`{"owner_username":"admin"}`,
		`{"display_name":"Ops"}`,
		`not-json`,
	} {
		w = consoleRequest(t, h, "POST", "/api/v1/console/apps", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad body %q: expected 400, got %d", body, w.Code)
		}
	}
}

func TestConsoleRotateRevokeLifecycle(t *testing.T) {
	h, db := newConsoleHandler(t)
	seedConsoleAdmin(t, db, "admin")

	w := consoleRequest(t, h, "POST", "/api/v1/console/apps",
		`{"display_name":"Lifecycle","owner_username":"admin"}`)
	var created struct {
		Data struct {
			Info struct {
				AppID string `json:"app_id"`
			} `json:"info"`
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	appID := created.Data.Info.AppID

	// Rotate: the replacement mints while the birth key stays valid.
	w = consoleRequest(t, h, "POST", "/api/v1/console/apps/"+appID+"/secrets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("rotate: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	var rotated struct {
		Data struct {
			ID     string `json:"id"`
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rotated); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.VerifyAppSecret(appID, created.Data.Secret); !ok {
		t.Error("birth key stopped authenticating after rotate")
	}
	if ok, _ := db.VerifyAppSecret(appID, rotated.Data.Secret); !ok {
		t.Error("rotated key does not authenticate")
	}

	// Ceiling: a third active key conflicts.
	w = consoleRequest(t, h, "POST", "/api/v1/console/apps/"+appID+"/secrets", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("third mint: expected 409, got %d", w.Code)
	}

	// Revoke the birth key: immediate effect, then 404 on repeat.
	w = consoleRequest(t, h, "DELETE", "/api/v1/console/apps/"+appID+"/secrets/sec_none", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown secret revoke: expected 404, got %d", w.Code)
	}
	var birthID string
	detail := consoleRequest(t, h, "GET", "/api/v1/console/apps/"+appID, "")
	var detailResp struct {
		Data struct {
			Secrets []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"secrets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	for _, s := range detailResp.Data.Secrets {
		if s.Status == "active" && s.ID != rotated.Data.ID {
			birthID = s.ID
		}
	}
	if birthID == "" {
		t.Fatal("could not locate the birth key in the detail view")
	}
	w = consoleRequest(t, h, "DELETE", "/api/v1/console/apps/"+appID+"/secrets/"+birthID, "")
	if w.Code != http.StatusOK {
		t.Fatalf("revoke: expected 200, got %d", w.Code)
	}
	w = consoleRequest(t, h, "DELETE", "/api/v1/console/apps/"+appID+"/secrets/"+birthID, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("second revoke: expected 404, got %d", w.Code)
	}
	if ok, _ := db.VerifyAppSecret(appID, created.Data.Secret); ok {
		t.Error("revoked birth key still authenticates through the store")
	}
}

func TestConsoleDisableEnableAndDetail(t *testing.T) {
	h, db := newConsoleHandler(t)
	seedConsoleAdmin(t, db, "admin")

	w := consoleRequest(t, h, "POST", "/api/v1/console/apps",
		`{"display_name":"Switch","owner_username":"admin"}`)
	var created struct {
		Data struct {
			Info struct {
				AppID string `json:"app_id"`
			} `json:"info"`
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	appID := created.Data.Info.AppID

	w = consoleRequest(t, h, "POST", "/api/v1/console/apps/"+appID+"/disable", "")
	if w.Code != http.StatusOK {
		t.Fatalf("disable: expected 200, got %d", w.Code)
	}
	if ok, _ := db.VerifyAppSecret(appID, created.Data.Secret); ok {
		t.Error("disabled app still authenticates")
	}
	w = consoleRequest(t, h, "GET", "/api/v1/console/apps/"+appID, "")
	if !strings.Contains(w.Body.String(), `"status":"disabled"`) {
		t.Errorf("detail lost the disabled status: %s", w.Body.String())
	}

	w = consoleRequest(t, h, "POST", "/api/v1/console/apps/"+appID+"/enable", "")
	if w.Code != http.StatusOK {
		t.Fatalf("enable: expected 200, got %d", w.Code)
	}
	if ok, _ := db.VerifyAppSecret(appID, created.Data.Secret); !ok {
		t.Error("re-enabled app does not authenticate")
	}

	// Detail and list on an unknown id: 404.
	if w = consoleRequest(t, h, "GET", "/api/v1/console/apps/her_missing000000", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown detail: expected 404, got %d", w.Code)
	}
}

// APP-M4-03: the detail-page stats face. The 24h view carries the
// preceding-window comparison (M3-00 拍板: the 7d view is trend-only),
// the stacked per-channel trend and the failure ranking share the
// window, and everything sits behind the M2-03 owner gate.
func TestConsoleAppStatsFace(t *testing.T) {
	h, db := newConsoleHandler(t)
	seedConsoleAdmin(t, db, "admin")
	appID := consoleCreateApp(t, h, "Trendy")

	// Current-window rows (hour-aligned, ~2h back): one delivered and a
	// failed+dead pair on webhook, one failed and one in-flight on email —
	// the failed and dead rows rank, delivered and in-flight do not.
	anchor := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	mk := func(id, status, prov string, at time.Time) *store.AppDelivery {
		return &store.AppDelivery{ID: id, AppID: appID, Provider: prov, Status: status,
			Source: "app:" + appID, CreatedAt: at, UpdatedAt: at}
	}
	batch := []*store.AppDelivery{
		mk("t-cur-w1", "delivered", "webhook", anchor),
		mk("t-cur-w2", "failed", "webhook", anchor.Add(time.Minute)),
		mk("t-cur-e1", "failed", "email", anchor.Add(2*time.Minute)),
		mk("t-cur-w3", "dead", "webhook", anchor.Add(3*time.Minute)),
		mk("t-cur-e2", "delivering", "email", anchor.Add(4*time.Minute)),
		// Preceding-window rows (~25h back): the 24h view's comparison base.
		mk("t-prev-e1", "delivered", "email", anchor.Add(-23*time.Hour)),
		mk("t-prev-e2", "failed", "email", anchor.Add(-23*time.Hour).Add(time.Minute)),
		mk("t-prev-w1", "failed", "webhook", anchor.Add(-23*time.Hour).Add(2*time.Minute)),
	}
	if err := db.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed stats rows: %v", err)
	}
	emptyID := consoleCreateApp(t, h, "Blank")

	statsPath := "/api/v1/console/apps/" + appID + "/stats"
	w := consoleRequest(t, h, http.MethodGet, statsPath+"?window=24h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("stats face: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	face := dataOf(t, decodeOf(t, w))
	t.Logf("DEBUG body: %s", w.Body.String())
	if face["window"] != "24h" || face["bucket"] != "hour" {
		t.Fatalf("window/bucket: %v %v", face["window"], face["bucket"])
	}
	if _, err := time.Parse(time.RFC3339, face["since"].(string)); err != nil {
		t.Fatalf("since not RFC3339: %v", face["since"])
	}
	cur := face["current"].(map[string]any)
	if cur["total"].(float64) != 5 {
		t.Fatalf("current total: %v", cur["total"])
	}
	if cur["success_rate"].(float64) != 0.25 { // 1 delivered of 4 terminal
		t.Fatalf("current rate: %v", cur["success_rate"])
	}
	prev, ok := face["previous"].(map[string]any)
	if !ok || prev["total"].(float64) != 3 {
		t.Fatalf("previous window: %v", face["previous"])
	}
	if _, err := time.Parse(time.RFC3339, face["prev_since"].(string)); err != nil {
		t.Fatalf("prev_since not RFC3339: %v", face["prev_since"])
	}
	if _, err := time.Parse(time.RFC3339, face["prev_until"].(string)); err != nil {
		t.Fatalf("prev_until not RFC3339: %v", face["prev_until"])
	}

	// The stacked trend: every channel's arrays span all 24 hour buckets;
	// webhook carried 3 rows (failed+dead among them), email 2 (one failed).
	trend := face["trend"].(map[string]any)
	tsList, _ := trend["ts"].([]any)
	if len(tsList) != 24 {
		t.Fatalf("trend timeline: %d buckets", len(tsList))
	}
	sum := func(vals any) float64 {
		total := 0.0
		for _, v := range vals.([]any) {
			total += v.(float64)
		}
		return total
	}
	totals, _ := trend["total"].(map[string]any)
	failures, _ := trend["failed"].(map[string]any)
	if sum(totals["webhook"]) != 3 || sum(failures["webhook"]) != 2 {
		t.Fatalf("webhook trend: total %v failed %v", totals["webhook"], failures["webhook"])
	}
	if sum(totals["email"]) != 2 || sum(failures["email"]) != 1 {
		t.Fatalf("email trend: total %v failed %v", totals["email"], failures["email"])
	}

	// The failure ranking: webhook's dead+failed on top, email's failed
	// second, delivered and in-flight rows absent.
	top, _ := face["failure_top"].([]any)
	if len(top) != 2 {
		t.Fatalf("failure top: %v", face["failure_top"])
	}
	first := top[0].(map[string]any)
	second := top[1].(map[string]any)
	if first["provider"] != "webhook" || first["count"].(float64) != 2 ||
		second["provider"] != "email" || second["count"].(float64) != 1 {
		t.Fatalf("ranking order: %v %v", first, second)
	}

	// An app with no history: zeros, null rate, empty ranking, full
	// timeline — the empty state is data, not an error.
	w = consoleRequest(t, h, http.MethodGet, "/api/v1/console/apps/"+emptyID+"/stats?window=24h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("empty stats: %d (%s)", w.Code, w.Body.String())
	}
	face = dataOf(t, decodeOf(t, w))
	cur = face["current"].(map[string]any)
	if cur["total"].(float64) != 0 || cur["success_rate"] != nil {
		t.Fatalf("empty current: %v", cur)
	}
	if top, _ := face["failure_top"].([]any); len(top) != 0 {
		t.Fatalf("empty ranking: %v", face["failure_top"])
	}

	// The 7d view is trend-only: day buckets, no comparison window.
	w = consoleRequest(t, h, http.MethodGet, statsPath+"?window=7d", "")
	if w.Code != http.StatusOK {
		t.Fatalf("7d face: %d (%s)", w.Code, w.Body.String())
	}
	face = dataOf(t, decodeOf(t, w))
	if face["bucket"] != "day" || face["previous"] != nil {
		t.Fatalf("7d shape: bucket %v previous %v", face["bucket"], face["previous"])
	}
	if _, present := face["prev_since"]; present {
		t.Fatalf("7d must not carry prev_since: %v", face["prev_since"])
	}
	if trend = face["trend"].(map[string]any); len(trend["ts"].([]any)) != 7 {
		t.Fatalf("7d timeline: %v", trend["ts"])
	}

	// An absent window parameter defaults to 24h.
	w = consoleRequest(t, h, http.MethodGet, statsPath, "")
	if w.Code != http.StatusOK || dataOf(t, decodeOf(t, w))["window"] != "24h" {
		t.Fatalf("default window: %d (%s)", w.Code, w.Body.String())
	}
	// An unknown window is a 400, a POST is a 405, and a regular caller
	// that owns nothing gets the same 404 an unknown id gets.
	if w = consoleRequest(t, h, http.MethodGet, statsPath+"?window=48h", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown window: %d", w.Code)
	}
	if w = consoleRequest(t, h, http.MethodPost, statsPath, ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST stats: %d", w.Code)
	}
	w = consoleRequestAs(t, h, &auth.Identity{UserID: "usr_other", Username: "other", Role: auth.RoleUser},
		http.MethodGet, statsPath, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("regular caller: expected 404, got %d (%s)", w.Code, w.Body.String())
	}
}
