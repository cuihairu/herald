package runtime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/deliverystore"
	"github.com/cuihairu/herald/core/limiter"
	"github.com/cuihairu/herald/core/logstore"
	"github.com/cuihairu/herald/core/retry"
	"github.com/cuihairu/herald/core/rules"
)

// Manager manages provider runtimes.
type Manager struct {
	mu        sync.RWMutex
	providers map[string]*registeredProvider
	factories map[string]core.ProviderFactory
	logStore  *logstore.LogStore
	// deliveryStore owns the delivery state machine (lifecycle status
	// and retry progression) per task, separate from the log store which
	// records factual events. Neither writes state into the other.
	deliveryStore *deliverystore.Store
	retryer       *retry.Retryer
	shadowSampler *rules.ShadowSampler
	limiters      *limiter.Manager
	callbackSink  CallbackSink
}

// CallbackSink observes settled deliveries (the §13.5 webhook 回调:
// heraldd wires the app callback emitter here). Called inline on the
// settling goroutine — implementations must be cheap (enqueue, not
// HTTP) and must not re-enter the manager.
type CallbackSink interface {
	OnSettle(task *core.DeliveryTask, err error)
}

// SetCallbackSink wires the settle observer. Nil clears it.
func (m *Manager) SetCallbackSink(sink CallbackSink) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callbackSink = sink
}

var providerSchemas = map[string]map[string]string{
	"telegram":   {"token": "string", "chat_id": "string", "parse_mode": "string", "api_url": "string"},
	"feishu":     {"webhook_url": "string", "sign_secret": "string"},
	"wecom":      {"webhook_url": "string", "key": "string"},
	"dingtalk":   {"webhook_url": "string", "access_token": "string", "secret": "string"},
	"slack":      {"webhook_url": "string"},
	"discord":    {"webhook_url": "string", "webhook_id": "string", "webhook_token": "string", "bot_token": "string", "channel_id": "string", "api_url": "string"},
	"email":      {"host": "string", "port": "number", "username": "string", "password": "string", "from": "string", "from_name": "string"},
	"webhook":    {"url": "string", "method": "string", "headers": "object"},
	"wechat":     {"service": "string", "send_key": "string", "token": "string", "app_token": "string", "uid": "string"},
	"wechatmp":   {"app_id": "string", "app_secret": "string", "template_id": "string", "default_url": "string"},
	"aliyunsms":  {"access_key_id": "string", "access_key_secret": "string", "sign_name": "string", "region": "string", "endpoint": "string"},
	"tencentsms": {"secret_id": "string", "secret_key": "string", "app_id": "string", "sign_name": "string", "region": "string", "endpoint": "string"},
	"neteasesms": {"app_key": "string", "app_secret": "string", "endpoint": "string"},
	"fcm":        {"project_id": "string", "client_email": "string", "private_key": "string", "endpoint": "string"},
	"apns":       {"key_id": "string", "team_id": "string", "private_key": "string", "cert_pem": "string", "topic": "string", "push_type": "string", "priority": "number", "endpoint": "string"},
	"jpush":      {"app_key": "string", "master_secret": "string", "platform": "string", "apns_production": "bool", "time_to_live": "number", "endpoint": "string"},
	"getui":      {"app_id": "string", "app_key": "string", "master_secret": "string", "ttl": "number", "click_type": "string", "endpoint": "string"},
	"bark":       {"device_key": "string", "server": "string", "group": "string", "ttl": "number", "sound": "string", "url": "string", "level_sound": "object"},
}

type registeredProvider struct {
	name     string
	provider core.Provider
	enabled  bool
}

// NewManager creates a new runtime manager.
func NewManager(logLimit int, retryCfg ...*retry.Config) *Manager {
	var r *retry.Retryer
	if len(retryCfg) > 0 && retryCfg[0] != nil {
		r = retry.NewRetryer(retryCfg[0])
	}
	return &Manager{
		providers:     make(map[string]*registeredProvider),
		factories:     make(map[string]core.ProviderFactory),
		logStore:      logstore.New(logLimit),
		deliveryStore: deliverystore.New(logLimit),
		retryer:       r,
		shadowSampler: rules.NewDefaultShadowSampler(),
	}
}

// RecordShadow implements the rule observer contract: it records a
// shadow-mode rule hit into the delivery log stream (status "shadow"),
// sampled per rule so high-QPS traffic does not flood the ring buffer.
// The counter it advances is the one the rules API reports: how often the
// rule would have fired had it been active. Every hit also feeds the
// rule's sample ring (independent of the log sampling) so the detail view
// always shows the latest hits.
func (m *Manager) RecordShadow(ruleID string, channels []string, n *core.Notification) {
	m.shadowSampler.AddSample(ruleID, rules.ShadowSample{
		Type:     n.Type,
		Level:    n.Level,
		Title:    notificationTitle(n),
		Channels: channels,
	})
	if !m.shadowSampler.ShouldRecord(rules.KindShadow, ruleID) {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "shadow:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "shadow",
		CreatedAt: now,
		RuleID:    ruleID,
		WouldFire: true,
		MatchedAt: now,
		Channels:  channels,
	})
}

// RecordEvalError implements the rule observer contract: it records a
// rule expression that failed to evaluate. Errors are never sampled —
// they usually mean a misconfigured rule and every occurrence matters.
func (m *Manager) RecordEvalError(ruleID string, err error, n *core.Notification) {
	if err == nil {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "ruleerr:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "shadow",
		Error:     err.Error(),
		CreatedAt: now,
		RuleID:    ruleID,
		MatchedAt: now,
	})
}

// RecordForPending implements the rule observer contract: it records an
// event suppressed because the governing rule's "for" window was still
// running. Suppressions are sampled per rule like shadow hits — a pending
// window is exactly the noise-reduction scenario where volume is high.
func (m *Manager) RecordForPending(ruleID string, n *core.Notification) {
	if !m.shadowSampler.ShouldRecord(rules.KindForPending, ruleID) {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "forpending:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "pending",
		CreatedAt: now,
		RuleID:    ruleID,
		MatchedAt: now,
	})
}

// RecordGroupFolded implements the rule observer contract: it records an
// event counted into an open group-aggregation round instead of being
// delivered. Folded events are sampled per rule like shadow hits — folding
// exists exactly for the high-volume scenario.
func (m *Manager) RecordGroupFolded(ruleID string, n *core.Notification) {
	if !m.shadowSampler.ShouldRecord(rules.KindGroupFolded, ruleID) {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "folded:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "folded",
		CreatedAt: now,
		RuleID:    ruleID,
		MatchedAt: now,
	})
}

// RecordInhibited implements the rule observer contract: it records an
// event withheld because the rule's inhibit.source root cause is currently
// present for the same equal-field values. Sampled per rule like shadow
// hits — a storm of sub-alerts under one root cause is exactly the
// high-volume scenario inhibition exists for.
func (m *Manager) RecordInhibited(ruleID string, n *core.Notification) {
	if !m.shadowSampler.ShouldRecord(rules.KindInhibited, ruleID) {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "inhibited:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "inhibited",
		CreatedAt: now,
		RuleID:    ruleID,
		MatchedAt: now,
	})
}

// RecordSilenced implements the rule observer contract: it records an
// event withheld because the rule's daily silence window covers the
// current time. Sampled per rule like shadow hits.
func (m *Manager) RecordSilenced(ruleID string, n *core.Notification) {
	if !m.shadowSampler.ShouldRecord(rules.KindSilenced, ruleID) {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "silenced:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "silenced",
		CreatedAt: now,
		RuleID:    ruleID,
		MatchedAt: now,
	})
}

// RecordSuppressed implements the rule observer contract: it records an
// event withheld by an explicit suppress action or by the default deny
// policy (ruleID empty there — the configuration decided). Sampled per
// rule like shadow hits: unconditional filters exist exactly for the
// high-volume traffic nobody wants page through.
func (m *Manager) RecordSuppressed(ruleID string, n *core.Notification) {
	if !m.shadowSampler.ShouldRecord(rules.KindSuppressed, ruleID) {
		return
	}
	now := time.Now()
	m.logStore.Add(&logstore.TaskLog{
		ID:        "suppressed:" + ruleID + ":" + n.ID,
		Level:     n.Level,
		Status:    "suppressed",
		CreatedAt: now,
		RuleID:    ruleID,
		MatchedAt: now,
	})
}

// ShadowRuleCount returns how many times a rule has matched during shadow
// evaluation so far — the exact total behind the sampled log entries, and
// the number the rules API serves as `shadow_hits`.
//
// Only KindShadow observations count. Events the engine withheld for other
// reasons (for-window pending, group folding, inhibition, silence,
// explicit suppression) have their own kinds: counting them here would
// report "would have fired" as "did anything at all", which is exactly the
// number an operator reads before switching a rule to active.
func (m *Manager) ShadowRuleCount(ruleID string) uint64 {
	return m.shadowSampler.Count(rules.KindShadow, ruleID)
}

// ShadowStats returns the full shadow observation state of one rule: the
// exact total behind ShadowRuleCount, the trailing 24h/7d windows and the
// latest hit samples. Process-local like the counter (restart resets it);
// the rule detail read surface serves it as `shadow_stats`.
func (m *Manager) ShadowStats(ruleID string) rules.ShadowStats {
	return m.shadowSampler.Stats(ruleID)
}

// notificationTitle reads a notification's inline title; notifications
// built from templates have none and the sample simply omits it.
func notificationTitle(n *core.Notification) string {
	if n.Content == nil {
		return ""
	}
	return n.Content.Title
}

// RegisterFactory registers a provider factory keyed by provider type.
func (m *Manager) RegisterFactory(factory core.ProviderFactory) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.factories[factory.Name()] = factory
}

// RegisterProvider registers a provider instance using the supplied instance name.
func (m *Manager) RegisterProvider(name string, provider core.Provider, enabled ...bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.providers[name]; exists {
		return fmt.Errorf("provider already registered: %s", name)
	}

	isEnabled := true
	if len(enabled) > 0 {
		isEnabled = enabled[0]
	}

	m.providers[name] = &registeredProvider{
		name:     name,
		provider: provider,
		enabled:  isEnabled,
	}
	return nil
}

// CreateProvider creates a provider from config using its provider type.
func (m *Manager) CreateProvider(providerType string, config map[string]interface{}) (core.Provider, error) {
	m.mu.RLock()
	factory, ok := m.factories[providerType]
	m.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("factory not found: %s", providerType)
	}

	return factory.Create(config)
}

// GetProviderType returns the provider type for a registered instance.
func (m *Manager) GetProviderType(name string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entry, ok := m.providers[name]
	if !ok {
		return "", fmt.Errorf("provider not found: %s", name)
	}

	return entry.provider.Type(), nil
}

// GetProviderSchema returns the config schema for a provider type.
func (m *Manager) GetProviderSchema(providerType string) map[string]string {
	if schema, ok := providerSchemas[providerType]; ok {
		result := make(map[string]string, len(schema))
		for k, v := range schema {
			result[k] = v
		}
		return result
	}
	return map[string]string{"config": "object"}
}

// GetProvider returns a provider by instance name.
func (m *Manager) GetProvider(name string) (core.Provider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entry, ok := m.providers[name]
	if !ok {
		return nil, fmt.Errorf("provider not found: %s", name)
	}

	return entry.provider, nil
}

// GetProviders returns all registered providers.
func (m *Manager) GetProviders() []core.Provider {
	m.mu.RLock()
	defer m.mu.RUnlock()

	providers := make([]core.Provider, 0, len(m.providers))
	for _, entry := range m.providers {
		providers = append(providers, entry.provider)
	}

	return providers
}

// GetProviderStatus returns the status of all providers.
func (m *Manager) GetProviderStatus() []*core.ProviderStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()

	statuses := make([]*core.ProviderStatus, 0, len(m.providers))
	for name, entry := range m.providers {
		s := entry.provider.Status()
		s.Name = name
		s.Enabled = entry.enabled
		statuses = append(statuses, s)
	}

	// map iteration order is random; return providers in stable order:
	// enabled first, then alphabetical by name, so the dashboard renders
	// deterministically with active providers on top.
	sort.SliceStable(statuses, func(i, j int) bool {
		if statuses[i].Enabled != statuses[j].Enabled {
			return statuses[i].Enabled
		}
		return statuses[i].Name < statuses[j].Name
	})

	return statuses
}

// SetProviderLimiter attaches a rate limiter to a provider: every Deliver
// for that provider waits for a token before calling the provider. Calling
// it twice for the same provider keeps the first limiter (rate limits are
// set once at configuration time). Config is never nil — a nil config
// selects the limiter package default.
func (m *Manager) SetProviderLimiter(provider string, cfg *limiter.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.limiters == nil {
		m.limiters = limiter.NewManager()
	}
	_, err := m.limiters.GetOrCreate(provider, cfg)
	return err
}

// LimiterFor returns the rate limiter registered for a provider, if any.
// It exists for introspection (tests, dashboards); delivery goes through
// Deliver, which waits on this limiter automatically.
func (m *Manager) LimiterFor(provider string) (limiter.Limiter, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.limiters == nil {
		return nil, false
	}
	return m.limiters.Get(provider)
}

// lookupEnabled resolves a provider under one lock: the returned provider
// exists AND is enabled, so Deliver never observes a disabled or
// concurrently unregistered provider between two separate lookups.
func (m *Manager) lookupEnabled(name string) (core.Provider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entry, ok := m.providers[name]
	if !ok {
		return nil, fmt.Errorf("provider not found: %s", name)
	}
	if !entry.enabled {
		return nil, fmt.Errorf("provider is disabled: %s", name)
	}
	return entry.provider, nil
}

// Deliver delivers a task through the named provider, honoring the
// provider's rate limiter (if configured) and the retry policy (if
// configured), and records the outcome into the delivery log. Retryable
// failures wait out their backoff inside this call (sync path).
func (m *Manager) Deliver(ctx context.Context, task *core.DeliveryTask) error {
	if task == nil {
		return fmt.Errorf("task is nil")
	}

	provider, err := m.deliverPrologue(ctx, task)
	if err != nil {
		return err
	}

	logEntry := logstore.NewTaskLog(task)
	m.logStore.Add(logEntry)

	// Every attempt re-enters "delivering"; a retrying attempt was marked
	// "retrying" by the retryer between attempts. The delivery store owns
	// that lifecycle — the log row is opened separately and never carries
	// it.
	deliverFn := func() error {
		task.Status = core.StatusDelivering
		m.deliveryStore.Put(deliverystore.NewDelivery(task))
		return provider.Deliver(ctx, task)
	}

	var deliverErr error
	if m.retryer != nil {
		deliverErr = m.retryer.Execute(ctx, task, deliverFn)
	} else {
		deliverErr = deliverFn()
	}

	return m.settle(task, deliverErr)
}

// DeliverOnce is the async-path attempt: exactly one provider try. A
// retryable failure with budget left does not sleep here — the task leaves
// under StatusRetrying with NextRetryAt stamped, and the returned *retry.
// Deferred tells the worker how long the queue should hold it. Terminal
// failures settle exactly like Deliver. The delivery log holds one entry
// per task (AddIfAbsent), so a task's retries keep a single row that stays
// "pending" until the final attempt settles it.
func (m *Manager) DeliverOnce(ctx context.Context, task *core.DeliveryTask) error {
	if task == nil {
		return fmt.Errorf("task is nil")
	}

	provider, err := m.deliverPrologue(ctx, task)
	if err != nil {
		return err
	}

	m.logStore.AddIfAbsent(logstore.NewTaskLog(task))

	// The stamped wait is over: this attempt is happening now.
	task.NextRetryAt = nil
	task.Status = core.StatusDelivering
	m.deliveryStore.Put(deliverystore.NewDelivery(task))
	deliverErr := provider.Deliver(ctx, task)
	if deliverErr == nil {
		return m.settle(task, nil)
	}
	if m.retryer == nil {
		return m.settle(task, deliverErr)
	}
	deferErr := m.retryer.Defer(task, deliverErr)
	var deferred *retry.Deferred
	if errors.As(deferErr, &deferred) {
		// Retry owed: nothing settles yet — the delivery store holds the
		// retrying lifecycle, the log row stays "pending", and the task
		// comes back through the queue for the next attempt.
		m.deliveryStore.Put(deliverystore.NewDelivery(task))
		return deferErr
	}
	return m.settle(task, deferErr)
}

// deliverPrologue is the shared setup before any attempt: provider lookup,
// budget snapshot, and the channel rate-limiter wait (the rule engine can
// fan one notification out to many channels, so a misconfigured rule must
// not turn into a provider-side storm). A non-nil error aborts delivery; a
// limiter failure additionally settles the task as failed before returning.
func (m *Manager) deliverPrologue(ctx context.Context, task *core.DeliveryTask) (core.Provider, error) {
	provider, err := m.lookupEnabled(task.Provider)
	if err != nil {
		return nil, err
	}

	// Snapshot the delivery budget onto the task before any attempt:
	// MaxAttempts is the policy total (retries + initial try), or a single
	// attempt with no retryer configured.
	if m.retryer != nil {
		task.MaxAttempts = m.retryer.MaxAttempts()
	} else {
		task.MaxAttempts = 1
	}

	m.mu.RLock()
	limiters := m.limiters
	m.mu.RUnlock()
	if limiters != nil {
		if lm, ok := limiters.Get(task.Provider); ok {
			if err := lm.Wait(ctx); err != nil {
				err = fmt.Errorf("rate limit wait aborted: %w", err)
				m.logStore.Add(logstore.NewTaskLog(task))
				m.logStore.UpdateStatus(task.ID, "failed", err.Error())
				task.Status = core.StatusFailed
				task.LastError = err.Error()
				m.deliveryStore.Put(deliverystore.NewDelivery(task))
				return nil, err
			}
		}
	}
	return provider, nil
}

// settle maps a delivery outcome onto the task and the two independent
// records: nil is delivered, an ErrMaxRetries-wrapped error is dead
// (retries owed but spent — a config/provider problem worth a distinct
// signal), anything else failed (nothing was ever going to retry). The
// state machine goes to the delivery store; the log row records its own
// factual event outcome. The two vocabularies do not share a write: the
// dead/failed distinction the state machine keeps never reaches the log.
func (m *Manager) settle(task *core.DeliveryTask, deliverErr error) error {
	// Snapshot under the lock: SetCallbackSink may race a settle, and
	// the detector would rightly call the unlocked read a race.
	m.mu.RLock()
	sink := m.callbackSink
	m.mu.RUnlock()
	if sink != nil {
		sink.OnSettle(task, deliverErr)
	}
	if deliverErr == nil {
		task.Status = core.StatusDelivered
		task.LastError = ""
	} else if errors.Is(deliverErr, retry.ErrMaxRetries) {
		task.Status = core.StatusDead
	} else {
		task.Status = core.StatusFailed
	}
	// The task carries its own last_error: observers read the settled
	// error off the task; the delivery store keeps the full lifecycle.
	task.LastError = ""
	if deliverErr != nil {
		task.LastError = deliverErr.Error()
	}
	// State machine → delivery store: the authoritative lifecycle.
	m.deliveryStore.Put(deliverystore.NewDelivery(task))
	// Factual event → log: the attempt outcome is success or failed —
	// a fact, not the lifecycle. The log row never learns the dead/failed
	// split.
	if deliverErr == nil {
		m.logStore.UpdateStatus(task.ID, "success", "")
	} else {
		m.logStore.UpdateStatus(task.ID, "failed", deliverErr.Error())
	}
	return deliverErr
}

// SetDeliverySink wires the terminal-transition observer (APP-M3-01): the
// async history writer registers before traffic flows so every settled
// delivery reaches it. The delivery store forwards the record; nil
// unregisters.
func (m *Manager) SetDeliverySink(fn func(*deliverystore.Delivery)) {
	m.deliveryStore.SetSink(fn)
}

// Enable enables a provider instance.
func (m *Manager) Enable(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, exists := m.providers[name]
	if !exists {
		return fmt.Errorf("provider not found: %s", name)
	}

	entry.enabled = true
	return nil
}

// Disable disables a provider instance.
func (m *Manager) Disable(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, exists := m.providers[name]
	if !exists {
		return fmt.Errorf("provider not found: %s", name)
	}

	entry.enabled = false
	return nil
}

// IsEnabled checks if a provider instance is enabled.
func (m *Manager) IsEnabled(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entry, ok := m.providers[name]
	return ok && entry.enabled
}

// Close closes all providers.
func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, entry := range m.providers {
		if closer, ok := entry.provider.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	}

	return nil
}

// GetLogs returns logs with optional filtering.
func (m *Manager) GetLogs(offset, limit int, filter *logstore.Filter) []*logstore.TaskLog {
	return m.logStore.Get(offset, limit, filter)
}

// GetLogsCount returns the total count of logs.
func (m *Manager) GetLogsCount(filter *logstore.Filter) int {
	return m.logStore.Count(filter)
}

// GetLogByID returns a log entry by ID.
func (m *Manager) GetLogByID(id string) *logstore.TaskLog {
	return m.logStore.GetByID(id)
}

// GetLogsStats returns log statistics.
func (m *Manager) GetLogsStats() *logstore.Stats {
	return m.logStore.Stats()
}

// OldestLogCreatedAt reports the earliest delivery-log entry, so the
// overview can state the true coverage of its bounded in-memory window.
func (m *Manager) OldestLogCreatedAt() (time.Time, bool) {
	return m.logStore.OldestCreatedAt()
}

// GetLogsTimeseries aggregates the send volume over the window into
// fixed buckets (dashboard send-volume chart).
func (m *Manager) GetLogsTimeseries(window, bucket time.Duration) []logstore.TimeseriesPoint {
	return m.logStore.Timeseries(window, bucket)
}

// ClearLogs clears all logs.
func (m *Manager) ClearLogs() {
	m.logStore.Clear()
}

// GetDeliveries returns the delivery state-machine records with optional
// filtering. This read face answers the lifecycle question the log face
// cannot (dead vs failed, retry progress, next retry).
func (m *Manager) GetDeliveries(offset, limit int, filter *deliverystore.Filter) []*deliverystore.Delivery {
	return m.deliveryStore.List(offset, limit, filter)
}

// GetDeliveriesCount returns the total count of delivery records.
func (m *Manager) GetDeliveriesCount(filter *deliverystore.Filter) int {
	return m.deliveryStore.Count(filter)
}

// GetDeliveryByID returns a delivery record by task ID.
func (m *Manager) GetDeliveryByID(id string) (*deliverystore.Delivery, bool) {
	return m.deliveryStore.Get(id)
}

// GetDeliveriesStats returns delivery statistics by lifecycle status.
func (m *Manager) GetDeliveriesStats() *deliverystore.Stats {
	return m.deliveryStore.Stats()
}

// ClearDeliveries clears all delivery records.
func (m *Manager) ClearDeliveries() {
	m.deliveryStore.Clear()
}

// ReplaceProvider replaces an existing provider instance.
func (m *Manager) ReplaceProvider(name string, provider core.Provider) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, exists := m.providers[name]
	if !exists {
		return fmt.Errorf("provider not found: %s", name)
	}

	if closer, ok := entry.provider.(interface{ Close() error }); ok {
		_ = closer.Close()
	}

	entry.provider = provider
	return nil
}
