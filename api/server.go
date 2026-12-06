package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"path"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/ack"
	"github.com/cuihairu/herald/core/appratelimit"
	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/audit"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/core/brief"
	"github.com/cuihairu/herald/core/dedup"
	"github.com/cuihairu/herald/core/digest"
	"github.com/cuihairu/herald/core/escalation"
	"github.com/cuihairu/herald/core/feeds"
	"github.com/cuihairu/herald/core/groups"
	"github.com/cuihairu/herald/core/incident"
	"github.com/cuihairu/herald/core/metrics"
	"github.com/cuihairu/herald/core/roster"
	"github.com/cuihairu/herald/core/route"
	"github.com/cuihairu/herald/core/rules"
	"github.com/cuihairu/herald/core/runtime"
	"github.com/cuihairu/herald/core/service"
	"github.com/cuihairu/herald/core/template"
	"github.com/cuihairu/herald/core/websocket"
	"github.com/cuihairu/herald/core/worker"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/logger"
	"github.com/cuihairu/herald/internal/store"
)

// Server is the herald server
type Server struct {
	addr                string
	handler             *Handler
	server              *http.Server
	auth                *auth.Auth
	maxRequestBodyBytes int64
	requestBodyLimits   map[string]int64
	// apps is the §13.1 integration-namespace registry; nil keeps the
	// whole app face 404 (not configured = closed).
	apps *apps.Registry
	// appLimit is the APP-M1-10 per-app quota over Redis; nil leaves the
	// face unthrottled (not configured = unthrottled, not "closed").
	appLimit appratelimit.Limiter
	// notificationSvc is kept for the digest flush face: the §10 flip
	// loop calls back through FlushDigestBatch per flipped window.
	notificationSvc *service.NotificationService
	// delivery is the §6 strategy件 for the dispatch face's matching;
	// filter is the 关系×联系面 intersection. Both optional: a nil
	// delivery (or filter) leaves the dispatch endpoint unable to
	// compose and the face stays closed.
	delivery *audience.DeliveryPolicy
	filter   *audience.Filter
	// audit is the §13.4 审计流 store for the app query face (nil
	// keeps the audit endpoint 404); relations is the audience
	// registry behind the 受众关系 read (nil keeps it 404).
	audit     *audit.Store
	relations *audience.Registry
	// appHistory is the app history store (APP-M3-05/M3-03): the
	// dispatch face writes accepted triggers into app_events through it
	// (before the dedup gate runs, so an intercepted dispatch still has
	// its event row), and the §13.4 delivery query merges the persisted
	// half with the memory hot window through it. nil keeps both faces
	// working with no history.
	appHistory *store.DB
	// appPlatform is the store→registry mirror (APP-M1-08). The auth
	// gate drives it per request (APP-M1-11) so a store-backed app's
	// credentials and disabled flag are read from the store — the same
	// truth every replica shares — before the registry answers. nil
	// (no console store) keeps the auth gate registry-only.
	appPlatform *appplatform.Mirror
}

// Config is the server configuration
type Config struct {
	Addr                string
	Timeout             time.Duration
	MaxRequestBodyBytes int64
	RequestBodyLimits   map[string]int64
	// PublicBaseURL is server.public_base_url (APP-M1-09): the externally
	// reachable origin when serve sits behind an API gateway on its own
	// domain. Empty keeps every public URL relative. It prefixes the feed
	// addresses the dashboard copies so an RSS reader can subscribe
	// through the gateway instead of the internal bind address.
	PublicBaseURL string

	Router          *route.Router
	Queue           core.Queue
	Runtime         *runtime.Manager
	Dedup           *dedup.Dedup
	Auth            *auth.Auth
	TemplateManager *template.Manager
	WorkerRegistry  *worker.Registry
	Metrics         *metrics.Sampler
	Rules           *rules.Engine   // optional; nil keeps static routing only
	Groups          *groups.Manager // optional; nil keeps group endpoints off
	// Users carries the user-level audience tables (core/audience);
	// optional, nil keeps "user:" references unresolvable and the
	// audience CRUD endpoints off.
	Users *audience.Manager
	// Keys wires the sqlite credential store behind the dashboard key
	// management endpoints (GET/POST/DELETE /api/v1/keys). nil keeps
	// those endpoints 503 (not configured = closed).
	Keys *store.DB
	// Console wires the same credential store behind the console app
	// CRUD face (/api/v1/console/apps, APP-M1-06). nil keeps those
	// endpoints 503. The store is also the merge source the registry
	// loader consumes at startup (serve.go), so a console-created app
	// authenticates from the next process start on.
	Console *store.DB
	// Mobile wires the same credential store behind the §8 device faces
	// (APP-M7-01, /api/v1/mobile/*). nil keeps those endpoints 503.
	Mobile *store.DB
	// StatsLocation is the zone the console stats windows align to (the
	// digest flip zone, M3-00 拍板 4; APP-M4-02). nil falls back to UTC.
	StatsLocation *time.Location
	// BriefLocation is the zone the §5 briefing schedule and its rendered
	// window times live in (APP-M5-03; the brief section's own tz, falling
	// back to the digest zone at assembly). nil keeps the preview on
	// StatsLocation.
	BriefLocation *time.Location
	// Rosters supplies the silence schedule placeholder: nil keeps roster
	// endpoints off and every roster-named silence gate open (fail open).
	Rosters    *roster.Manager
	AckStore   ack.Store           // optional; nil keeps alert endpoints off
	Escalation *escalation.Manager // optional; enables ack-cancel of upgrades
	Incidents  *incident.Store     // optional; nil keeps incident endpoints off
	// CardCallbackEncryptKey verifies Feishu interactive-card callbacks
	// (POST /api/v1/callbacks/feishu). Empty keeps encrypted callbacks
	// rejected and the endpoint refuses plaintext card actions, so no card
	// action lands until the key is set; the endpoint itself needs an
	// AckStore to be useful.
	CardCallbackEncryptKey string
	// Digest wires the §10 aggregator: folding preferences collect events
	// into windows instead of delivering them. nil keeps every event
	// direct. DigestPrefs resolves per-audience preferences; nil falls
	// back to the category default table.
	Digest      *digest.Aggregator
	DigestPrefs *audience.PreferenceRegistry
	// Feeds wires the §9 RSS pull channel (边界审计 §4): the store the
	// notification service projects rss-classified channels into and the
	// endpoints that render it. nil keeps the pull half off — the rss
	// channel then behaves as an unknown provider. FeedSurfaces resolves
	// private feed tokens to audiences; FeedRelations is the read-time
	// subscription table a private feed consults per pull.
	Feeds         *feeds.Store
	FeedMeta      feeds.ChannelMeta
	FeedSurfaces  *audience.SurfaceRegistry
	FeedRelations *audience.Registry
	// Sources wires the §8 来源适配器: the registry mutator behind the
	// bot / MP / in-app entries, its surface registry for identity
	// resolution, and the per-entry configs (empty secret/token keeps
	// that endpoint 404). nil keeps every source entry off.
	Sources        *audience.SourceAdapter
	SourceSurfaces *audience.SurfaceRegistry
	SourceBot      BotSourceConfig
	SourceWeChatMP WeChatMPSourceConfig
	// Delivery is the §6 strategy件 (channel intensity × message
	// urgency × mode) built from the delivery: config block. The
	// trigger face (expandRef/category dimension) wires it into the
	// pipeline in a later batch; until then it is validated at
	// startup and held here for that face.
	Delivery *audience.DeliveryPolicy
	// Apps seeds the §13.1 集成者接入面 (namespaced app tokens with
	// 分级权限). nil keeps every /api/v1/apps/** endpoint 404.
	Apps *apps.Registry
	// AppRateLimit is the APP-M1-10 per-app quota backend. nil leaves the
	// app face unthrottled.
	AppRateLimit appratelimit.Limiter
	// Filter is the 关系矩阵×联系面绑定 intersection for the §13.3
	// dispatch face's three-way channel match. nil keeps dispatch's
	// relation half open (matching then keys on intensity only).
	Filter *audience.Filter
	// AppHistory is the app history store behind the dispatch face
	// (APP-M3-05 accepted-trigger rows) and the §13.4 delivery query
	// (APP-M3-03 merged read). nil keeps both faces working with no
	// history.
	AppHistory *store.DB
	// Audit is the §12 审计流水 store: when wired, the app query face
	// serves the namespace's trail and dispatch folds land in it.
	Audit *audit.Store
}

// NewServer creates a new server
func NewServer(config *Config) *Server {
	if config.Timeout == 0 {
		config.Timeout = 30 * time.Second
	}
	if config.MaxRequestBodyBytes <= 0 {
		config.MaxRequestBodyBytes = 1 << 20
	}

	notificationSvc := service.NewNotificationService(
		config.TemplateManager,
		config.Router,
		config.Runtime,
		config.Dedup,
		config.Queue,
	)
	// Digest aggregator (§10): when wired, folding preferences collect
	// events into windows instead of delivering them; nil keeps every
	// event direct.
	if config.Digest != nil {
		notificationSvc.SetDigest(config.Digest, config.DigestPrefs)
	}
	if config.Rules != nil {
		notificationSvc.SetRuleEngine(config.Rules)
		// The runtime manager observes shadow hits into the delivery log.
		notificationSvc.SetRuleObserver(config.Runtime)
		// The silence gate consults the roster read face for rules whose
		// silence names a roster; nil (no rosters configured) keeps those
		// gates open.
		config.Rules.SetRosterSource(config.Rosters)
	}

	handler := NewHandler(notificationSvc, config.Runtime, config.TemplateManager)
	handler.SetQueue(config.Queue)
	handler.SetWorkerRegistry(config.WorkerRegistry)
	if config.PublicBaseURL != "" {
		handler.SetPublicBaseURL(config.PublicBaseURL)
	}
	if config.Metrics != nil {
		handler.SetMetrics(config.Metrics)
	}
	if config.Rules != nil {
		handler.SetRuleEngine(config.Rules)
	}
	if config.Groups != nil {
		handler.SetGroupManager(config.Groups)
		// Group references in any channel list resolve through the
		// manager's live table.
		notificationSvc.SetGroupResolver(config.Groups.Resolver())
	}
	if config.Users != nil {
		// "user:" references in any channel list resolve through the
		// manager's audience/recipient tables, and the audience CRUD
		// endpoints serve its live table.
		notificationSvc.SetUserResolver(config.Users)
		handler.SetAudiencesManager(config.Users)
	}
	if config.Keys != nil {
		handler.SetKeyStore(config.Keys)
	}
	if config.Console != nil {
		handler.SetConsoleStore(config.Console)
		// The brief send ledger (APP-M5-02) rides the same store: a
		// store-less process keeps the ledger unwired, and SendBrief
		// refuses — the no-ledger process must not become the one
		// replica that double-sends.
		notificationSvc.SetBriefLedger(config.Console)
	}
	if config.Mobile != nil {
		handler.SetMobileStore(config.Mobile)
		// The same device table feeds the delivery fan-out (APP-M7-03):
		// user references expand with the registered devices, routed by
		// platform onto the enabled push providers.
		if config.Runtime != nil {
			notificationSvc.SetDeviceSource(&registeredDevices{db: config.Mobile, runtime: config.Runtime})
		}
	}
	handler.SetStatsLocation(config.StatsLocation)
	handler.SetBriefLocation(config.BriefLocation)
	// The store→registry mirror (APP-M1-08) built here and wired onto the
	// server below: the same mirror serves the §13.1 auth gate
	// (APP-M1-11), where every app-face request re-reads the store row
	// first so another replica's create/revoke/disable is honored without
	// a restart.
	var appMirror *appplatform.Mirror
	if config.Console != nil && config.Apps != nil {
		appMirror = appplatform.NewMirror(config.Apps, config.Console)
		handler.SetAppPlatform(appMirror)
	}
	// Plain channel names that are not provider instances resolve through
	// the router's channels block (an explicit provider always wins).
	notificationSvc.SetChannelResolver(config.Router)
	if config.Rosters != nil {
		handler.SetRosterManager(config.Rosters)
	}
	if config.AckStore != nil {
		handler.SetAckStore(config.AckStore)
	}
	if config.Escalation != nil {
		handler.SetEscalationManager(config.Escalation)
		// The manager arms upgrades for routed rule events; the service
		// delivers them when one fires. An ack arriving through the API
		// cancels via the handler's reference to the same manager.
		notificationSvc.SetEscalationScheduler(config.Escalation)
		config.Escalation.SetNotifier(notificationSvc)
	}
	if config.Incidents != nil {
		handler.SetIncidentStore(config.Incidents)
		notificationSvc.SetIncidentStore(config.Incidents)
		// The engine reports recovered alert groups (fired, match stopped
		// holding); the service closes the episode and delivers the
		// recovery summary on the episode's original channels.
		if config.Rules != nil {
			config.Rules.SetResolvedFunc(notificationSvc.HandleResolved)
		}
	}
	if config.CardCallbackEncryptKey != "" {
		handler.SetCardCallbackKey(config.CardCallbackEncryptKey)
	}
	// RSS pull channel (§9): the service projects rss-classified channels
	// into the store; the feed endpoints render it back out. nil keeps
	// the pull half off entirely.
	if config.Feeds != nil {
		notificationSvc.SetFeeds(config.Feeds)
		handler.SetFeeds(config.Feeds, config.FeedMeta, config.FeedSurfaces, config.FeedRelations)
	}
	// Source adapters (§8): platform entries converge external actions
	// (bot /start /stop, MP follow events, in-app checkboxes) onto the
	// registries. nil keeps every entry off.
	if config.Sources != nil {
		handler.SetSources(config.Sources, config.SourceSurfaces, config.SourceBot, config.SourceWeChatMP)
	}

	s := &Server{
		addr:                config.Addr,
		maxRequestBodyBytes: config.MaxRequestBodyBytes,
		requestBodyLimits:   config.RequestBodyLimits,
		handler:             handler,
		auth:                config.Auth,
		apps:                config.Apps,
		appLimit:            config.AppRateLimit,
		delivery:            config.Delivery,
		filter:              config.Filter,
		audit:               config.Audit,
		relations:           config.FeedRelations,
		appHistory:          config.AppHistory,
		notificationSvc:     notificationSvc,
	}
	// The auth gate folds the store row per request (APP-M1-11); the
	// mirror is nil without a console store and the gate stays
	// registry-only.
	s.appPlatform = appMirror
	if config.Audit != nil {
		// Dispatch fold audits (§11 去重/折叠明细) land in the same
		// trail the registries record into — one 流水 answers 谁在何时
		// 改了什么 and 为什么这条没投.
		notificationSvc.SetFoldAudit(config.Audit)
	}
	// §13.3 dispatch face candidate resolution rides the process-wide
	// contact-surface table (the same registry heraldd seeds for feeds
	// and sources); nil keeps dispatch on reference expansion alone.
	notificationSvc.SetSurfaces(config.FeedSurfaces)

	mux := http.NewServeMux()

	// Public endpoints
	mux.HandleFunc("/api/v1/status", s.handleStatus)
	mux.HandleFunc("/api/v1/auth/login", s.auth.HandleLogin)
	mux.HandleFunc("/api/v1/auth/register", s.auth.HandleRegister)
	mux.HandleFunc("/api/v1/auth/refresh", s.auth.HandleRefresh)
	mux.HandleFunc("/api/v1/auth/me", s.auth.HandleMe)
	mux.HandleFunc("/api/v1/auth/password", s.withAuth(s.auth.HandlePasswordChange))
	mux.HandleFunc("/api/v1/keys", s.withAuth(s.handler.HandleKeys))
	mux.HandleFunc("/api/v1/keys/{id}", s.withAuth(s.handler.HandleKeyByID))
	// Console app face (APP-M1-06): operator CRUD over platform apps.
	mux.HandleFunc("GET /api/v1/console/apps", s.withAuth(s.handler.HandleConsoleApps))
	mux.HandleFunc("POST /api/v1/console/apps", s.withAuth(s.handler.HandleConsoleApps))
	mux.HandleFunc("GET /api/v1/console/apps/{id}", s.withAuth(s.handler.HandleConsoleAppByID))
	// APP-M3-04: the owner-scoped delivery history face rides the same
	// dashboard identity gate as the rest of the console. Unqualified
	// method (like the app face) so the handler answers 405 itself.
	mux.HandleFunc("/api/v1/console/apps/{id}/deliveries", s.withAuth(s.handleConsoleAppDeliveries))
	// APP-M4-03: the owner-scoped stats face behind the detail page's
	// 24h/7d aggregation. Unqualified method, same 405 rationale.
	mux.HandleFunc("/api/v1/console/apps/{id}/stats", s.withAuth(s.handler.HandleConsoleAppStats))
	mux.HandleFunc("POST /api/v1/console/apps/{id}/secrets", s.withAuth(s.handler.HandleConsoleAppSecrets))
	mux.HandleFunc("DELETE /api/v1/console/apps/{id}/secrets/{sid}", s.withAuth(s.handler.HandleConsoleAppSecretByID))
	mux.HandleFunc("POST /api/v1/console/apps/{id}/disable", s.withAuth(s.handler.HandleConsoleAppStatus))
	mux.HandleFunc("POST /api/v1/console/apps/{id}/enable", s.withAuth(s.handler.HandleConsoleAppStatus))
	// APP-M5-02: per-app briefing switch and the render-only preview,
	// both behind the M2-03 console gate. Unqualified methods — the
	// handlers own their 405 (same rationale as the stats face).
	mux.HandleFunc("/api/v1/console/apps/{id}/brief", s.withAuth(s.handler.HandleConsoleAppBrief))
	mux.HandleFunc("/api/v1/console/apps/{id}/brief/preview", s.withAuth(s.handler.HandleConsoleAppBriefPreview))
	// Registration approval face (APP-M2-02/M2-03): operator queue and
	// approval — global management, admin-only.
	mux.HandleFunc("GET /api/v1/console/users", s.withAdmin(s.handler.HandleConsoleUsers))
	mux.HandleFunc("POST /api/v1/console/users/{username}/approve", s.withAdmin(s.handler.HandleConsoleUserApprove))

	// §8 mobile device faces (APP-M7-01, contract
	// docs/design/mobile-push-contract.md): user-JWT clients register,
	// list and unbind their push devices. Unqualified methods — the
	// handlers own their 405.
	mux.HandleFunc("/api/v1/mobile/register-device", s.withAuth(s.handler.HandleMobileRegisterDevice))
	mux.HandleFunc("/api/v1/mobile/devices", s.withAuth(s.handler.HandleMobileDevices))
	mux.HandleFunc("/api/v1/mobile/devices/{id}", s.withAuth(s.handler.HandleMobileDeviceByID))
	mux.HandleFunc("/api/v1/mobile/notifications", s.withAuth(s.handler.HandleMobileNotifications))

	// Protected endpoints
	mux.HandleFunc("/api/v1/notify", s.withAuth(s.handleNotify))
	mux.HandleFunc("/api/v1/overview", s.withAuth(s.handleOverview))
	mux.HandleFunc("/api/v1/metrics/history", s.withAuth(s.handleMetricsHistory))
	mux.HandleFunc("/api/v1/providers", s.withAuth(s.handleProviders))
	mux.HandleFunc("/api/v1/workers", s.withAuth(s.handleWorkers))
	mux.HandleFunc("/api/v1/queue", s.withAuth(s.handleQueue))
	mux.HandleFunc("/api/v1/providers/{name}/enable", s.withAuth(s.handleProviderEnable))
	mux.HandleFunc("/api/v1/providers/{name}/disable", s.withAuth(s.handleProviderDisable))
	mux.HandleFunc("/api/v1/logs", s.withAuth(s.handleLogs))
	mux.HandleFunc("/api/v1/logs/stats", s.withAuth(s.handleLogsStats))
	mux.HandleFunc("/api/v1/logs/timeseries", s.withAuth(s.handleLogsTimeseries))
	mux.HandleFunc("/api/v1/logs/{id}", s.withAuth(s.handleLogByID))
	mux.HandleFunc("/api/v1/deliveries", s.withAuth(s.handleDeliveries))
	mux.HandleFunc("/api/v1/deliveries/stats", s.withAuth(s.handleDeliveriesStats))
	mux.HandleFunc("/api/v1/deliveries/{id}", s.withAuth(s.handleDeliveryByID))
	mux.HandleFunc("/api/v1/config/{name}", s.withAuth(s.handleProviderConfig))

	// Template management
	mux.HandleFunc("/api/v1/templates", s.withAuth(s.handleTemplates))
	mux.HandleFunc("/api/v1/templates/create", s.withAuth(s.handleCreateTemplate))
	mux.HandleFunc("/api/v1/templates/{id}", s.withAuth(s.handleTemplateByID))

	// Rule management
	mux.HandleFunc("/api/v1/rules", s.withAuth(s.handleRules))
	mux.HandleFunc("/api/v1/rules/{id}", s.withAuth(s.handleRuleByID))
	mux.HandleFunc("/api/v1/groups", s.withAuth(s.handleGroups))
	mux.HandleFunc("/api/v1/groups/{id}", s.withAuth(s.handleGroupByID))
	mux.HandleFunc("/api/v1/audiences", s.withAuth(s.handleAudiences))
	mux.HandleFunc("/api/v1/audiences/{id}", s.withAuth(s.handleAudienceByID))
	mux.HandleFunc("/api/v1/rosters", s.withAuth(s.handleRosters))
	mux.HandleFunc("/api/v1/rosters/{id}", s.withAuth(s.handleRosterByID))
	mux.HandleFunc("/api/v1/alerts/{id}", s.withAuth(s.handleAlertByID))
	mux.HandleFunc("/api/v1/alerts/{id}/ack", s.withAuth(s.handleAlertAck))
	// Feishu's servers call this endpoint — it authenticates with the
	// card-callback encryption key, not with the API token.
	mux.HandleFunc("/api/v1/callbacks/feishu", s.handler.HandleFeishuCallback)

	// Incident ledger
	mux.HandleFunc("/api/v1/incidents", s.withAuth(s.handleIncidents))
	mux.HandleFunc("/api/v1/incidents/{id}", s.withAuth(s.handleIncidentByID))

	// RSS pull channel (§9): readers pull on their own cadence with no
	// auth headers, so the private feed's URL token IS the credential —
	// the same trust shape as the unauthenticated bot callbacks.
	mux.HandleFunc("/feeds/{name}", s.handler.HandleFeed)
	mux.HandleFunc("/feeds/private/{name}", s.handler.HandlePrivateFeed)
	mux.HandleFunc("/api/v1/feeds", s.withAuth(s.handler.HandleFeedsIndex))

	// §13.1 集成者接入面: app-token auth (分级权限), independent of the
	// operator API key. The namespace rides in the path.
	mux.HandleFunc("/api/v1/apps/{app}", s.withApp(apps.ScopeQuery, s.handleAppShow))
	mux.HandleFunc("/api/v1/apps", s.withAuth(s.handleAppList))
	mux.HandleFunc("/api/v1/apps/{app}/categories", s.handleAppCategories)
	// §13.2 policy overrides: each family PUTs its own shape, the
	// aggregate GET reads the whole set back.
	mux.HandleFunc("/api/v1/apps/{app}/policies", s.handleAppPoliciesRead)
	mux.HandleFunc("/api/v1/apps/{app}/policies/intensity", s.handleAppPoliciesIntensity)
	mux.HandleFunc("/api/v1/apps/{app}/policies/delivery-mode", s.handleAppPoliciesMode)
	mux.HandleFunc("/api/v1/apps/{app}/policies/escalation", s.handleAppPoliciesEscalation)
	mux.HandleFunc("/api/v1/apps/{app}/policies/dedup", s.handleAppPoliciesDedup)
	// §13.2 模板注册: namespace-scoped templates with per-channel
	// bindings; rendering stays inside the namespace.
	mux.HandleFunc("/api/v1/apps/{app}/templates", s.handleAppTemplates)
	mux.HandleFunc("/api/v1/apps/{app}/templates/{id}", s.handleAppTemplateByID)
	mux.HandleFunc("/api/v1/apps/{app}/callback", s.handleAppCallback)
	// §13.3 触发面: the namespaced dispatch with full policy semantics —
	// /notify stays the anonymous-compatible face.
	mux.HandleFunc("/api/v1/apps/{app}/dispatch", s.handleAppDispatch)
	// 告警通道设计 §3 事件接入适配面: integrator event semantics
	// (kind/severity/target + outbox id) mapped onto the dispatch face.
	mux.HandleFunc("/api/v1/apps/{app}/events", s.handleAppEvents)
	// §13.4 查询面: the namespace's own delivery attempts and trail,
	// plus the operator-side 受众关系 read.
	mux.HandleFunc("/api/v1/apps/{app}/deliveries", s.handleAppDeliveries)
	mux.HandleFunc("/api/v1/apps/{app}/audit", s.handleAppAudit)
	mux.HandleFunc("/api/v1/audiences/{id}/relations", s.withAuth(s.handleAudienceRelations))

	// §8 source entries: platform-vouched callbacks authenticate with
	// their shared secrets, the in-app checkbox face sits behind the
	// API token like the rest of the operator surface.
	mux.HandleFunc("/api/v1/callbacks/bot", s.handler.HandleBotCallback)
	mux.HandleFunc("/api/v1/callbacks/wechat-mp", s.handler.HandleWeChatMPCallback)
	mux.HandleFunc("/api/v1/audiences/{id}/subscriptions", s.withAuth(s.handler.HandleSubscriptions))
	// 联系面绑定: the operator-side machine entry for integrators whose
	// users' contact info lives outside Herald (bot/公众号 only cover
	// platform-vouched follows).
	mux.HandleFunc("/api/v1/audiences/{id}/surfaces", s.withAuth(s.handler.HandleAudienceSurfaces))

	s.server = &http.Server{
		Addr:         config.Addr,
		Handler:      s.limitRequestBodies(mux),
		ReadTimeout:  config.Timeout,
		WriteTimeout: config.Timeout,
	}

	return s
}

func (s *Server) limitRequestBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := s.maxRequestBodyBytes
		for pattern, routeLimit := range s.requestBodyLimits {
			if routeLimit > 0 {
				if matched, _ := path.Match(pattern, r.URL.Path); matched && routeLimit < limit {
					limit = routeLimit
				}
			}
		}
		if r.Body != nil && r.Body != http.NoBody {
			body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
			if err != nil {
				http.Error(w, "failed to read request body", http.StatusBadRequest)
				return
			}
			if int64(len(body)) > limit {
				logger.Warn("request body exceeds configured limit", "method", r.Method, "remote", r.RemoteAddr, "limit_bytes", limit)
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		next.ServeHTTP(w, r)
	})
}

// SendBrief hands one collected snapshot to the delivery pipeline — the
// brief loop's send face (APP-M5-03). The ledger decides sent vs
// skipped; the result is the caller's logging material.
func (s *Server) SendBrief(snap brief.Snapshot, loc *time.Location) (service.BriefSendResult, error) {
	return s.notificationSvc.SendBrief(snap, loc)
}

// Start starts the server
// Handler exposes the routed http.Handler: embedding hosts and the
// apps-sdk integration tests mount the API without binding a listener.
func (s *Server) Handler() http.Handler { return s.server.Handler }

func (s *Server) Start(ctx context.Context) error {
	logger.Info("server starting", "addr", s.addr)

	if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}

	return nil
}

// SetWebSocketServer sets the websocket server for worker endpoints.
func (s *Server) SetWebSocketServer(wsServer *websocket.Server) {
	s.handler.SetWebSocketServer(wsServer)
}

// Shutdown shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	logger.Info("server shutting down")
	return s.server.Shutdown(ctx)
}

func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleNotify(w, r)
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleOverview(w, r)
}

func (s *Server) handleMetricsHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleMetricsHistory(w, r)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleStatus(w, r)
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleProviders(w, r)
}

func (s *Server) handleWorkers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleWorkers(w, r)
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleQueue(w, r)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleLogs(w, r)
}

func (s *Server) handleLogsStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleLogsStats(w, r)
}

func (s *Server) handleLogsTimeseries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleLogsTimeseries(w, r)
}

func (s *Server) handleLogByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleLogByID(w, r)
}

func (s *Server) handleDeliveries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleDeliveries(w, r)
}

func (s *Server) handleDeliveriesStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleDeliveriesStats(w, r)
}

func (s *Server) handleDeliveryByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handler.HandleDeliveryByID(w, r)
}

func (s *Server) handleProviderConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "provider name is required", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.handler.HandleProviderConfig(w, r, name)
	case http.MethodPut, http.MethodPost:
		s.handler.HandleUpdateProviderConfig(w, r, name)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleProviderEnable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "provider name is required", http.StatusBadRequest)
		return
	}
	s.handler.HandleEnableProviderWithName(w, r, name)
}

func (s *Server) handleProviderDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "provider name is required", http.StatusBadRequest)
		return
	}
	s.handler.HandleDisableProviderWithName(w, r, name)
}

// withAuth wraps a handler with authentication middleware
func (s *Server) withAuth(fn http.HandlerFunc) http.HandlerFunc {
	if s.auth == nil || !s.auth.IsEnabled() {
		return fn
	}
	return s.auth.Middleware(fn).ServeHTTP
}

// withAdmin is withAuth plus an operator check (APP-M2-03): global
// management faces (registration approval, cross-owner listings) refuse
// regular users with 403. Admin JWTs, API keys and the auth-disabled mode
// pass; a regular JWT user does not.
func (s *Server) withAdmin(fn http.HandlerFunc) http.HandlerFunc {
	return s.withAuth(func(w http.ResponseWriter, r *http.Request) {
		if id := auth.IdentityFrom(r); !id.IsAdmin() {
			s.handler.respondError(w, http.StatusForbidden, "administrator privileges required")
			return
		}
		fn(w, r)
	})
}

// Template management handlers

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleTemplates(w, r)
}

func (s *Server) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleCreateTemplate(w, r)
}

func (s *Server) handleTemplateByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleTemplateByID(w, r)
}

// Rule management handlers

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleRules(w, r)
}

func (s *Server) handleRuleByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleRuleByID(w, r)
}

func (s *Server) handleGroups(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleGroups(w, r)
}

func (s *Server) handleGroupByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleGroupByID(w, r)
}

func (s *Server) handleAudiences(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleAudiences(w, r)
}

func (s *Server) handleAudienceByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleAudienceByID(w, r)
}

func (s *Server) handleRosters(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleRosters(w, r)
}

func (s *Server) handleRosterByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleRosterByID(w, r)
}

// Alert acknowledgement handlers

func (s *Server) handleAlertByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleAlertByID(w, r)
}

func (s *Server) handleAlertAck(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleAlertAck(w, r)
}

func (s *Server) handleIncidents(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleIncidents(w, r)
}

// SetCardCallbackKey sets the Feishu card-callback encryption key on the
// underlying handler.
func (s *Server) SetCardCallbackKey(key string) {
	s.handler.SetCardCallbackKey(key)
}

// FlushDigestBatch flushes one flipped digest window through the
// pipeline — the digest flip loop's callback face (§10 定时器).
func (s *Server) FlushDigestBatch(b digest.Batch) error {
	return s.notificationSvc.FlushDigestBatch(b)
}

func (s *Server) handleIncidentByID(w http.ResponseWriter, r *http.Request) {
	s.handler.HandleIncidentByID(w, r)
}
