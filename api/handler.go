package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/ack"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/escalation"
	"github.com/cuihairu/herald/core/feeds"
	"github.com/cuihairu/herald/core/groups"
	"github.com/cuihairu/herald/core/incident"
	"github.com/cuihairu/herald/core/metrics"
	"github.com/cuihairu/herald/core/roster"
	"github.com/cuihairu/herald/core/rules"
	"github.com/cuihairu/herald/core/runtime"
	"github.com/cuihairu/herald/core/service"
	"github.com/cuihairu/herald/core/template"
	"github.com/cuihairu/herald/core/websocket"
	"github.com/cuihairu/herald/core/worker"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// Handler handles HTTP requests
type Handler struct {
	notificationSvc  *service.NotificationService
	runtime          *runtime.Manager
	templateManager  *template.Manager
	workerRegistry   *worker.Registry
	metrics          *metrics.Sampler
	_wsServer        *websocket.Server
	queue            core.Queue
	rulesEngine      *rules.Engine
	groupsManager    *groups.Manager
	audiencesManager *audience.Manager
	rostersManager   *roster.Manager
	keysDB           *store.DB
	consoleDB        *store.DB
	// mobileDB is the device table behind the §8 mobile faces (APP-M7-01);
	// nil keeps them answering 503.
	mobileDB *store.DB
	// statsLoc is the zone the console stats windows align to (the digest
	// flip zone per M3-00 拍板 4); nil falls back to UTC (APP-M4-02).
	statsLoc *time.Location
	// briefLoc is the zone the §5 briefing schedule and its rendered
	// window times live in (APP-M5-03); nil keeps the preview on statsLoc
	// so a process without a brief section renders in the digest zone.
	briefLoc *time.Location
	// appPlatform mirrors console store writes into the runtime app
	// registry (APP-M1-08), so the §13.1 app face authenticates the new
	// state on the next request instead of after a restart. Nil (no
	// registry wired) keeps the console store-only.
	appPlatform    *appplatform.Mirror
	ackStore       ack.Store
	escalation     *escalation.Manager
	incidents      *incident.Store
	cardEncryptKey string
	idempotency    *notifyIdempotency
	feedStore      *feeds.Store
	feedMeta       feeds.ChannelMeta
	feedSurfaces   *audience.SurfaceRegistry
	feedRelations  *audience.Registry
	// §8 source adapters: the registry mutator, the reverse identity
	// index, and the two platform entry configs (empty config = that
	// endpoint stays 404).
	sourceAdapter  *audience.SourceAdapter
	sourceSurfaces *audience.SurfaceRegistry
	sourceBot      BotSourceConfig
	sourceMP       WeChatMPSourceConfig
	// publicBaseURL is server.public_base_url (APP-M1-09): the origin
	// clients reach through the API gateway. Empty keeps public URLs
	// relative; when set, the feed index joins it onto the feed paths so
	// copied addresses work from outside the internal bind.
	publicBaseURL string
}

// NewHandler creates a new handler
func NewHandler(notificationSvc *service.NotificationService, rt *runtime.Manager, templateMgr *template.Manager) *Handler {
	if templateMgr == nil {
		templateMgr = template.NewManager()
	}
	return &Handler{
		notificationSvc: notificationSvc,
		runtime:         rt,
		templateManager: templateMgr,
		idempotency:     newNotifyIdempotency(0),
	}
}

// SetWebSocketServer sets the WebSocket server
func (h *Handler) SetWebSocketServer(wsServer *websocket.Server) {
	h._wsServer = wsServer
}

// SetWorkerRegistry sets the shared worker registry for worker status endpoints.
func (h *Handler) SetWorkerRegistry(registry *worker.Registry) {
	h.workerRegistry = registry
}

// SetMetrics wires the process metrics sampler for the history endpoint.
func (h *Handler) SetMetrics(s *metrics.Sampler) {
	h.metrics = s
}

// SetCardCallbackKey sets the Feishu card-callback encryption key. Empty
// (the default) keeps encrypted callbacks rejected with 501; plaintext
// callbacks and the URL verification challenge work either way.
func (h *Handler) SetCardCallbackKey(key string) {
	h.cardEncryptKey = key
}

// SetPublicBaseURL sets the externally reachable origin (APP-M1-09) the
// feed index prefixes onto feed paths. Empty keeps them relative.
func (h *Handler) SetPublicBaseURL(base string) {
	h.publicBaseURL = strings.TrimSuffix(base, "/")
}

// GetTemplateManager returns the template manager
func (h *Handler) GetTemplateManager() *template.Manager {
	return h.templateManager
}

// getQueue returns the queue for observability endpoints.
func (h *Handler) getQueue() core.Queue {
	return h.queue
}

// SetQueue sets the queue reference used by status endpoints.
func (h *Handler) SetQueue(q core.Queue) {
	h.queue = q
}

// SetRuleEngine attaches the rule engine for rule CRUD endpoints.
func (h *Handler) SetRuleEngine(engine *rules.Engine) {
	h.rulesEngine = engine
}

// SetGroupManager attaches the notification group manager for group CRUD
// endpoints.
func (h *Handler) SetGroupManager(m *groups.Manager) {
	h.groupsManager = m
}

// SetAudiencesManager attaches the audience manager for audience CRUD
// endpoints (the write half of the user-level tables).
func (h *Handler) SetAudiencesManager(m *audience.Manager) {
	h.audiencesManager = m
}

// SetRosterManager attaches the duty roster manager for roster CRUD
// endpoints (the push face of the silence schedule placeholder).
func (h *Handler) SetRosterManager(m *roster.Manager) {
	h.rostersManager = m
}

// SetAckStore attaches the alert acknowledgement store for alert endpoints.
func (h *Handler) SetAckStore(s ack.Store) {
	h.ackStore = s
}

// SetEscalationManager attaches the escalation manager so an ack arriving
// in time cancels the pending upgrade for the alert.
func (h *Handler) SetEscalationManager(m *escalation.Manager) {
	h.escalation = m
}

// SetIncidentStore attaches the incident ledger for the query endpoints.
func (h *Handler) SetIncidentStore(store *incident.Store) {
	h.incidents = store
}

// Response is a response
type Response struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

func (h *Handler) respondJSON(w http.ResponseWriter, data *Response) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func (h *Handler) respondError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(&Response{Code: status, Message: message})
}
