package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/jwt"
	"github.com/cuihairu/herald/core/limiter"
)

func TestAuth_MiddlewareJWTAuthentication(t *testing.T) {
	t.Run("valid JWT grants access", func(t *testing.T) {
		a := New(&Config{
			Enabled:   true,
			SecretKey: "jwt-secret",
			AdminUser: map[string]string{"admin": "password123"},
		})

		token, err := a.jwtManager.Generate("u1", "admin", "admin")
		if err != nil {
			t.Fatalf("failed to generate token: %v", err)
		}

		handlerCalled := false
		next := func(w http.ResponseWriter, r *http.Request) {
			handlerCalled = true
			w.WriteHeader(http.StatusOK)
		}

		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()

		a.Middleware(next).ServeHTTP(w, req)

		if !handlerCalled {
			t.Error("expected handler to be called with a valid JWT")
		}
		if w.Code != http.StatusOK {
			t.Errorf("expected status 200, got %d", w.Code)
		}
	})

	t.Run("invalid JWT is rejected", func(t *testing.T) {
		a := New(&Config{Enabled: true, SecretKey: "jwt-secret"})

		handlerCalled := false
		next := func(w http.ResponseWriter, r *http.Request) {
			handlerCalled = true
			w.WriteHeader(http.StatusOK)
		}

		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer not-a-real-token")
		w := httptest.NewRecorder()

		a.Middleware(next).ServeHTTP(w, req)

		if handlerCalled {
			t.Error("expected handler NOT to be called with an invalid JWT")
		}
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected status 401, got %d", w.Code)
		}
	})
}

func TestAuth_HandleRefreshInvalidToken(t *testing.T) {
	a := New(&Config{SecretKey: "jwt-secret"})

	req := httptest.NewRequest("POST", "/refresh", nil)
	req.Header.Set("Authorization", "Bearer tampered.token.value")
	w := httptest.NewRecorder()

	a.HandleRefresh(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "invalid token") {
		t.Errorf("expected 'invalid token' message, got %q", w.Body.String())
	}
}

func TestAuth_HandleMeInvalidToken(t *testing.T) {
	a := New(&Config{SecretKey: "jwt-secret"})

	req := httptest.NewRequest("GET", "/me", nil)
	req.Header.Set("Authorization", "Bearer tampered.token.value")
	w := httptest.NewRecorder()

	a.HandleMe(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "invalid token") {
		t.Errorf("expected 'invalid token' message, got %q", w.Body.String())
	}
}

func TestAuth_HandleMeUserNotFound(t *testing.T) {
	// The token is valid, but no user record exists for its username.
	a := New(&Config{SecretKey: "jwt-secret"})

	token, err := a.jwtManager.Generate("u404", "ghost", "user")
	if err != nil {
		t.Fatalf("failed to generate token: %v", err)
	}

	req := httptest.NewRequest("GET", "/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	a.HandleMe(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "user not found") {
		t.Errorf("expected 'user not found' message, got %q", w.Body.String())
	}
}

// Note: the `if err != nil` branch after jwtManager.Generate in HandleLogin
// (auth.go:156) is only reachable by injecting a marshal failure — see
// TestAuth_HandleLoginGenerateError, which overrides jwt.JSONMarshal.

// TestAuth_HandleLoginGenerateError drives the jwtManager.Generate failure
// branch in HandleLogin by injecting a failing claims marshaler. The override
// window is kept minimal and the package uses no t.Parallel, so no other test
// in this binary runs a JWT call concurrently.
func TestAuth_HandleLoginGenerateError(t *testing.T) {
	a := New(&Config{
		AdminUser: map[string]string{"admin": "password123"},
	})

	orig := jwt.JSONMarshal
	jwt.JSONMarshal = func(v any) ([]byte, error) { return nil, errors.New("boom") }
	defer func() { jwt.JSONMarshal = orig }()

	body := `{"username": "admin", "password": "password123"}`
	req := httptest.NewRequest("POST", "/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	a.HandleLogin(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected status 500, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "failed to generate token") {
		t.Errorf("expected 'failed to generate token' message, got %q", w.Body.String())
	}
}

func TestLoginRateLimiterEvictsIdleKeys(t *testing.T) {
	limiter := newLoginRateLimiter(1, 100)

	// Simulate a cap-sized table where every key has gone idle. allow
	// must keep the table bounded instead of inserting the 10001st key.
	for i := 0; i < loginLimiterMaxKeys; i++ {
		key := "192.0.2.1|user-" + string(rune('a'+i%26)) + time.Duration(i).String()
		limiter.keys[key] = nil
		limiter.lastSeen[key] = time.Now().Add(-loginLimiterIdleTTL - time.Second)
	}

	if !limiter.allow("192.0.2.2|new-user") {
		t.Fatal("new key must be allowed after eviction")
	}
	if got := len(limiter.keys); got > loginLimiterMaxKeys {
		t.Fatalf("limiter key table = %d, want <= %d", got, loginLimiterMaxKeys)
	}
	if _, ok := limiter.keys["192.0.2.2|new-user"]; !ok {
		t.Fatal("new key was not retained after eviction")
	}
}

// TestLoginRateLimiterFullActiveTableGrantsSingleTrial: when the table is at
// cap and every key is still active, a new key must get exactly one granted
// trial attempt, then be denied; it must not evict an active bucket (which
// would reset its budget) and must not be retained in the main table (which
// would admit the flood).
func TestLoginRateLimiterFullActiveTableGrantsSingleTrial(t *testing.T) {
	limiter := newLoginRateLimiter(1, 100)
	now := time.Now()
	for i := 0; i < loginLimiterMaxKeys; i++ {
		key := "192.0.2.1|user-" + string(rune('a'+i%26)) + time.Duration(i).String()
		limiter.keys[key] = nil
		limiter.lastSeen[key] = now
	}

	if !limiter.allow("192.0.2.2|new-user") {
		t.Fatal("first unknown key under a full active table must be granted its single trial attempt")
	}
	if limiter.allow("192.0.2.2|new-user") {
		t.Fatal("unknown key must be denied on its second attempt without a retained bucket")
	}
	if got := len(limiter.keys); got != loginLimiterMaxKeys {
		t.Fatalf("limiter key table = %d, want unchanged %d", got, loginLimiterMaxKeys)
	}
	if _, ok := limiter.keys["192.0.2.2|new-user"]; ok {
		t.Fatal("unknown key must not be retained in the main table under a full active table")
	}
}

// TestLoginRateLimiterTrialTableStaysBounded: a flood of distinct keys under
// a full active table must each get at most one trial attempt, must not grow
// the main table, and must not grow the trial table past the cap.
func TestLoginRateLimiterTrialTableStaysBounded(t *testing.T) {
	limiter := newLoginRateLimiter(1, 100)
	now := time.Now()
	for i := 0; i < loginLimiterMaxKeys; i++ {
		key := "192.0.2.1|user-" + string(rune('a'+i%26)) + time.Duration(i).String()
		limiter.keys[key] = nil
		limiter.lastSeen[key] = now
	}
	// Pre-fill the trial table to the cap with active entries so a flood
	// must evict a batch to stay bounded (no per-key main-table sweep).
	for i := 0; i < loginLimiterMaxKeys; i++ {
		key := "198.51.100.1|fill-" + time.Duration(i).String()
		limiter.trial[key] = newTokenBucketForTest(1, 1)
		limiter.trialSeen[key] = now
	}
	for i := 0; i < 2000; i++ {
		key := "203.0.113.1|flood-" + time.Duration(i).String()
		if !limiter.allow(key) {
			t.Fatalf("distinct flood key %q must be granted its single trial attempt", key)
		}
		if limiter.allow(key) {
			t.Fatalf("flood key %q must not be granted a second attempt", key)
		}
	}
	if got := len(limiter.keys); got != loginLimiterMaxKeys {
		t.Fatalf("main table = %d, want unchanged %d", got, loginLimiterMaxKeys)
	}
	if got := len(limiter.trial); got > loginLimiterMaxKeys {
		t.Fatalf("trial table = %d, want <= %d", got, loginLimiterMaxKeys)
	}
}

// TestLoginRateLimiterFallbackPreservesActiveBudget: a key whose bucket has
// been exhausted stays exhausted when the table is full with active keys —
// another key's arrival cannot reset it.
func TestLoginRateLimiterFallbackPreservesActiveBudget(t *testing.T) {
	limiter := newLoginRateLimiter(1, 1)
	now := time.Now()
	limiter.keys["192.0.2.1|exhausted"] = newTokenBucketForTest(1, 1)
	limiter.lastSeen["192.0.2.1|exhausted"] = now
	_ = limiter.allow("192.0.2.1|exhausted") // spends the single token
	if limiter.allow("192.0.2.1|exhausted") {
		t.Fatal("exhausted key must be denied before table pressure")
	}
	// Fill the remaining table so the exhausted key is surrounded by
	// active keys and cannot be evicted to make room.
	for i := 1; i < loginLimiterMaxKeys; i++ {
		key := "192.0.2.1|filler-" + time.Duration(i).String()
		// Fillers are never admitted; a nil bucket is enough to occupy
		// the table and keeps the test light under -race.
		limiter.keys[key] = nil
		limiter.lastSeen[key] = now
	}
	if !limiter.allow("192.0.2.1|new-key") {
		t.Fatal("new key must be granted its single fallback trial token")
	}
	if limiter.allow("192.0.2.1|new-key") {
		t.Fatal("new key must not receive a second trial token")
	}
	if limiter.allow("192.0.2.1|exhausted") {
		t.Fatal("exhausted key must stay denied; table pressure must not reset it")
	}
}

// TestLoginRateLimiterTrialExpires: a trial key reclaims its single attempt
// after the idle TTL, so a legitimately new login later is not permanently
// locked out by a one-off trial.
func TestLoginRateLimiterTrialExpires(t *testing.T) {
	limiter := newLoginRateLimiter(1, 100)
	now := time.Now()
	for i := 0; i < loginLimiterMaxKeys; i++ {
		key := "192.0.2.1|user-" + string(rune('a'+i%26)) + time.Duration(i).String()
		limiter.keys[key] = nil
		limiter.lastSeen[key] = now
	}
	key := "192.0.2.2|new-user"
	if !limiter.allow(key) {
		t.Fatal("first trial attempt must be granted")
	}
	if limiter.allow(key) {
		t.Fatal("second attempt must be denied")
	}
	// Reclaim the trial key and verify a later legitimate login works.
	// The tick gap keeps the eviction deterministic on coarse clocks
	// (Windows can resolve consecutive time.Now() calls to one instant).
	time.Sleep(2 * time.Millisecond)
	limiter.evictTrialIdleLocked(time.Nanosecond)
	if !limiter.allow(key) {
		t.Fatal("trial attempt must be granted again after the trial entry expires")
	}
}

// TestLoginRateLimiterEvictIdleFloorOne covers the idle floor: a table with
// only two idle keys drops the older one, never zero.
func TestLoginRateLimiterEvictIdleFloorOne(t *testing.T) {
	limiter := newLoginRateLimiter(1, 100)
	now := time.Now()
	limiter.keys["a"] = newTokenBucketForTest(1, 1)
	limiter.lastSeen["a"] = now.Add(-2 * time.Hour)
	limiter.keys["b"] = newTokenBucketForTest(1, 1)
	limiter.lastSeen["b"] = now.Add(-1 * time.Hour)

	// The tick gap keeps the cutoff strictly later than the seeded
	// timestamps on coarse clocks (Windows can resolve consecutive
	// time.Now() calls to one instant).
	time.Sleep(2 * time.Millisecond)
	limiter.evictIdleLocked(time.Hour)
	if len(limiter.keys) != 0 {
		t.Fatalf("keys after evict = %d, want 0 (both idle past ttl)", len(limiter.keys))
	}
}

func newTokenBucketForTest(rate float64, burst int) *limiter.TokenBucket {
	return limiter.NewTokenBucket(rate, burst)
}

// TestLoginRateLimiterNegativeRateDisables covers the disable path: a negative
// configured rate yields a disabled limiter that admits every request, and a
// nil limiter admits too.
func TestLoginRateLimiterNegativeRateDisables(t *testing.T) {
	limiter := newLoginRateLimiter(-1, 5)
	if limiter.enabled {
		t.Fatal("negative rate must disable the limiter")
	}
	if !limiter.allow("192.0.2.1|user-a") {
		t.Fatal("disabled limiter must admit")
	}
	if !(*loginRateLimiter)(nil).allow("192.0.2.1|user-b") {
		t.Fatal("nil limiter must admit")
	}
}

// TestClientIP covers the RemoteAddr fallbacks: a host:port split, a raw value
// that cannot be split, and an empty RemoteAddr.
func TestClientIP(t *testing.T) {
	if got := clientIP(&http.Request{RemoteAddr: "10.0.0.1:1234"}); got != "10.0.0.1" {
		t.Errorf("host:port = %q, want host", got)
	}
	if got := clientIP(&http.Request{RemoteAddr: "no-port"}); got != "no-port" {
		t.Errorf("unsplittable RemoteAddr = %q, want raw", got)
	}
	if got := clientIP(&http.Request{}); got != "unknown" {
		t.Errorf("empty RemoteAddr = %q, want unknown", got)
	}
}

// TestLoginRateLimiterTrialSingleAttemptNeverRefills: a flood key in the
// trial table gets exactly one attempt and stays denied even after enough
// time for a rate-based bucket to refill. The trial bucket is a one-shot
// gate, not a burst-1 token bucket at the full login rate (which would let
// a sustained flood retry at the login rate).
func TestLoginRateLimiterTrialSingleAttemptNeverRefills(t *testing.T) {
	// Use a high rate (10k/s) so a rate-based bucket would refill within
	// milliseconds; the one-shot gate must not.
	limiter := newLoginRateLimiter(10000, 100)
	now := time.Now()
	for i := 0; i < loginLimiterMaxKeys; i++ {
		key := "192.0.2.1|user-" + string(rune('a'+i%26)) + time.Duration(i).String()
		limiter.keys[key] = nil
		limiter.lastSeen[key] = now
	}
	key := "192.0.2.2|flood"
	if !limiter.allow(key) {
		t.Fatal("first flood attempt must be granted")
	}
	if limiter.allow(key) {
		t.Fatal("second flood attempt must be denied")
	}
	// Allow a window long enough for a 10k/s bucket to mint a fresh token.
	time.Sleep(5 * time.Millisecond)
	if limiter.allow(key) {
		t.Fatal("flood key must not regain a token after idle time under a one-shot trial gate")
	}
}

// TestEvictTrialLRUBatchLockedGuards: the batch-LRU sweep's two defensive
// guards (empty table, sub-quarter table) sit behind callers that only fire
// at loginLimiterMaxKeys entries, so no end-to-end path reaches them. They
// are still real behavior for future callers, so exercise them directly.
func TestEvictTrialLRUBatchLockedGuards(t *testing.T) {
	// Empty table: the sweep must be a no-op, not a panic.
	l := newLoginRateLimiter(1, 100)
	l.evictTrialLRUBatchLocked()
	if len(l.trial) != 0 || len(l.trialSeen) != 0 {
		t.Fatal("empty sweep must leave the trial table untouched")
	}

	// Fewer than four entries: a quarter rounds down to zero, the sweep
	// must still evict the single least-recently-used entry.
	now := time.Now()
	keys := []string{"k1", "k2", "k3"}
	for i, k := range keys {
		l.trial[k] = limiter.NewOnce()
		l.trialSeen[k] = now.Add(time.Duration(i) * time.Second)
	}
	l.evictTrialLRUBatchLocked()
	if len(l.trial) != 2 {
		t.Fatalf("expected 2 trial entries after sweep, got %d", len(l.trial))
	}
	if _, ok := l.trialSeen["k1"]; ok {
		t.Fatal("oldest entry k1 must have been evicted")
	}
	if _, ok := l.trial["k2"]; !ok {
		t.Fatal("newer entries k2/k3 must survive the sweep")
	}
}
