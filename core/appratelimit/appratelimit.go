// Package appratelimit rate-limits the §13.1 integration face per app
// and operation group (APP-M1-10). Quotas live in Redis so every heraldd
// instance shares one budget per app, keyed by the app identity — never
// by the bearer credential, so two rotating secrets of one app drain the
// same bucket.
//
// The three operation groups mirror the three scopes: trigger (dispatch
// and external-event routes share one bucket), query and config. Each
// group holds an independent per-minute quota with a config default plus
// per-app overrides.
package appratelimit

import (
	"errors"
	"fmt"
)

// Group is one operation class of the app face. The vocabulary is the
// scope vocabulary (§13.1: config/trigger/query); the group of a request
// is the scope its route enforces.
type Group string

const (
	GroupTrigger Group = "trigger"
	GroupQuery   Group = "query"
	GroupConfig  Group = "config"
)

// Built-in per-minute quotas applied when the config omits a value.
// Trigger is the dispatch firehose and gets the tightest default; query
// serves dashboards and polls; config writes are rare but powerful.
const (
	DefaultTriggerRPM = 120
	DefaultQueryRPM   = 600
	DefaultConfigRPM  = 120
)

// GroupQuota is one per-minute quota per operation group. Zero values
// fall through: an override field of 0 keeps the config default, and a
// default field of 0 takes the built-in constant. Negative values are a
// config error (Validate refuses).
type GroupQuota struct {
	TriggerRPM int `yaml:"trigger_rpm"`
	QueryRPM   int `yaml:"query_rpm"`
	ConfigRPM  int `yaml:"config_rpm"`
}

// For returns the quota of one group; unknown groups answer 0.
func (q GroupQuota) For(g Group) int {
	switch g {
	case GroupTrigger:
		return q.TriggerRPM
	case GroupQuery:
		return q.QueryRPM
	case GroupConfig:
		return q.ConfigRPM
	default:
		return 0
	}
}

// min reports the first negative field, for validation messages.
func (q GroupQuota) min() (Group, bool) {
	for _, g := range []Group{GroupTrigger, GroupQuery, GroupConfig} {
		if q.For(g) < 0 {
			return g, true
		}
	}
	return "", false
}

// Config is the app-rate-limit section (yaml app_rate_limit). Enabled is
// opt-in: without it the app face is unthrottled and Redis is never
// contacted.
type Config struct {
	Enabled  bool   `yaml:"enabled"`
	Addr     string `yaml:"addr"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
	// Defaults applies to every app without a matching override.
	Defaults GroupQuota `yaml:"defaults"`
	// Overrides carries per-app quotas keyed by app name. Only positive
	// fields take effect; a 0 field keeps Defaults for that group.
	Overrides map[string]GroupQuota `yaml:"overrides"`
}

// LimitFor resolves the effective per-minute quota of one app+group:
// the app's override wins over the config default, which wins over the
// built-in constant. 0 means unlimited (the caller skips Redis entirely).
func (c *Config) LimitFor(app string, g Group) int {
	if o, ok := c.Overrides[app]; ok {
		if v := o.For(g); v > 0 {
			return v
		}
	}
	if v := c.Defaults.For(g); v > 0 {
		return v
	}
	switch g {
	case GroupTrigger:
		return DefaultTriggerRPM
	case GroupQuery:
		return DefaultQueryRPM
	case GroupConfig:
		return DefaultConfigRPM
	default:
		return 0
	}
}

// Validate refuses a half-specified section: negative quotas anywhere,
// or an override entry without an app name. Disabled sections are
// always valid.
func (c *Config) Validate() error {
	if !c.Enabled {
		return nil
	}
	if g, bad := c.Defaults.min(); bad {
		return fmt.Errorf("app_rate_limit: default %s quota must be non-negative", g)
	}
	for name, q := range c.Overrides {
		if name == "" {
			return errors.New("app_rate_limit: override entries need an app name")
		}
		if g, bad := q.min(); bad {
			return fmt.Errorf("app_rate_limit: %s override %s quota must be non-negative", name, g)
		}
	}
	return nil
}
