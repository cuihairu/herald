package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/herald/core/appratelimit"
	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/dedup"
	"github.com/cuihairu/herald/core/deliverystore"
	"github.com/cuihairu/herald/core/service"
	"github.com/cuihairu/herald/core/template"
	"github.com/cuihairu/herald/internal/logger"
	"github.com/cuihairu/herald/internal/store"
	"github.com/google/uuid"
)

// The §13.1 集成者接入面. App routes authenticate with the namespace's
// own tokens (分级权限 config/trigger/query), NOT with the operator API
// key — an integration app never holds operator power. A nil registry
// keeps the whole face 404, the same "not configured = closed" shape as
// the source entries.

// withApp gates one app-scoped handler behind namespace auth: the app
// name comes from the path, the credential from the bearer/X-API-Key
// header (never the query string — URLs outlive the request in logs).
// Unknown app and wrong secret answer one uniform 401.
func (s *Server) withApp(scope apps.Scope, fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.withAppScope(w, r, scope) {
			return
		}
		fn(w, r)
	}
}

// syncAppFromStore re-reads one app's store rows into the runtime
// registry (APP-M1-11): the §2.4 store is the authoritative app state
// every API replica shares, so the auth gate folds the row before the
// registry answers — another replica's mint, rotation, revocation or
// disable/enable takes effect on this process's very next request
// instead of after a restart. Best effort: ErrNotFound is the seed and
// unknown-app shape (the registry's own answer stands), a failed read
// keeps the last folded state (the whole face is store-backed anyway;
// the fold failing means the request fails one gate later).
func (s *Server) syncAppFromStore(app string) {
	if s.appPlatform == nil {
		return
	}
	if err := s.appPlatform.SyncApp(app); err != nil && !errors.Is(err, store.ErrNotFound) {
		logger.Error("app store fold failed", "app", app, "error", err)
	}
}

// withAppScope is the check half of withApp, for handlers that route
// several methods (and therefore scopes) through one endpoint.
func (s *Server) withAppScope(w http.ResponseWriter, r *http.Request, scope apps.Scope) bool {
	if s.apps == nil {
		http.NotFound(w, r)
		return false
	}
	s.syncAppFromStore(r.PathValue("app"))
	scopes, ok := s.apps.Authenticate(r.PathValue("app"), appSecret(r))
	if !ok {
		s.handler.respondError(w, http.StatusUnauthorized, "invalid app credentials")
		return false
	}
	if !scopes.Allows(scope) {
		s.handler.respondError(w, http.StatusForbidden, "token lacks "+string(scope)+" scope")
		return false
	}
	// Only an admitted request spends quota: authentication and scope
	// refusals leave the app's budget untouched, so a wrong secret cannot
	// starve the legitimate traffic. The operation group is the scope the
	// route enforces — both trigger routes (dispatch and external events)
	// therefore share one bucket.
	if s.appLimit != nil && !s.appLimitAllow(w, r, r.PathValue("app"), appratelimit.Group(scope)) {
		return false
	}
	return true
}

// appLimitAllow asks the quota backend for one request of the app's
// operation group. A refusal is a 429 carrying the window's remaining
// life as Retry-After; a backend that cannot answer is a 503 with the
// failure logged, never a guessed allow.
func (s *Server) appLimitAllow(w http.ResponseWriter, r *http.Request, app string, g appratelimit.Group) bool {
	allowed, retryAfter, err := s.appLimit.Allow(r.Context(), app, g)
	switch {
	case err != nil:
		logger.Warn("app rate limiter unavailable", "app", app, "group", g, "error", err)
		s.handler.respondError(w, http.StatusServiceUnavailable, "rate limiter unavailable")
		return false
	case !allowed:
		wait := int(math.Ceil(retryAfter.Seconds()))
		if wait < 1 {
			wait = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		s.handler.respondError(w, http.StatusTooManyRequests, "app rate limit exceeded for "+string(g)+" operations")
		return false
	}
	return true
}

// appSecret extracts the bearer credential without the query-string
// fallback the operator API key allows.
func appSecret(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		parts := strings.SplitN(h, " ", 2)
		if len(parts) == 2 && strings.ToLower(parts[0]) == "bearer" {
			return parts[1]
		}
	}
	return r.Header.Get("X-API-Key")
}

// handleAppShow is the namespace introspection read: confirms the
// credential works and reports the token's granted scopes.
func (s *Server) handleAppShow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	app := r.PathValue("app")
	s.syncAppFromStore(app)
	scopes, _ := s.apps.Authenticate(app, appSecret(r))
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]any{
		"name":   app,
		"scopes": scopes.Strings(),
	}})
}

// handleAppCategories is the §13.2 品类注册 face: POST registers (or
// idempotently re-confirms) a namespace category with its default
// urgency, GET lists the namespace's categories. POST is config power,
// GET is query power.
func (s *Server) handleAppCategories(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	switch r.Method {
	case http.MethodPost:
		if !s.withAppScope(w, r, apps.ScopeConfig) {
			return
		}
		var body struct {
			Name           string `json:"name"`
			DefaultUrgency string `json:"default_urgency"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			s.handler.respondError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if body.Name == "" || body.DefaultUrgency == "" {
			s.handler.respondError(w, http.StatusUnprocessableEntity, "name and default_urgency are required")
			return
		}
		// withAppScope already proved the namespace exists (no API
		// removes one), so RegisterCategory can only refuse on
		// validation or conflict here.
		err := s.apps.RegisterCategory(app, body.Name, body.DefaultUrgency)
		switch {
		case err == nil:
			s.handler.respondJSON(w, &Response{Code: 0, Message: "created"})
		case errors.Is(err, apps.ErrCategoryConflict):
			s.handler.respondError(w, http.StatusConflict, "category already registered with a different default urgency")
		default:
			s.handler.respondError(w, http.StatusUnprocessableEntity, err.Error())
		}
	case http.MethodGet:
		if !s.withAppScope(w, r, apps.ScopeQuery) {
			return
		}
		// Auth proved the namespace exists; the list may be empty.
		categories, _ := s.apps.Categories(app)
		s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]any{"categories": categories}})
	default:
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// policiesJSON renders the namespace's override set in canonical
// vocabulary (intensities L0..L5, modes fixed/escalation/parallel,
// durations Go-style) so read-back is stable across writes.
func policiesJSON(p apps.AppPolicies) map[string]any {
	intensity := make(map[string]string, len(p.ChannelIntensity))
	for ch, i := range p.ChannelIntensity {
		intensity[ch] = i.String()
	}
	modes := make(map[string]string, len(p.ModeByCategory))
	for cat, m := range p.ModeByCategory {
		modes[cat] = m.String()
	}
	tiers := make(map[string]string, len(p.DedupTiers))
	for cat, tier := range p.DedupTiers {
		tiers[cat] = string(tier)
	}
	windows := make(map[string]string, len(p.DedupWindows))
	for cat, d := range p.DedupWindows {
		windows[cat] = d.String()
	}
	data := map[string]any{}
	if len(intensity) > 0 {
		data["channel_intensity"] = intensity
	}
	if len(modes) > 0 {
		data["mode_by_category"] = modes
	}
	if p.AckTimeout > 0 {
		data["ack_timeout"] = p.AckTimeout.String()
	}
	if len(tiers) > 0 {
		data["dedup_tiers"] = tiers
	}
	if len(windows) > 0 {
		data["dedup_windows"] = windows
	}
	return data
}

// handleAppPoliciesRead is the aggregate read-back (query power).
func (s *Server) handleAppPoliciesRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.withAppScope(w, r, apps.ScopeQuery) {
		return
	}
	// Auth proved the namespace exists; an unset override set reads
	// back as an empty object.
	p, _ := s.apps.Policies(r.PathValue("app"))
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: policiesJSON(p)})
}

// putAppPolicies runs the shared PUT shape: the family parser turns the
// body into a typed setter (refusing any bad value with 422 naming the
// key) and the setter applies under the registry lock; the answer is
// the full read-back.
func (s *Server) putAppPolicies(w http.ResponseWriter, r *http.Request, parse func(body map[string]any) (func(*apps.AppPolicies), error)) {
	if r.Method != http.MethodPut {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.withAppScope(w, r, apps.ScopeConfig) {
		return
	}
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		s.handler.respondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	set, err := parse(body)
	if err != nil {
		s.handler.respondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	// withAppScope already proved the namespace exists (no API removes
	// one) and the family was validated above, so the write cannot
	// refuse — the ignored error is the same contract impossibility as
	// the nil second return of the reads above.
	app := r.PathValue("app")
	_ = s.apps.UpdatePolicies(app, set)
	updated, _ := s.apps.Policies(app)
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: policiesJSON(updated)})
}

func intensityFamily(body map[string]any) (func(*apps.AppPolicies), error) {
	table := make(map[string]audience.Intensity, len(body))
	for key, raw := range body {
		name, _ := raw.(string)
		i, err := audience.ParseIntensity(name)
		if err != nil {
			return nil, fmt.Errorf("channel_intensity[%s]: %w", key, err)
		}
		table[key] = i
	}
	return func(p *apps.AppPolicies) { p.ChannelIntensity = table }, nil
}

func modeFamily(body map[string]any) (func(*apps.AppPolicies), error) {
	table := make(map[string]audience.Mode, len(body))
	for key, raw := range body {
		name, _ := raw.(string)
		m, err := audience.ParseMode(name)
		if err != nil {
			return nil, fmt.Errorf("mode_by_category[%s]: %w", key, err)
		}
		table[key] = m
	}
	return func(p *apps.AppPolicies) { p.ModeByCategory = table }, nil
}

func escalationFamily(body map[string]any) (func(*apps.AppPolicies), error) {
	raw, _ := body["ack_timeout"].(string)
	if raw == "" {
		return nil, errors.New("ack_timeout is required (e.g. \"15m\"; \"0s\" clears the override)")
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return nil, fmt.Errorf("ack_timeout %q: not a non-negative duration", raw)
	}
	return func(p *apps.AppPolicies) { p.AckTimeout = d }, nil
}

func dedupFamily(body map[string]any) (func(*apps.AppPolicies), error) {
	tiers := make(map[string]dedup.Tier)
	if rawTiers, ok := body["tiers"].(map[string]any); ok {
		for cat, raw := range rawTiers {
			name, _ := raw.(string)
			tier, err := dedup.ParseTier(name)
			if err != nil {
				return nil, fmt.Errorf("tiers[%s]: %w", cat, err)
			}
			tiers[cat] = tier
		}
	}
	windows := make(map[string]time.Duration)
	if rawWins, ok := body["windows"].(map[string]any); ok {
		for cat, raw := range rawWins {
			name, _ := raw.(string)
			d, err := time.ParseDuration(name)
			if err != nil || d <= 0 {
				return nil, fmt.Errorf("windows[%s]: %q is not a positive duration", cat, name)
			}
			windows[cat] = d
		}
	}
	return func(p *apps.AppPolicies) { p.DedupTiers = tiers; p.DedupWindows = windows }, nil
}

// The four PUT families each own their body shape; the aggregate GET
// (handleAppPoliciesRead) reads the whole set back.
func (s *Server) handleAppPoliciesIntensity(w http.ResponseWriter, r *http.Request) {
	s.putAppPolicies(w, r, intensityFamily)
}

func (s *Server) handleAppPoliciesMode(w http.ResponseWriter, r *http.Request) {
	s.putAppPolicies(w, r, modeFamily)
}

func (s *Server) handleAppPoliciesEscalation(w http.ResponseWriter, r *http.Request) {
	s.putAppPolicies(w, r, escalationFamily)
}

func (s *Server) handleAppPoliciesDedup(w http.ResponseWriter, r *http.Request) {
	s.putAppPolicies(w, r, dedupFamily)
}

// handleAppTemplates is the §13.2 模板注册 face. POST upserts (config
// power) with the manager's validation refusing bad templates; GET
// lists the namespace's templates (query power). Rendering goes through
// the namespace's own manager — global templates are invisible here.
func (s *Server) handleAppTemplates(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		if !s.withAppScope(w, r, apps.ScopeConfig) {
			return
		}
		var tmpl template.Template
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&tmpl); err != nil {
			s.handler.respondError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// withAppScope already proved the namespace exists (no API
		// removes one), so the manager lookup cannot refuse.
		mgr, _ := s.apps.Templates(r.PathValue("app"))
		if err := mgr.Register(&tmpl); err != nil {
			s.handler.respondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: tmpl})
	case http.MethodGet:
		if !s.withAppScope(w, r, apps.ScopeQuery) {
			return
		}
		// Auth proved the namespace exists; the manager's List always
		// answers a non-nil slice, so a fresh namespace marshals [] not null.
		list, _ := s.apps.ListTemplates(r.PathValue("app"))
		s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: list})
	default:
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleAppTemplateByID reads or removes one namespace template.
func (s *Server) handleAppTemplateByID(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		if !s.withAppScope(w, r, apps.ScopeQuery) {
			return
		}
		tmpl, err := s.apps.GetTemplate(app, id)
		if err != nil {
			s.handler.respondError(w, http.StatusNotFound, err.Error())
			return
		}
		s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: tmpl})
	case http.MethodDelete:
		if !s.withAppScope(w, r, apps.ScopeConfig) {
			return
		}
		if err := s.apps.DeleteTemplate(app, id); err != nil {
			s.handler.respondError(w, http.StatusNotFound, err.Error())
			return
		}
		s.handler.respondJSON(w, &Response{Code: 0, Message: "deleted"})
	default:
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleAppCallback is the §13.5 webhook 回调 configuration face: the
// app registers where delivery results and unsubscribe backflow land,
// and the secret the payload signatures are computed with.
func (s *Server) handleAppCallback(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	switch r.Method {
	case http.MethodGet:
		if !s.withAppScope(w, r, apps.ScopeQuery) {
			return
		}
		url, hasSecret := "", false
		if cb, ok := s.apps.Callback(app); ok {
			url, hasSecret = cb.URL, cb.Secret != ""
		}
		s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]any{
			"url": url, "has_secret": hasSecret,
		}})
	case http.MethodPut:
		if !s.withAppScope(w, r, apps.ScopeConfig) {
			return
		}
		var body struct {
			URL    string `json:"url"`
			Secret string `json:"secret"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			s.handler.respondError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// withAppScope just authenticated this app, so the registry's
		// unknown-app branch is unreachable here.
		if err := s.apps.SetCallback(app, body.URL, body.Secret); err != nil {
			s.handler.respondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		s.handler.respondJSON(w, &Response{Code: 0, Message: "ok"})
	case http.MethodDelete:
		if !s.withAppScope(w, r, apps.ScopeConfig) {
			return
		}
		// Same existence proof as PUT.
		_ = s.apps.ClearCallback(app)
		s.handler.respondJSON(w, &Response{Code: 0, Message: "deleted"})
	default:
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// dispatchBody is the §13.3 request shape. urgency is optional — 缺省取
// 品类默认; relation_type is optional — subscription by default, the
// 指派型 (enrollment) trigger must declare itself.
type dispatchBody struct {
	Category     string         `json:"category"`
	Urgency      string         `json:"urgency"`
	RelationType string         `json:"relation_type"`
	Audiences    []string       `json:"audiences"`
	DedupKey     string         `json:"dedup_key"`
	EventID      string         `json:"event_id"`
	State        string         `json:"state"`
	Template     string         `json:"template"`
	Params       map[string]any `json:"params"`
	Title        string         `json:"title"`
	Body         string         `json:"body"`
}

// handleAppDispatch is the §13.3 触发面: the namespaced dispatch with
// full policy semantics. The handler resolves the namespace half (the
// registered category's default urgency, the app's policy overrides
// over the global §6 tables, the namespace template manager) and the
// service owns the matching and delivery. /notify stays the
// anonymous-compatible face — this path is the one with categories.
func (s *Server) handleAppDispatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.withAppScope(w, r, apps.ScopeTrigger) {
		return
	}
	var body dispatchBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		s.handler.respondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s.runDispatch(w, r, r.PathValue("app"), body)
}

// runDispatch is the shared §13.3 dispatch path for both trigger faces
// (the raw dispatch and the §3 external-event adapter below): category
// registration, urgency, relation type, policy overlay and the service
// call. The request context carries the cancel signal through to the
// gates.
func (s *Server) runDispatch(w http.ResponseWriter, r *http.Request, app string, body dispatchBody) {
	if body.Category == "" {
		s.handler.respondError(w, http.StatusUnprocessableEntity, "category is required")
		return
	}
	if len(body.Audiences) == 0 {
		s.handler.respondError(w, http.StatusUnprocessableEntity, "audiences must name at least one audience")
		return
	}
	if s.delivery == nil {
		// The §6 strategy件 is a startup fact; without it there is no
		// matching to speak of — the face stays closed, same shape as
		// every unconfigured face.
		s.handler.respondError(w, http.StatusNotFound, "delivery policy not configured")
		return
	}

	// The namespace taxonomy is the point of the app face: an
	// unregistered category is 422, never a silent fallback to the
	// operator's global vocabulary.
	def, ok := s.apps.CategoryUrgency(app, body.Category)
	if !ok {
		s.handler.respondError(w, http.StatusUnprocessableEntity, "category "+body.Category+" is not registered in this namespace")
		return
	}
	var urgency audience.Urgency
	if body.Urgency != "" {
		u, err := audience.ParseUrgency(body.Urgency)
		if err != nil {
			s.handler.respondError(w, http.StatusUnprocessableEntity, "urgency "+body.Urgency+": "+err.Error())
			return
		}
		urgency = u
	} else {
		// Registry-stored urgencies are canonical vocabulary by
		// construction (RegisterCategory parsed and re-rendered them),
		// so this parse cannot refuse.
		urgency, _ = audience.ParseUrgency(def)
	}

	rel := audience.RelationSubscription
	switch body.RelationType {
	case "":
	case "subscription":
		rel = audience.RelationSubscription
	case "enrollment":
		rel = audience.RelationEnrollment
	default:
		s.handler.respondError(w, http.StatusUnprocessableEntity, "relation_type must be subscription or enrollment")
		return
	}

	// The namespace's overrides ride on top of the operator's global
	// policy; the phone gate is not overridable (§6.2 双重同意).
	appPolicies, _ := s.apps.Policies(app)
	effective := s.delivery.Overlay(audience.Overlay{
		ChannelIntensity: appPolicies.ChannelIntensity,
		ModeByCategory:   appPolicies.ModeByCategory,
	})

	// withAppScope already proved the namespace exists, so the manager
	// lookup cannot refuse; a template render miss fails the dispatch
	// with 422 inside Dispatch.
	templates, _ := s.apps.Templates(app)

	// The event identity (APP-M3-05): one accepted trigger is one event.
	// An integrator-supplied id rides through; otherwise the process
	// mints one so every app dispatch carries an idempotency identity
	// end to end — the dedup gate, the tasks and the persisted deliveries
	// all name the same event. The row lands before the dedup gate runs
	// inside Dispatch, so an intercepted trigger still has its event row:
	// "event present, deliveries absent" is the interception semantics.
	// Best effort — a history write failure must not fail the trigger.
	eventID := body.EventID
	if s.appHistory != nil {
		if eventID == "" {
			eventID = uuid.NewString()
		} else if _, err := s.appHistory.AppEventByID(eventID); err == nil {
			// §11 event idempotency across replicas (APP-M1-11): the
			// M3-05 event row is the ledger every API replica shares,
			// so a repeat id — retried here or accepted at another
			// replica — is already one accepted trigger. Answer the
			// gate's suppress shape; a second plan never enqueues. The
			// in-process §14 gate keeps the same leg for callers that
			// bypass this face.
			s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: service.DispatchOutcome{
				Category:   body.Category,
				Urgency:    urgency.String(),
				Suppressed: true,
			}})
			return
		}
		ev := &store.AppEvent{
			ID:    eventID,
			AppID: app,
			Kind:  body.Category,
			// Target carries the dispatch's audience ids (comma-joined,
			// the same vocabulary app_deliveries.audience_id keys on —
			// the §3 wire target has already mapped through
			// audienceIDOfTarget by the time runDispatch sees it).
			Target:  strings.Join(body.Audiences, ","),
			Urgency: urgency.String(),
			Title:   body.Title,
		}
		if err := s.appHistory.SaveAppEvent(ev); err != nil {
			logger.Error("app event persist failed", "app", app, "event", eventID, "error", err)
		}
	}

	out, err := s.notificationSvc.Dispatch(r.Context(), service.DispatchRequest{
		Spec: service.DispatchSpec{
			App:          app,
			Category:     body.Category,
			Urgency:      urgency,
			RelationType: rel,
			Audiences:    body.Audiences,
			DedupKey:     body.DedupKey,
			EventID:      eventID,
			State:        body.State,
			Template:     body.Template,
			Params:       body.Params,
			Title:        body.Title,
			Body:         body.Body,
		},
		Policy:    effective,
		Filter:    s.filter,
		Templates: templates,
	})
	if err != nil {
		s.handler.respondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: out})
}

// externalEventBody is the 告警通道设计 §3 wire shape integrators push at
// {base}/events: semantics ride kind/severity/target,
// and the id extension field is the source outbox's primary key, kept for
// receipt correlation. occurred_at has no §13.3 face — herald timestamps
// its own audit trail and callback events.
type externalEventBody struct {
	ID         int64           `json:"id"`
	Kind       string          `json:"kind"`
	Severity   string          `json:"severity"`
	Title      string          `json:"title"`
	Body       string          `json:"body,omitempty"`
	Target     string          `json:"target"`
	DedupKey   string          `json:"dedup_key,omitempty"`
	Meta       json.RawMessage `json:"meta,omitempty"`
	OccurredAt time.Time       `json:"occurred_at"`
}

// handleAppEvents is the §3 事件接入适配面: integrator event semantics
// mapped onto the namespace dispatch — kind becomes the registered
// category, severity the urgency (critical→critical, warning→urgent,
// info→normal), target the single-element audiences. The outbox id rides
// through as the dispatch event_id and comes back echoed on the §13.5
// delivery_result, closing the receipt correlation loop.
func (s *Server) handleAppEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.withAppScope(w, r, apps.ScopeTrigger) {
		return
	}
	var ev externalEventBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&ev); err != nil {
		s.handler.respondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if ev.Kind == "" {
		s.handler.respondError(w, http.StatusUnprocessableEntity, "kind is required")
		return
	}
	if ev.Target == "" {
		s.handler.respondError(w, http.StatusUnprocessableEntity, "target is required")
		return
	}
	var urgency string
	switch ev.Severity {
	case "critical":
		urgency = "critical"
	case "warning":
		urgency = "urgent"
	case "info":
		urgency = "normal"
	default:
		s.handler.respondError(w, http.StatusUnprocessableEntity, "severity must be critical/warning/info")
		return
	}
	var params map[string]any
	if len(ev.Meta) > 0 {
		if err := json.Unmarshal(ev.Meta, &params); err != nil {
			s.handler.respondError(w, http.StatusBadRequest, "meta must be a JSON object")
			return
		}
	}
	eventID := ""
	if ev.ID > 0 {
		eventID = strconv.FormatInt(ev.ID, 10)
	}
	s.runDispatch(w, r, r.PathValue("app"), dispatchBody{
		Category:  ev.Kind,
		Urgency:   urgency,
		Audiences: []string{audienceIDOfTarget(ev.Target)},
		DedupKey:  ev.DedupKey,
		EventID:   eventID,
		Title:     ev.Title,
		Body:      ev.Body,
		Params:    params,
	})
}

// mergeAppDeliveries is the APP-M3-03 union: the memory hot window (the
// live state machine — mid-flight rows only exist here) and the
// persisted terminal snapshots (what survives a restart) dedupe by task
// ID with the newer stamp winning, then one stable order across both
// halves — updated_at descending, task ID descending — so pagination
// walks the union the same way on every page.
func mergeAppDeliveries(mem []*deliverystore.Delivery, hist []*store.AppDelivery) []*deliverystore.Delivery {
	out := make([]*deliverystore.Delivery, 0, len(mem)+len(hist))
	seen := make(map[string]int, len(mem))
	for _, d := range mem {
		if d == nil {
			continue
		}
		seen[d.ID] = len(out)
		out = append(out, d)
	}
	for _, a := range hist {
		d := a.ToStore()
		if d == nil {
			continue
		}
		if i, ok := seen[d.ID]; ok {
			if out[i].UpdatedAt.Before(d.UpdatedAt) {
				out[i] = d
			}
			continue
		}
		seen[d.ID] = len(out)
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// audienceIDOfTarget maps a source-side target reference onto the
// audience registry's id vocabulary: ref-shaped targets (user:<id>)
// keep their prefix but swap the separator — ':' is reserved for the
// expandRef refs (user:/group:) and never appears in a registry id.
func audienceIDOfTarget(target string) string {
	if i := strings.Index(target, ":"); i > 0 {
		return target[:i] + "." + target[i+1:]
	}
	return target
}

// handleAppDeliveries is the §13.4 投递状态 query: the namespace's own
// delivery attempts, scoped by the "app:<name>" source the dispatch
// face stamps, narrowed by audience/category/status.
func (s *Server) handleAppDeliveries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.withAppScope(w, r, apps.ScopeQuery) {
		return
	}
	query := r.URL.Query()
	offset, _ := strconv.Atoi(query.Get("offset"))
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	// The namespace boundary rides the source dimension: an app reads
	// its own dispatches, never the operator's or a sibling's. The
	// delivery state machine (not the log event stream) is the source
	// of truth here: lifecycle status, retry progress and the dead/failed
	// split are only in the delivery store.
	filter := &deliverystore.Filter{
		Status:     query.Get("status"),
		Category:   query.Get("category"),
		AudienceID: query.Get("audience"),
		Source:     "app:" + r.PathValue("app"),
	}
	s.respondAppDeliveries(w, r.PathValue("app"), filter, offset, limit)
}

// respondAppDeliveries is the shared body of both delivery query faces
// (APP-M3-03/M3-04): the merged read, the pagination slice and the wire
// shape the app token face and the console owner face answer alike.
func (s *Server) respondAppDeliveries(w http.ResponseWriter, appID string, filter *deliverystore.Filter, offset, limit int) {
	// APP-M3-03: with the history store wired the face answers the union
	// of the memory hot window and the persisted terminal snapshots —
	// deduped by task ID (newer stamp wins), one stable order across both
	// halves. Without it the in-memory deployment keeps the pre-M3-03
	// behavior. A history read failure degrades to the hot window rather
	// than taking the face down.
	var deliveries []*deliverystore.Delivery
	var total int
	if s.appHistory != nil {
		hist, err := s.appHistory.ListAppDeliveries(&store.AppDeliveryFilter{
			Status:     filter.Status,
			Provider:   filter.Provider,
			Level:      filter.Level,
			Category:   filter.Category,
			AudienceID: filter.AudienceID,
			Source:     filter.Source,
			Since:      filter.Since,
			Until:      filter.Until,
		})
		if err != nil {
			logger.Error("app delivery history read failed", "app", appID, "error", err)
		}
		deliveries = mergeAppDeliveries(s.handler.runtime.GetDeliveries(0, 0, filter), hist)
		total = len(deliveries)
	} else {
		deliveries = s.handler.runtime.GetDeliveries(offset, limit, filter)
		total = s.handler.runtime.GetDeliveriesCount(filter)
	}
	if len(deliveries) > 0 {
		if offset < 0 {
			offset = 0
		}
		if offset >= len(deliveries) {
			// An empty page answers [], never null — the wire contract
			// of the pre-merge face.
			deliveries = []*deliverystore.Delivery{}
		} else {
			end := offset + limit
			if end > len(deliveries) {
				end = len(deliveries)
			}
			deliveries = deliveries[offset:end]
		}
	}
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]any{
		"total":      total,
		"offset":     offset,
		"limit":      limit,
		"deliveries": deliveries,
	}})
}

// handleConsoleAppDeliveries is the §3.3/§4.1 console delivery face
// (APP-M3-04): one owner's app delivery history — the same merged wire
// shape as the app token face, behind the dashboard identity instead of
// the app token, widened with provider/level and the since/until window.
// Owner scoping rides the M2-03 gate: a regular caller reading somebody
// else's app gets the same 404 an unknown id gets.
func (s *Server) handleConsoleAppDeliveries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	appID := r.PathValue("id")
	if _, ok := s.handler.consoleAppForCaller(w, r, appID); !ok {
		return
	}
	query := r.URL.Query()
	offset, _ := strconv.Atoi(query.Get("offset"))
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	// Same namespace boundary as the app face: the console reads the
	// dispatch-stamped slice of the delivery store for this app id.
	filter := &deliverystore.Filter{
		Status:     query.Get("status"),
		Provider:   query.Get("provider"),
		Level:      query.Get("level"),
		Category:   query.Get("category"),
		AudienceID: query.Get("audience"),
		Source:     "app:" + appID,
	}
	if since := query.Get("since"); since != "" {
		if t, err := time.Parse(time.RFC3339, since); err == nil {
			filter.Since = t
		}
	}
	if until := query.Get("until"); until != "" {
		if t, err := time.Parse(time.RFC3339, until); err == nil {
			filter.Until = t
		}
	}
	s.respondAppDeliveries(w, appID, filter, offset, limit)
}

// handleAppAudit is the §13.4 审计流: the namespace's relational trail
// (dispatch folds, later relation changes) since an RFC3339 timestamp.
func (s *Server) handleAppAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.audit == nil {
		// The audit trail is a process-wide face; unconfigured means
		// closed, same as every other face.
		s.handler.respondError(w, http.StatusNotFound, "audit trail not configured")
		return
	}
	if !s.withAppScope(w, r, apps.ScopeQuery) {
		return
	}
	var since time.Time
	if raw := r.URL.Query().Get("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			s.handler.respondError(w, http.StatusBadRequest, "since must be RFC3339")
			return
		}
		since = t
	}
	events := s.audit.ListBySource("app:"+r.PathValue("app"), since)
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]any{"events": events}})
}

// handleAudienceRelations is the §13.4 受众关系 read: one audience's
// standing relations (type/来源/策略位). Operator power — the audience
// registry is global, not namespaced, so this is not an app-token face.
func (s *Server) handleAudienceRelations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handler.respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.relations == nil {
		s.handler.respondError(w, http.StatusNotFound, "not found")
		return
	}
	relations := s.relations.Relations(r.PathValue("id"))
	rows := make([]map[string]any, 0, len(relations))
	// Rendered field-by-field in wire vocabulary: audience.Relation has
	// no json tags (the subscription faces return it verbatim), so this
	// read spells its own lowercase contract instead of leaking Go
	// field names onto the wire.
	for _, rel := range relations {
		rows = append(rows, map[string]any{
			"audience_id": rel.AudienceID,
			"category":    rel.Category,
			"channel":     rel.Channel,
			"type":        rel.Type,
			"source":      rel.Source,
			"policy": map[string]any{
				"allow_unsubscribe": rel.Policy.AllowUnsubscribe,
				"must_deliver":      rel.Policy.MustDeliver,
			},
		})
	}
	s.handler.respondJSON(w, &Response{Code: 0, Message: "ok", Data: map[string]any{"relations": rows}})
}
