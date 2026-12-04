package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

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
