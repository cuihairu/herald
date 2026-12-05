package appratelimit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Window is the fixed counting window. A quota of N rpm admits N
// requests per window per (app, group); the window's remaining TTL is
// what the 429 Retry-After reports.
const Window = time.Minute

// keyPrefix namespaces the buckets in a shared Redis. App names are
// [a-zA-Z0-9._-]{1,64} and groups are the fixed scope vocabulary, so no
// key can collide with another app+group pair.
const keyPrefix = "appratelimit:"

// callTimeout bounds one Redis round trip so a slow Redis cannot pin the
// request path; the caller answers 503 instead.
const callTimeout = 2 * time.Second

// pingTimeout bounds the constructor's connectivity check.
const pingTimeout = 2 * time.Second

// LimitSource resolves the effective quota. *Config implements it;
// tests substitute stubs.
type LimitSource interface {
	LimitFor(app string, g Group) int
}

// Limiter answers one allow/deny question per authenticated app
// request. An error means the backend could not answer — the caller must
// not guess; the app face answers 503.
type Limiter interface {
	Allow(ctx context.Context, app string, g Group) (allowed bool, retryAfter time.Duration, err error)
	Close() error
}

// RedisLimiter is the Redis-backed fixed-window counter. One bucket per
// (app, group); the app identity — not the bearer credential — is the
// key, so rotating credentials never widen a budget.
type RedisLimiter struct {
	client *redis.Client
	source LimitSource
}

// NewRedisLimiter connects and verifies, so a misconfigured address
// fails at startup instead of at the first dispatch (same shape as the
// rules state store).
func NewRedisLimiter(addr, password string, db int, source LimitSource) (*RedisLimiter, error) {
	if addr == "" {
		addr = "localhost:6379"
	}
	client := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
		DB:       db,
	})
	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("appratelimit: connect redis: %w", err)
	}
	return &RedisLimiter{client: client, source: source}, nil
}

// NewFromConfig builds the limiter from its config section, which is
// also the quota source.
func NewFromConfig(cfg Config) (*RedisLimiter, error) {
	return NewRedisLimiter(cfg.Addr, cfg.Password, cfg.DB, &cfg)
}

// Allow counts one request against the app's bucket for the group. The
// pipeline is one round trip: SET NX (initialises the window and its
// TTL atomically), INCR (this request's count) and PTTL (the window's
// remaining life, which becomes the Retry-After on denial).
func (l *RedisLimiter) Allow(ctx context.Context, app string, g Group) (bool, time.Duration, error) {
	if app == "" {
		return false, 0, errors.New("appratelimit: empty app")
	}
	switch g {
	case GroupTrigger, GroupQuery, GroupConfig:
	default:
		return false, 0, errors.New("appratelimit: unknown group " + string(g))
	}
	limit := l.source.LimitFor(app, g)
	if limit <= 0 {
		// Unlimited: no Redis contact, no budget to drain.
		return true, 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	key := keyPrefix + app + ":" + string(g)
	pipe := l.client.TxPipeline()
	pipe.SetNX(ctx, key, 0, Window)
	incr := pipe.Incr(ctx, key)
	pttl := pipe.PTTL(ctx, key)
	if _, err := pipe.Exec(ctx); err != nil {
		return false, 0, fmt.Errorf("appratelimit: redis allow %s %s: %w", app, g, err)
	}
	count := incr.Val()
	ttl := pttl.Val()
	if ttl < 0 {
		// The key always carries the SET NX expiry, so a negative TTL
		// only means the entry expired between the two answers; the
		// next request starts a fresh window anyway.
		ttl = Window
	}
	if count > int64(limit) {
		return false, ttl, nil
	}
	return true, 0, nil
}

// Close releases the Redis connection.
func (l *RedisLimiter) Close() error {
	return l.client.Close()
}
