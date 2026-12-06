package hmspush

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/httpclient"
)

const (
	// defaultEndpoint is the Push Kit REST base. The project id is
	// appended per call: {endpoint}/v1/{project_id}/messages:send.
	defaultEndpoint = "https://push-api.cloud.huawei.com"

	// oauthEndpoint is AGC's OAuth 2.0 token endpoint. The client
	// credentials grant (client_id + client_secret) answers the access
	// token every push call carries as Bearer.
	oauthEndpoint = "https://oauth-login.cloud.huawei.com/oauth2/v3/token"

	// tokenTTL backs the refresh deadline when the response omits a
	// parsable expires_in (the documented validity is one hour).
	tokenTTL = time.Hour

	// tokenRefreshMargin refreshes the token this long before it expires.
	tokenRefreshMargin = 5 * time.Minute

	// codeSuccess is the business success code of messages:send (string,
	// per the response envelope {code, msg, requestId}).
	codeSuccess = "80000000"

	// codeTokenInvalid / codeTokenExpired are the OAuth-token failures
	// (HTTP 401). The docs' recommended recovery is a passive refresh,
	// then one retry of the same message.
	codeTokenInvalid = "80200001"
	codeTokenExpired = "80200003"
)

// oauthURL is the token endpoint used at runtime. It is a package-level
// variable as a test seam (same convention as fcm) so conformance tests
// can point both legs of the flow at one stub server.
var oauthURL = oauthEndpoint

// Provider sends push notifications through Huawei Push Kit's REST API
// (POST {endpoint}/v1/{project_id}/messages:send). Authentication is a
// short-lived AGC OAuth access token obtained with the client credentials
// grant. Each delivery target is one push token, sent individually so a
// bad token is attributed to exactly that target.
type Provider struct {
	projectID    string
	clientID     string
	clientSecret string
	endpoint     string
	oauth        string
	status       *core.ProviderStatus
	client       *httpclient.Client

	tokens tokenCache
}

// Config is the hmspush provider configuration (contract §8: AGC holds
// the project id plus the OAuth client pair; endpoint retargets the REST
// base for proxies and tests).
type Config struct {
	ProjectID    string
	ClientID     string
	ClientSecret string
	Endpoint     string
}

// tokenCache holds the OAuth access token between calls. The AGC token
// endpoint is rate limited like every OAuth issuer, so the token is
// cached until shortly before it expires and the refresh is deduplicated.
//
// A plain Mutex covers both the read and the refresh path on purpose (the
// same shape as getui): the refresh holds the lock across the token
// round trip, so a separate read fast path would only save the
// nanoseconds of reading two fields while costing the deduplication — a
// concurrent cold start collapses to one token call, and that outcome is
// assertable instead of schedule-dependent.
type tokenCache struct {
	mu       sync.Mutex
	token    string
	expireAt time.Time
}

// tokenResponse is the OAuth token endpoint reply. Rejections answer
// non-2xx (surfaced by httpclient's statusError), so only the success
// shape is decoded.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	TokenType   string `json:"token_type"`
}

// pushRequest is the messages:send body. validate_only defaults to false
// (the zero value) — a dry-run mode is a client concern Herald does not
// carry.
type pushRequest struct {
	ValidateOnly bool     `json:"validate_only"`
	Message      *message `json:"message"`
}

type message struct {
	Data    string         `json:"data,omitempty"`
	Android *androidConfig `json:"android,omitempty"`
	Token   []string       `json:"token,omitempty"`
}

// androidConfig carries the notification body. Herald sends plain
// notification messages and rides raw payload keys in message.data —
// without a click_action the tap opens the app, which is where the
// deep_link contract (§2) picks the story up.
type androidConfig struct {
	Notification *androidNotification `json:"notification,omitempty"`
}

type androidNotification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// pushResponse is the messages:send envelope. The code is a documented
// string ("80000000" on success); requestId identifies the send in AGC
// diagnostics.
type pushResponse struct {
	Code      string `json:"code"`
	Msg       string `json:"msg"`
	RequestID string `json:"requestId"`
}

// NewProvider creates a new hmspush provider
func NewProvider(config map[string]interface{}) (core.Provider, error) {
	cfg := parseConfig(config)

	if cfg.ProjectID == "" {
		return nil, fmt.Errorf("hmspush: project_id is required")
	}
	if cfg.ClientID == "" {
		return nil, fmt.Errorf("hmspush: client_id is required")
	}
	if cfg.ClientSecret == "" {
		return nil, fmt.Errorf("hmspush: client_secret is required")
	}

	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = defaultEndpoint
	}

	return &Provider{
		projectID:    cfg.ProjectID,
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		endpoint:     strings.TrimRight(endpoint, "/"),
		oauth:        oauthURL,
		status: &core.ProviderStatus{
			Name:   "hmspush",
			Type:   "hmspush",
			Status: "available",
			Since:  time.Now(),
		},
		client: httpclient.NewClient(nil),
	}, nil
}

// parseConfig parses the configuration
func parseConfig(config map[string]interface{}) *Config {
	cfg := &Config{}
	if v, ok := config["project_id"].(string); ok {
		cfg.ProjectID = v
	}
	if v, ok := config["client_id"].(string); ok {
		cfg.ClientID = v
	}
	if v, ok := config["client_secret"].(string); ok {
		cfg.ClientSecret = v
	}
	if v, ok := config["endpoint"].(string); ok {
		cfg.Endpoint = v
	}
	return cfg
}

// GetConfig returns the provider configuration. client_secret is masked
// by core.MaskConfig (see core.SensitiveFields) before API exposure.
func (p *Provider) GetConfig() map[string]interface{} {
	return map[string]interface{}{
		"project_id":    p.projectID,
		"client_id":     p.clientID,
		"client_secret": p.clientSecret,
		"endpoint":      p.endpoint,
	}
}

// Capability returns the provider capabilities
func (p *Provider) Capability() core.ProviderCapability {
	return core.ProviderCapability{
		PayloadKinds:   []core.PayloadKind{core.PayloadContent, core.PayloadRaw},
		ContentFormats: []string{"plain"},
	}
}

// Deliver delivers a task to the given push tokens. It follows the
// fcm/jpush/getui convention: per-target sends with a partial-success
// aggregation error, so the pool's retryer sees one error for the whole
// task.
func (p *Provider) Deliver(ctx context.Context, task *core.DeliveryTask) error {
	if task == nil {
		return fmt.Errorf("hmspush: task is nil")
	}
	if len(task.Targets) == 0 {
		return fmt.Errorf("hmspush: at least one target (push token) is required")
	}
	for _, target := range task.Targets {
		if target == "" {
			return fmt.Errorf("hmspush: empty target found in targets")
		}
	}

	req, err := p.buildRequest(task)
	if err != nil {
		return err
	}

	var errs []string
	successCount := 0
	for _, target := range task.Targets {
		if err := p.sendPush(ctx, target, req); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", truncate(target, 8), err))
		} else {
			successCount++
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("hmspush: %d/%d succeeded - failed: %s", successCount, len(task.Targets), strings.Join(errs, "; "))
	}

	return nil
}

// buildRequest renders the message skeleton (the token array is filled
// per target by sendPush).
func (p *Provider) buildRequest(task *core.DeliveryTask) (*pushRequest, error) {
	msg := &message{}

	if task.Payload.Content != nil {
		title, body := task.Payload.Content.Title, task.Payload.Content.Body
		// AGC marks both title and body required; a title-only or
		// body-only message borrows the other field.
		if title == "" {
			title = body
		}
		if body == "" {
			body = title
		}
		msg.Android = &androidConfig{Notification: &androidNotification{Title: title, Body: body}}
	}

	if len(task.Payload.Raw) > 0 {
		raw, err := encodeRaw(task.Payload.Raw)
		if err != nil {
			return nil, err
		}
		msg.Data = raw
	}

	if msg.Android == nil && msg.Data == "" {
		return nil, fmt.Errorf("hmspush: payload needs content or raw data")
	}

	return &pushRequest{Message: msg}, nil
}

// sendPush posts the request for one push token. An OAuth-token failure
// (80200001/80200003, answered as HTTP 401 with the code in the body)
// triggers the passive refresh, then one retry with the same message so
// a duplicate send cannot drop the push.
func (p *Provider) sendPush(ctx context.Context, target string, req *pushRequest) error {
	token, err := p.getToken(ctx)
	if err != nil {
		return err
	}

	req.Message.Token = []string{target}

	resp, err := p.postPush(ctx, token, req)
	if err != nil && isTokenCode(responseCode(resp)) {
		p.invalidateToken()
		fresh, ferr := p.getToken(ctx)
		if ferr == nil {
			resp, err = p.postPush(ctx, fresh, req)
		}
	}
	if err != nil {
		return p.pushError(resp, err)
	}
	return checkResponse(resp)
}

// pushError prefers AGC's business envelope when the response carries
// one: failures answer HTTP 401/429 with {code, msg}, and the bare
// status text hides which failure class the pool is looking at. A body
// without an envelope (proxy garbage, empty body) falls back to the
// transport error.
func (p *Provider) pushError(resp *httpclient.Response, err error) error {
	var result pushResponse
	if resp != nil && resp.JSON(&result) == nil && result.Code != "" {
		if result.Msg == "" {
			return fmt.Errorf("hmspush: push failed (code %s)", result.Code)
		}
		return fmt.Errorf("hmspush: push failed (code %s): %s", result.Code, result.Msg)
	}
	return err
}

// postPush sends one request; non-2xx responses surface through
// httpclient's statusError (which applies the repo-wide retry semantics,
// 408/429/5xx) with the response body still attached, so the business
// code stays readable for the token-refresh branch.
func (p *Provider) postPush(ctx context.Context, token string, req *pushRequest) (*httpclient.Response, error) {
	return p.client.PostJSONWithHeaders(ctx, p.sendURL(), req, map[string]string{
		"Authorization": "Bearer " + token,
	})
}

// sendURL returns the project-scoped send URL.
func (p *Provider) sendURL() string {
	return p.endpoint + "/v1/" + p.projectID + "/messages:send"
}

// getToken returns a cached access token, fetching a new one when
// missing or within the refresh margin of expiry. The refresh runs under
// the cache lock, so concurrent callers arriving on a cold cache queue
// up and only the first one reaches the token endpoint.
func (p *Provider) getToken(ctx context.Context) (string, error) {
	p.tokens.mu.Lock()
	defer p.tokens.mu.Unlock()

	if p.tokens.token != "" && time.Now().Before(p.tokens.expireAt) {
		return p.tokens.token, nil
	}

	token, expireAt, err := p.fetchToken(ctx)
	if err != nil {
		return "", err
	}

	p.tokens.token = token
	p.tokens.expireAt = expireAt
	return token, nil
}

// invalidateToken drops the cached token so the next getToken refetches.
func (p *Provider) invalidateToken() {
	p.tokens.mu.Lock()
	p.tokens.token = ""
	p.tokens.expireAt = time.Time{}
	p.tokens.mu.Unlock()
}

// fetchToken exchanges the AGC client credentials for an access token
// (the client credentials grant, form-encoded).
func (p *Provider) fetchToken(ctx context.Context) (string, time.Time, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", p.clientID)
	form.Set("client_secret", p.clientSecret)

	resp, err := p.client.PostForm(ctx, p.oauth, form)
	if err != nil {
		return "", time.Time{}, err
	}

	var result tokenResponse
	if err := resp.JSON(&result); err != nil {
		return "", time.Time{}, fmt.Errorf("hmspush: failed to parse token response: %w", err)
	}
	if result.AccessToken == "" {
		return "", time.Time{}, fmt.Errorf("hmspush: token response missing access_token")
	}

	return result.AccessToken, expireAt(result.ExpiresIn, time.Now()), nil
}

// expireAt converts the response expires_in (seconds) into a local
// refresh deadline, keeping the refresh margin. Unparsable values fall
// back to the documented token lifetime.
func expireAt(expiresIn int, now time.Time) time.Time {
	if expiresIn <= 0 {
		return now.Add(tokenTTL - tokenRefreshMargin)
	}
	deadline := now.Add(time.Duration(expiresIn) * time.Second).Add(-tokenRefreshMargin)
	if !deadline.After(now) {
		return now.Add(time.Minute)
	}
	return deadline
}

// checkResponse surfaces a business-level failure: messages:send answers
// HTTP 200 with code 80000000 on success and another code (matching the
// HTTP status) otherwise.
func checkResponse(resp *httpclient.Response) error {
	if resp == nil {
		return nil
	}
	var result pushResponse
	if err := resp.JSON(&result); err != nil {
		return fmt.Errorf("hmspush: failed to parse push response: %w", err)
	}
	if result.Code == codeSuccess {
		return nil
	}
	if result.Msg == "" {
		return fmt.Errorf("hmspush: push failed (code %s)", result.Code)
	}
	return fmt.Errorf("hmspush: push failed (code %s): %s", result.Code, result.Msg)
}

// responseCode reads the business code from a response body, or "" when
// the body is absent or unparsable.
func responseCode(resp *httpclient.Response) string {
	if resp == nil {
		return ""
	}
	var result pushResponse
	if err := resp.JSON(&result); err != nil {
		return ""
	}
	return result.Code
}

// isTokenCode reports whether a business code names the OAuth token as
// the failure — the class the docs recover with a passive refresh.
func isTokenCode(code string) bool {
	return code == codeTokenInvalid || code == codeTokenExpired
}

// encodeRaw renders the Raw payload as the JSON string message.data
// carries.
func encodeRaw(raw map[string]interface{}) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return "", fmt.Errorf("hmspush: failed to encode raw payload: %w", err)
	}
	return string(encoded), nil
}

// truncate truncates a string to max length
func truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) > maxLen {
		return string(runes[:maxLen])
	}
	return s
}

// Name returns the provider name
func (p *Provider) Name() string {
	return "hmspush"
}

// Type returns the provider type
func (p *Provider) Type() string {
	return "hmspush"
}

// Status returns the current status
func (p *Provider) Status() *core.ProviderStatus {
	p.status.Status = "available"
	return p.status
}

// Close closes the provider
func (p *Provider) Close() error {
	return nil
}

// Factory creates hmspush providers
type Factory struct{}

// Create creates a new hmspush provider
func (f *Factory) Create(config map[string]interface{}) (core.Provider, error) {
	return NewProvider(config)
}

// Name returns the factory name
func (f *Factory) Name() string {
	return "hmspush"
}

// Type returns the factory type
func (f *Factory) Type() string {
	return "hmspush"
}
