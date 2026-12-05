package config

import (
	"strings"
	"testing"

	"github.com/cuihairu/herald/core/appratelimit"
	"gopkg.in/yaml.v3"
)

// APP-M1-10: the app face's Redis quota is a config plane section, so a
// quota change is a config change and a refusal answers at load time.

// The shipped section stays zero, so a deployment that never writes
// app_rate_limit keeps the face unthrottled and off Redis.
func TestDefaultAppRateLimitSectionIsEmpty(t *testing.T) {
	cfg := validStoreConfig(t)
	if cfg.AppRateLimit.Enabled {
		t.Errorf("shipped app_rate_limit.Enabled = true, want the face unthrottled")
	}
	if cfg.AppRateLimit.Addr != "" || cfg.AppRateLimit.Password != "" || cfg.AppRateLimit.DB != 0 {
		t.Errorf("shipped app_rate_limit carries backend settings: %+v", cfg.AppRateLimit)
	}
	if cfg.AppRateLimit.Defaults != (appratelimit.GroupQuota{}) {
		t.Errorf("shipped app_rate_limit.defaults = %+v, want unset", cfg.AppRateLimit.Defaults)
	}
	if len(cfg.AppRateLimit.Overrides) != 0 {
		t.Errorf("shipped app_rate_limit.overrides = %+v, want unset", cfg.AppRateLimit.Overrides)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("shipped config should validate, got %v", err)
	}
}

// TestAppRateLimitYAML walks the wire shape an operator writes through
// into the quota the limiter resolves per app and group.
func TestAppRateLimitYAML(t *testing.T) {
	raw := `
app_rate_limit:
  enabled: true
  addr: 127.0.0.1:6379
  db: 1
  defaults:
    trigger_rpm: 30
    query_rpm: 300
  overrides:
    billing:
      trigger_rpm: 5
`
	cfg := validStoreConfig(t)
	if err := yaml.Unmarshal([]byte(raw), cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !cfg.AppRateLimit.Enabled || cfg.AppRateLimit.Addr != "127.0.0.1:6379" || cfg.AppRateLimit.DB != 1 {
		t.Fatalf("parsed section = %+v", cfg.AppRateLimit)
	}
	cases := []struct {
		app  string
		g    appratelimit.Group
		want int
	}{
		{"billing", appratelimit.GroupTrigger, 5},                            // override wins
		{"billing", appratelimit.GroupQuery, 300},                            // unset override field falls to the default
		{"billing", appratelimit.GroupConfig, appratelimit.DefaultConfigRPM}, // no default set
		{"other", appratelimit.GroupTrigger, 30},                             // config default
	}
	for _, c := range cases {
		if got := cfg.AppRateLimit.LimitFor(c.app, c.g); got != c.want {
			t.Errorf("LimitFor(%q, %s) = %d, want %d", c.app, c.g, got, c.want)
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("parsed section should validate, got %v", err)
	}
}

// TestAppRateLimitPasswordExpands pins the secret to the same treatment
// as the other Redis passwords, so "$VAR" never ships to the backend.
func TestAppRateLimitPasswordExpands(t *testing.T) {
	t.Setenv("HERALD_APP_RL_PASSWORD", "s3cret")
	cfg := validStoreConfig(t)
	cfg.AppRateLimit = appratelimit.Config{Enabled: true, Password: "$HERALD_APP_RL_PASSWORD"}
	cfg.ExpandEnv()
	if cfg.AppRateLimit.Password != "s3cret" {
		t.Fatalf("app_rate_limit.password not expanded: %q", cfg.AppRateLimit.Password)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("expanded password should validate, got %v", err)
	}
}

// TestValidateAppRateLimit pins the section's refusals: an unresolved
// password reference and a negative quota both answer at load time.
func TestValidateAppRateLimit(t *testing.T) {
	t.Run("an unresolved password reference is refused", func(t *testing.T) {
		t.Setenv("HERALD_APP_RL_PASSWORD", "")
		cfg := validStoreConfig(t)
		cfg.AppRateLimit = appratelimit.Config{Enabled: true, Password: "$HERALD_APP_RL_PASSWORD"}
		err := cfg.Validate()
		if err == nil {
			t.Fatal("expected a refusal for an unresolved app_rate_limit.password")
		}
		if !strings.Contains(err.Error(), "app_rate_limit.password") {
			t.Errorf("unexpected message: %v", err)
		}
	})

	t.Run("a negative quota is refused", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.AppRateLimit = appratelimit.Config{
			Enabled:  true,
			Defaults: appratelimit.GroupQuota{QueryRPM: -1},
		}
		err := cfg.Validate()
		if err == nil {
			t.Fatal("expected a refusal for a negative quota")
		}
		if !strings.Contains(err.Error(), "app_rate_limit") {
			t.Errorf("unexpected message: %v", err)
		}
	})

	t.Run("a negative override quota is refused", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.AppRateLimit = appratelimit.Config{
			Enabled:   true,
			Overrides: map[string]appratelimit.GroupQuota{"billing": {TriggerRPM: -2}},
		}
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected a refusal for a negative override quota")
		}
	})

	t.Run("a disabled section with bad quotas is accepted", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.AppRateLimit = appratelimit.Config{
			Enabled:  false,
			Defaults: appratelimit.GroupQuota{TriggerRPM: -1},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("disabled section should not validate, got %v", err)
		}
	})

	t.Run("a well-formed section is accepted", func(t *testing.T) {
		cfg := validStoreConfig(t)
		cfg.AppRateLimit = appratelimit.Config{
			Enabled:  true,
			Addr:     "127.0.0.1:6379",
			Defaults: appratelimit.GroupQuota{TriggerRPM: 10, QueryRPM: 100, ConfigRPM: 5},
			Overrides: map[string]appratelimit.GroupQuota{
				"billing": {TriggerRPM: 2},
			},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})
}
