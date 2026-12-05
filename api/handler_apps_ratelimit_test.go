package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/cuihairu/herald/core/appratelimit"
	"github.com/cuihairu/herald/core/apps"
)

// APP-M1-10: the app face spends quota only for admitted requests, one
// bucket per (app, operation group), and answers 429/503 on the way out.

// ratelimitRegistry seeds two namespaces: demo-app with a full-scope
// credential, a trigger-only credential (the second rotating key) and a
// query-only credential, plus billing used for the override case.
func ratelimitRegistry() *apps.Registry {
	r, err := apps.NewRegistry([]apps.SeedApp{
		{Name: "demo-app", Tokens: []apps.SeedToken{
			{Secret: "demo-full", Scopes: []string{"config", "trigger", "query"}},
			{Secret: "demo-rotated", Scopes: []string{"trigger"}},
			{Secret: "demo-query", Scopes: []string{"query"}},
		}},
		{Name: "billing", Tokens: []apps.SeedToken{
			{Secret: "billing-full", Scopes: []string{"config", "trigger", "query"}},
		}},
	})
	if err != nil {
		panic(err)
	}
	return r
}

// ratelimitEnv builds the app face behind a real Redis quota backend
// (miniredis stands in for Redis, so the test needs no running server).
func ratelimitEnv(t *testing.T, defaults appratelimit.GroupQuota, overrides map[string]appratelimit.GroupQuota) (*testEnv, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	cfg := appratelimit.Config{
		Enabled:   true,
		Addr:      mr.Addr(),
		Defaults:  defaults,
		Overrides: overrides,
	}
	l, err := appratelimit.NewFromConfig(cfg)
	if err != nil {
		t.Fatalf("NewFromConfig: %v", err)
	}
	e := newTestEnv(t, func(c *Config) {
		c.Apps = ratelimitRegistry()
		c.AppRateLimit = l
	})
	t.Cleanup(func() { _ = l.Close() })
	return e, mr
}

// appDo drives one app-face request and hands back the status, body and
// headers, because the 429 contract lives in a response header.
func appDo(t *testing.T, e *testEnv, method, path, body, secret string) (int, map[string]any, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, reader)
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read response: %v", err)
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, resp.Header
}

func bearerAppPath(app string) string { return "/api/v1/apps/" + app + "/events" }

// TestAppRateLimitTriggerRoutesShareOneBucket pins the first two
// semantics: the dispatch and event routes draw on one trigger bucket,
// while query and config keep their own.
func TestAppRateLimitTriggerRoutesShareOneBucket(t *testing.T) {
	e, _ := ratelimitEnv(t, appratelimit.GroupQuota{TriggerRPM: 2, QueryRPM: 10, ConfigRPM: 10}, nil)

	// Two trigger calls on two different routes exhaust the shared bucket.
	code, _, _ := appDo(t, e, http.MethodPost, "/api/v1/apps/demo-app/dispatch", `{"category":"c"}`, "demo-full")
	if code == http.StatusTooManyRequests {
		t.Fatalf("dispatch exhausted the bucket on the first call: %d", code)
	}
	code, _, _ = appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), `{"kind":"c","target":"user.a","severity":"info"}`, "demo-full")
	if code == http.StatusTooManyRequests {
		t.Fatalf("events exhausted the bucket on the second call: %d", code)
	}

	// The next trigger call is refused, with the window's remaining life.
	code, _, hdr := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), `{"kind":"c","target":"user.a","severity":"info"}`, "demo-full")
	if code != http.StatusTooManyRequests {
		t.Fatalf("code = %d, want 429", code)
	}
	if ra, err := strconv.Atoi(hdr.Get("Retry-After")); err != nil || ra < 1 || ra > 60 {
		t.Errorf("Retry-After = %q (%v), want a whole second count within the window", hdr.Get("Retry-After"), err)
	}

	// Query and config draw on their own buckets and stay admitted.
	if code, _, _ := appDo(t, e, http.MethodGet, "/api/v1/apps/demo-app", "", "demo-full"); code != http.StatusOK {
		t.Errorf("query after trigger drain = %d, want 200 (independent quota)", code)
	}
	if code, _, _ := appDo(t, e, http.MethodPost, "/api/v1/apps/demo-app/categories", `{"name":"c","default_urgency":"normal"}`, "demo-full"); code != http.StatusOK {
		t.Errorf("config after trigger drain = %d, want 200 (independent quota)", code)
	}
}

// TestAppRateLimitRotatingCredentialsShareOneBucket pins the rotation
// rule: both live secrets of one app draw the same trigger budget.
func TestAppRateLimitRotatingCredentialsShareOneBucket(t *testing.T) {
	e, _ := ratelimitEnv(t, appratelimit.GroupQuota{TriggerRPM: 2, QueryRPM: 10, ConfigRPM: 10}, nil)

	for _, secret := range []string{"demo-full", "demo-rotated"} {
		code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), `{"kind":"c","target":"user.a","severity":"info"}`, secret)
		if code == http.StatusTooManyRequests {
			t.Fatalf("secret %s refused early: %d", secret, code)
		}
	}
	// The third call, on either credential, hits the shared budget.
	if code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), `{"kind":"c","target":"user.a","severity":"info"}`, "demo-rotated"); code != http.StatusTooManyRequests {
		t.Fatalf("code = %d, want 429 once both credentials spent the app's bucket", code)
	}
}

// TestAppRateLimitAuthFailuresSpendNoQuota pins the refusal rule: a bad
// secret (and a scope refusal) never touches the app's budget.
func TestAppRateLimitAuthFailuresSpendNoQuota(t *testing.T) {
	e, _ := ratelimitEnv(t, appratelimit.GroupQuota{TriggerRPM: 1, QueryRPM: 10, ConfigRPM: 10}, nil)
	body := `{"kind":"c","target":"user.a","severity":"info"}`

	for _, want := range []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusForbidden} {
		secret := "not-a-credential"
		if want == http.StatusForbidden {
			secret = "demo-query"
		}
		code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), body, secret)
		if code != want {
			t.Fatalf("rejection code = %d, want %d", code, want)
		}
	}

	// The app's whole trigger budget is still on the table.
	if code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), body, "demo-full"); code == http.StatusTooManyRequests {
		t.Fatal("rejections consumed the app's quota, want the first admitted request allowed")
	}
	if code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), body, "demo-full"); code != http.StatusTooManyRequests {
		t.Fatalf("code = %d, want 429 once the single slot is spent", code)
	}
}

// TestAppRateLimitPerAppOverride pins the override plane end to end: the
// default bound and a per-app bound hold independently.
func TestAppRateLimitPerAppOverride(t *testing.T) {
	e, _ := ratelimitEnv(t,
		appratelimit.GroupQuota{TriggerRPM: 1, QueryRPM: 10, ConfigRPM: 10},
		map[string]appratelimit.GroupQuota{"billing": {TriggerRPM: 3}},
	)
	body := `{"kind":"c","target":"user.a","severity":"info"}`

	for i := 0; i < 3; i++ {
		if code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("billing"), body, "billing-full"); code == http.StatusTooManyRequests {
			t.Fatalf("billing call %d refused, want the override budget of 3", i+1)
		}
	}
	if code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("billing"), body, "billing-full"); code != http.StatusTooManyRequests {
		t.Fatalf("billing 4th code = %d, want 429 at the override bound", code)
	}
	// The override never leaks into the default app's bucket.
	if code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), body, "demo-full"); code == http.StatusTooManyRequests {
		t.Fatal("demo-app refused, want its own default budget")
	}
}

// TestAppRateLimitBackendFailureAnswers503 pins the failure contract: a
// backend that cannot answer is a 503, never a guessed allow.
func TestAppRateLimitBackendFailureAnswers503(t *testing.T) {
	e, mr := ratelimitEnv(t, appratelimit.GroupQuota{TriggerRPM: 5}, nil)
	mr.Close()
	code, body, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), `{"kind":"c","target":"user.a","severity":"info"}`, "demo-full")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503 while the limiter backend is down", code)
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "rate limiter") {
		t.Errorf("message = %q, want it to name the limiter so the failure is observable", msg)
	}
}

// TestAppRateLimitUnconfiguredFaceIsUnthrottled keeps the opt-in shape:
// without a limiter the face never answers 429.
func TestAppRateLimitUnconfiguredFaceIsUnthrottled(t *testing.T) {
	e := newTestEnv(t, func(c *Config) { c.Apps = ratelimitRegistry() })
	body := `{"kind":"c","target":"user.a","severity":"info"}`
	for i := 0; i < 15; i++ {
		code, _, _ := appDo(t, e, http.MethodPost, bearerAppPath("demo-app"), body, "demo-full")
		if code == http.StatusTooManyRequests {
			t.Fatalf("call %d answered 429 without a limiter configured", i+1)
		}
	}
}
