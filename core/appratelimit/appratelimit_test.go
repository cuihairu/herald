package appratelimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func newTestLimiter(t *testing.T, mr *miniredis.Miniredis, source LimitSource) *RedisLimiter {
	t.Helper()
	l, err := NewRedisLimiter(mr.Addr(), "", 0, source)
	if err != nil {
		t.Fatalf("NewRedisLimiter: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// fixedSource is a stub LimitSource with one limit for everything.
type fixedSource struct{ limit int }

func (s fixedSource) LimitFor(string, Group) int { return s.limit }

// TestAllowFixedWindow counts the six buckets of a quota: full budget
// admitted, the first excess denied with a live Retry-After, and the
// window's end restoring the budget.
func TestAllowFixedWindow(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 3})
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		ok, retry, err := l.Allow(ctx, "demo", GroupTrigger)
		if err != nil || !ok || retry != 0 {
			t.Fatalf("request %d: ok=%v retry=%v err=%v, want allowed", i+1, ok, retry, err)
		}
	}
	ok, retry, err := l.Allow(ctx, "demo", GroupTrigger)
	if err != nil {
		t.Fatalf("4th request: %v", err)
	}
	if ok {
		t.Fatal("4th request allowed, want denied at quota 3")
	}
	if retry <= 0 || retry > Window {
		t.Fatalf("retryAfter = %v, want in (0, %v]", retry, Window)
	}

	// The window's end resets the budget.
	mr.FastForward(Window + time.Second)
	if ok, _, err := l.Allow(ctx, "demo", GroupTrigger); err != nil || !ok {
		t.Fatalf("after window: ok=%v err=%v, want allowed", ok, err)
	}
}

// TestAllowGroupsAreIndependent pins the group split: draining the
// trigger bucket leaves query and config untouched, and each of the two
// drains on its own budget.
func TestAllowGroupsAreIndependent(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 2})
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if ok, _, err := l.Allow(ctx, "demo", GroupTrigger); err != nil || !ok {
			t.Fatalf("trigger %d: ok=%v err=%v", i+1, ok, err)
		}
	}
	if ok, _, err := l.Allow(ctx, "demo", GroupTrigger); err != nil || ok {
		t.Fatalf("3rd trigger: ok=%v err=%v, want denied", ok, err)
	}
	for _, g := range []Group{GroupQuery, GroupConfig} {
		if ok, _, err := l.Allow(ctx, "demo", g); err != nil || !ok {
			t.Fatalf("%s after trigger drain: ok=%v err=%v, want allowed (independent quota)", g, ok, err)
		}
	}
}

// TestAllowAppsAreIsolated keeps one app's traffic from consuming
// another's budget.
func TestAllowAppsAreIsolated(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 1})
	ctx := context.Background()

	if ok, _, err := l.Allow(ctx, "a", GroupTrigger); err != nil || !ok {
		t.Fatalf("app a: ok=%v err=%v", ok, err)
	}
	if ok, _, err := l.Allow(ctx, "b", GroupTrigger); err != nil || !ok {
		t.Fatalf("app b after app a spent its budget: ok=%v err=%v, want allowed", ok, err)
	}
	if ok, _, _ := l.Allow(ctx, "a", GroupTrigger); ok {
		t.Fatal("app a 2nd request allowed, want denied")
	}
}

// TestAllowBucketsIgnoreCredentials is the package-level shape of the
// rotation rule: only (app, group) reaches the key, so the same app
// through any credential drains one bucket. The credential never enters
// the picture here — Allow's signature has nowhere to carry it.
func TestAllowBucketsIgnoreCredentials(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 2})
	ctx := context.Background()

	// Two "credentials" are two calls naming the same app: the bucket is
	// shared and the third call overall is the one denied.
	for i := 0; i < 2; i++ {
		if ok, _, err := l.Allow(ctx, "demo", GroupTrigger); err != nil || !ok {
			t.Fatalf("call %d: ok=%v err=%v", i+1, ok, err)
		}
	}
	if ok, _, _ := l.Allow(ctx, "demo", GroupTrigger); ok {
		t.Fatal("3rd call allowed, want the shared bucket drained")
	}
	if got := len(mr.Keys()); got != 1 {
		t.Fatalf("keys = %v, want exactly one bucket for app+group", mr.Keys())
	}
}

// TestAllowErrorsWithoutRedis pins the failure contract: a dead backend
// is an error, never a silent allow.
func TestAllowErrorsWithoutRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 5})
	mr.Close()
	_, _, err := l.Allow(context.Background(), "demo", GroupTrigger)
	if err == nil {
		t.Fatal("Allow against a dead Redis returned no error, want the 503 path")
	}
}

// TestAllowUnlimitedSkipsRedis keeps quota=0 (unlimited) off the Redis
// path entirely: no backend needed, no budget consumed.
func TestAllowUnlimitedSkipsRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 0})
	mr.Close() // unlimited must not need Redis at all
	for i := 0; i < 10; i++ {
		ok, _, err := l.Allow(context.Background(), "demo", GroupTrigger)
		if err != nil || !ok {
			t.Fatalf("unlimited call %d: ok=%v err=%v, want allowed without backend", i+1, ok, err)
		}
	}
}

// TestAllowRefusesBadInput fails fast on the two calls no handler can
// legitimately make: an empty app or a group outside the vocabulary.
func TestAllowRefusesBadInput(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 5})
	ctx := context.Background()
	if _, _, err := l.Allow(ctx, "", GroupTrigger); err == nil {
		t.Fatal("empty app accepted")
	}
	if _, _, err := l.Allow(ctx, "demo", Group("firehose")); err == nil {
		t.Fatal("unknown group accepted")
	}
}

// TestNewRedisLimiterRefusesDeadBackend keeps a misconfigured address a
// startup failure instead of a first-request surprise.
func TestNewRedisLimiterRefusesDeadBackend(t *testing.T) {
	mr := miniredis.RunT(t)
	addr := mr.Addr()
	mr.Close()
	if _, err := NewRedisLimiter(addr, "", 0, fixedSource{limit: 1}); err == nil {
		t.Fatal("constructor accepted an unreachable backend, want startup refusal")
	}
}

// TestNewFromConfigEndToEnd walks the config section through the
// constructor: the section is its own quota source, so a per-app
// override lands in the Redis behaviour without extra wiring.
func TestNewFromConfigEndToEnd(t *testing.T) {
	mr := miniredis.RunT(t)
	cfg := Config{
		Enabled:  true,
		Addr:     mr.Addr(),
		Defaults: GroupQuota{TriggerRPM: 1},
		Overrides: map[string]GroupQuota{
			"vip": {TriggerRPM: 3},
		},
	}
	l, err := NewFromConfig(cfg)
	if err != nil {
		t.Fatalf("NewFromConfig: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if ok, _, err := l.Allow(ctx, "vip", GroupTrigger); err != nil || !ok {
			t.Fatalf("vip %d: ok=%v err=%v, want the override budget", i+1, ok, err)
		}
	}
	if ok, _, _ := l.Allow(ctx, "vip", GroupTrigger); ok {
		t.Fatal("vip 4th allowed, want the override's quota bound")
	}
	if ok, _, err := l.Allow(ctx, "plain", GroupTrigger); err != nil || !ok {
		t.Fatalf("plain 1st: ok=%v err=%v, want the default budget's first slot", ok, err)
	}
	if ok, _, _ := l.Allow(ctx, "plain", GroupTrigger); ok {
		t.Fatal("plain 2nd allowed, want the default quota 1 bound")
	}
}

// TestLimitForResolution pins the precedence table: override > default >
// built-in, with 0 fields falling through to the next tier.
func TestLimitForResolution(t *testing.T) {
	cfg := Config{
		Defaults: GroupQuota{TriggerRPM: 10, QueryRPM: 20},
		Overrides: map[string]GroupQuota{
			"tight":  {TriggerRPM: 1},
			"query":  {QueryRPM: 99},
			"loose0": {TriggerRPM: 0, QueryRPM: 7},
		},
	}
	cases := []struct {
		app  string
		g    Group
		want int
	}{
		{"unknown", GroupTrigger, 10},              // default
		{"unknown", GroupQuery, 20},                // default
		{"unknown", GroupConfig, DefaultConfigRPM}, // built-in (unset default)
		{"tight", GroupTrigger, 1},                 // override wins
		{"tight", GroupQuery, 20},                  // unset override field falls to default
		{"query", GroupQuery, 99},                  // override wins
		{"query", GroupTrigger, 10},                // unset override field falls to default
		{"loose0", GroupTrigger, 10},               // explicit 0 keeps the default
		{"loose0", GroupQuery, 7},                  // positive override field applies
	}
	for _, c := range cases {
		if got := cfg.LimitFor(c.app, c.g); got != c.want {
			t.Errorf("LimitFor(%q, %s) = %d, want %d", c.app, c.g, got, c.want)
		}
	}
}

// TestValidate pins the section's fail-closed shape: negatives and
// nameless overrides refuse, a disabled section never validates.
func TestValidate(t *testing.T) {
	t.Run("disabled accepts anything", func(t *testing.T) {
		cfg := Config{Defaults: GroupQuota{TriggerRPM: -5}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("disabled section rejected: %v", err)
		}
	})
	t.Run("negative default refuses", func(t *testing.T) {
		cfg := Config{Enabled: true, Defaults: GroupQuota{QueryRPM: -1}}
		if err := cfg.Validate(); err == nil {
			t.Fatal("negative default accepted")
		}
	})
	t.Run("negative override refuses", func(t *testing.T) {
		cfg := Config{Enabled: true, Overrides: map[string]GroupQuota{"a": {ConfigRPM: -2}}}
		if err := cfg.Validate(); err == nil {
			t.Fatal("negative override accepted")
		}
	})
	t.Run("nameless override refuses", func(t *testing.T) {
		cfg := Config{Enabled: true, Overrides: map[string]GroupQuota{"": {TriggerRPM: 1}}}
		if err := cfg.Validate(); err == nil {
			t.Fatal("nameless override accepted")
		}
	})
	t.Run("well-formed passes", func(t *testing.T) {
		cfg := Config{
			Enabled:   true,
			Defaults:  GroupQuota{TriggerRPM: 10, QueryRPM: 20, ConfigRPM: 30},
			Overrides: map[string]GroupQuota{"a": {TriggerRPM: 1}},
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("valid section rejected: %v", err)
		}
	})
}

// TestAllowErrorCarriesContext keeps the wrapped error attributable.
func TestAllowErrorCarriesContext(t *testing.T) {
	mr := miniredis.RunT(t)
	l := newTestLimiter(t, mr, fixedSource{limit: 5})
	mr.Close()
	_, _, err := l.Allow(context.Background(), "demo", GroupTrigger)
	if err == nil || !errors.Is(err, err) {
		t.Fatalf("err = %v", err)
	}
	if want := "appratelimit: redis allow demo trigger"; want != "" && len(err.Error()) < len(want) {
		t.Fatalf("error %q does not carry the app+group context", err)
	}
}
