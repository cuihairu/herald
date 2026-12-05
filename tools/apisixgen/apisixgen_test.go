package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const sampleServerGo = `package api

func build() {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/status", s.handleStatus)
	mux.HandleFunc("/api/v1/auth/login", s.auth.HandleLogin)
	mux.HandleFunc("GET /api/v1/console/apps", s.withAuth(s.handler.HandleConsoleApps))
	mux.HandleFunc("GET /api/v1/console/users", s.withAdmin(s.handler.HandleConsoleUsers))
	mux.HandleFunc("POST /api/v1/console/users/{username}/approve", s.withAdmin(s.handler.HandleConsoleUserApprove))
	mux.HandleFunc("/api/v1/apps/{app}/dispatch", s.withApp(apps.ScopeTrigger, s.handleAppDispatch))
	mux.HandleFunc("GET /api/v1/apps/{app}/deliveries", s.withApp(apps.ScopeQuery, s.handleAppDeliveries))
	mux.HandleFunc("/api/v1/apps/{app}/callback", s.withApp(apps.ScopeConfig, s.handleAppCallback))
	mux.HandleFunc("/feeds/{name}", s.handler.HandleFeed)
	mux.HandleFunc("/feeds/private/{name}", s.handler.HandlePrivateFeed)
	// mux.HandleFunc("/commented/out", s.shouldNotAppear)
}
`

func TestScrapeRoutes(t *testing.T) {
	entries, err := scrapeRoutes(sampleServerGo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 10 {
		t.Fatalf("expected 10 registrations, got %d: %+v", len(entries), entries)
	}

	cases := []struct {
		path, method, face string
	}{
		{"/api/v1/status", "ANY", "public"},
		{"/api/v1/auth/login", "ANY", "public"},
		{"/api/v1/console/apps", "GET", "auth"},
		{"/api/v1/console/users", "GET", "admin"},
		{"/api/v1/console/users/{username}/approve", "POST", "admin"},
		{"/api/v1/apps/{app}/dispatch", "ANY", "app:trigger"},
		{"/api/v1/apps/{app}/deliveries", "GET", "app:query"},
		{"/api/v1/apps/{app}/callback", "ANY", "app:config"},
		{"/feeds/{name}", "ANY", "public"},
		{"/feeds/private/{name}", "ANY", "public"},
	}
	for _, c := range cases {
		var got *RouteEntry
		for i := range entries {
			if entries[i].Path == c.path {
				got = &entries[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("path %q missing from scraped table", c.path)
		}
		if got.Method != c.method || got.Face != c.face {
			t.Errorf("path %q = {%s %s}, want {%s %s}", c.path, got.Method, got.Face, c.method, c.face)
		}
	}
}

func TestScrapeRoutesFailsLoudOnEmpty(t *testing.T) {
	if _, err := scrapeRoutes("package api\n// nothing here\n"); err == nil {
		t.Fatal("expected a loud failure when no registration matches")
	}
}

func TestGatewayRouteCovers(t *testing.T) {
	prefix := gatewayRoute{ID: "api", URIs: []string{"/api/v1/*"}}
	exact := gatewayRoute{ID: "exact", URIs: []string{"/healthz"}}
	multi := gatewayRoute{ID: "multi", URIs: []string{"/a", "/b/*"}}

	if !prefix.covers("/api/v1/notify") || !prefix.covers("/api/v1/") {
		t.Error("prefix route should cover everything under its prefix")
	}
	if prefix.covers("/api/v2/notify") {
		t.Error("prefix route must not cover sibling prefixes (/api/v2 vs /api/v2x style overlaps)")
	}
	if !exact.covers("/healthz") || exact.covers("/healthz/extra") {
		t.Error("exact route must match only itself")
	}
	if !multi.covers("/a") || !multi.covers("/b/anything") {
		t.Error("multi-uri route should cover each of its uris")
	}
}

func TestRenderTemplate(t *testing.T) {
	tmpl := "routes:\n  - id: r\n    uri: /p/*\n{{HERALD_SERVER_NAME_HOSTS}}\n    upstream:\n      nodes:\n        \"{{HERALD_UPSTREAM}}\": 1\n"

	withHosts, err := renderTemplate(tmpl, renderVars{Upstream: "127.0.0.1:8080", HostsYAML: "    hosts:\n      - \"notify.example.com\""})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"127.0.0.1:8080", "hosts:", "\"notify.example.com\""} {
		if !strings.Contains(withHosts, want) {
			t.Errorf("rendered output lost %q:\n%s", want, withHosts)
		}
	}
	if strings.Contains(withHosts, "{{") {
		t.Errorf("rendered output keeps a placeholder:\n%s", withHosts)
	}

	withoutHosts, err := renderTemplate(tmpl, renderVars{Upstream: "10.0.0.9:8080"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(withoutHosts, "hosts:") || strings.Contains(withoutHosts, "{{") {
		t.Errorf("hosts line should disappear without a public base:\n%s", withoutHosts)
	}
	if !strings.Contains(withoutHosts, "10.0.0.9:8080") {
		t.Errorf("upstream not substituted:\n%s", withoutHosts)
	}
}

func TestRenderTemplateRejectsBrokenTemplates(t *testing.T) {
	if _, err := renderTemplate("routes: []\n", renderVars{Upstream: "x:1"}); err == nil {
		t.Error("expected an error when the template lost its placeholders")
	}
	if _, err := renderTemplate("{{HERALD_UPSTREAM}} {{LEFTOVER}}\n", renderVars{Upstream: "x:1"}); err == nil {
		t.Error("expected an error when substitution leaves a placeholder behind")
	}
}

func TestRenderVarsFromConfig(t *testing.T) {
	vars, err := renderVarsFromConfig(heraldConfigOf(t, "server:\n  addr: \":8080\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if vars.Upstream != "127.0.0.1:8080" || vars.HostsYAML != "" {
		t.Errorf("bare bind without a public base = %+v", vars)
	}

	vars, err = renderVarsFromConfig(heraldConfigOf(t, "server:\n  addr: \"192.168.5.10:9090\"\n  public_base_url: \"https://notify.example.com\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if vars.Upstream != "192.168.5.10:9090" {
		t.Errorf("upstream = %q, want the explicit host kept", vars.Upstream)
	}
	if !strings.Contains(vars.HostsYAML, "notify.example.com") {
		t.Errorf("hosts block = %q", vars.HostsYAML)
	}

	if _, err := renderVarsFromConfig(heraldConfigOf(t, "server:\n  addr: \"no-port-here\"\n")); err == nil {
		t.Error("expected an error for a bind address without a port")
	}
	if _, err := renderVarsFromConfig(heraldConfigOf(t, "server:\n  addr: \":8080\"\n  public_base_url: \"not-a-url\"\n")); err == nil {
		t.Error("expected an error for a public_base_url without a host")
	}
}

func heraldConfigOf(t *testing.T, yamlText string) heraldConfig {
	t.Helper()
	var cfg heraldConfig
	if err := yaml.Unmarshal([]byte(yamlText), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The smoke: render the committed template against a realistic config and
// prove the gateway covers the real API surface scraped from the real
// api/server.go — no APISIX process involved.
func TestSmokeRenderedTemplateCoversRealAPISurface(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "api", "server.go"))
	if err != nil {
		t.Fatalf("read api/server.go: %v", err)
	}
	entries, err := scrapeRoutes(string(src))
	if err != nil {
		t.Fatal(err)
	}
	// Loud floor: a scrape refactor that silently half-matches must fail
	// here rather than shrink the table.
	if len(entries) < 40 {
		t.Fatalf("only %d registrations scraped from api/server.go — scrape pattern drifted", len(entries))
	}
	if err := resolveFaces(entries, []string{
		filepath.Join("..", "..", "api"),
		filepath.Join("..", "..", "core", "auth"),
	}); err != nil {
		t.Fatal(err)
	}
	mustContain(t, entries, "/api/v1/notify", "auth")
	mustContain(t, entries, "/api/v1/apps/{app}/dispatch", "app:trigger")
	mustContain(t, entries, "/api/v1/apps/{app}/policies/intensity", "app:config") // forwarded to putAppPolicies
	mustContain(t, entries, "/api/v1/auth/me", "jwt")
	mustContain(t, entries, "/api/v1/console/apps", "auth")
	mustContain(t, entries, "/api/v1/status", "public")
	mustContain(t, entries, "/feeds/{name}", "public")

	tmpl, err := os.ReadFile(filepath.Join("..", "..", "docs", "deploy", "apisix", "apisix.yaml.template"))
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	vars, err := renderVarsFromConfig(heraldConfigOf(t, "server:\n  addr: \":8080\"\n  public_base_url: \"https://notify.example.com\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderTemplate(string(tmpl), vars)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "127.0.0.1:8080") || !strings.Contains(rendered, "notify.example.com") {
		t.Errorf("rendered config lost the substituted values:\n%s", rendered)
	}

	routes, err := parseGatewayRoutes(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) < 2 {
		t.Fatalf("expected at least the api and feeds gateway routes, got %d", len(routes))
	}

	table, err := routeTable(entries, routes)
	if err != nil {
		t.Fatalf("gateway coverage incomplete: %v", err)
	}
	if !strings.Contains(table, "uncovered paths: 0") {
		t.Errorf("route table should report full coverage:\n%s", table)
	}
}

// Same smoke without a public domain: the hosts lines disappear and the
// coverage must still hold.
func TestSmokeWithoutPublicBaseURLStillCovers(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "api", "server.go"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := scrapeRoutes(string(src))
	if err != nil {
		t.Fatal(err)
	}
	if err := resolveFaces(entries, []string{
		filepath.Join("..", "..", "api"),
		filepath.Join("..", "..", "core", "auth"),
	}); err != nil {
		t.Fatal(err)
	}
	tmpl, err := os.ReadFile(filepath.Join("..", "..", "docs", "deploy", "apisix", "apisix.yaml.template"))
	if err != nil {
		t.Fatal(err)
	}
	vars, err := renderVarsFromConfig(heraldConfigOf(t, "server:\n  addr: \":8080\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderTemplate(string(tmpl), vars)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, "hosts:") {
		t.Errorf("no public base configured, yet hosts rendered:\n%s", rendered)
	}
	routes, err := parseGatewayRoutes(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routeTable(entries, routes); err != nil {
		t.Fatalf("gateway coverage incomplete: %v", err)
	}
}

func mustContain(t *testing.T, entries []RouteEntry, path, face string) {
	t.Helper()
	for _, e := range entries {
		if e.Path == path {
			if e.Face != face {
				t.Fatalf("path %q sits behind %q, want %q", path, e.Face, face)
			}
			return
		}
	}
	t.Fatalf("path %q missing from the scraped table", path)
}
