package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/core/runtime"
	"github.com/cuihairu/herald/internal/store"
)

// §8 设备面（APP-M7-01，契约 docs/design/mobile-push-contract.md）：三个
// 面都要求用户 JWT——归属键是 Identity.UserID。直调臂覆盖 mux 会吃掉的
// 405 与 nil-store 503；env 腿不经此文件（登录面 M2 已有真 JWT 腿）。

func mobileJWT(userID string) context.Context {
	return auth.WithIdentity(context.Background(), &auth.Identity{UserID: "id_" + userID, Username: userID, Role: auth.RoleUser})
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
	case "/api/v1/mobile/notifications":
		h.HandleMobileNotifications(w, req)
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
	if !strings.Contains(w.Body.String(), `"username":"usr_a"`) ||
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
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"username":"usr_b"`) {
		t.Fatalf("rebind: %d (%s)", w.Code, w.Body.String())
	}

	// The list face shows only the caller's rows.
	w = mobileDo(t, h, http.MethodGet, "/api/v1/mobile/devices", "", mobileJWT("usr_b"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "tok-1") ||
		strings.Contains(w.Body.String(), `"username":"usr_a"`) {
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

// APP-M7-03 收件人通知列表：可见集 = username ∪ 所属受众（注册表现算），
// 行带服务端下发的 deep_link/web_url；异受众行不泄漏，存储故障 500。
func TestMobileNotificationsFace(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetMobileStore(db)
	mgr, err := audience.NewManager(nil,
		map[string]audience.Audience{"squad-a": {Recipients: []string{"alice"}}},
		map[string]audience.Recipient{"alice": {Endpoints: []audience.Endpoint{{Type: "feishu", Target: "alice-id"}}}})
	if err != nil {
		t.Fatalf("audience manager: %v", err)
	}
	h.SetAudiencesManager(mgr)
	h.SetPublicBaseURL("https://herald.example.com")

	seed := func() {
		base := time.Unix(1764900000, 0)
		mk := func(id, aud string, offset time.Duration) *store.AppDelivery {
			return &store.AppDelivery{ID: id, AppID: "demo", Provider: "fcm", Status: "delivered",
				Level: "error", AudienceID: aud, Category: "deploy", Source: "app:demo",
				EventID: "evt-" + id, CreatedAt: base.Add(offset), UpdatedAt: base.Add(offset)}
		}
		batch := []*store.AppDelivery{
			mk("n-own", "alice", -time.Hour),
			mk("n-squad", "squad-a", -30*time.Minute),
			mk("n-foreign", "bob", -20*time.Minute),
			// The dispatch face stamps rows ref-shaped ("user:<id>", the
			// §3 wire vocabulary) — the visible set must match those too.
			mk("n-own-ref", "user:alice", -15*time.Minute),
			mk("n-squad-ref", "user:squad-a", -10*time.Minute),
		}
		if err := db.SaveAppDeliveries(batch); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	seed()

	w := mobileDo(t, h, http.MethodGet, "/api/v1/mobile/notifications", "", mobileJWT("alice"))
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d (%s)", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"id":"n-squad"`) || !strings.Contains(body, `"id":"n-own"`) {
		t.Fatalf("own rows missing: %s", body)
	}
	// Ref-shaped rows (production dispatch vocabulary) surface equally.
	if !strings.Contains(body, `"id":"n-own-ref"`) || !strings.Contains(body, `"id":"n-squad-ref"`) {
		t.Fatalf("ref-shaped rows missing: %s", body)
	}
	if strings.Contains(body, "n-foreign") {
		t.Fatalf("foreign audience row leaked: %s", body)
	}
	// Newest first: squad (30m) before own (1h).
	if strings.Index(body, "n-squad") > strings.Index(body, "n-own") {
		t.Fatalf("order must be newest first: %s", body)
	}
	// Server-computed jump targets (contract §2).
	if !strings.Contains(body, `"deep_link":"herald://delivery/n-squad"`) ||
		!strings.Contains(body, `"web_url":"https://herald.example.com/my-apps/demo"`) {
		t.Fatalf("jump targets: %s", body)
	}

	// A user in no audience sees only their direct rows — here, none.
	w = mobileDo(t, h, http.MethodGet, "/api/v1/mobile/notifications", "", mobileJWT("carol"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"notifications":[]`) {
		t.Fatalf("no-audience user: %d (%s)", w.Code, w.Body.String())
	}
}

// APP-M8-02 验收补臂：无受众管理器的部署（SetMobileStore 但不
// SetAudiencesManager）可见集退化为 username 直属行——所属受众的行
// 一律不可见，ref 形状的种子行与裸 id 同判。
func TestMobileNotificationsNoAudienceManager(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetMobileStore(db)

	base := time.Unix(1764900000, 0)
	batch := []*store.AppDelivery{
		{ID: "n-own", AppID: "demo", Provider: "fcm", Status: "delivered",
			AudienceID: "alice", Category: "deploy", Source: "app:demo",
			CreatedAt: base, UpdatedAt: base},
		{ID: "n-own-ref", AppID: "demo", Provider: "fcm", Status: "delivered",
			AudienceID: "user:alice", Category: "deploy", Source: "app:demo",
			CreatedAt: base.Add(-time.Minute), UpdatedAt: base.Add(-time.Minute)},
		{ID: "n-squad", AppID: "demo", Provider: "fcm", Status: "delivered",
			AudienceID: "user:squad-a", Category: "deploy", Source: "app:demo",
			CreatedAt: base.Add(-2 * time.Minute), UpdatedAt: base.Add(-2 * time.Minute)},
	}
	if err := db.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed: %v", err)
	}

	w := mobileDo(t, h, http.MethodGet, "/api/v1/mobile/notifications", "", mobileJWT("alice"))
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d (%s)", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"id":"n-own"`) || !strings.Contains(body, `"id":"n-own-ref"`) {
		t.Fatalf("own rows missing: %s", body)
	}
	if strings.Contains(body, "n-squad") {
		t.Fatalf("audience row leaked without audiences manager: %s", body)
	}
}

func TestMobileNotificationsArms(t *testing.T) {
	h, db := newConsoleHandler(t)
	h.SetMobileStore(db)

	// Method arm the mux would otherwise eat.
	if w := mobileDo(t, h, http.MethodPost, "/api/v1/mobile/notifications", `{}`, mobileJWT("alice")); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST notifications: %d", w.Code)
	}
	// Identity arms on the list face.
	if w := mobileDo(t, h, http.MethodGet, "/api/v1/mobile/notifications", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil identity: %d", w.Code)
	}
	if w := mobileDo(t, h, http.MethodGet, "/api/v1/mobile/notifications", "",
		auth.WithIdentity(context.Background(), &auth.Identity{Role: auth.RoleAdmin})); w.Code != http.StatusForbidden {
		t.Fatalf("api-key identity: %d", w.Code)
	}
	// Store-less handler: 503.
	bare := NewHandler(nil, nil, nil)
	if w := mobileDo(t, bare, http.MethodGet, "/api/v1/mobile/notifications", "", mobileJWT("alice")); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("bare list: %d", w.Code)
	}
}

// APP-M7-03 存储故障：通知列表读失败是 500，不是静默空表（坑 13 idiom：
// fault 落在目标查询上）。
func TestMobileNotificationsFaultIs500(t *testing.T) {
	h, db, dbPath := openConsoleFixture(t)
	h.SetMobileStore(db)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := raw.Exec(`DROP TABLE app_deliveries`); err != nil {
		t.Fatalf("drop app_deliveries: %v", err)
	}
	_ = raw.Close()
	w := mobileDo(t, h, http.MethodGet, "/api/v1/mobile/notifications", "", mobileJWT("alice"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("fault: %d (%s)", w.Code, w.Body.String())
	}
}

// APP-M7-03 设备下发适配器：active 设备按平台路由到确定性 provider 实例，
// invalid 设备与无实例服务的平台跳过，disabled 实例不接流量。
func TestRegisteredDevicesAdapter(t *testing.T) {
	// The console fixture (not newConsoleHandler) so the fault leg below
	// can reach the on-disk sqlite path.
	_, db, dbPath := openConsoleFixture(t)
	mgr := runtime.NewManager(10)
	reg := func(name, typ string, enabled bool) {
		p := &fakePushProvider{name: name, typ: typ}
		if err := mgr.RegisterProvider(name, p, enabled); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	reg("push-fcm", "fcm", true)
	reg("push-jpush", "jpush", true)
	reg("apns-main", "apns", true)
	reg("apns-off", "apns", false)
	reg("feishu", "feishu", true)

	seed := func(username, platform, token, status string) {
		if _, err := db.UpsertDevice(username, platform, token, store.EnvProduction, ""); err != nil {
			t.Fatalf("register %s: %v", token, err)
		}
		if status == store.DeviceStatusInvalid {
			if err := db.MarkDeviceInvalid(token); err != nil {
				t.Fatalf("mark %s: %v", token, err)
			}
		}
	}
	seed("alice", "android", "tok-fcm", store.DeviceStatusActive)
	seed("alice", "ios", "tok-apns", store.DeviceStatusActive)
	seed("alice", "android", "tok-dead", store.DeviceStatusInvalid)
	seed("alice", "harmony", "tok-harmony", store.DeviceStatusActive)
	seed("bob", "android", "tok-bob", store.DeviceStatusActive)

	src := &registeredDevices{db: db, runtime: mgr}
	eps := src.DeviceEndpoints("alice")
	if len(eps) != 2 {
		t.Fatalf("alice endpoints = %d, want 2 (fcm + apns; invalid and unserved skipped)", len(eps))
	}
	got := map[string]string{}
	for _, ep := range eps {
		got[ep.Type] = ep.Target
	}
	// Android rides the single deterministic fcm instance — the jpush
	// instance also serves the platform type, but one instance wins so
	// a token never leaves its push namespace.
	if got["push-fcm"] != "tok-fcm" {
		t.Fatalf("android routing: %v", got)
	}
	if got["apns-main"] != "tok-apns" {
		t.Fatalf("ios routing must skip the disabled apns-off: %v", got)
	}
	// bob's device never rides alice's fan-out.
	for _, ep := range eps {
		if ep.Target == "tok-bob" {
			t.Fatal("another user's device leaked into alice's fan-out")
		}
	}
	// Unknown user: no devices, no endpoints.
	if eps := src.DeviceEndpoints("carol"); len(eps) != 0 {
		t.Fatalf("carol: %v", eps)
	}
	// Storage fault degrades to no device endpoints (config-only
	// fan-out) instead of failing the whole delivery planning.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := raw.Exec(`DROP TABLE user_devices`); err != nil {
		t.Fatalf("drop user_devices: %v", err)
	}
	_ = raw.Close()
	if eps := src.DeviceEndpoints("alice"); eps != nil {
		t.Fatalf("broken device table must degrade to nil, got %v", eps)
	}
}

// fakePushProvider is the minimal core.Provider the adapter test needs
// — the manager only reads Name/Type/enabled for routing.
type fakePushProvider struct {
	name string
	typ  string
}

func (f *fakePushProvider) Deliver(ctx context.Context, task *core.DeliveryTask) error {
	return nil
}
func (f *fakePushProvider) Name() string                  { return f.name }
func (f *fakePushProvider) Type() string                  { return f.typ }
func (f *fakePushProvider) Status() *core.ProviderStatus  { return &core.ProviderStatus{Name: f.name} }
