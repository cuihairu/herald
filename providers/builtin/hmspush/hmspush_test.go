package hmspush

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
)

// newTestProvider builds a provider wired to a stub server that serves
// both legs (OAuth token + messages:send) — the provider derives them
// from two hosts in production, so the tests rewrite the provider's
// oauth field onto the same server.
func newTestProvider(t *testing.T, push func(w http.ResponseWriter, r *http.Request)) (*Provider, *hmsServer) {
	t.Helper()
	s := newHmsServer(t, 200, push, nil)
	p := newProvider(t, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath
	return p, s
}

// oauthPath is the AGC token endpoint path, appended to the stub URL so
// one httptest server serves both legs.
const oauthPath = "/oauth2/v3/token"

// baseConfig returns a valid config map; tests mutate copies.
func baseConfig() map[string]interface{} {
	return map[string]interface{}{
		"project_id":    "proj-1",
		"client_id":     "cid-1",
		"client_secret": "sec-1",
	}
}

// newProvider constructs a provider from cfg (nil = baseConfig), failing
// the test on construction errors.
func newProvider(t *testing.T, cfg map[string]interface{}) *Provider {
	t.Helper()
	if cfg == nil {
		cfg = baseConfig()
	}
	p, err := NewProvider(cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return p.(*Provider)
}

// readBody drains and returns a request body for assertions.
func readBody(r *http.Request) []byte {
	body, _ := io.ReadAll(r.Body)
	return body
}

// hmsServer is the stub for both legs. tokenRespond overrides the token
// leg when non-nil; push legs route to the handler given at construction.
// The seen-request slices are mutex-guarded: the cold-start test fires
// concurrent sends and -race reads everything afterwards.
type hmsServer struct {
	*httptest.Server
	tokenCalls int32
	pushCalls  int32
	mu         sync.Mutex
	tokenSeen  url.Values
	pushSeen   []pushRequest
	wire       []pushWire
}

// pushWire is the request shape a push leg saw (path + auth headers),
// recorded by the wrapper so test bodies can assert on it.
type pushWire struct {
	Path          string
	Authorization string
	ContentType   string
}

func newHmsServer(t *testing.T, status int, push func(w http.ResponseWriter, r *http.Request), tokenRespond func(w http.ResponseWriter, r *http.Request)) *hmsServer {
	t.Helper()
	s := &hmsServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, oauthPath) {
			atomic.AddInt32(&s.tokenCalls, 1)
			body, _ := io.ReadAll(r.Body)
			v, _ := url.ParseQuery(string(body))
			s.tokenSeen = v
			if tokenRespond != nil {
				tokenRespond(w, r)
				return
			}
			n := atomic.LoadInt32(&s.tokenCalls)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":3600,"token_type":"Bearer"}`, n)
			return
		}
		atomic.AddInt32(&s.pushCalls, 1)
		body, _ := io.ReadAll(r.Body)
		var req pushRequest
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.pushSeen = append(s.pushSeen, req)
		s.wire = append(s.wire, pushWire{Path: r.URL.Path,
			Authorization: r.Header.Get("Authorization"),
			ContentType:   r.Header.Get("Content-Type")})
		s.mu.Unlock()
		if push == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if status != 200 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"code":"80100001","msg":"params invalid","requestId":"r-%d"}`, atomic.LoadInt32(&s.pushCalls))
			return
		}
		push(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// tokenCallsNow returns the number of token requests served.
func (s *hmsServer) tokenCallsNow() int32 {
	return atomic.LoadInt32(&s.tokenCalls)
}

func TestNewProviderValidation(t *testing.T) {
	t.Run("missing project_id", func(t *testing.T) {
		cfg := baseConfig()
		cfg["project_id"] = ""
		_, err := NewProvider(cfg)
		if err == nil || err.Error() != "hmspush: project_id is required" {
			t.Errorf("NewProvider = %v, want project_id required", err)
		}
	})
	t.Run("missing client_id", func(t *testing.T) {
		cfg := baseConfig()
		delete(cfg, "client_id")
		_, err := NewProvider(cfg)
		if err == nil || err.Error() != "hmspush: client_id is required" {
			t.Errorf("NewProvider = %v, want client_id required", err)
		}
	})
	t.Run("missing client_secret", func(t *testing.T) {
		cfg := baseConfig()
		cfg["client_secret"] = ""
		_, err := NewProvider(cfg)
		if err == nil || err.Error() != "hmspush: client_secret is required" {
			t.Errorf("NewProvider = %v, want client_secret required", err)
		}
	})
	t.Run("endpoint defaults and trims", func(t *testing.T) {
		p := newProvider(t, map[string]interface{}{
			"project_id": "p", "client_id": "c", "client_secret": "s",
			"endpoint": "https://proxy.example.com/",
		})
		if p.endpoint != "https://proxy.example.com" {
			t.Errorf("endpoint = %q, want trimmed", p.endpoint)
		}
		if got := newProvider(t, nil).endpoint; got != defaultEndpoint {
			t.Errorf("default endpoint = %q", got)
		}
		if got := p.sendURL(); got != "https://proxy.example.com/v1/p/messages:send" {
			t.Errorf("sendURL = %q", got)
		}
	})
	t.Run("defaults are the documented hosts", func(t *testing.T) {
		if defaultEndpoint != "https://push-api.cloud.huawei.com" || oauthEndpoint != "https://oauth-login.cloud.huawei.com/oauth2/v3/token" {
			t.Errorf("defaults: %q / %q", defaultEndpoint, oauthEndpoint)
		}
	})
}

func TestParseConfig(t *testing.T) {
	cfg := parseConfig(map[string]interface{}{
		"project_id":    "proj",
		"client_id":     42,
		"client_secret": "s",
		"endpoint":      nil,
	})
	if cfg.ProjectID != "proj" || cfg.ClientID != "" || cfg.ClientSecret != "s" || cfg.Endpoint != "" {
		t.Errorf("parseConfig = %+v (non-string and nil values must be ignored)", cfg)
	}
}

func TestGetConfigShape(t *testing.T) {
	p := newProvider(t, nil)
	cfg := p.GetConfig()
	for _, k := range []string{"project_id", "client_id", "client_secret", "endpoint"} {
		if _, ok := cfg[k]; !ok {
			t.Errorf("GetConfig missing %q", k)
		}
	}
	if cfg["endpoint"] != defaultEndpoint {
		t.Errorf("endpoint = %v", cfg["endpoint"])
	}
}

func TestProviderFaces(t *testing.T) {
	p := newProvider(t, nil)
	if p.Name() != "hmspush" || p.Type() != "hmspush" || p.Close() != nil {
		t.Errorf("faces: %q %q %v", p.Name(), p.Type(), p.Close())
	}
	st := p.Status()
	if st.Name != "hmspush" || st.Status != "available" {
		t.Errorf("status: %+v", st)
	}
	cap := p.Capability()
	if len(cap.PayloadKinds) != 2 {
		t.Errorf("capability: %+v", cap)
	}
	if f := (&Factory{}); f.Name() != "hmspush" || f.Type() != "hmspush" {
		t.Errorf("factory faces: %q %q", f.Name(), f.Type())
	}
	if _, err := (&Factory{}).Create(baseConfig()); err != nil {
		t.Errorf("factory create: %v", err)
	}
	if _, err := (&Factory{}).Create(map[string]interface{}{}); err == nil {
		t.Error("factory create with empty config must fail")
	}
}

func TestDeliverValidation(t *testing.T) {
	p := newProvider(t, nil)
	if err := p.Deliver(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "task is nil") {
		t.Errorf("nil task: %v", err)
	}
	if err := p.Deliver(context.Background(), &core.DeliveryTask{}); err == nil || !strings.Contains(err.Error(), "at least one target") {
		t.Errorf("no targets: %v", err)
	}
	if err := p.Deliver(context.Background(), &core.DeliveryTask{Targets: []string{"tok", ""}}); err == nil || !strings.Contains(err.Error(), "empty target") {
		t.Errorf("empty target: %v", err)
	}
	if err := p.Deliver(context.Background(), &core.DeliveryTask{Targets: []string{"tok"}}); err == nil || !strings.Contains(err.Error(), "needs content or raw data") {
		t.Errorf("no payload: %v", err)
	}
}

// happyPush answers the success envelope. Wire-shape assertions live in
// the test bodies (read from s.wire) — a handler runs on the server
// goroutine, where t calls are unsafe and a captured nil pointer panics.
func happyPush(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, `{"code":"80000000","msg":"Success","requestId":"r"}`)
}

func contentTask(targets ...string) *core.DeliveryTask {
	return &core.DeliveryTask{
		Targets: targets,
		Payload: core.DeliveryPayload{Kind: core.PayloadContent,
			Content: &core.RenderedContent{Title: "deploy ok", Body: "app demo finished", Format: "plain"}},
	}
}

func TestDeliverSendsNotification(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	if err := p.Deliver(context.Background(), contentTask("IQAAA-token-1")); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if s.tokenCallsNow() != 1 {
		t.Errorf("token calls = %d, want 1 (cached afterwards)", s.tokenCallsNow())
	}
	if len(s.pushSeen) != 1 {
		t.Fatalf("push calls = %d", len(s.pushSeen))
	}
	req := s.pushSeen[0]
	if req.ValidateOnly {
		t.Error("validate_only must default to false")
	}
	// Wire shape: bearer token, JSON content type, project-scoped path.
	if got := s.wire[0].Authorization; got != "Bearer tok-1" {
		t.Errorf("Authorization = %q", got)
	}
	if !strings.Contains(s.wire[0].ContentType, "application/json") {
		t.Errorf("Content-Type = %q", s.wire[0].ContentType)
	}
	if !strings.HasSuffix(s.wire[0].Path, "/v1/proj-1/messages:send") {
		t.Errorf("path = %q, want project-scoped send", s.wire[0].Path)
	}
	if req.Message == nil || req.Message.Android == nil || req.Message.Android.Notification == nil {
		t.Fatalf("notification message missing: %+v", req)
	}
	if req.Message.Android.Notification.Title != "deploy ok" || req.Message.Android.Notification.Body != "app demo finished" {
		t.Errorf("notification: %+v", req.Message.Android.Notification)
	}
	if len(req.Message.Token) != 1 || req.Message.Token[0] != "IQAAA-token-1" {
		t.Errorf("token array: %v", req.Message.Token)
	}
	// The client credentials grant reached the stub with the right form.
	if s.tokenSeen.Get("grant_type") != "client_credentials" ||
		s.tokenSeen.Get("client_id") != "cid-1" || s.tokenSeen.Get("client_secret") != "sec-1" {
		t.Errorf("token form: %v", s.tokenSeen)
	}
}

func TestDeliverCachesToken(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	if err := p.Deliver(context.Background(), contentTask("tok-1", "tok-2", "tok-3")); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if s.tokenCallsNow() != 1 {
		t.Errorf("token calls = %d, want 1 across three sends", s.tokenCallsNow())
	}
	if len(s.pushSeen) != 3 {
		t.Fatalf("push calls = %d, want one per target", len(s.pushSeen))
	}
	for i, want := range []string{"tok-1", "tok-2", "tok-3"} {
		if len(s.pushSeen[i].Message.Token) != 1 || s.pushSeen[i].Message.Token[0] != want {
			t.Errorf("send %d token = %v, want [%s]", i, s.pushSeen[i].Message.Token, want)
		}
	}
}

func TestTokenInsideMarginDoesNotThrash(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	// expires_in 60s lands inside the 5-minute refresh margin; the
	// deadline floors to one minute instead of going negative, so back-
	// to-back sends reuse the token rather than refetching per call.
	push := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"code":"80000000","msg":"Success","requestId":"r"}`)
	}
	s = newHmsServer(t, 200, push, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"tok-short","expires_in":60,"token_type":"Bearer"}`)
	})
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	if err := p.Deliver(context.Background(), contentTask("tok-1", "tok-2")); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if s.tokenCallsNow() != 1 {
		t.Errorf("token calls = %d, want 1 (margin-inside expiry floors, no thrash)", s.tokenCallsNow())
	}
}

func TestExpireAtArms(t *testing.T) {
	now := time.Now()
	if got := expireAt(0, now); !got.After(now.Add(tokenTTL - tokenRefreshMargin - time.Second)) {
		t.Errorf("expireAt(0) = %v, want documented-lifetime fallback", got)
	}
	if got := expireAt(-5, now); !got.After(now) {
		t.Errorf("expireAt(-5) = %v, want future", got)
	}
	if got := expireAt(30, now); !got.After(now) {
		t.Errorf("expireAt(30s, inside margin) = %v, want min-floor fallback", got)
	}
	if got, want := expireAt(3600, now), now.Add(3600*time.Second-tokenRefreshMargin); got.Sub(want) > time.Second {
		t.Errorf("expireAt(3600) = %v, want ~%v", got, want)
	}
}

func TestDeliverTokenExpiredRetries(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	calls := 0
	push := func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			// First send answers the expired-OAuth class (401 + code).
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"code":"80200003","msg":"token expired","requestId":"r1"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"code":"80000000","msg":"Success","requestId":"r2"}`)
	}
	s = newHmsServer(t, 200, push, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	if err := p.Deliver(context.Background(), contentTask("tok-1")); err != nil {
		t.Fatalf("Deliver after refresh-retry: %v", err)
	}
	if s.tokenCallsNow() != 2 {
		t.Errorf("token calls = %d, want 2 (refresh on 80200003)", s.tokenCallsNow())
	}
	if calls != 2 {
		t.Errorf("push calls = %d, want 2 (one retry)", calls)
	}
}

func TestDeliverTokenInvalidRetriedThenSurfaces(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	push := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"code":"80200001","msg":"token invalid","requestId":"r"}`)
	}
	s = newHmsServer(t, 200, push, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	err := p.Deliver(context.Background(), contentTask("IQAAA-token-xyz"))
	if err == nil || !strings.Contains(err.Error(), "80200001") || !strings.Contains(err.Error(), "IQAAA-to") {
		t.Errorf("Deliver = %v, want per-target token failure surfaced", err)
	}
	if s.tokenCallsNow() != 2 {
		t.Errorf("token calls = %d, want 2 (one passive refresh)", s.tokenCallsNow())
	}
}

func TestDeliverPartialSuccess(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	calls := 0
	push := func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 2 {
			_, _ = fmt.Fprint(w, `{"code":"80300002","msg":"token not in app","requestId":"r"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"code":"80000000","msg":"Success","requestId":"r"}`)
	}
	s = newHmsServer(t, 200, push, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	err := p.Deliver(context.Background(), contentTask("tok-ok", "tok-bad"))
	if err == nil || !strings.Contains(err.Error(), "1/2 succeeded") || !strings.Contains(err.Error(), "80300002") {
		t.Errorf("Deliver = %v, want partial-success aggregate", err)
	}
}

func TestDeliverRawPayload(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	task := &core.DeliveryTask{
		Targets: []string{"tok-1"},
		Payload: core.DeliveryPayload{Kind: core.PayloadRaw, Raw: map[string]any{"event": "deploy", "app": "demo"}},
	}
	if err := p.Deliver(context.Background(), task); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	req := s.pushSeen[0]
	if req.Message.Android != nil {
		t.Errorf("raw-only message must omit the notification: %+v", req.Message)
	}
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(req.Message.Data), &data); err != nil {
		t.Fatalf("data is not a JSON string: %q (%v)", req.Message.Data, err)
	}
	if data["event"] != "deploy" || data["app"] != "demo" {
		t.Errorf("data payload: %v", data)
	}
}

// Content and raw keys ride together: the notification shows, the raw
// keys land in message.data for the app to act on.
func TestDeliverContentAndRaw(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	task := contentTask("tok-1")
	task.Payload.Raw = map[string]any{"deep_link": "herald://delivery/d1"}
	if err := p.Deliver(context.Background(), task); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	req := s.pushSeen[0]
	if req.Message.Android == nil || req.Message.Android.Notification == nil {
		t.Fatalf("notification missing: %+v", req.Message)
	}
	if !strings.Contains(req.Message.Data, "herald://delivery/d1") {
		t.Errorf("data = %q, want raw keys riding along", req.Message.Data)
	}
}

func TestDeliverBorrowedTitleBody(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	// Title-only borrows into the body…
	task := &core.DeliveryTask{Targets: []string{"tok-1"},
		Payload: core.DeliveryPayload{Kind: core.PayloadContent, Content: &core.RenderedContent{Title: "only title", Format: "plain"}}}
	if err := p.Deliver(context.Background(), task); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	n := s.pushSeen[0].Message.Android.Notification
	if n.Title != "only title" || n.Body != "only title" {
		t.Errorf("borrowed body: %+v", n)
	}

	// …and body-only borrows into the title (both fields are required
	// by Push Kit; the empty side falls back to the filled one).
	task2 := &core.DeliveryTask{Targets: []string{"tok-2"},
		Payload: core.DeliveryPayload{Kind: core.PayloadContent, Content: &core.RenderedContent{Body: "only body", Format: "plain"}}}
	if err := p.Deliver(context.Background(), task2); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	n2 := s.pushSeen[1].Message.Android.Notification
	if n2.Title != "only body" || n2.Body != "only body" {
		t.Errorf("borrowed title: %+v", n2)
	}
}

func TestDeliverBusinessErrorArms(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	push := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"code":"80100001","msg":"params invalid","requestId":"r"}`)
	}
	s = newHmsServer(t, 200, push, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	err := p.Deliver(context.Background(), contentTask("tok-1"))
	if err == nil || !strings.Contains(err.Error(), "80100001") || !strings.Contains(err.Error(), "params invalid") {
		t.Errorf("business error = %v", err)
	}
	if s.tokenCallsNow() != 1 {
		t.Errorf("token calls = %d, want 1 (non-token codes must not refresh)", s.tokenCallsNow())
	}
}

// Response-shape arms: envelopes without msg collapse to code-only
// errors, a 200 with an unparsable body surfaces as a parse failure —
// both through the same "push failed (code …)" prefix so log greps stay
// single-shaped.
func TestDeliverResponseShapeArms(t *testing.T) {
	t.Run("non-2xx envelope without msg", func(t *testing.T) {
		var s *hmsServer
		p := newProvider(t, nil)
		// The stub's non-200 branch answers a canned envelope, so the
		// msg-less failure writes its own status.
		push := func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"code":"80300002","requestId":"r"}`)
		}
		s = newHmsServer(t, 200, push, nil)
		p.endpoint = s.URL
		p.oauth = s.URL + oauthPath

		err := p.Deliver(context.Background(), contentTask("tok-1"))
		if err == nil || !strings.HasSuffix(err.Error(), "push failed (code 80300002)") {
			t.Errorf("msg-less envelope = %v, want code-only error", err)
		}
	})
	t.Run("200 with unparsable body", func(t *testing.T) {
		var s *hmsServer
		p := newProvider(t, nil)
		push := func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `not-json`)
		}
		s = newHmsServer(t, 200, push, nil)
		p.endpoint = s.URL
		p.oauth = s.URL + oauthPath

		err := p.Deliver(context.Background(), contentTask("tok-1"))
		if err == nil || !strings.Contains(err.Error(), "failed to parse push response") {
			t.Errorf("unparsable 200 = %v, want parse failure", err)
		}
	})
	t.Run("200 code without msg", func(t *testing.T) {
		var s *hmsServer
		p := newProvider(t, nil)
		push := func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"code":"80000001","requestId":"r"}`)
		}
		s = newHmsServer(t, 200, push, nil)
		p.endpoint = s.URL
		p.oauth = s.URL + oauthPath

		err := p.Deliver(context.Background(), contentTask("tok-1"))
		if err == nil || !strings.HasSuffix(err.Error(), "push failed (code 80000001)") {
			t.Errorf("msg-less business code = %v, want code-only error", err)
		}
	})
}

func TestEncodeRawArms(t *testing.T) {
	// Deliver guards len(Raw) > 0 before calling encodeRaw, so the empty
	// early-return is exercised directly.
	if got, err := encodeRaw(nil); got != "" || err != nil {
		t.Errorf("encodeRaw(nil) = %q, %v; want empty and nil", got, err)
	}
	// json.Marshal rejects NaN — the failure must surface, not silently
	// encode garbage into message.data.
	if _, err := encodeRaw(map[string]any{"v": math.NaN()}); err == nil || !strings.Contains(err.Error(), "failed to encode raw payload") {
		t.Errorf("encodeRaw(NaN) err = %v, want encode failure", err)
	}

	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath
	task := contentTask("tok-1")
	task.Payload.Raw = map[string]any{"v": math.NaN()}
	if err := p.Deliver(context.Background(), task); err == nil || !strings.Contains(err.Error(), "failed to encode raw payload") {
		t.Errorf("Deliver(NaN raw) = %v, want encode failure surfaced to the caller", err)
	}
	if len(s.pushSeen) != 0 {
		t.Errorf("push calls = %d, want 0 (encode failure must precede any send)", len(s.pushSeen))
	}
}

func TestDeliverNon2xxWithoutJSONBody(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	push := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprint(w, `not-json`)
	}
	s = newHmsServer(t, 200, push, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	err := p.Deliver(context.Background(), contentTask("tok-1"))
	if err == nil {
		t.Fatal("502 must surface as an error")
	}
	if s.tokenCallsNow() != 1 {
		t.Errorf("token calls = %d, want 1 (unparsable body is not a token code)", s.tokenCallsNow())
	}
}

func TestTokenEndpointArms(t *testing.T) {
	t.Run("missing access_token", func(t *testing.T) {
		var s *hmsServer
		p := newProvider(t, nil)
		s = newHmsServer(t, 200, nil, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"token_type":"Bearer"}`)
		})
		p.endpoint = s.URL
		p.oauth = s.URL + oauthPath
		err := p.Deliver(context.Background(), contentTask("tok-1"))
		if err == nil || !strings.Contains(err.Error(), "missing access_token") {
			t.Errorf("Deliver = %v", err)
		}
	})
	t.Run("unparsable token body", func(t *testing.T) {
		var s *hmsServer
		p := newProvider(t, nil)
		s = newHmsServer(t, 200, nil, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `not-json`)
		})
		p.endpoint = s.URL
		p.oauth = s.URL + oauthPath
		err := p.Deliver(context.Background(), contentTask("tok-1"))
		if err == nil || !strings.Contains(err.Error(), "parse token response") {
			t.Errorf("Deliver = %v", err)
		}
	})
	t.Run("oauth rejection is non-2xx", func(t *testing.T) {
		var s *hmsServer
		p := newProvider(t, nil)
		s = newHmsServer(t, 200, nil, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":"invalid_client"}`)
		})
		p.endpoint = s.URL
		p.oauth = s.URL + oauthPath
		err := p.Deliver(context.Background(), contentTask("tok-1"))
		if err == nil {
			t.Error("OAuth rejection must surface")
		}
	})
	t.Run("unreachable oauth endpoint", func(t *testing.T) {
		p := newProvider(t, nil)
		p.oauth = "http://127.0.0.1:1/oauth2/v3/token"
		if err := p.Deliver(context.Background(), contentTask("tok-1")); err == nil {
			t.Error("unreachable token endpoint must surface")
		}
	})
}

func TestResponseCodeArms(t *testing.T) {
	if got := responseCode(nil); got != "" {
		t.Errorf("responseCode(nil) = %q", got)
	}
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, nil, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `not-json`)
	})
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath
	// A live but unparsable body yields "" — covered end-to-end above; the
	// direct arm for the helper keeps the zero-count honest.
	resp, err := p.client.PostForm(context.Background(), s.URL+"/oauth2/v3/token", url.Values{"grant_type": {"client_credentials"}})
	if err != nil {
		t.Fatalf("PostForm: %v", err)
	}
	if got := responseCode(resp); got != "" {
		t.Errorf("responseCode(not-json) = %q", got)
	}
}

func TestCheckResponseNilResponse(t *testing.T) {
	// checkResponse only ever sees a response on the success path of
	// postPush (errors short-circuit earlier), so the nil arm is a
	// defensive guard no Deliver route reaches — exercised directly to
	// keep the zero-count honest rather than ledgered.
	if err := checkResponse(nil); err != nil {
		t.Errorf("checkResponse(nil) = %v, want nil", err)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("abcdefghij", 8); got != "abcdefgh" {
		t.Errorf("truncate = %q", got)
	}
	if got := truncate("短", 8); got != "短" {
		t.Errorf("truncate rune-safe = %q", got)
	}
}

// A concurrent cold start must collapse to one token call: the refresh
// holds the cache lock across the round trip, so the queued callers find
// the token fresh when their turn comes.
func TestConcurrentColdStartSingleTokenCall(t *testing.T) {
	var s *hmsServer
	p := newProvider(t, nil)
	s = newHmsServer(t, 200, happyPush, nil)
	p.endpoint = s.URL
	p.oauth = s.URL + oauthPath

	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			done <- p.Deliver(context.Background(), contentTask("tok-1"))
		}()
	}
	for i := 0; i < 8; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent Deliver: %v", err)
		}
	}
	if n := s.tokenCallsNow(); n != 1 {
		t.Errorf("token calls = %d, want 1 (cold start must deduplicate)", n)
	}
}
