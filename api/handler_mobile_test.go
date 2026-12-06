package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cuihairu/herald/core/auth"
)

// §8 设备面（APP-M7-01，契约 docs/design/mobile-push-contract.md）：三个
// 面都要求用户 JWT——归属键是 Identity.UserID。直调臂覆盖 mux 会吃掉的
// 405 与 nil-store 503；env 腿不经此文件（登录面 M2 已有真 JWT 腿）。

func mobileJWT(userID string) context.Context {
	return auth.WithIdentity(context.Background(), &auth.Identity{UserID: userID, Username: "u_" + userID, Role: auth.RoleUser})
}

func mobileDo(t *testing.T, h *Handler, method, path, body string, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	w := httptest.NewRecorder()
	switch path {
	case "/api/v1/mobile/register-device":
		h.HandleMobileRegisterDevice(w, req)
	case "/api/v1/mobile/devices":
		h.HandleMobileDevices(w, req)
	default:
		req.SetPathValue("id", strings.TrimPrefix(path, "/api/v1/mobile/devices/"))
		h.HandleMobileDeviceByID(w, req)
	}
	return w
}

func TestMobileRegisterDeviceLifecycle(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetMobileStore(db)

	// Happy register: the row carries the caller's user id and the
	// default environment.
	w := mobileDo(t, h, http.MethodPost, "/api/v1/mobile/register-device",
		`{"platform":"android","push_token":"tok-1","app_version":"1.0.0"}`, mobileJWT("usr_a"))
	if w.Code != http.StatusOK {
		t.Fatalf("register: %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"user_id":"usr_a"`) ||
		!strings.Contains(w.Body.String(), `"environment":"production"`) ||
		!strings.Contains(w.Body.String(), `"status":"active"`) {
		t.Fatalf("register body: %s", w.Body.String())
	}
	rows, err := db.ListDevicesByUser("usr_a")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	device := rows[0]

	// Re-register from another user: the row rebids (the latest login
	// owns the device's pushes), and the response says so.
	w = mobileDo(t, h, http.MethodPost, "/api/v1/mobile/register-device",
		`{"platform":"android","push_token":"tok-1"}`, mobileJWT("usr_b"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"user_id":"usr_b"`) {
		t.Fatalf("rebind: %d (%s)", w.Code, w.Body.String())
	}

	// The list face shows only the caller's rows.
	w = mobileDo(t, h, http.MethodGet, "/api/v1/mobile/devices", "", mobileJWT("usr_b"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "tok-1") ||
		strings.Contains(w.Body.String(), `"user_id":"usr_a"`) {
		t.Fatalf("list usr_b: %d (%s)", w.Code, w.Body.String())
	}
	w = mobileDo(t, h, http.MethodGet, "/api/v1/mobile/devices", "", mobileJWT("usr_a"))
	if !strings.Contains(w.Body.String(), `"devices":[]`) {
		t.Fatalf("list usr_a after rebind must be empty: %s", w.Body.String())
	}

	// Logout unbinds own row; a foreign id is a 404 with no leak.
	w = mobileDo(t, h, http.MethodDelete, "/api/v1/mobile/devices/"+device.ID, "", mobileJWT("usr_a"))
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign delete: %d", w.Code)
	}
	w = mobileDo(t, h, http.MethodDelete, "/api/v1/mobile/devices/"+device.ID, "", mobileJWT("usr_b"))
	if w.Code != http.StatusOK {
		t.Fatalf("own delete: %d (%s)", w.Code, w.Body.String())
	}
	w = mobileDo(t, h, http.MethodDelete, "/api/v1/mobile/devices/"+device.ID, "", mobileJWT("usr_b"))
	if w.Code != http.StatusNotFound {
		t.Fatalf("double delete: %d", w.Code)
	}
}

// The refusal arms: no identity (auth off) can't attribute rows, an API
// key has no user id, and the request vocabulary is fixed by the
// contract.
func TestMobileRegisterRefusalArms(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetMobileStore(db)

	// Auth disabled: no identity, no user system to attribute to.
	w := mobileDo(t, h, http.MethodPost, "/api/v1/mobile/register-device",
		`{"platform":"android","push_token":"tok-1"}`, nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil identity: %d", w.Code)
	}
	// API key operator: authenticated, but not a client login.
	w = mobileDo(t, h, http.MethodPost, "/api/v1/mobile/register-device",
		`{"platform":"android","push_token":"tok-1"}`,
		auth.WithIdentity(context.Background(), &auth.Identity{Role: auth.RoleAdmin}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("api-key identity: %d", w.Code)
	}

	// The same gate arms on the other two faces: listing and unbinding
	// need a user id just as much as registering does.
	if w = mobileDo(t, h, http.MethodGet, "/api/v1/mobile/devices", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("list without identity: %d", w.Code)
	}
	if w = mobileDo(t, h, http.MethodDelete, "/api/v1/mobile/devices/dev_x", "",
		auth.WithIdentity(context.Background(), &auth.Identity{Role: auth.RoleAdmin})); w.Code != http.StatusForbidden {
		t.Fatalf("delete with api-key identity: %d", w.Code)
	}

	for _, tc := range []struct {
		name, body string
	}{
		{"not json", `not-json`},
		{"missing token", `{"platform":"android"}`},
		{"empty token", `{"platform":"android","push_token":""}`},
		{"oversized token", `{"platform":"android","push_token":"` + strings.Repeat("x", 4097) + `"}`},
		{"unknown platform", `{"platform":"windows","push_token":"tok"}`},
		{"unknown environment", `{"platform":"android","push_token":"tok","environment":"staging"}`},
	} {
		w = mobileDo(t, h, http.MethodPost, "/api/v1/mobile/register-device", tc.body, mobileJWT("usr_a"))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d (%s)", tc.name, w.Code, w.Body.String())
		}
	}
}

// The arms the mux would otherwise eat: 405 per face, and 503 without a
// store (or without auth) on all three faces.
func TestMobileArms(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetMobileStore(db)

	// 405s with a wired store and a valid identity.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/mobile/register-device"},
		{http.MethodPost, "/api/v1/mobile/devices"},
		{http.MethodPost, "/api/v1/mobile/devices/dev_x"},
		{http.MethodGet, "/api/v1/mobile/devices/dev_x"},
	} {
		if w := mobileDo(t, h, tc.method, tc.path, `{}`, mobileJWT("usr_a")); w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d", tc.method, tc.path, w.Code)
		}
	}

	// Store-less handler: everything 503.
	bare := NewHandler(nil, nil, nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/mobile/register-device"},
		{http.MethodGet, "/api/v1/mobile/devices"},
		{http.MethodDelete, "/api/v1/mobile/devices/dev_x"},
	} {
		if w := mobileDo(t, bare, tc.method, tc.path, `{}`, mobileJWT("usr_a")); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("bare %s %s: %d", tc.method, tc.path, w.Code)
		}
	}
}

// APP-M7-01 storage fault: a broken device table surfaces as 500 on
// every face — not a silent pass (same raw-sqlite idiom as the brief
// faults). One dropped table aims at all three reads/writes; the
// identity gate runs first, so the fault is what breaks each face.
func TestMobileStorageFaultsAre500(t *testing.T) {
	h, db, dbPath := openConsoleFixture(t)
	h.SetMobileStore(db)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := raw.Exec(`DROP TABLE user_devices`); err != nil {
		t.Fatalf("drop user_devices: %v", err)
	}
	_ = raw.Close()
	for _, tc := range []struct{ name, method, path string }{
		{"register", http.MethodPost, "/api/v1/mobile/register-device"},
		{"list", http.MethodGet, "/api/v1/mobile/devices"},
		{"delete", http.MethodDelete, "/api/v1/mobile/devices/dev_x"},
	} {
		w := mobileDo(t, h, tc.method, tc.path,
			`{"platform":"android","push_token":"tok-1"}`, mobileJWT("usr_a"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%s on a broken table: 500 expected, got %d (%s)", tc.name, w.Code, w.Body.String())
		}
	}
}
