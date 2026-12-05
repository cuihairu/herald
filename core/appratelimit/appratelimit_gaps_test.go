package appratelimit

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// APP-M1-10 quota-resolution and window edges the happy-path suite leaves
// dark: the unknown-group fallbacks, the built-in defaults, the address
// default, and the expired-between-answers TTL window.

func TestGroupQuotaForUnknownGroupIsZero(t *testing.T) {
	q := GroupQuota{TriggerRPM: 10, QueryRPM: 20, ConfigRPM: 30}
	if got := q.For(GroupTrigger); got != 10 {
		t.Errorf("trigger = %d, want 10", got)
	}
	if got := q.For(Group("bogus")); got != 0 {
		t.Errorf("unknown group = %d, want 0", got)
	}
}

func TestLimitForFallsBackToBuiltins(t *testing.T) {
	c := &Config{} // no defaults, no overrides
	for _, tc := range []struct {
		group Group
		want  int
	}{
		{GroupTrigger, DefaultTriggerRPM},
		{GroupQuery, DefaultQueryRPM},
		{GroupConfig, DefaultConfigRPM},
		{Group("bogus"), 0},
	} {
		if got := c.LimitFor("any-app", tc.group); got != tc.want {
			t.Errorf("LimitFor(%s) = %d, want %d", tc.group, got, tc.want)
		}
	}
	// A default of 0 means "no quota configured here" and must not shadow
	// the built-in.
	c.Defaults = GroupQuota{TriggerRPM: 7}
	if got := c.LimitFor("any-app", GroupTrigger); got != 7 {
		t.Errorf("configured default = %d, want 7", got)
	}
	if got := c.LimitFor("any-app", GroupQuery); got != DefaultQueryRPM {
		t.Errorf("unset group = %d, want the builtin %d", got, DefaultQueryRPM)
	}
}

func TestNewRedisLimiterDefaultsTheAddress(t *testing.T) {
	// The empty address defaults to localhost:6379 and the constructor
	// verifies the backend at startup. The bogus password guarantees the
	// verification fails whether or not a local Redis happens to be
	// listening: a real one rejects it, no server refuses the dial —
	// unless the local one runs passwordless, where any AUTH is accepted.
	// Such a backend voids the premise, so probe and skip rather than
	// fail on machines that happen to expose an open Redis on the default
	// port.
	if _, err := NewRedisLimiter("", "", 0, &Config{}); err == nil {
		t.Skip("a passwordless Redis answers at localhost:6379; the wrong-password refusal premise does not hold here")
	}
	if _, err := NewRedisLimiter("", "not-the-password", 0, &Config{}); err == nil {
		t.Fatal("startup verification must fail against an unreachable or passwordless backend")
	}
}

func TestAllowTreatsExpiredWindowAsFresh(t *testing.T) {
	mr := miniredis.RunT(t)
	l, err := NewRedisLimiter(mr.Addr(), "", 0, &Config{Defaults: GroupQuota{TriggerRPM: 5}})
	if err != nil {
		t.Fatalf("NewRedisLimiter: %v", err)
	}
	defer func() { _ = l.Close() }()

	// Pre-plant the bucket WITHOUT a TTL: SET NX stays a no-op, the
	// pipeline's PTTL answers -1, and the window logic must treat that
	// as a fresh window instead of serving a negative Retry-After.
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = client.Close() }()
	key := keyPrefix + "stale-app" + ":" + string(GroupTrigger)
	if err := client.Set(context.Background(), key, "0", 0).Err(); err != nil {
		t.Fatalf("plant key: %v", err)
	}

	allowed, retryAfter, err := l.Allow(context.Background(), "stale-app", GroupTrigger)
	if err != nil || !allowed {
		t.Fatalf("allow on the stale key: allowed=%v err=%v", allowed, err)
	}
	if retryAfter != 0 {
		t.Fatalf("an admitted request must not carry a retry hint, got %v", retryAfter)
	}
	if got, _ := client.Get(context.Background(), key).Result(); got != "1" {
		t.Fatalf("the stale window must keep counting, counter = %q", got)
	}
}
