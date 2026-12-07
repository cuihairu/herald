package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}
	return path
}

func TestLoad(t *testing.T) {
	t.Run("file not found", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.yaml")
		_, err := Load(path)
		if err == nil {
			t.Error("expected error for missing file")
		}
	})

	t.Run("invalid yaml", func(t *testing.T) {
		path := writeConfigFile(t, "server: [unclosed")
		_, err := Load(path)
		if err == nil {
			t.Error("expected error for invalid yaml")
		}
	})

	t.Run("empty file applies defaults", func(t *testing.T) {
		path := writeConfigFile(t, "")
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		if cfg.Server.Addr != ":8080" {
			t.Errorf("expected server addr :8080, got %s", cfg.Server.Addr)
		}
		if cfg.Server.Timeout != 30*time.Second {
			t.Errorf("expected server timeout 30s, got %v", cfg.Server.Timeout)
		}
		if cfg.WebSocket.Addr != ":8081" {
			t.Errorf("expected websocket addr :8081, got %s", cfg.WebSocket.Addr)
		}
		if cfg.WebSocket.ReadTimeout != 60*time.Second {
			t.Errorf("expected websocket read timeout 60s, got %v", cfg.WebSocket.ReadTimeout)
		}
		if cfg.WebSocket.WriteTimeout != 60*time.Second {
			t.Errorf("expected websocket write timeout 60s, got %v", cfg.WebSocket.WriteTimeout)
		}
		if cfg.WebSocket.PingTimeout != 30*time.Second {
			t.Errorf("expected websocket ping timeout 30s, got %v", cfg.WebSocket.PingTimeout)
		}
		if cfg.WebSocket.PingInterval != 20*time.Second {
			t.Errorf("expected websocket ping interval 20s, got %v", cfg.WebSocket.PingInterval)
		}
		if cfg.WebSocket.MaxMessageSize != 1<<20 {
			t.Errorf("expected websocket max message size 1 MiB, got %d", cfg.WebSocket.MaxMessageSize)
		}
		// Design §2.5: an omitted queue.type defaults to redis — a config
		// with no queue section is a multi-replica deployment, and the
		// missing queue.redis.addr must fail startup at the queue factory.
		if cfg.Queue.Type != "redis" {
			t.Errorf("expected default queue type redis, got %s", cfg.Queue.Type)
		}
		if cfg.Queue.Size != 10000 {
			t.Errorf("expected queue size 10000, got %d", cfg.Queue.Size)
		}
		expectedWorkers := runtime.NumCPU()*2 + 1
		if cfg.Queue.Workers != expectedWorkers {
			t.Errorf("expected queue workers %d, got %d", expectedWorkers, cfg.Queue.Workers)
		}
		if cfg.Routes == nil {
			t.Error("expected non-nil routes")
		}
		if len(cfg.Routes) != 0 {
			t.Errorf("expected empty routes, got %v", cfg.Routes)
		}
		if cfg.Providers == nil {
			t.Error("expected non-nil providers")
		}
		if cfg.Templates == nil {
			t.Error("expected non-nil templates")
		}
		if cfg.Dedup.Window != 5*time.Minute {
			t.Errorf("expected dedup window 5m, got %v", cfg.Dedup.Window)
		}
		if cfg.Retry.Max != 3 {
			t.Errorf("expected retry max 3, got %d", cfg.Retry.Max)
		}
		if cfg.Retry.Backoff != "exponential" {
			t.Errorf("expected retry backoff exponential, got %s", cfg.Retry.Backoff)
		}
		if cfg.Retry.InitialDelay != time.Second {
			t.Errorf("expected retry initial delay 1s, got %v", cfg.Retry.InitialDelay)
		}
		if cfg.Retry.MaxDelay != time.Minute {
			t.Errorf("expected retry max delay 1m, got %v", cfg.Retry.MaxDelay)
		}
		if cfg.Worker.HeartbeatInterval != 20*time.Second {
			t.Errorf("expected worker heartbeat interval 20s, got %v", cfg.Worker.HeartbeatInterval)
		}
		if cfg.Worker.ReconnectDelay != 5*time.Second {
			t.Errorf("expected worker reconnect delay 5s, got %v", cfg.Worker.ReconnectDelay)
		}
	})

	t.Run("partial config fills unset defaults", func(t *testing.T) {
		path := writeConfigFile(t, "server:\n  addr: \":9090\"\n")
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if cfg.Server.Addr != ":9090" {
			t.Errorf("expected server addr :9090, got %s", cfg.Server.Addr)
		}
		if cfg.Server.Timeout != 30*time.Second {
			t.Errorf("expected default server timeout 30s, got %v", cfg.Server.Timeout)
		}
		if cfg.Queue.Type != "redis" {
			t.Errorf("expected default queue type redis, got %s", cfg.Queue.Type)
		}
	})

	t.Run("explicit memory queue is preserved", func(t *testing.T) {
		// Design §2.5 acceptance 3: an explicit queue.type: memory keeps
		// the single-process behavior for dev/test deployments.
		path := writeConfigFile(t, "queue:\n  type: memory\n")
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if cfg.Queue.Type != "memory" {
			t.Errorf("expected explicit queue type memory, got %s", cfg.Queue.Type)
		}
	})

	t.Run("full config", func(t *testing.T) {
		content := `
server:
  addr: ":9090"
  timeout: 10s

websocket:
  addr: ":9091"
  read_timeout: 11s
  write_timeout: 12s
  ping_timeout: 13s
  ping_interval: 14s
  allowed_origins:
    - http://example.com

worker:
  id: worker-1
  server_url: http://localhost:8080
  heartbeat_interval: 15s
  reconnect_delay: 16s
  capabilities:
    - log

auth:
  enabled: true
  api_keys:
    admin: secret-key
  secret_key: jwt-secret
  admin_user:
    admin: password

providers:
  webhook:
    type: webhook
    enabled: false
    config:
      url: http://example.com/hook
      method: POST

routes:
  error:
    - webhook

queue:
  type: redis
  size: 100
  workers: 4
  timeout: 6s
  redis:
    addr: localhost:6379
    password: redis-pass
    db: 1
    stream: herald-stream
    group: herald-group

retry:
  max: 5
  backoff: fixed
  initial_delay: 2s
  max_delay: 3m

dedup:
  enabled: true
  window: 10m

templates:
  server_alert:
    name: "server alert"
    title: "alert"
    level: "error"
    fields:
      - label: "server"
        value: "web-1"
        type: "text"
`
		path := writeConfigFile(t, content)
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		if cfg.Server.Addr != ":9090" {
			t.Errorf("expected server addr :9090, got %s", cfg.Server.Addr)
		}
		if cfg.Server.Timeout != 10*time.Second {
			t.Errorf("expected server timeout 10s, got %v", cfg.Server.Timeout)
		}
		if cfg.WebSocket.Addr != ":9091" {
			t.Errorf("expected websocket addr :9091, got %s", cfg.WebSocket.Addr)
		}
		if cfg.WebSocket.ReadTimeout != 11*time.Second {
			t.Errorf("expected websocket read timeout 11s, got %v", cfg.WebSocket.ReadTimeout)
		}
		if cfg.WebSocket.WriteTimeout != 12*time.Second {
			t.Errorf("expected websocket write timeout 12s, got %v", cfg.WebSocket.WriteTimeout)
		}
		if cfg.WebSocket.PingTimeout != 13*time.Second {
			t.Errorf("expected websocket ping timeout 13s, got %v", cfg.WebSocket.PingTimeout)
		}
		if cfg.WebSocket.PingInterval != 14*time.Second {
			t.Errorf("expected websocket ping interval 14s, got %v", cfg.WebSocket.PingInterval)
		}
		if len(cfg.WebSocket.AllowedOrigins) != 1 || cfg.WebSocket.AllowedOrigins[0] != "http://example.com" {
			t.Errorf("expected allowed origins [http://example.com], got %v", cfg.WebSocket.AllowedOrigins)
		}
		if cfg.Worker.ID != "worker-1" {
			t.Errorf("expected worker id worker-1, got %s", cfg.Worker.ID)
		}
		if cfg.Worker.ServerURL != "http://localhost:8080" {
			t.Errorf("expected worker server url http://localhost:8080, got %s", cfg.Worker.ServerURL)
		}
		if cfg.Worker.HeartbeatInterval != 15*time.Second {
			t.Errorf("expected worker heartbeat interval 15s, got %v", cfg.Worker.HeartbeatInterval)
		}
		if cfg.Worker.ReconnectDelay != 16*time.Second {
			t.Errorf("expected worker reconnect delay 16s, got %v", cfg.Worker.ReconnectDelay)
		}
		if len(cfg.Worker.Capabilities) != 1 || cfg.Worker.Capabilities[0] != "log" {
			t.Errorf("expected worker capabilities [log], got %v", cfg.Worker.Capabilities)
		}
		if !cfg.Auth.Enabled {
			t.Error("expected auth enabled")
		}
		if cfg.Auth.APIKeys["admin"] != "secret-key" {
			t.Errorf("expected api key admin=secret-key, got %v", cfg.Auth.APIKeys)
		}
		if cfg.Auth.SecretKey != "jwt-secret" {
			t.Errorf("expected secret key jwt-secret, got %s", cfg.Auth.SecretKey)
		}
		if cfg.Auth.AdminUser["admin"] != "password" {
			t.Errorf("expected admin user admin=password, got %v", cfg.Auth.AdminUser)
		}
		provider, ok := cfg.Providers["webhook"]
		if !ok {
			t.Fatal("expected webhook provider")
		}
		if provider.Type != "webhook" {
			t.Errorf("expected provider type webhook, got %s", provider.Type)
		}
		if provider.Enabled == nil || *provider.Enabled {
			t.Errorf("expected provider enabled false, got %v", provider.Enabled)
		}
		if provider.Config["url"] != "http://example.com/hook" {
			t.Errorf("expected provider config url, got %v", provider.Config)
		}
		if len(cfg.Routes["error"]) != 1 || cfg.Routes["error"][0] != "webhook" {
			t.Errorf("expected routes error=[webhook], got %v", cfg.Routes)
		}
		if cfg.Queue.Type != "redis" {
			t.Errorf("expected queue type redis, got %s", cfg.Queue.Type)
		}
		if cfg.Queue.Size != 100 {
			t.Errorf("expected queue size 100, got %d", cfg.Queue.Size)
		}
		if cfg.Queue.Workers != 4 {
			t.Errorf("expected queue workers 4, got %d", cfg.Queue.Workers)
		}
		if cfg.Queue.Timeout != 6*time.Second {
			t.Errorf("expected queue timeout 6s, got %v", cfg.Queue.Timeout)
		}
		if cfg.Queue.Redis.Addr != "localhost:6379" {
			t.Errorf("expected redis addr localhost:6379, got %s", cfg.Queue.Redis.Addr)
		}
		if cfg.Queue.Redis.Password != "redis-pass" {
			t.Errorf("expected redis password redis-pass, got %s", cfg.Queue.Redis.Password)
		}
		if cfg.Queue.Redis.DB != 1 {
			t.Errorf("expected redis db 1, got %d", cfg.Queue.Redis.DB)
		}
		if cfg.Queue.Redis.Stream != "herald-stream" {
			t.Errorf("expected redis stream herald-stream, got %s", cfg.Queue.Redis.Stream)
		}
		if cfg.Queue.Redis.Group != "herald-group" {
			t.Errorf("expected redis group herald-group, got %s", cfg.Queue.Redis.Group)
		}
		if cfg.Retry.Max != 5 {
			t.Errorf("expected retry max 5, got %d", cfg.Retry.Max)
		}
		if cfg.Retry.Backoff != "fixed" {
			t.Errorf("expected retry backoff fixed, got %s", cfg.Retry.Backoff)
		}
		if cfg.Retry.InitialDelay != 2*time.Second {
			t.Errorf("expected retry initial delay 2s, got %v", cfg.Retry.InitialDelay)
		}
		if cfg.Retry.MaxDelay != 3*time.Minute {
			t.Errorf("expected retry max delay 3m, got %v", cfg.Retry.MaxDelay)
		}
		if !cfg.Dedup.Enabled {
			t.Error("expected dedup enabled")
		}
		if cfg.Dedup.Window != 10*time.Minute {
			t.Errorf("expected dedup window 10m, got %v", cfg.Dedup.Window)
		}
		tmpl, ok := cfg.Templates["server_alert"]
		if !ok {
			t.Fatal("expected server_alert template")
		}
		if tmpl.Name != "server alert" {
			t.Errorf("expected template name server alert, got %s", tmpl.Name)
		}
		if tmpl.Level != "error" {
			t.Errorf("expected template level error, got %s", tmpl.Level)
		}
		if len(tmpl.Fields) != 1 || tmpl.Fields[0].Label != "server" {
			t.Errorf("expected template fields [server], got %v", tmpl.Fields)
		}
	})
}

func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.Server.Addr != ":8080" {
		t.Errorf("expected server addr :8080, got %s", cfg.Server.Addr)
	}
	if cfg.Server.Timeout != 30*time.Second {
		t.Errorf("expected server timeout 30s, got %v", cfg.Server.Timeout)
	}
	if cfg.WebSocket.Addr != ":8081" {
		t.Errorf("expected websocket addr :8081, got %s", cfg.WebSocket.Addr)
	}
	if cfg.WebSocket.PingTimeout != 30*time.Second {
		t.Errorf("expected websocket ping timeout 30s, got %v", cfg.WebSocket.PingTimeout)
	}
	if cfg.WebSocket.MaxMessageSize != 1<<20 {
		t.Errorf("expected websocket max message size 1 MiB, got %d", cfg.WebSocket.MaxMessageSize)
	}
	if cfg.Worker.HeartbeatInterval != 20*time.Second {
		t.Errorf("expected worker heartbeat interval 20s, got %v", cfg.Worker.HeartbeatInterval)
	}
	if cfg.Worker.ReconnectDelay != 5*time.Second {
		t.Errorf("expected worker reconnect delay 5s, got %v", cfg.Worker.ReconnectDelay)
	}
	if cfg.Auth.Enabled {
		t.Error("expected auth disabled")
	}
	if len(cfg.Auth.AdminUser) != 0 {
		t.Errorf("expected no default admin user, got %v", cfg.Auth.AdminUser)
	}
	// Default is the library/embedded zero config: an in-process queue
	// with no connection requirements (design §2.5 keeps memory as the
	// explicit dev option; the yaml deployment default is redis via Load).
	if cfg.Queue.Type != "memory" {
		t.Errorf("expected queue type memory, got %s", cfg.Queue.Type)
	}
	if cfg.Queue.Size != 10000 {
		t.Errorf("expected queue size 10000, got %d", cfg.Queue.Size)
	}
	if cfg.Queue.Timeout != 5*time.Second {
		t.Errorf("expected queue timeout 5s, got %v", cfg.Queue.Timeout)
	}
	if cfg.Retry.Max != 3 {
		t.Errorf("expected retry max 3, got %d", cfg.Retry.Max)
	}
	if !cfg.Dedup.Enabled {
		t.Error("expected dedup enabled")
	}
	if cfg.Dedup.Window != 5*time.Minute {
		t.Errorf("expected dedup window 5m, got %v", cfg.Dedup.Window)
	}
	if len(cfg.Routes["error"]) != 0 {
		t.Errorf("expected empty error route, got %v", cfg.Routes["error"])
	}
}

func TestExpandEnv(t *testing.T) {
	t.Run("expands env variable", func(t *testing.T) {
		t.Setenv("HERALD_TEST_TOKEN", "tok123")
		cfg := &Config{
			Providers: map[string]ProviderConfig{
				"webhook": {
					Type: "webhook",
					Config: map[string]interface{}{
						"url": "$HERALD_TEST_TOKEN",
					},
				},
			},
		}
		cfg.ExpandEnv()
		if cfg.Providers["webhook"].Config["url"] != "tok123" {
			t.Errorf("expected url tok123, got %v", cfg.Providers["webhook"].Config["url"])
		}
	})

	t.Run("unset env variable unchanged", func(t *testing.T) {
		cfg := &Config{
			Providers: map[string]ProviderConfig{
				"webhook": {
					Type: "webhook",
					Config: map[string]interface{}{
						"url": "$HERALD_UNSET_VAR",
					},
				},
			},
		}
		cfg.ExpandEnv()
		if cfg.Providers["webhook"].Config["url"] != "$HERALD_UNSET_VAR" {
			t.Errorf("expected url unchanged, got %v", cfg.Providers["webhook"].Config["url"])
		}
	})

	t.Run("non env prefix unchanged", func(t *testing.T) {
		cfg := &Config{
			Providers: map[string]ProviderConfig{
				"webhook": {
					Type: "webhook",
					Config: map[string]interface{}{
						"method": "POST",
					},
				},
			},
		}
		cfg.ExpandEnv()
		if cfg.Providers["webhook"].Config["method"] != "POST" {
			t.Errorf("expected method POST, got %v", cfg.Providers["webhook"].Config["method"])
		}
	})

	t.Run("empty string unchanged", func(t *testing.T) {
		cfg := &Config{
			Providers: map[string]ProviderConfig{
				"webhook": {
					Config: map[string]interface{}{
						"url": "",
					},
				},
			},
		}
		cfg.ExpandEnv()
		if cfg.Providers["webhook"].Config["url"] != "" {
			t.Errorf("expected empty url, got %v", cfg.Providers["webhook"].Config["url"])
		}
	})

	t.Run("non string value unchanged", func(t *testing.T) {
		cfg := &Config{
			Providers: map[string]ProviderConfig{
				"email": {
					Type: "email",
					Config: map[string]interface{}{
						"port": 587,
					},
				},
			},
		}
		cfg.ExpandEnv()
		if cfg.Providers["email"].Config["port"] != 587 {
			t.Errorf("expected port 587, got %v", cfg.Providers["email"].Config["port"])
		}
	})

	t.Run("nil config initialized", func(t *testing.T) {
		cfg := &Config{
			Providers: map[string]ProviderConfig{
				"log": {
					Type:   "log",
					Config: nil,
				},
			},
		}
		cfg.ExpandEnv()
		if cfg.Providers["log"].Config == nil {
			t.Error("expected non-nil config map")
		}
	})
}

func TestExpandEnvSecrets(t *testing.T) {
	t.Setenv("HERALD_TEST_API_KEY", "real-api-key")
	t.Setenv("HERALD_TEST_JWT_SECRET", "real-jwt-secret")
	t.Setenv("HERALD_TEST_ADMIN_PASSWORD", "real-admin-password")
	t.Setenv("HERALD_TEST_APP_TOKEN", "real-app-token")
	t.Setenv("HERALD_TEST_CARD_KEY", "real-card-key")
	t.Setenv("HERALD_TEST_SOURCE_SECRET", "real-source-secret")
	t.Setenv("HERALD_TEST_WORKER_TOKEN", "real-worker-token")

	cfg := &Config{
		Auth: AuthConfig{
			APIKeys: map[string]string{
				"$HERALD_TEST_API_KEY": "operator",
			},
			SecretKey: "$HERALD_TEST_JWT_SECRET",
			AdminUser: map[string]string{
				"admin": "$HERALD_TEST_ADMIN_PASSWORD",
			},
		},
		Apps: map[string]AppConfig{
			"demo-app": {Tokens: []AppTokenConfig{
				{Secret: "$HERALD_TEST_APP_TOKEN", Scopes: []string{"query"}},
			}},
		},
		CardCallback: &CardCallbackConfig{EncryptKey: "$HERALD_TEST_CARD_KEY"},
		Sources: SourcesConfig{
			Bot:      SourceBotConfig{Secret: "$HERALD_TEST_SOURCE_SECRET"},
			WeChatMP: SourceWeChatMPConfig{Token: "$HERALD_TEST_SOURCE_SECRET"},
		},
		WebSocket: WebSocketConfig{AuthToken: "$HERALD_TEST_WORKER_TOKEN"},
		Worker:    WorkerConfig{AuthToken: "$HERALD_TEST_WORKER_TOKEN"},
	}
	cfg.ExpandEnv()

	if _, ok := cfg.Auth.APIKeys["real-api-key"]; !ok {
		t.Fatalf("api key map key must be expanded, got %v", cfg.Auth.APIKeys)
	}
	if got := cfg.Auth.APIKeys["real-api-key"]; got != "operator" {
		t.Errorf("api key description = %q, want operator", got)
	}
	if cfg.Auth.SecretKey != "real-jwt-secret" {
		t.Errorf("secret key = %q, want expanded value", cfg.Auth.SecretKey)
	}
	if got := cfg.Auth.AdminUser["admin"]; got != "real-admin-password" {
		t.Errorf("admin password = %q, want expanded value", got)
	}
	if got := cfg.Apps["demo-app"].Tokens[0].Secret; got != "real-app-token" {
		t.Errorf("app token = %q, want expanded value", got)
	}
	if got := cfg.CardCallback.EncryptKey; got != "real-card-key" {
		t.Errorf("card callback key = %q, want expanded value", got)
	}
	if got := cfg.Sources.Bot.Secret; got != "real-source-secret" {
		t.Errorf("bot secret = %q, want expanded value", got)
	}
	if got := cfg.Sources.WeChatMP.Token; got != "real-source-secret" {
		t.Errorf("wechat mp token = %q, want expanded value", got)
	}
	if got := cfg.WebSocket.AuthToken; got != "real-worker-token" {
		t.Errorf("websocket auth_token = %q, want expanded value", got)
	}
	if got := cfg.Worker.AuthToken; got != "real-worker-token" {
		t.Errorf("worker auth_token = %q, want expanded value", got)
	}
}

// TestShippedConfigAuthOrientation pins the sample config's api_keys
// direction: the environment reference must be the map key (the secret),
// never the description. Getting this backwards makes the literal
// description — here "operator" — the accepted API key.
func TestShippedConfigAuthOrientation(t *testing.T) {
	t.Setenv("HERALD_ADMIN_API_KEY", "test-admin-key")
	t.Setenv("HERALD_ADMIN_PASSWORD", "test-admin-password")
	t.Setenv("HERALD_WORKER_TOKEN", "test-worker-token")

	cfg, err := Load("../config.yaml")
	if err != nil {
		t.Fatalf("load shipped config: %v", err)
	}
	cfg.ExpandEnv()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("shipped config must validate with the env set: %v", err)
	}
	if _, ok := cfg.Auth.APIKeys["test-admin-key"]; !ok {
		t.Fatalf("the expanded key must authenticate, got %v", cfg.Auth.APIKeys)
	}
	if _, ok := cfg.Auth.APIKeys["operator"]; ok {
		t.Fatalf("the description must never become the key, got %v", cfg.Auth.APIKeys)
	}
	if got := cfg.WebSocket.AuthToken; got != "test-worker-token" {
		t.Fatalf("websocket.auth_token must be expanded to the env value, got %q", got)
	}
}

func TestValidateRejectsUnresolvedSecrets(t *testing.T) {
	t.Run("api key reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.APIKeys = map[string]string{"$HERALD_UNSET_KEY": "operator"}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "unresolved environment reference") {
			t.Errorf("err = %v, want unresolved api key refusal", err)
		}
	})

	t.Run("empty api key", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.APIKeys = map[string]string{"": "empty"}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "empty key") {
			t.Errorf("err = %v, want empty api key refusal", err)
		}
	})

	t.Run("jwt secret reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.APIKeys = map[string]string{"real-key": "operator"}
		cfg.Auth.SecretKey = "$HERALD_UNSET_JWT"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "secret_key") {
			t.Errorf("err = %v, want unresolved secret_key refusal", err)
		}
	})

	t.Run("admin password reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.APIKeys = map[string]string{"real-key": "operator"}
		cfg.Auth.AdminUser = map[string]string{"admin": "$HERALD_UNSET_PASSWORD"}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "admin_user") {
			t.Errorf("err = %v, want unresolved admin password refusal", err)
		}
	})

	t.Run("empty admin password", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.AdminUser = map[string]string{"admin": ""}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "admin_user[admin]") {
			t.Errorf("err = %v, want empty admin password refusal", err)
		}
	})

	t.Run("empty admin username", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.AdminUser = map[string]string{"": "password"}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "empty username") {
			t.Errorf("err = %v, want empty admin username refusal", err)
		}
	})

	t.Run("card callback key reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.CardCallback = &CardCallbackConfig{EncryptKey: "$HERALD_UNSET_CARD_KEY"}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "encrypt_key") {
			t.Errorf("err = %v, want unresolved card callback key refusal", err)
		}
	})

	t.Run("app token reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Apps = map[string]AppConfig{
			"demo-app": {Tokens: []AppTokenConfig{{Secret: "$HERALD_UNSET_APP_TOKEN", Scopes: []string{"query"}}}},
		}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "demo-app") {
			t.Errorf("err = %v, want unresolved app token refusal", err)
		}
	})

	t.Run("source bot secret reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Sources.Bot.Secret = "$HERALD_UNSET_BOT_SECRET"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "sources.bot.secret") {
			t.Errorf("err = %v, want unresolved source bot secret refusal", err)
		}
	})

	t.Run("source wechat token reference", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Sources.WeChatMP.Token = "$HERALD_UNSET_WECHAT_TOKEN"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "sources.wechat_mp.token") {
			t.Errorf("err = %v, want unresolved source wechat token refusal", err)
		}
	})

	t.Run("websocket auth token reference", func(t *testing.T) {
		cfg := Default()
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.WebSocket.AuthToken = "$HERALD_UNSET_WS_TOKEN"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "websocket.auth_token") {
			t.Errorf("err = %v, want unresolved websocket auth_token refusal", err)
		}
	})

	t.Run("worker auth token reference", func(t *testing.T) {
		cfg := Default()
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.WebSocket.AuthToken = "real-token"
		cfg.Worker.AuthToken = "$HERALD_UNSET_WORKER_TOKEN"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "worker.auth_token") {
			t.Errorf("err = %v, want unresolved worker auth_token refusal", err)
		}
	})
}

func TestValidate(t *testing.T) {
	// Default() has websocket.addr ":8081" (wildcard). Most cases exercise
	// unrelated validators, so use loopback plus a token unless the case
	// targets websocket binding itself.
	t.Run("valid config", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Auth.Enabled = true
		cfg.Auth.APIKeys["admin"] = "secret"
		cfg.Providers["webhook"] = ProviderConfig{Type: "webhook"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("missing server addr", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Server.Addr = ""
		err := cfg.Validate()
		if err == nil {
			t.Error("expected error for missing server addr")
		}
	})

	t.Run("auth enabled without api keys", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		err := cfg.Validate()
		if err == nil {
			t.Error("expected error for auth enabled without api keys")
		}
	})

	t.Run("auth enabled with admin user only", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.AdminUser["admin"] = "password"
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error for admin_user-only auth, got %v", err)
		}
	})

	t.Run("rejects public bind without auth", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "auth is disabled") {
			t.Errorf("expected public unauthenticated bind refusal, got %v", err)
		}
	})

	t.Run("allows loopback bind without auth", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Server.Addr = "127.0.0.1:8080"
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected loopback to be allowed, got %v", err)
		}
	})

	t.Run("allows localhost bind without auth", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "LocalHost:8080"
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected localhost bind to be allowed, got %v", err)
		}
	})

	t.Run("websocket non-loopback requires auth_token", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.WebSocket.Addr = ":8081"
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "auth_token") {
			t.Errorf("expected non-loopback websocket without token to be refused, got %v", err)
		}
		cfg.WebSocket.AuthToken = "shared-worker-secret"
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected non-loopback websocket with token to pass, got %v", err)
		}
	})

	t.Run("websocket loopback without auth_token allowed", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected loopback websocket without token to be allowed, got %v", err)
		}
	})

	t.Run("provider missing type", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Providers["log"] = ProviderConfig{Type: ""}
		err := cfg.Validate()
		if err == nil {
			t.Error("expected error for provider missing type")
		}
	})

	t.Run("channel without providers", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Channels["ci"] = ChannelConfig{}
		err := cfg.Validate()
		if err == nil {
			t.Error("expected error for a channel with no providers")
		}
	})

	t.Run("channel references unknown provider", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Channels["ci"] = ChannelConfig{Providers: []string{"ghost"}}
		err := cfg.Validate()
		if err == nil {
			t.Error("expected error for a channel referencing an unknown provider")
		}
	})

	t.Run("channel naming a real provider", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Providers["feishu"] = ProviderConfig{Type: "webhook"}
		cfg.Channels["ci"] = ChannelConfig{Providers: []string{"feishu"}}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("dedup override tables parse", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Dedup.CategoryTiers = map[string]string{"bills": "always", "alerts": "once"}
		cfg.Dedup.CategoryWindows = map[string]time.Duration{"alerts": 30 * time.Minute}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("dedup unparseable tier refuses to start", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Dedup.CategoryTiers = map[string]string{"alerts": "hourly"}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "alerts") {
			t.Errorf("err = %v, want unknown-tier refusal naming the category", err)
		}
	})

	t.Run("dedup non-positive window refuses to start", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Dedup.CategoryWindows = map[string]time.Duration{"alerts": -time.Minute}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "alerts") {
			t.Errorf("err = %v, want window refusal naming the category", err)
		}
	})

	t.Run("app seeds validate", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Apps = map[string]AppConfig{
			"demo-app": {Tokens: []AppTokenConfig{
				{Secret: "demo-app-a", Scopes: []string{"config", "trigger"}},
			}},
			"app-b": {Tokens: []AppTokenConfig{
				{Secret: "sino-1", Scopes: []string{"query"}},
			}},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("app without tokens refuses to start", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Apps = map[string]AppConfig{"demo-app": {}}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "demo-app") {
			t.Errorf("err = %v, want token-less refusal naming the app", err)
		}
	})

	t.Run("app with unparseable scope refuses to start", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Apps = map[string]AppConfig{
			"demo-app": {Tokens: []AppTokenConfig{{Secret: "s", Scopes: []string{"admin"}}}},
		}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "demo-app") {
			t.Errorf("err = %v, want scope refusal naming the app", err)
		}
	})

	t.Run("app secret shared across namespaces refuses to start", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Apps = map[string]AppConfig{
			"demo-app": {Tokens: []AppTokenConfig{{Secret: "twin", Scopes: []string{"query"}}}},
			"app-b":    {Tokens: []AppTokenConfig{{Secret: "twin", Scopes: []string{"query"}}}},
		}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "demo-app") || !strings.Contains(err.Error(), "app-b") {
			t.Errorf("err = %v, want cross-app secret refusal naming both apps", err)
		}
	})

	t.Run("app with invalid name refuses to start", func(t *testing.T) {
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Apps = map[string]AppConfig{
			"bad name!": {Tokens: []AppTokenConfig{{Secret: "s", Scopes: []string{"query"}}}},
		}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "bad name!") {
			t.Errorf("err = %v, want name refusal", err)
		}
	})
}

func TestLoadChannels(t *testing.T) {
	path := writeConfigFile(t, `
providers:
  telegram:
    type: webhook
  feishu:
    type: webhook
channels:
  ci:
    providers: [telegram, feishu]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	ci, ok := cfg.Channels["ci"]
	if !ok {
		t.Fatalf("channels table not parsed: %+v", cfg.Channels)
	}
	if len(ci.Providers) != 2 || ci.Providers[0] != "telegram" || ci.Providers[1] != "feishu" {
		t.Errorf("channel parse: %+v", ci)
	}

	flat := cfg.ChannelRoutes()
	if len(flat) != 1 || len(flat["ci"]) != 2 || flat["ci"][1] != "feishu" {
		t.Errorf("ChannelRoutes: %+v", flat)
	}
}

func TestLoadLevelRoutes(t *testing.T) {
	path := writeConfigFile(t, `
level_routes:
  error: [telegram, feishu]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, ok := cfg.LevelRoutes["error"]
	if !ok || len(got) != 2 || got[0] != "telegram" || got[1] != "feishu" {
		t.Errorf("level_routes parse: %+v", cfg.LevelRoutes)
	}

	// A config without the key still leaves an empty (non-nil) table.
	path = writeConfigFile(t, "providers:\n  log:\n    type: log\n")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LevelRoutes == nil {
		t.Error("level_routes should default to an empty map, got nil")
	}
}

func TestToQueueConfig(t *testing.T) {
	cfg := QueueConfig{
		Type:    "redis",
		Size:    100,
		Timeout: 6 * time.Second,
		Redis: RedisConfig{
			Addr:     "localhost:6379",
			Password: "pass",
			DB:       2,
			Stream:   "stream",
			Group:    "group",
		},
	}
	qc := cfg.ToQueueConfig()
	if qc.Type != "redis" {
		t.Errorf("expected type redis, got %s", qc.Type)
	}
	if qc.Size != 100 {
		t.Errorf("expected size 100, got %d", qc.Size)
	}
	if qc.Timeout != 6*time.Second {
		t.Errorf("expected timeout 6s, got %v", qc.Timeout)
	}
	if qc.Redis.Addr != "localhost:6379" {
		t.Errorf("expected redis addr localhost:6379, got %s", qc.Redis.Addr)
	}
	if qc.Redis.Password != "pass" {
		t.Errorf("expected redis password pass, got %s", qc.Redis.Password)
	}
	if qc.Redis.DB != 2 {
		t.Errorf("expected redis db 2, got %d", qc.Redis.DB)
	}
	if qc.Redis.Stream != "stream" {
		t.Errorf("expected redis stream stream, got %s", qc.Redis.Stream)
	}
	if qc.Redis.Group != "group" {
		t.Errorf("expected redis group group, got %s", qc.Redis.Group)
	}
}

func TestLoadAudiencesAndRecipients(t *testing.T) {
	path := writeConfigFile(t, `
providers:
  feishu:
    type: webhook
    config:
      url: http://example.com/hook
recipients:
  alice:
    endpoints:
      - type: feishu
        target: "@alice"
audiences:
  ops:
    recipients: [alice]
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	alice, ok := cfg.Recipients["alice"]
	if !ok {
		t.Fatalf("recipients table not parsed: %+v", cfg.Recipients)
	}
	if len(alice.Endpoints) != 1 || alice.Endpoints[0].Type != "feishu" || alice.Endpoints[0].Target != "@alice" {
		t.Errorf("recipient parse: %+v", alice)
	}
	ops, ok := cfg.Audiences["ops"]
	if !ok {
		t.Fatalf("audiences table not parsed: %+v", cfg.Audiences)
	}
	if len(ops.Recipients) != 1 || ops.Recipients[0] != "alice" {
		t.Errorf("audience parse: %+v", ops)
	}
}

// APP-M1-07: the §3.0 store section must be startable — unknown dialects,
// postgres without a DSN, and negative pool caps refuse to start; a DSN
// with environment references expands like every other secret.
func TestStoreConfigValidateAndExpand(t *testing.T) {
	base := func(t *testing.T) *Config {
		t.Helper()
		cfg := Default()
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.Auth.Enabled = true
		cfg.Auth.APIKeys["admin"] = "secret"
		cfg.Providers["webhook"] = ProviderConfig{Type: "webhook"}
		return cfg
	}

	t.Run("empty store section valid", func(t *testing.T) {
		if err := base(t).Validate(); err != nil {
			t.Errorf("empty store: %v", err)
		}
	})

	t.Run("unknown dialect refused", func(t *testing.T) {
		cfg := base(t)
		cfg.Store.Dialect = "mysql"
		cfg.Store.DSN = "/tmp/whatever"
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "store.dialect") {
			t.Errorf("unknown dialect: got %v", err)
		}
	})

	t.Run("postgres without dsn refused", func(t *testing.T) {
		cfg := base(t)
		cfg.Store.Dialect = "postgres"
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "store.dsn") {
			t.Errorf("postgres without dsn: got %v", err)
		}
	})

	t.Run("postgres with dsn accepted", func(t *testing.T) {
		cfg := base(t)
		cfg.Store.Dialect = "postgres"
		cfg.Store.DSN = "postgres://postgres:postgres@127.0.0.1:5433/postgres?sslmode=disable"
		if err := cfg.Validate(); err != nil {
			t.Errorf("postgres with dsn: %v", err)
		}
	})

	t.Run("negative pool cap refused", func(t *testing.T) {
		cfg := base(t)
		cfg.Store.Dialect = "postgres"
		cfg.Store.DSN = "postgres://localhost/db"
		cfg.Store.MaxOpenConns = -1
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "max_open_conns") {
			t.Errorf("negative cap: got %v", err)
		}
	})

	t.Run("dsn expands environment references", func(t *testing.T) {
		t.Setenv("HERALD_TEST_STORE_DSN", "postgres://pg.example.test/herald")
		cfg := base(t)
		cfg.Store.Dialect = "postgres"
		cfg.Store.DSN = "$HERALD_TEST_STORE_DSN"
		cfg.ExpandEnv()
		if cfg.Store.DSN != "postgres://pg.example.test/herald" {
			t.Errorf("expanded dsn: %q", cfg.Store.DSN)
		}
	})
}

// TestHistoryConfigValidate (APP-M3-02): retention_days must not be
// negative; zero stays legal and means the design default of 7 days.
func TestHistoryConfigValidate(t *testing.T) {
	cfg := Default()
	cfg.WebSocket.Addr = "127.0.0.1:8081"
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.Auth.Enabled = true
	cfg.Auth.APIKeys["admin"] = "secret"
	cfg.Providers["webhook"] = ProviderConfig{Type: "webhook"}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("unset retention refused: %v", err)
	}
	cfg.History.RetentionDays = 7
	if err := cfg.Validate(); err != nil {
		t.Fatalf("retention 7 refused: %v", err)
	}
	cfg.History.RetentionDays = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative retention_days accepted")
	}
}

// APP-M1-11: the §2.4 run-role split — unknown names refuse, the empty
// list keeps the single-process default, and HasRole answers per role.
func TestServerRolesValidateAndGate(t *testing.T) {
	base := func() *Config {
		cfg := Default()
		cfg.Server.Addr = "127.0.0.1:8080"
		cfg.WebSocket.Addr = "127.0.0.1:8081"
		return cfg
	}

	t.Run("unknown role refuses at startup", func(t *testing.T) {
		cfg := base()
		cfg.Server.Roles = []string{"api", "cron"}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "unknown role") {
			t.Errorf("want unknown-role refusal, got %v", err)
		}
	})

	t.Run("every known subset validates", func(t *testing.T) {
		for _, roles := range [][]string{
			{"api"}, {"worker"}, {"scheduler"},
			{"api", "worker"}, {"api", "scheduler"}, {"worker", "scheduler"},
			{"api", "worker", "scheduler"},
		} {
			cfg := base()
			cfg.Server.Roles = roles
			if err := cfg.Validate(); err != nil {
				t.Errorf("roles %v: unexpected refusal %v", roles, err)
			}
		}
	})

	t.Run("empty list means every role", func(t *testing.T) {
		cfg := base()
		cfg.Server.Roles = nil
		for _, role := range []string{"api", "worker", "scheduler"} {
			if !cfg.Server.HasRole(role) {
				t.Errorf("empty roles: %q must be on", role)
			}
		}
	})

	t.Run("HasRole answers the configured subset", func(t *testing.T) {
		cfg := base()
		cfg.Server.Roles = []string{"api"}
		if !cfg.Server.HasRole("api") {
			t.Error("api must be on")
		}
		if cfg.Server.HasRole("worker") || cfg.Server.HasRole("scheduler") {
			t.Error("worker/scheduler must be off")
		}
	})
}
