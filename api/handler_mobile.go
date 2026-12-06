package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/store"
)

// §8 移动端设备面（APP-M7-01，契约 docs/design/mobile-push-contract.md）：
// 注册即 upsert、退出解绑、我的设备列表。三个面都要求用户 JWT——设备行
// 的归属键是 Identity.Username（受众系统的轴，M7-03 起 fan-out 与列表都
// 按 username 走；config admin 与 store 用户的双 id 空间不统一，username
// 是唯一横跨两界的稳定标识），API key（无 username）与 auth 关闭（无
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
// rows to (503), and an operator credential without a username (API key)
// is not a client login (403).
func mobileUser(r *http.Request) (string, int, string) {
	id := auth.IdentityFrom(r)
	if id == nil {
		return "", http.StatusServiceUnavailable, "user auth is not enabled"
	}
	if id.Username == "" {
		return "", http.StatusForbidden, "device faces require user jwt authentication"
	}
	return id.Username, 0, ""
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
	username, code, msg := mobileUser(r)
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
	device, err := h.mobileDB.UpsertDevice(username, req.Platform, req.PushToken,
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
	username, code, msg := mobileUser(r)
	if code != 0 {
		h.respondError(w, code, msg)
		return
	}
	devices, err := h.mobileDB.ListDevicesByUser(username)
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
// username predicate is the owner gate.
func (h *Handler) HandleMobileDeviceByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.mobileDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "device store is not configured")
		return
	}
	username, code, msg := mobileUser(r)
	if code != 0 {
		h.respondError(w, code, msg)
		return
	}
	id := r.PathValue("id")
	if err := h.mobileDB.DeleteDevice(username, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			h.respondError(w, http.StatusNotFound, "device not found")
			return
		}
		h.respondError(w, http.StatusInternalServerError, "delete device failed")
		return
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok"})
}

// mobileNotification is one recipient-list row: the delivery ledger row
// with the server-computed jump targets (contract §2 — the client
// renders, never infers). deep_link is the in-app detail; web_url rides
// the public base URL to the app's console history and is empty when no
// base is configured. The ledger row carries no title — that lives in
// the task payload, not the history table.
type mobileNotification struct {
	ID        string `json:"id"`
	AppID     string `json:"app_id"`
	Provider  string `json:"provider"`
	Status    string `json:"status"`
	Level     string `json:"level,omitempty"`
	Category  string `json:"category,omitempty"`
	CreatedAt int64  `json:"created_at"`
	DeepLink  string `json:"deep_link"`
	WebURL    string `json:"web_url,omitempty"`
}

// visibleAudiences computes the recipient-list filter set per request
// (contract §1): the username itself plus every audience the live
// registry lists the username in — no cache, so membership changes take
// effect on the next read. Each id enters the set in both shapes it can
// wear in the ledger: bare (registry vocabulary, direct store writes)
// and ref-prefixed ("user:<id>" — the §3 wire vocabulary the dispatch
// face stamps on every row, audienceIDOfTarget keeps the prefix).
func (h *Handler) visibleAudiences(r *http.Request, username string) []string {
	add := func(visible []string, id string) []string {
		visible = append(visible, id)
		if !audience.IsUserRef(id) {
			return append(visible, audience.UserPrefix+id)
		}
		return visible
	}
	visible := add(nil, username)
	if h.audiencesManager == nil {
		return visible
	}
	entries, err := h.audiencesManager.List(r.Context())
	if err != nil {
		return visible
	}
	for _, e := range entries {
		for _, name := range e.Recipients {
			if name == username {
				visible = add(visible, e.ID)
				break
			}
		}
	}
	return visible
}

// HandleMobileNotifications lists the caller's recipient notifications
// (GET): delivery ledger rows whose audience_id names a visible audience
// — the same rows the push fan-out (and every other channel) writes, so
// the list needs no side ledger. A store-less or auth-less request is
// refused like the device faces.
func (h *Handler) HandleMobileNotifications(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.mobileDB == nil {
		h.respondError(w, http.StatusServiceUnavailable, "device store is not configured")
		return
	}
	username, code, msg := mobileUser(r)
	if code != 0 {
		h.respondError(w, code, msg)
		return
	}
	deliveries, err := h.mobileDB.ListDeliveriesForAudiences(h.visibleAudiences(r, username))
	if err != nil {
		h.respondError(w, http.StatusInternalServerError, "list notifications failed")
		return
	}
	rows := make([]mobileNotification, 0, len(deliveries))
	for _, d := range deliveries {
		row := mobileNotification{
			ID:        d.ID,
			AppID:     d.AppID,
			Provider:  d.Provider,
			Status:    d.Status,
			Level:     d.Level,
			Category:  d.Category,
			CreatedAt: d.CreatedAt.Unix(),
			DeepLink:  "herald://delivery/" + d.ID,
		}
		if h.publicBaseURL != "" {
			row.WebURL = h.publicBaseURL + "/my-apps/" + d.AppID
		}
		rows = append(rows, row)
	}
	h.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]interface{}{
		"notifications": rows,
	}})
}
