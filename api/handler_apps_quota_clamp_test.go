package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/appratelimit"
)

// The 429 contract of the app quota: Retry-After carries the window's
// remaining life in whole seconds, floored at one — a sub-second remainder
// must not advertise "retry after 0s".

type stubQuotaLimiter struct {
	allowed    bool
	retryAfter time.Duration
	err        error
}

func (s *stubQuotaLimiter) Allow(context.Context, string, appratelimit.Group) (bool, time.Duration, error) {
	return s.allowed, s.retryAfter, s.err
}

func (s *stubQuotaLimiter) Close() error { return nil }

func TestAppQuota429ClampsSubSecondRetryAfter(t *testing.T) {
	e := newTestEnv(t, func(c *Config) {
		c.Apps = ratelimitRegistry()
		c.AppRateLimit = &stubQuotaLimiter{allowed: false, retryAfter: 300 * time.Millisecond}
	})

	// Drive the real mux so the header lands on the recorder.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-app/deliveries", nil)
	req.Header.Set("Authorization", "Bearer demo-full")
	rec := httptest.NewRecorder()
	e.server.server.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("quota refusal: expected 429, got %d (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want the 1s floor (300ms must not read 0)", got)
	}

	// A refusal carrying no window at all (retryAfter 0) also floors: a
	// limiter that answers "not allowed, no window left" must still tell
	// the client a positive second, never "retry after 0s".
	e2 := newTestEnv(t, func(c *Config) {
		c.Apps = ratelimitRegistry()
		c.AppRateLimit = &stubQuotaLimiter{allowed: false}
	})
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-app/deliveries", nil)
	req2.Header.Set("Authorization", "Bearer demo-full")
	rec2 := httptest.NewRecorder()
	e2.server.server.Handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("zero-window refusal: expected 429, got %d", rec2.Code)
	}
	if got := rec2.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want the 1s floor on a zero remainder", got)
	}
}
