package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// §8 移动端设备面（APP-M7-01，契约 docs/design/mobile-push-contract.md）：
// 注册即 upsert、退出解绑、我的设备列表。三个面都要求用户 JWT——设备行
// 的归属键是 Identity.UserID，API key（无 UserID）与 auth 关闭（无
// identity）都构造不出归属，一律拒绝；移动端是客户端不是集成方，不认
// app token。

// registerDeviceRequest is the register-device body. Environment is
// optional and defaults to production (single-environment platforms
// report production; APNs declares its sandbox explicitly).
type registerDeviceRequest struct {
	Platform    string `json:"platform"`
	PushToken   string `json:"push_token"`
	Environment string `json:"environment"`
	AppVersion  string `json:"app_version"`
}

// SetMobileStore wires the device table. Nil (the default) keeps every
// device face answering 503 — a store-less process has nowhere to bind
// devices.
func (h *Handler) SetMobileStore(db *store.DB) {
	h.mobileDB = db
}

// mobileUser resolves the JWT user behind the request or reports which
// contract arm refused: auth disabled has no user system to attribute
// rows to (503), and an operator credential without a user id (API key)
// is not a client login (403).
func mobileUser(r *http.Request) (string, int, string) {
	id := auth.IdentityFrom(r)
	if id == nil {
		return "", http.StatusServiceUnavailable, "user auth is not enabled"
	}
	if id.UserID == "" {
		return "", http.StatusForbidden, "device faces require user jwt authentication"
	}
	return id.UserID, 0, ""
}

// HandleMobileRegisterDevice registers or refreshes one device (POST,
// the lifecycle's single entry: token refresh, rebind and invalid-row
// revival all land here as an upsert by push token).
func (h *Handler) HandleMobileRegisterDevice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.mobileDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "device store is not configured")
		return
	}
	userID, code, msg := mobileUser(r)
	if code != 0 {
		h.respondError(w, code, msg)
		return
	}
	var req registerDeviceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.PushToken == "" || len(req.PushToken) > 4096 {
		h.respondError(w, http.StatusBadRequest, "push_token is required (1-4096 chars)")
		return
	}
	if !store.ValidPlatform(req.Platform) {
		h.respondError(w, http.StatusBadRequest, "platform must be android, ios or harmony")
		return
	}
	if req.Environment == "" {
		req.Environment = store.EnvProduction
	}
	if !store.ValidEnvironment(req.Environment) {
		h.respondError(w, http.StatusBadRequest, "environment must be development or production")
		return
	}
	device, err := h.mobileDB.UpsertDevice(userID, req.Platform, req.PushToken,
		req.Environment, req.AppVersion)
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "register device failed")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: device})
}

// HandleMobileDevices lists the caller's devices (GET) — invalid rows
// included so the owner can diagnose a dead device from the status.
func (h *Handler) HandleMobileDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.mobileDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "device store is not configured")
		return
	}
	userID, code, msg := mobileUser(r)
	if code != 0 {
		h.respondError(w, code, msg)
		return
	}
	devices, err := h.mobileDB.ListDevicesByUser(userID)
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "list devices failed")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]interface{}{
		"devices": devices,
	}})
}

// HandleMobileDeviceByID unbinds one device on logout (DELETE). A
// foreign or unknown id answers 404 without revealing which — the
// user_id predicate is the owner gate.
func (h *Handler) HandleMobileDeviceByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.mobileDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "device store is not configured")
		return
	}
	userID, code, msg := mobileUser(r)
	if code != 0 {
		h.respondError(w, code, msg)
		return
	}
	id := r.PathValue("id")
	if err := h.mobileDB.DeleteDevice(userID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "device not found")
			return
		}
		h.respondError(w, http.StatusInternalServerError, "delete device failed")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok"})
}
