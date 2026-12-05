package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Composition and refusal coverage for run() and its helpers: the file
// write arms, every read/parse failure the tool reports, and the resolver
// guards. The fixtures are minimal stand-ins for api/server.go and the
// committed template so each arm fails for exactly one reason.

// writeRunFixture lays out a minimal tooling tree:
//
//	root/api/server.go   one public registration
//	root/config.yaml     bind address plus a public base url
//	root/template.yaml   a one-route gateway template with both placeholders
//
// and returns the three paths. coreAuth, when non-empty, is created as an
// extra package directory the resolver scans (the api/../core/auth arm).
func writeRunFixture(t *testing.T, coreAuth string) (serverPath, configPath, templatePath string) {
	t.Helper()
	root := t.TempDir()
	apiDir := filepath.Join(root, "api")
	if err := os.MkdirAll(apiDir, 0o755); err != nil {
		t.Fatalf("mkdir api: %v", err)
	}
	serverPath = filepath.Join(apiDir, "server.go")
	serverSrc := "package api\n\nfunc build() {\n\tmux := http.NewServeMux()\n\tmux.HandleFunc(\"/healthz\", s.handleHealth)\n}\n"
	if err := os.WriteFile(serverPath, []byte(serverSrc), 0o644); err != nil {
		t.Fatalf("write server.go: %v", err)
	}
	configPath = filepath.Join(root, "config.yaml")
	configSrc := "server:\n  addr: \":8080\"\n  public_base_url: \"https://notify.example.com\"\n"
	if err := os.WriteFile(configPath, []byte(configSrc), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
	templatePath = filepath.Join(root, "template.yaml")
	tmplSrc := "routes:\n  - id: api\n    uri: /healthz\n    upstream:\n      nodes:\n        \"{{HERALD_UPSTREAM}}\": 1\n{{HERALD_SERVER_NAME_HOSTS}}\n"
	if err := os.WriteFile(templatePath, []byte(tmplSrc), 0o644); err != nil {
		t.Fatalf("write template.yaml: %v", err)
	}
	if coreAuth != "" {
		authDir := filepath.Join(root, "core", "auth")
		if err := os.MkdirAll(authDir, 0o755); err != nil {
			t.Fatalf("mkdir core/auth: %v", err)
		}
		if err := os.WriteFile(filepath.Join(authDir, coreAuth), []byte("package auth\n"), 0o644); err != nil {
			t.Fatalf("write core/auth source: %v", err)
		}
	}
	return serverPath, configPath, templatePath
}

func TestRunWritesConfigAndRouteTable(t *testing.T) {
	// Without core/auth next to the api package the resolver scans one
	// directory; with it, two. Both must render and write both files.
	for _, tc := range []struct {
		name     string
		coreAuth string
	}{{"api only", ""}, {"api plus core/auth", "handlers.go"}} {
		t.Run(tc.name, func(t *testing.T) {
			serverPath, configPath, templatePath := writeRunFixture(t, tc.coreAuth)
			out := filepath.Join(t.TempDir(), "apisix.yaml")
			routes := filepath.Join(t.TempDir(), "routes.md")
			if err := run(configPath, templatePath, serverPath, out, routes, os.Stdout); err != nil {
				t.Fatalf("run: %v", err)
			}
			rendered, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("read rendered: %v", err)
			}
			if !strings.Contains(string(rendered), "127.0.0.1:8080") || !strings.Contains(string(rendered), "notify.example.com") {
				t.Errorf("rendered config lost its substitutions:\n%s", rendered)
			}
			table, err := os.ReadFile(routes)
			if err != nil {
				t.Fatalf("read route table: %v", err)
			}
			if !strings.Contains(string(table), "`/healthz`") || !strings.Contains(string(table), "uncovered paths: 0") {
				t.Errorf("route table wrong:\n%s", table)
			}
		})
	}
}

func TestRunRefusesBrokenInputs(t *testing.T) {
	serverPath, configPath, templatePath := writeRunFixture(t, "")
	root := filepath.Dir(configPath)

	// A second api dir whose *.go glob entry is a directory: reading a
	// directory as a source file must fail loudly, not skip silently.
	unreadableDir := filepath.Join(t.TempDir(), "api")
	if err := os.MkdirAll(filepath.Join(unreadableDir, "not-a-file.go"), 0o755); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	unreadableServer := "package api\n\nfunc b() {\n\tmux.HandleFunc(\"/healthz\", s.handleHealth)\n}\n"
	if err := os.WriteFile(filepath.Join(unreadableDir, "server.go"), []byte(unreadableServer), 0o644); err != nil {
		t.Fatalf("write server.go: %v", err)
	}

	cases := []struct {
		name       string
		serverPath string
		config     string
		template   string
	}{
		{"api server missing", filepath.Join(root, "missing-server.go"), configPath, templatePath},
		{"no registrations", func() string {
			p := filepath.Join(root, "empty.go")
			if err := os.WriteFile(p, []byte("package api\n// nothing\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return p
		}(), configPath, templatePath},
		{"bad scrape pattern", func() string {
			p := filepath.Join(root, "weird.go")
			src := "package api\n\nfunc b() {\n\tmux.HandleFunc(\"relative/path\", s.x)\n}\n"
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			return p
		}(), configPath, templatePath},
		{"unreadable source entry", filepath.Join(unreadableDir, "server.go"), configPath, templatePath},
		{"bad glob pattern in the api dir", func() string {
			// A directory whose name opens a glob character class breaks
			// the resolver's scan before any file is read.
			p := filepath.Join(root, "[odd", "server.go")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			src := "package api\n\nfunc b() {\n\tmux.HandleFunc(\"/healthz\", s.handleHealth)\n}\n"
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatalf("write server.go: %v", err)
			}
			return p
		}(), configPath, templatePath},
		{"config missing", serverPath, filepath.Join(root, "missing-config.yaml"), templatePath},
		{"config not yaml", serverPath, filepath.Join(root, "bad-config.yaml"), templatePath},
		{"bind without port", serverPath, filepath.Join(root, "portless.yaml"), templatePath},
		{"template missing", serverPath, configPath, filepath.Join(root, "missing-template.yaml")},
		{"template without placeholders", serverPath, configPath, filepath.Join(root, "placeholderless.yaml")},
		{"rendered config without routes", serverPath, configPath, filepath.Join(root, "routeless.yaml")},
		{"gateway covers nothing", serverPath, configPath, filepath.Join(root, "covering-nothing.yaml")},
	}
	for _, extra := range []struct {
		name, content string
	}{
		{"bad-config.yaml", ":\n\t- [unclosed\n"},
		{"portless.yaml", "server:\n  addr: no-port-here\n"},
		{"placeholderless.yaml", "routes:\n  - id: r\n    uri: /healthz\n"},
		{"routeless.yaml", "{{HERALD_SERVER_NAME_HOSTS}}\n# {{HERALD_UPSTREAM}}\nroutes: []\n"},
		{"covering-nothing.yaml", "routes:\n  - id: r\n    uri: /other/*\n    upstream:\n      nodes:\n        \"{{HERALD_UPSTREAM}}\": 1\n{{HERALD_SERVER_NAME_HOSTS}}\n"},
	} {
		if err := os.WriteFile(filepath.Join(root, extra.name), []byte(extra.content), 0o644); err != nil {
			t.Fatalf("write %s: %v", extra.name, err)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := run(tc.config, tc.template, tc.serverPath, "", "", os.Stdout); err == nil {
				t.Fatal("expected the broken input to be refused")
			}
		})
	}
}

func TestParseGatewayRoutesRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, rendered string
	}{
		{"not yaml", "{not yaml"},
		{"no routes", "routes: []\n"},
		{"stanza without uri", "routes:\n  - id: r\n"},
	} {
		if _, err := parseGatewayRoutes(tc.rendered); err == nil {
			t.Errorf("%s: expected a refusal", tc.name)
		}
	}
}

func TestScrapeRoutesRejectsRelativePattern(t *testing.T) {
	src := "package api\n\nfunc b() {\n\tmux.HandleFunc(\"relative/path\", s.x)\n}\n"
	if _, err := scrapeRoutes(src); err == nil {
		t.Fatal("a pattern without a leading slash must be refused, not half-parsed")
	}
}

func TestClassifyFacesFromWrapperAndBody(t *testing.T) {
	if got := classifyFace("s.withApp(s.x)"); got != "app" {
		t.Errorf("withApp without a scope literal = %q, want app", got)
	}
	if got := classifyFromBody("if ok := withAppScope(r, nil); !ok {"); got != "app" {
		t.Errorf("withAppScope without a scope literal = %q, want app", got)
	}
	if got := classifyFromBody("if !s.withAdmin(r) {"); got != "admin" {
		t.Errorf("withAdmin body = %q, want admin", got)
	}
	if got := classifyFromBody("if !s.withAuth(r) {"); got != "auth" {
		t.Errorf("withAuth body = %q, want auth", got)
	}
}

// TestResolveFacesGuards walks the delegation guards with crafted sources:
// a handler with no dot in its reference, a name that resolves nowhere, a
// mutual delegation cycle, and the name-shape guards of handlerFuncName.
func TestResolveFacesGuards(t *testing.T) {
	dir := t.TempDir()
	src := `package x

func (s *S) Alpha() { s.Beta() }
func (s *S) Beta() { s.Alpha() }
`
	if err := os.WriteFile(filepath.Join(dir, "cycle.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write sources: %v", err)
	}

	// "localHandler(" carries no dot: no name, no refinement.
	// "s.NowhereStated" resolves to no body: stays public.
	// "s.Alpha"/"s.Beta" cycle: depth guard returns public instead of
	// looping.
	entries := []RouteEntry{
		{Path: "/a", Face: "public", expr: "localHandler("},
		{Path: "/b", Face: "public", expr: "s.NowhereStated"},
		{Path: "/c", Face: "public", expr: "s.Alpha"},
	}
	if err := resolveFaces(entries, []string{dir}); err != nil {
		t.Fatalf("resolveFaces: %v", err)
	}
	for i, want := range []string{"public", "public", "public"} {
		if entries[i].Face != want {
			t.Errorf("entry %d face = %q, want %q", i, entries[i].Face, want)
		}
	}

	if name := handlerFuncName("bare"); name != "" {
		t.Errorf("expression without a dot = %q, want empty", name)
	}
	if name := handlerFuncName("s.x."); name != "" {
		t.Errorf("trailing dot = %q, want empty", name)
	}
	if name := handlerFuncName("s.x.H-1"); name != "" {
		t.Errorf("non-word name = %q, want empty", name)
	}
	if _, ok := findFuncBody("package x\n", "Missing"); ok {
		t.Error("missing function must not resolve")
	}
	tail, ok := findFuncBody("package x\n\nfunc (s *S) Last() {\n\treturn\n", "Last")
	if !ok || !strings.Contains(tail, "return") {
		t.Errorf("last function in file = %q ok=%v, want its body", tail, ok)
	}
}

func TestRenderTemplateRefusesPlaceholderLookingValues(t *testing.T) {
	tmpl := "routes: []\n{{HERALD_UPSTREAM}}\n{{HERALD_SERVER_NAME_HOSTS}}\n"
	if _, err := renderTemplate(tmpl, renderVars{Upstream: "{{odd"}); err == nil {
		t.Fatal("a substituted value that reintroduces a placeholder must be refused")
	}
}

func TestRouteTableReportsUncoveredPaths(t *testing.T) {
	table, err := routeTable([]RouteEntry{{Method: "GET", Path: "/zzz"}}, []gatewayRoute{{ID: "r", URIs: []string{"/a/*"}}})
	if err == nil {
		t.Fatal("an uncovered registration must fail the coverage check")
	}
	if !strings.Contains(table, "**UNCOVERED**") {
		t.Errorf("the table must name the uncovered path:\n%s", table)
	}
	if !strings.Contains(err.Error(), "uncovered") {
		t.Errorf("error lost the reason: %v", err)
	}
}

func TestRunRefusesUnwritableDestinations(t *testing.T) {
	serverPath, configPath, templatePath := writeRunFixture(t, "")
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	// A valid render target with an unwritable route table, and the
	// inverse: each write arm reports its own failure.
	if err := run(configPath, templatePath, serverPath, missing+"/apisix.yaml", "", os.Stdout); err == nil {
		t.Fatal("an unwritable render target must be refused")
	}
	if err := run(configPath, templatePath, serverPath, "", missing+"/routes.md", os.Stdout); err == nil {
		t.Fatal("an unwritable route-table target must be refused")
	}
}
