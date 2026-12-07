package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/cuihairu/herald/core/appratelimit"
	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/dedup"
	"github.com/cuihairu/herald/core/groups"
	"github.com/cuihairu/herald/core/limiter"
	"github.com/cuihairu/herald/core/queue"
	"github.com/cuihairu/herald/core/rules"
	"github.com/cuihairu/herald/core/template"
	"gopkg.in/yaml.v3"
)

// DeliveryConfig overrides the §6 taxonomy tables (品类→紧急度,
// 渠道→强度, 品类→投递模式). The defaults already cover the documented
// categories; these maps exist so an operator can re-grade a category or
// demote/promote a channel without a code change. An unparseable value
// refuses to start (validated where the policy is built), never a
// silent clamp.
type DeliveryConfig struct {
	// CategoryUrgency maps a category to routine|normal|urgent|critical.
	CategoryUrgency map[string]string `yaml:"category_urgency"`
	// ChannelIntensity maps a channel name to L0..L5.
	ChannelIntensity map[string]string `yaml:"channel_intensity"`
	// CategoryMode maps a category to fixed|escalation|parallel.
	CategoryMode map[string]string `yaml:"category_mode"`
	// AllowPhone lifts the §6.2 电话默认禁用 gate: channels whose
	// effective intensity is L5 stay refused until this is set — the
	// 配置同意 half of the 配置+受众双重同意 rule (the audience half is
	// binding a phone contact surface at all).
	AllowPhone bool `yaml:"allow_phone"`
}

// AppTokenConfig is one integration credential (关系详设 §13.1): the
// bearer secret plus the permission classes it carries.
type AppTokenConfig struct {
	Secret string   `yaml:"secret"`
	Scopes []string `yaml:"scopes"`
}

// AppConfig seeds one integration namespace. Categories, templates and
// policies registered inside it are isolated from every other app.
type AppConfig struct {
	Tokens []AppTokenConfig `yaml:"tokens"`
}

// AppPlatformConfig is the §6 app-platform section: the self-service
// registration face and its knobs.
type AppPlatformConfig struct {
	// Registration controls POST /api/v1/auth/register: "open" activates
	// accounts immediately, "approval" lands them pending until an
	// administrator approves (the approval face is APP-M2-02). Empty keeps
	// the design default "open". Unknown values refuse to start.
	Registration string `yaml:"registration"`
}

// StoreConfig is the §3.0 storage section: the production backend for the
// app-platform tables AND the dashboard credentials. When dsn is set it
// owns every store face (users, apps, secrets, deliveries, api keys,
// password hashes) so owner identity has one source of truth;
// auth.store_path then only matters as the legacy sqlite fallback when
// dsn is unset. Empty dsn keeps the legacy behaviour untouched.
type StoreConfig struct {
	// Dialect selects the backend: "sqlite" (or empty) with dsn as the
	// database file path, "postgres" with dsn as a pgx connection string
	// (URL or keyword form). Unknown values refuse to start.
	Dialect string `yaml:"dialect"`
	// DSN is the backend-specific connection target. Empty keeps the
	// process off the §3.0 store entirely (auth.store_path stays the
	// legacy credential face).
	DSN string `yaml:"dsn"`
	// MaxOpenConns caps the connection pool (postgres only; sqlite is
	// fixed at one serialized writer). 0 keeps the built-in cap.
	MaxOpenConns int `yaml:"max_open_conns"`
}

// HistoryConfig is the §3.1 history retention section: how long
// app_events and app_deliveries rows stay before the daily cleanup job
// deletes them. retention_days 0 (unset) keeps the design default of 7
// days; negative values refuse to start.
type HistoryConfig struct {
	RetentionDays int `yaml:"retention_days"`
}

// BriefConfig is the §5 stats briefing section (APP-M5-03): when the
// briefing loop runs and in which zone. Every briefing-enabled app
// shares this one schedule — the per-app switch only gates
// participation, it does not carry its own clock. Delivery channels are
// not configured here: the sender resolves the owner's audience-registry
// binding (APP-M5-02 拍板), so the design sketch's global `channel` key
// is intentionally absent.
type BriefConfig struct {
	Enabled bool `yaml:"enabled"`
	// Schedule is the single briefing schedule, "daily HH:MM" or
	// "weekly Weekday HH:MM" (default "daily 09:00"). Invalid schedules
	// refuse to start (digest precedent).
	Schedule string `yaml:"schedule"`
	// Location names the IANA timezone for the schedule window and the
	// rendered times. Empty falls back to digest.location.
	Location string `yaml:"location"`
	// Interval is the loop tick (how often due windows are checked).
	// Defaults to 1m when zero; negative values refuse to start.
	Interval time.Duration `yaml:"interval"`
}

// Config is the herald configuration
type Config struct {
	Server    ServerConfig              `yaml:"server"`
	WebSocket WebSocketConfig           `yaml:"websocket"`
	Worker    WorkerConfig              `yaml:"worker"`
	Auth      AuthConfig                `yaml:"auth"`
	Metrics   MetricsConfig             `yaml:"metrics"`
	Providers map[string]ProviderConfig `yaml:"providers"`
	// Channels seeds the channel table: a named channel mapping to the
	// provider instances that deliver for it. A plain channel reference
	// that is not itself a provider instance resolves through it.
	Channels map[string]ChannelConfig `yaml:"channels"`
	Routes   map[string][]string      `yaml:"routes"`
	// LevelRoutes is the fallback routing table consulted when the type
	// route misses: level -> providers, tried in Router.Route after the
	// type table.
	LevelRoutes map[string][]string `yaml:"level_routes"`
	Queue       QueueConfig         `yaml:"queue"`
	Retry       RetryConfig         `yaml:"retry"`
	Dedup       DedupConfig         `yaml:"dedup"`
	// Digest configures the §10 aggregator (window fold schedules and the
	// multi-instance leader lease). Disabled (the zero value) keeps every
	// event direct.
	Digest DigestConfig `yaml:"digest"`
	// Feeds configures the §9 RSS pull channel (边界审计 §4): per-category
	// public feeds and per-audience private feeds readers pull at their
	// own cadence. Disabled (the zero value) keeps the feed endpoints off
	// and the rss channel behaving as an unknown provider.
	Feeds FeedsConfig `yaml:"feeds"`
	// Delivery configures the §6 强度×紧急度×模式策略件 (batch 9 scaffolding):
	// category→urgency, channel→intensity, category→mode override tables.
	// Invalid values refuse to start; missing tables fall back to taxonomy defaults.
	Delivery DeliveryConfig `yaml:"delivery"`
	// Apps seeds the §13.1 集成者命名空间: app name → bootstrap tokens.
	// There is no runtime way to mint a first token, so every namespace
	// starts with at least one.
	Apps map[string]AppConfig `yaml:"apps"`
	// AppPlatform is the §6 self-service app platform section. M2-01
	// lands the registration switch; the remaining knobs arrive with
	// their milestones.
	AppPlatform AppPlatformConfig `yaml:"app_platform"`
	// Store is the §3.0 backend section (APP-M1-07): when dsn is set it
	// carries the app-platform tables and the dashboard credentials on
	// one database.
	Store StoreConfig `yaml:"store"`
	// History is the §3.1 retention section (APP-M3-02): the daily
	// cleanup job ages app_events/app_deliveries rows out after
	// retention_days (default 7).
	History HistoryConfig `yaml:"history"`
	// Brief is the §5 stats briefing section (APP-M5-03): one schedule
	// every briefing-enabled app shares. Disabled (the zero value) keeps
	// the briefing loop off.
	Brief BriefConfig `yaml:"brief"`
	// AppRateLimit configures the Redis rate limiting of the §13.1 app face
	// per app and operation group (APP-M1-10). Disabled (the zero value)
	// leaves the face unthrottled and never contacts Redis.
	AppRateLimit appratelimit.Config `yaml:"app_rate_limit"`
	// Sources configures the §8 来源适配器 (关系详设): the platform entry
	// points that converge follow/unfollow/check actions onto the
	// registries. Disabled (the zero value) keeps every source endpoint
	// off and the registries untouched by external events.
	Sources   SourcesConfig                      `yaml:"sources"`
	Templates map[string]template.TemplateConfig `yaml:"templates"`
	Rules     []rules.Rule                       `yaml:"rules"`
	// RulesStore points at the persistent rules file. Empty keeps rules
	// in memory only (seeds from Rules are still honored).
	RulesStore string `yaml:"rules_store"`
	// RulesDefaultPolicy decides what happens to notifications no active
	// rule matched: "allow" (default) falls back to static routing,
	// "deny" withholds them (whitelist mode). Empty means "allow".
	RulesDefaultPolicy string `yaml:"rules_default_policy"`
	// RulesState configures the external store for stateful rule semantics
	// (the "for" duration). Nil keeps state in-process (single instance).
	RulesState *RulesStateConfig `yaml:"rules_state"`
	// Groups seeds notification groups (named delivery audiences that
	// "group:" channel references expand to).
	Groups []groups.Group `yaml:"groups"`
	// GroupsStore points at the persistent groups file. Empty keeps groups
	// in memory only (seeds from Groups are still honored).
	GroupsStore string `yaml:"groups_store"`
	// Audiences seeds the user-level audience table (core/audience): named
	// sets of recipient ids that "user:" channel references can name.
	Audiences map[string]audience.Audience `yaml:"audiences"`
	// AudiencesStore points at the persistent audiences file. Empty keeps
	// audiences in memory only (seeds from Audiences are still honored and
	// the runtime API still serves, without persistence).
	AudiencesStore string `yaml:"audiences_store"`
	// Recipients seeds the user-level recipient table: each named person
	// holds the provider endpoints they receive on. "user:<id>" in any
	// channel list resolves through Audiences first, then Recipients.
	Recipients map[string]audience.Recipient `yaml:"recipients"`
	// RostersStore points at the persistent duty-roster file (the push
	// target of the silence schedule placeholder). Empty keeps rosters in
	// memory only.
	RostersStore string `yaml:"rosters_store"`
	// EscalationStore points at the persistent pending-upgrade file for
	// ack-gated escalation. Empty keeps pending upgrades in memory only
	// (a restart then silently drops them instead of escalating).
	EscalationStore string `yaml:"escalation_store"`
	// IncidentLimit caps the in-memory incident ledger. Zero picks the
	// default (1000); open incidents are never evicted.
	IncidentLimit int `yaml:"incident_limit"`
	// CardCallback configures the Feishu interactive-card acknowledge
	// button callback (POST /api/v1/callbacks/feishu).
	CardCallback *CardCallbackConfig `yaml:"card_callback"`
}

// CardCallbackConfig holds the provider-side secrets of card button
// callbacks. EncryptKey is the Feishu console's "Encrypt Key": callbacks
// that arrive encrypted are decrypted with it, and plaintext card actions
// are rejected with 401 whether or not it is set (the URL verification
// challenge still works). Empty — i.e. leaving card actions
// unauthenticated — also keeps encrypted callbacks rejected, so no card
// action lands until the key is configured.
type CardCallbackConfig struct {
	EncryptKey string `yaml:"encrypt_key"`
}

// RulesStateConfig selects where rule evaluation state (for windows) lives.
// Type "memory" (default) keeps state in-process; "redis" shares state
// across instances and restarts.
type RulesStateConfig struct {
	// Type is "memory" (default) or "redis".
	Type string `yaml:"type"`
	// Redis connection settings, used when Type is "redis".
	Addr     string `yaml:"addr"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
}

// ServerConfig is the server configuration
type ServerConfig struct {
	// Addr is the bind address herald serves on (the gateway upstream
	// behind a reverse proxy). Defaults to ":8080".
	Addr                string           `yaml:"addr"`
	Timeout             time.Duration    `yaml:"timeout"`
	MaxRequestBodyBytes int64            `yaml:"max_request_body_bytes"`
	RequestBodyLimits   map[string]int64 `yaml:"request_body_limits"`
	// PublicBaseURL is the externally reachable base URL clients use —
	// "https://notify.example.com" when serve sits behind an API gateway
	// on its own domain. Empty (the default) keeps every public URL
	// relative, exactly as before the field existed. It feeds the
	// absolute feed addresses the dashboard copies and the RSS channel
	// link; herald never binds or advertises it on its own.
	PublicBaseURL string `yaml:"public_base_url"`
	// Roles splits the §2.4 run responsibilities (APP-M1-11): "api"
	// serves HTTP, "worker" consumes the dispatch queue, "scheduler"
	// runs the periodic loops (digest flips, source reconcile, history
	// retention). One build, any subset; the default and the empty list
	// mean all three — the single-process deployment is untouched. An
	// unknown name or an all-empty resolution is a config error
	// (Validate refuses).
	Roles []string `yaml:"roles"`
}

// RoleAPI / RoleWorker / RoleScheduler are the §2.4 run roles.
const (
	RoleAPI       = "api"
	RoleWorker    = "worker"
	RoleScheduler = "scheduler"
)

// HasRole reports whether the configured roles include one — an empty
// list means every role (single-process default).
func (c ServerConfig) HasRole(role string) bool {
	if len(c.Roles) == 0 {
		return true
	}
	for _, r := range c.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// validateRoles refuses unknown role names; an explicit but empty
// effective set (e.g. only unknown names) is caught by the same pass.
func (c ServerConfig) validateRoles() error {
	known := map[string]bool{RoleAPI: true, RoleWorker: true, RoleScheduler: true}
	for _, r := range c.Roles {
		if !known[r] {
			return fmt.Errorf("server.roles: unknown role %q (use api, worker, scheduler)", r)
		}
	}
	return nil
}

// WebSocketConfig is the websocket worker server configuration
type WebSocketConfig struct {
	Addr           string        `yaml:"addr"`
	ReadTimeout    time.Duration `yaml:"read_timeout"`
	WriteTimeout   time.Duration `yaml:"write_timeout"`
	PingTimeout    time.Duration `yaml:"ping_timeout"`
	PingInterval   time.Duration `yaml:"ping_interval"`
	AllowedOrigins []string      `yaml:"allowed_origins"`
	// AuthToken is the shared secret a remote worker must present when
	// registering. Empty means the management channel accepts anonymous
	// registration (development/local only); production deployments that
	// bind the channel beyond loopback must set it.
	AuthToken string `yaml:"auth_token"`
	// MaxMessageSize bounds one worker frame (bytes). Defaults to 1 MiB;
	// the management channel is unauthenticated, so an unbounded frame is
	// a remote memory-exhaustion vector.
	MaxMessageSize int64 `yaml:"max_message_size"`
}

// WorkerConfig is the remote worker control-plane configuration.
type WorkerConfig struct {
	ID                string        `yaml:"id"`
	ServerURL         string        `yaml:"server_url"`
	AuthToken         string        `yaml:"auth_token"`
	HeartbeatInterval time.Duration `yaml:"heartbeat_interval"`
	ReconnectDelay    time.Duration `yaml:"reconnect_delay"`
	Capabilities      []string      `yaml:"capabilities"`
}

// AuthConfig is the authentication configuration
type AuthConfig struct {
	Enabled   bool              `yaml:"enabled"`
	APIKeys   map[string]string `yaml:"api_keys"`
	SecretKey string            `yaml:"secret_key"`
	AdminUser map[string]string `yaml:"admin_user"` // username -> password
	// LoginRate is the login attempts per minute per client+username key
	// (0 = default 5/min). LoginBurst is the burst allowance. These bound
	// bcrypt cost on the public /auth/login endpoint.
	LoginRate  float64 `yaml:"login_rate"`
	LoginBurst int     `yaml:"login_burst"`
	// StorePath points at the sqlite credential store (api keys minted
	// from the dashboard + rotated password hashes). Empty keeps both
	// process-local: no key management API and passwords die with the
	// process.
	StorePath string `yaml:"store_path"`
}

// MetricsConfig is the process-metrics sampling configuration. The
// sampler feeds the dashboard trend charts; zero values fall back to the
// built-in defaults at startup (10s interval, 24h retention).
type MetricsConfig struct {
	// SampleInterval is how often the sampler records a snapshot.
	SampleInterval time.Duration `yaml:"sample_interval"`
	// Retention is how long sampled points stay in the ring.
	Retention time.Duration `yaml:"retention"`
}

// ProviderConfig is a provider configuration
type ProviderConfig struct {
	Type    string                 `yaml:"type"`
	Config  map[string]interface{} `yaml:"config"`
	Enabled *bool                  `yaml:"enabled"` // nil means true (default enabled)
	// RateLimit optionally rate-limits deliveries through this provider
	// (token bucket). Nil means unlimited.
	RateLimit *limiter.Config `yaml:"rate_limit"`
}

// ChannelConfig maps one named channel onto the provider instances that
// deliver for it (design §27: `channels: {ci: {providers: [...]}}`).
type ChannelConfig struct {
	Providers []string `yaml:"providers"`
}

// QueueConfig is the queue configuration
type QueueConfig struct {
	Type    string        `yaml:"type"`
	Size    int           `yaml:"size"`
	Workers int           `yaml:"workers"`
	Timeout time.Duration `yaml:"timeout"`
	Redis   RedisConfig   `yaml:"redis"`
}

// RedisConfig is the redis queue configuration
type RedisConfig struct {
	Addr     string `yaml:"addr"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
	Stream   string `yaml:"stream"`
	Group    string `yaml:"group"`
}

// ToQueueConfig converts to queue.QueueConfig
func (c QueueConfig) ToQueueConfig() *queue.QueueConfig {
	return &queue.QueueConfig{
		Type:    c.Type,
		Size:    c.Size,
		Timeout: c.Timeout,
		Redis: queue.RedisConfig{
			Addr:     c.Redis.Addr,
			Password: c.Redis.Password,
			DB:       c.Redis.DB,
			Stream:   c.Redis.Stream,
			Group:    c.Redis.Group,
		},
	}
}

// RetryConfig is the retry configuration
type RetryConfig struct {
	Max          int           `yaml:"max"`
	Backoff      string        `yaml:"backoff"`
	InitialDelay time.Duration `yaml:"initial_delay"`
	MaxDelay     time.Duration `yaml:"max_delay"`
}

// DedupConfig is the dedup configuration
type DedupConfig struct {
	Enabled bool          `yaml:"enabled"`
	Window  time.Duration `yaml:"window"`
	// CategoryTiers re-grades a category's §11.2 frequency tier
	// ("once"|"throttle"|"always"); missing categories keep the default
	// table (system=once, alerts=throttle, others window-throttled).
	// Unparseable values refuse to start (Validate).
	CategoryTiers map[string]string `yaml:"category_tiers"`
	// CategoryWindows overrides the fold window per category (§11.2
	// 「节点告警 30 分钟一条」). Non-positive values refuse to start.
	CategoryWindows map[string]time.Duration `yaml:"category_windows"`
}

// DigestConfig configures the digest flip loop (关系详设 §10): when the
// fold schedules run and — for multi-instance fleets — where the leader
// lease lives. All flip times are parsed as clock times in Location.
type DigestConfig struct {
	Enabled bool `yaml:"enabled"`
	// Interval is the flip-loop tick (how often due windows are checked).
	// Defaults to 1m when zero.
	Interval time.Duration `yaml:"interval"`
	// Daily is the daily flip time "HH:MM" (default "09:00").
	Daily string `yaml:"daily"`
	// Weekly is the weekly flip time "Weekday HH:MM" (default
	// "Mon 09:00").
	Weekly string `yaml:"weekly"`
	// Location names the IANA timezone for the flip times (default
	// "Asia/Shanghai").
	Location string `yaml:"location"`
	// RedisAddr points at redis for the leader lease (§10 redis 锁选主):
	// empty keeps the loop unlocked, which assumes a single instance.
	RedisAddr     string `yaml:"redis_addr"`
	RedisPassword string `yaml:"redis_password"`
	RedisDB       int    `yaml:"redis_db"`
	// LeaseTTL bounds one leader lease; renewed every tick while held.
	// Defaults to 60s when zero.
	LeaseTTL time.Duration `yaml:"lease_ttl"`
}

// FeedsConfig configures the §9 RSS pull channel: what the rendered
// feeds call themselves and how much history each keeps. The feed store
// is in-memory — a restart starts from an empty feed, which readers
// treat as "no new items", not as data loss.
type FeedsConfig struct {
	Enabled bool `yaml:"enabled"`
	// Title is the RSS channel title rendered into every feed. Defaults
	// to "Herald 通知" when empty (the renderer refuses an empty title).
	Title string `yaml:"title"`
	// Link is the feed's home link. Empty omits the <link> element.
	Link string `yaml:"link"`
	// Description is the feed's channel description. Empty omits it.
	Description string `yaml:"description"`
	// MaxItems caps each category's item log (FIFO — the oldest drop
	// first). Defaults to 500 when zero.
	MaxItems int `yaml:"max_items"`
}

// SourcesConfig configures the §8 来源适配器: the platform entry points
// (telegram bot webhook, 公众号 server callback) that turn external
// follow/unfollow actions into registry changes, and the periodic
// external-state sweep of rule 3 (Herald 只信自己登记的关系，外部状态
// 定期对账). Each entry keeps its own off switch: an empty secret or
// token means that endpoint never opens, even with enabled: true.
type SourcesConfig struct {
	Enabled bool `yaml:"enabled"`
	// Bot is the telegram bot entry.
	Bot SourceBotConfig `yaml:"bot"`
	// WeChatMP is the 公众号 entry.
	WeChatMP SourceWeChatMPConfig `yaml:"wechat_mp"`
	// Reconcile sweeps active surfaces against the platforms (rule 3).
	Reconcile SourceReconcileConfig `yaml:"reconcile"`
}

// SourceBotConfig is the telegram bot entry: the webhook secret token
// Telegram sends on every update (X-Telegram-Bot-Api-Secret-Token), and
// the default subscription group a successful `/start <token>` lays down.
type SourceBotConfig struct {
	Secret string `yaml:"secret"`
	// DefaultCategories are subscribed on a successful bind (source
	// bot, unsubscribable). Empty binds the surface only.
	DefaultCategories []string `yaml:"default_categories"`
}

// SourceWeChatMPConfig is the 公众号 entry: the console verification
// token request signatures are checked against, and the default
// subscription group a follow event lays down.
type SourceWeChatMPConfig struct {
	Token string `yaml:"token"`
	// DefaultCategories are subscribed on a follow event (source
	// wechat_mp, unsubscribable). Empty registers the surface only.
	DefaultCategories []string `yaml:"default_categories"`
}

// SourceReconcileConfig configures the periodic external-state sweep
// (rule 3 对账): active surfaces are probed ("does the platform still
// know this target?") and dead ones are invalidated with their channel
// subscriptions terminated. Probe errors skip — 对账 never guesses.
type SourceReconcileConfig struct {
	Enabled bool `yaml:"enabled"`
	// Interval between sweeps. Defaults to 1h when zero.
	Interval time.Duration `yaml:"interval"`
	// LeaseTTL is the redis leader lease (锁选主) so a multi-instance
	// fleet sweeps exactly once per round. Defaults to 1m when zero.
	// The lease shares digest's redis connection settings (digest
	// redis_addr / redis_password / redis_db); sweep state itself is
	// never persisted — each round re-reads the registries.
	LeaseTTL time.Duration `yaml:"lease_ttl"`
}

// Load loads configuration from a file
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Set defaults
	if cfg.Server.Addr == "" {
		cfg.Server.Addr = ":8080"
	}
	if cfg.Server.Timeout == 0 {
		cfg.Server.Timeout = 30 * time.Second
	}
	if cfg.Server.MaxRequestBodyBytes <= 0 {
		cfg.Server.MaxRequestBodyBytes = 1 << 20
	}
	if cfg.WebSocket.Addr == "" {
		cfg.WebSocket.Addr = ":8081"
	}
	if cfg.WebSocket.ReadTimeout == 0 {
		cfg.WebSocket.ReadTimeout = 60 * time.Second
	}
	if cfg.WebSocket.WriteTimeout == 0 {
		cfg.WebSocket.WriteTimeout = 60 * time.Second
	}
	if cfg.WebSocket.PingTimeout == 0 {
		cfg.WebSocket.PingTimeout = 30 * time.Second
	}
	if cfg.WebSocket.PingInterval == 0 {
		cfg.WebSocket.PingInterval = 20 * time.Second
	}
	if cfg.WebSocket.MaxMessageSize <= 0 {
		cfg.WebSocket.MaxMessageSize = 1 << 20
	}
	// Design §2.5: an omitted queue.type resolves to redis — multi-replica
	// deployment is the target form, and a missing queue.redis.addr must
	// fail startup (the queue factory refuses), never fall back to a
	// single-process memory queue silently.
	if cfg.Queue.Type == "" {
		cfg.Queue.Type = "redis"
	}
	if cfg.Queue.Size == 0 {
		cfg.Queue.Size = 10000
	}
	if cfg.Queue.Workers == 0 {
		cfg.Queue.Workers = runtime.NumCPU()*2 + 1
	}
	if cfg.Routes == nil {
		cfg.Routes = make(map[string][]string)
	}
	if cfg.LevelRoutes == nil {
		cfg.LevelRoutes = make(map[string][]string)
	}
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]ProviderConfig)
	}
	if cfg.Channels == nil {
		cfg.Channels = make(map[string]ChannelConfig)
	}
	if cfg.Audiences == nil {
		cfg.Audiences = make(map[string]audience.Audience)
	}
	if cfg.Recipients == nil {
		cfg.Recipients = make(map[string]audience.Recipient)
	}
	if cfg.Templates == nil {
		cfg.Templates = make(map[string]template.TemplateConfig)
	}
	if cfg.Dedup.Window == 0 {
		cfg.Dedup.Window = 5 * time.Minute
	}
	if cfg.Retry.Max == 0 {
		cfg.Retry.Max = 3
	}
	if cfg.Retry.Backoff == "" {
		cfg.Retry.Backoff = "exponential"
	}
	if cfg.Retry.InitialDelay == 0 {
		cfg.Retry.InitialDelay = time.Second
	}
	if cfg.Retry.MaxDelay == 0 {
		cfg.Retry.MaxDelay = time.Minute
	}
	if cfg.Worker.HeartbeatInterval == 0 {
		cfg.Worker.HeartbeatInterval = 20 * time.Second
	}
	if cfg.Worker.ReconnectDelay == 0 {
		cfg.Worker.ReconnectDelay = 5 * time.Second
	}

	return &cfg, nil
}

// Default returns default configuration
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Addr:                ":8080",
			Timeout:             30 * time.Second,
			MaxRequestBodyBytes: 1 << 20,
		},
		WebSocket: WebSocketConfig{
			Addr:           ":8081",
			ReadTimeout:    60 * time.Second,
			WriteTimeout:   60 * time.Second,
			PingTimeout:    30 * time.Second,
			PingInterval:   20 * time.Second,
			MaxMessageSize: 1 << 20,
		},
		Worker: WorkerConfig{
			HeartbeatInterval: 20 * time.Second,
			ReconnectDelay:    5 * time.Second,
			Capabilities:      []string{"*"},
		},
		Auth: AuthConfig{
			Enabled:   false,
			APIKeys:   make(map[string]string),
			SecretKey: "",
			// No built-in admin: a default password is a public password. An
			// enabled auth block must name its own credentials (Validate).
			AdminUser: make(map[string]string),
		},
		Providers:  make(map[string]ProviderConfig),
		Channels:   make(map[string]ChannelConfig),
		Audiences:  make(map[string]audience.Audience),
		Recipients: make(map[string]audience.Recipient),
		Routes: map[string][]string{
			"error": {},
		},
		LevelRoutes: make(map[string][]string),
		// memory, not redis: Default is the library/embedded zero config
		// (single-process dev — quickstart, SDK hosts, tests). The yaml
		// deployment default is redis, set by Load for an omitted
		// queue.type (design §2.5); an in-process queue needs no
		// connection config, so it stays the safe zero value here.
		Queue: QueueConfig{
			Type:    "memory",
			Size:    10000,
			Timeout: 5 * time.Second,
		},
		Retry: RetryConfig{
			Max:          3,
			Backoff:      "exponential",
			InitialDelay: time.Second,
			MaxDelay:     time.Minute,
		},
		Dedup: DedupConfig{
			Enabled: true,
			Window:  5 * time.Minute,
		},
		Metrics: MetricsConfig{
			SampleInterval: 10 * time.Second,
			Retention:      24 * time.Hour,
		},
	}
}

// ExpandEnv expands $VAR references in configuration values. Provider
// configs are free-form, so every string value is a candidate; the typed
// secret fields below are expanded explicitly because a literal "$VAR" left
// in place would become a real — and publicly known — credential.
func (c *Config) ExpandEnv() {
	for name, p := range c.Providers {
		if p.Config == nil {
			p.Config = make(map[string]interface{})
		}
		for k, v := range p.Config {
			if s, ok := v.(string); ok {
				p.Config[k] = expandEnv(s)
			}
		}
		c.Providers[name] = p
	}

	// auth.api_keys is key -> description: the key is the secret, so both
	// sides may carry a reference (e.g. "$HERALD_ADMIN_API_KEY": "operator").
	if len(c.Auth.APIKeys) > 0 {
		keys := make(map[string]string, len(c.Auth.APIKeys))
		for key, description := range c.Auth.APIKeys {
			keys[expandEnv(key)] = expandEnv(description)
		}
		c.Auth.APIKeys = keys
	}
	c.Auth.SecretKey = expandEnv(c.Auth.SecretKey)
	// The public base URL may name the gateway host through the
	// environment like every other deployment-specific address.
	c.Server.PublicBaseURL = expandEnv(c.Server.PublicBaseURL)
	for username, password := range c.Auth.AdminUser {
		c.Auth.AdminUser[username] = expandEnv(password)
	}
	c.WebSocket.AuthToken = expandEnv(c.WebSocket.AuthToken)
	c.Worker.AuthToken = expandEnv(c.Worker.AuthToken)
	// The §3.0 DSN usually carries a password reference ("$HERALD_PG_DSN");
	// a literal "$VAR" left unexpanded would name a sqlite file in the
	// working directory instead.
	c.Store.DSN = expandEnv(c.Store.DSN)

	for name, app := range c.Apps {
		for i := range app.Tokens {
			app.Tokens[i].Secret = expandEnv(app.Tokens[i].Secret)
		}
		c.Apps[name] = app
	}

	if c.CardCallback != nil {
		c.CardCallback.EncryptKey = expandEnv(c.CardCallback.EncryptKey)
	}
	c.Sources.Bot.Secret = expandEnv(c.Sources.Bot.Secret)
	c.Sources.WeChatMP.Token = expandEnv(c.Sources.WeChatMP.Token)
	c.Queue.Redis.Password = expandEnv(c.Queue.Redis.Password)
	c.Digest.RedisPassword = expandEnv(c.Digest.RedisPassword)
	c.AppRateLimit.Password = expandEnv(c.AppRateLimit.Password)
	if c.RulesState != nil {
		c.RulesState.Password = expandEnv(c.RulesState.Password)
	}
}

// unresolvedEnv reports a "$VAR" reference that ExpandEnv could not resolve
// (the variable is unset or empty). Such a value must never be used as a
// credential: it is a literal known to anyone reading the config.
func unresolvedEnv(s string) bool {
	return len(s) > 0 && s[0] == '$'
}

func expandEnv(s string) string {
	if len(s) > 0 && s[0] == '$' {
		key := s[1:]
		if val := os.Getenv(key); val != "" {
			return val
		}
	}
	return s
}

// ChannelRoutes flattens the channels block into the router's
// name -> providers shape (route.Config.Channels).
func (c *Config) ChannelRoutes() map[string][]string {
	out := make(map[string][]string, len(c.Channels))
	for name, ch := range c.Channels {
		out[name] = ch.Providers
	}
	return out
}

// Validate validates the configuration
func (c *Config) Validate() error {
	if c.Server.Addr == "" {
		return fmt.Errorf("server addr is required")
	}
	// server.public_base_url (APP-M1-09): when set it must be a bare
	// absolute http(s) origin — the gateway front of this instance. Feed
	// URLs are built by appending fixed paths to it, so a path, query,
	// fragment or userinfo would corrupt those joins; an unresolved "$VAR"
	// would publish a literal placeholder as the public host.
	if unresolvedEnv(c.Server.PublicBaseURL) {
		return fmt.Errorf("server.public_base_url %q is an unresolved environment reference; set the variable or configure a literal URL", c.Server.PublicBaseURL)
	}
	if err := validatePublicBaseURL(c.Server.PublicBaseURL); err != nil {
		return err
	}
	// server.roles (APP-M1-11): the §2.4 run-role split — unknown names
	// refuse at startup, an empty list keeps the single-process default.
	if err := c.Server.validateRoles(); err != nil {
		return err
	}
	if c.Auth.Enabled && len(c.Auth.APIKeys) == 0 && len(c.Auth.AdminUser) == 0 {
		return fmt.Errorf("auth enabled but no api_keys or admin_user configured")
	}
	switch c.AppPlatform.Registration {
	case "", "open", "approval":
	default:
		return fmt.Errorf("app_platform.registration %q is invalid (want open or approval)", c.AppPlatform.Registration)
	}
	// The §3.0 store must be startable: an unknown dialect, a postgres
	// dialect without a DSN, or a negative pool cap all fail here rather
	// than mid-serve. The dialect list mirrors store.ParseDialect (the
	// runtime authority); config keeps its leaf position by not importing
	// the store package.
	switch c.Store.Dialect {
	case "", "sqlite", "postgres":
	default:
		return fmt.Errorf("store.dialect %q is invalid (want sqlite or postgres)", c.Store.Dialect)
	}
	if c.Store.Dialect == "postgres" && c.Store.DSN == "" {
		return fmt.Errorf("store.dialect postgres requires store.dsn")
	}
	if unresolvedEnv(c.Store.DSN) {
		return fmt.Errorf("store.dsn %q is an unresolved environment reference; set the variable or configure a literal DSN", c.Store.DSN)
	}
	if c.Store.MaxOpenConns < 0 {
		return fmt.Errorf("store.max_open_conns %d is negative", c.Store.MaxOpenConns)
	}
	if c.History.RetentionDays < 0 {
		return fmt.Errorf("history.retention_days %d is negative", c.History.RetentionDays)
	}
	if c.Brief.Interval < 0 {
		return fmt.Errorf("brief.interval %s is negative", c.Brief.Interval)
	}
	// The app face's Redis quota (APP-M1-10): an enabled section must name a
	// resolvable backend password and non-negative quotas, otherwise the
	// face would silently run unthrottled or with a literal "$VAR" secret.
	// A dead Redis is refused at limiter construction, not here.
	if c.AppRateLimit.Enabled && unresolvedEnv(c.AppRateLimit.Password) {
		return fmt.Errorf("app_rate_limit.password %q is an unresolved environment reference; set the variable or configure a literal password", c.AppRateLimit.Password)
	}
	if err := c.AppRateLimit.Validate(); err != nil {
		return err
	}
	// The worker management channel drives register/heartbeat/ack/event and
	// hub mutation. Binding it beyond loopback without a shared token lets
	// anyone register, ack, and inject events. Refuse to start.
	if c.WebSocket.AuthToken == "" && !isLoopbackBind(c.WebSocket.Addr) {
		return fmt.Errorf("websocket management channel bound to non-loopback address %q but no auth_token configured; set websocket.auth_token or bind to loopback", c.WebSocket.Addr)
	}
	if unresolvedEnv(c.WebSocket.AuthToken) {
		return fmt.Errorf("websocket.auth_token %q is an unresolved environment reference; set the variable or configure a literal token", c.WebSocket.AuthToken)
	}
	if unresolvedEnv(c.Worker.AuthToken) {
		return fmt.Errorf("worker.auth_token %q is an unresolved environment reference; set the variable or configure a literal token", c.Worker.AuthToken)
	}
	if c.Auth.Enabled {
		// An unexpanded "$VAR" would become the literal key/password and
		// authenticate anyone who can read this repository's sample config.
		for key := range c.Auth.APIKeys {
			if key == "" {
				return fmt.Errorf("auth enabled but api_keys contains an empty key")
			}
			if unresolvedEnv(key) {
				return fmt.Errorf("auth enabled but api_keys entry %q is an unresolved environment reference; set the variable or configure a literal key", key)
			}
		}
		if unresolvedEnv(c.Auth.SecretKey) {
			return fmt.Errorf("auth secret_key %q is an unresolved environment reference; set the variable or leave secret_key empty to use a random per-process key", c.Auth.SecretKey)
		}
		for username, password := range c.Auth.AdminUser {
			if username == "" {
				return fmt.Errorf("auth enabled but admin_user contains an empty username")
			}
			if password == "" {
				return fmt.Errorf("auth enabled but admin_user[%s] password is empty; set a password or remove the user", username)
			}
			if unresolvedEnv(password) {
				return fmt.Errorf("auth admin_user[%s] password is an unresolved environment reference", username)
			}
		}
	}
	if !c.Auth.Enabled && !isLoopbackBind(c.Server.Addr) {
		return fmt.Errorf("refusing to bind public address %q while auth is disabled; enable auth and configure api_keys, or bind to loopback", c.Server.Addr)
	}
	for name, provider := range c.Providers {
		if provider.Type == "" {
			return fmt.Errorf("provider %s type is required", name)
		}
	}
	// The channels block is one level deep by construction: its entries are
	// provider instances, never other channels — an unknown name is
	// configuration drift and refuses to start, like the audience tables.
	for name, channel := range c.Channels {
		if len(channel.Providers) == 0 {
			return fmt.Errorf("channel %s has no providers", name)
		}
		for _, p := range channel.Providers {
			if _, ok := c.Providers[p]; !ok {
				return fmt.Errorf("channel %s references unknown provider %s", name, p)
			}
		}
	}
	// §11.2 override tables: a mis-graded tier refuses to start (the
	// gate would otherwise silently deliver differently than graded),
	// and a non-positive window is a configuration drift, not a clamp.
	for category, tier := range c.Dedup.CategoryTiers {
		if _, err := dedup.ParseTier(tier); err != nil {
			return fmt.Errorf("dedup category_tiers[%s]: %w", category, err)
		}
	}
	for category, window := range c.Dedup.CategoryWindows {
		if window <= 0 {
			return fmt.Errorf("dedup category_windows[%s]: window must be positive, got %v", category, window)
		}
	}
	// Secrets used outside auth (card callbacks, source adapters, app
	// tokens) must be resolved too: a "$VAR" here is a literal credential.
	if c.CardCallback != nil && unresolvedEnv(c.CardCallback.EncryptKey) {
		return fmt.Errorf("card_callback.encrypt_key %q is an unresolved environment reference", c.CardCallback.EncryptKey)
	}
	if unresolvedEnv(c.Sources.Bot.Secret) {
		return fmt.Errorf("sources.bot.secret is an unresolved environment reference")
	}
	if unresolvedEnv(c.Sources.WeChatMP.Token) {
		return fmt.Errorf("sources.wechat_mp.token is an unresolved environment reference")
	}

	// §13.1 app seeds: the registry constructor is the single validation
	// point (name slug, non-empty secrets, scope vocabulary, no secret
	// shared across namespaces) — config refuses exactly what it refuses.
	seeds := make([]apps.SeedApp, 0, len(c.Apps))
	for name, app := range c.Apps {
		tokens := make([]apps.SeedToken, 0, len(app.Tokens))
		for _, t := range app.Tokens {
			if unresolvedEnv(t.Secret) {
				return fmt.Errorf("app %s token secret is an unresolved environment reference", name)
			}
			tokens = append(tokens, apps.SeedToken{Secret: t.Secret, Scopes: t.Scopes})
		}
		seeds = append(seeds, apps.SeedApp{Name: name, Tokens: tokens})
	}
	if _, err := apps.NewRegistry(seeds); err != nil {
		return err
	}
	return nil
}

func isLoopbackBind(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validatePublicBaseURL accepts only a bare absolute http(s) origin —
// scheme://host[:port] with an optional trailing slash. Every consumer
// appends fixed paths ("/feeds/<name>.xml") to build public URLs, so
// anything beyond the origin is configuration drift that would leak into
// every generated address. Empty stays valid: the field is off by default.
func validatePublicBaseURL(s string) error {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("server.public_base_url %q is not a valid URL: %v", s, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("server.public_base_url %q must be an absolute http(s) URL", s)
	}
	if u.Host == "" {
		return fmt.Errorf("server.public_base_url %q must name a host", s)
	}
	if u.User != nil {
		return fmt.Errorf("server.public_base_url %q must not carry userinfo", s)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("server.public_base_url %q must be the bare origin without a path; consumers append fixed paths", s)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("server.public_base_url %q must be the bare origin without a query or fragment", s)
	}
	return nil
}
