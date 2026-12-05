// Package main implements apisixgen: it renders the APISIX standalone
// route configuration sample for a herald serve deployment on its own
// domain (APP-M1-09) and proves the gateway route table covers every HTTP
// face the API server registers — without starting APISIX.
package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// RouteEntry is one mux registration scraped from the API server source.
type RouteEntry struct {
	Method string // "GET"/"POST"/... as registered, or "ANY"
	Path   string // net/http pattern path, "{placeholder}" segments kept
	Face   string // public | auth | admin | jwt | app:<scope>
	// expr is the raw handler expression from the mux line, kept so
	// resolveFaces can inspect the handler body when the line carries no
	// wrapper.
	expr string
}

// muxLine matches one registration line. Anchored at the start so a
// commented-out registration never enters the table.
var muxLine = regexp.MustCompile(`^mux\.HandleFunc\("([^"]+)",\s*(.+)\)$`)

var scopeName = regexp.MustCompile(`apps\.Scope(\w+)`)

var methodPrefixes = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

// scrapeRoutes extracts every mux.HandleFunc registration from the API
// server source. It fails loudly when nothing matches — a refactor of the
// registration shape must update the scraper rather than silently empty
// the route table.
func scrapeRoutes(src string) ([]RouteEntry, error) {
	var entries []RouteEntry
	for i, line := range strings.Split(src, "\n") {
		m := muxLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		pattern, handlerExpr := m[1], m[2]
		method := "ANY"
		if head, rest, found := strings.Cut(pattern, " "); found && methodPrefixes[head] {
			method, pattern = head, strings.TrimSpace(rest)
		}
		if !strings.HasPrefix(pattern, "/") {
			return nil, fmt.Errorf("line %d: unsupported mux pattern %q", i+1, pattern)
		}
		entries = append(entries, RouteEntry{Method: method, Path: pattern, Face: classifyFace(handlerExpr), expr: handlerExpr})
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("no mux.HandleFunc registrations found — the scrape pattern no longer matches the API server source")
	}
	return entries, nil
}

// classifyFace names the auth surface a registration sits behind, read
// straight from the wrapper expression on the mux line. A bare handler
// reference says "public" here — several faces enforce their guard inside
// the handler instead, which resolveFaces refines from the definition.
func classifyFace(handlerExpr string) string {
	switch {
	case strings.Contains(handlerExpr, "withAdmin("):
		return "admin"
	case strings.Contains(handlerExpr, "withApp("):
		if m := scopeName.FindStringSubmatch(handlerExpr); m != nil {
			return "app:" + strings.ToLower(m[1])
		}
		return "app"
	case strings.Contains(handlerExpr, "withAuth("):
		return "auth"
	default:
		return "public"
	}
}

// resolveFaces refines the face of bare handler references by reading the
// handler's definition: the app face enforces scopes inside the handler
// (withAppScope), and core/auth endpoints gate themselves on the JWT.
// dirs are the packages to search (the api package plus core/auth).
func resolveFaces(entries []RouteEntry, dirs []string) error {
	var sources []string
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			return err
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			sources = append(sources, string(src))
		}
	}
	r := &faceResolver{sources: strings.Join(sources, "\n")}
	for i := range entries {
		if entries[i].Face != "public" {
			continue
		}
		name := handlerFuncName(entries[i].expr)
		if name == "" {
			continue
		}
		entries[i].Face = r.resolve(name, 0, map[string]bool{})
	}
	return nil
}

// faceResolver walks a bounded delegation chain: some handlers are
// one-line forwarders to a shared guard (the policy PUT family funnels
// into putAppPolicies, which owns the withAppScope check), so a plain
// body read would mislabel them as public.
type faceResolver struct {
	sources string
}

const maxResolveDepth = 3

func (r *faceResolver) resolve(name string, depth int, visited map[string]bool) string {
	if visited[name] || depth > maxResolveDepth {
		return "public"
	}
	visited[name] = true
	body, ok := findFuncBody(r.sources, name)
	if !ok {
		return "public"
	}
	if face := classifyFromBody(body); face != "public" {
		return face
	}
	for _, callee := range calleeNames(body) {
		if face := r.resolve(callee, depth+1, visited); face != "public" {
			return face
		}
	}
	return "public"
}

var calleeCall = regexp.MustCompile(`\bs\.(\w+)\(`)

// calleeNames lists the sibling methods a body calls, in source order.
func calleeNames(body string) []string {
	found := calleeCall.FindAllStringSubmatch(body, -1)
	names := make([]string, 0, len(found))
	for _, m := range found {
		names = append(names, m[1])
	}
	return names
}

// handlerFuncName extracts the method name from a mux handler expression:
// "s.handleAppDispatch", "s.handler.HandleFeed", "s.auth.HandleLogin".
func handlerFuncName(expr string) string {
	idx := strings.LastIndex(expr, ".")
	if idx < 0 || idx == len(expr)-1 {
		return ""
	}
	name := strings.TrimSpace(expr[idx+1:])
	if !regexp.MustCompile(`^\w+$`).MatchString(name) {
		return ""
	}
	return name
}

// findFuncBody returns the text of the named method's definition, from its
// signature to the next top-level func. Auth checks run at handler entry,
// so the truncated view is exactly the part that matters.
func findFuncBody(src, name string) (string, bool) {
	re := regexp.MustCompile(`(?m)^func\s+\(\w+\s+\*?\w+\)\s+` + regexp.QuoteMeta(name) + `\(`)
	loc := re.FindStringIndex(src)
	if loc == nil {
		return "", false
	}
	if body, _, found := strings.Cut(src[loc[1]:], "\nfunc "); found {
		return body, true
	}
	return src[loc[1]:], true
}

// classifyFromBody reads the auth guard out of a handler body, in the
// priority the API actually resolves it: app scope, admin, dashboard
// auth, bare JWT requirement, otherwise genuinely open.
func classifyFromBody(body string) string {
	switch {
	case strings.Contains(body, "withAppScope("):
		if m := scopeName.FindStringSubmatch(body); m != nil {
			return "app:" + strings.ToLower(m[1])
		}
		return "app"
	case strings.Contains(body, "withAdmin("):
		return "admin"
	case strings.Contains(body, "withAuth("):
		return "auth"
	case strings.Contains(body, "getJWTToken("):
		return "jwt"
	default:
		return "public"
	}
}

// gatewayRoute is one route stanza parsed back out of the rendered APISIX
// config — the template stays the single source of truth for what the
// gateway routes, and the coverage check reads it back from the rendered
// output rather than from a second copy in Go.
type gatewayRoute struct {
	ID   string
	URIs []string
}

// covers reports whether this route serves a request path. APISIX treats
// a trailing "*" as a prefix wildcard; anything else is exact.
func (g gatewayRoute) covers(path string) bool {
	for _, uri := range g.URIs {
		if prefix, wild := strings.CutSuffix(uri, "*"); wild {
			if strings.HasPrefix(path, prefix) {
				return true
			}
			continue
		}
		if uri == path {
			return true
		}
	}
	return false
}

const (
	upstreamPlaceholder = "{{HERALD_UPSTREAM}}"
	hostsPlaceholder    = "{{HERALD_SERVER_NAME_HOSTS}}"
)

// renderVars carries the values derived from herald's config.
type renderVars struct {
	Upstream  string // herald serve as host:port
	HostsYAML string // hosts block for the public domain, or "" when unset
}

// renderTemplate substitutes the placeholders. The hosts line is replaced
// as a whole line — with the hosts block when a public domain is set, or
// dropped entirely when it is not (the routes then match any Host).
func renderTemplate(tmpl string, vars renderVars) (string, error) {
	if !strings.Contains(tmpl, upstreamPlaceholder) || !strings.Contains(tmpl, hostsPlaceholder) {
		return "", fmt.Errorf("template is missing %s or %s", upstreamPlaceholder, hostsPlaceholder)
	}
	var b strings.Builder
	for _, line := range strings.Split(tmpl, "\n") {
		switch {
		case strings.Contains(line, upstreamPlaceholder):
			line = strings.ReplaceAll(line, upstreamPlaceholder, vars.Upstream)
		case strings.TrimSpace(line) == hostsPlaceholder:
			if vars.HostsYAML == "" {
				continue
			}
			line = vars.HostsYAML
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	out := b.String()
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") && strings.Contains(line, "{{") {
			return "", fmt.Errorf("rendered config carries an unsubstituted placeholder: %q", trimmed)
		}
	}
	return out, nil
}

// heraldConfig is the slice of config.yaml the renderer needs. Parsing it
// here (rather than through config.Load) keeps the tool runnable on any
// config file, including ones whose secrets the environment cannot
// resolve in the current shell.
type heraldConfig struct {
	Server struct {
		Addr          string `yaml:"addr"`
		PublicBaseURL string `yaml:"public_base_url"`
	} `yaml:"server"`
}

// renderVarsFromConfig derives the template values: the upstream node from
// the bind address, and the hosts block from the public domain's host.
func renderVarsFromConfig(cfg heraldConfig) (renderVars, error) {
	host, port, err := net.SplitHostPort(cfg.Server.Addr)
	if err != nil || port == "" {
		return renderVars{}, fmt.Errorf("server.addr %q must carry a port to name the gateway upstream", cfg.Server.Addr)
	}
	if host == "" {
		host = "127.0.0.1"
	}
	vars := renderVars{Upstream: net.JoinHostPort(host, port)}
	if cfg.Server.PublicBaseURL != "" {
		u, err := url.Parse(cfg.Server.PublicBaseURL)
		if err != nil || u.Host == "" {
			return renderVars{}, fmt.Errorf("server.public_base_url %q is not an absolute URL", cfg.Server.PublicBaseURL)
		}
		vars.HostsYAML = "    hosts:\n      - \"" + u.Host + "\""
	}
	return vars, nil
}

// routeTable renders the gateway route table as markdown: every herald
// HTTP face, the auth surface guarding it, and the gateway route carrying
// it. The always-on coverage check fails when a registered path is served
// by no gateway route — that combination would 404 at the gateway while
// working on the bind address, the worst kind of deployment drift.
func routeTable(entries []RouteEntry, routes []gatewayRoute) (string, error) {
	var b strings.Builder
	b.WriteString("# Herald gateway route table (generated by tools/apisixgen)\n\n")
	b.WriteString("Every HTTP face `heraldd serve` registers, the auth surface that guards it, and the gateway route that carries it. Source: `api/server.go` plus the rendered APISIX sample (APP-M1-09).\n\n")
	b.WriteString("Face vocabulary: `auth` = dashboard JWT/API-key middleware; `admin` = admin-role middleware; `app:<scope>` = app token with trigger/query/config scope (the APP-M1-10 quota applies here); `jwt` = endpoint-gated JWT (token refresh / session read); `public` = open at the gateway too — feeds carry their token in the path and callbacks carry their platform signature.\n\n")
	b.WriteString("| Method | Path | Face | Gateway route |\n|---|---|---|---|\n")
	uncovered := 0
	perRoute := make(map[string]int, len(routes))
	for _, e := range entries {
		carrier := ""
		for _, g := range routes {
			if g.covers(e.Path) {
				carrier = g.ID
				break
			}
		}
		if carrier == "" {
			uncovered++
			carrier = "**UNCOVERED**"
		} else {
			perRoute[carrier]++
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s |\n", e.Method, e.Path, e.Face, carrier)
	}
	summary := fmt.Sprintf("\n%d registered paths on %d gateway routes; uncovered paths: %d.\n", len(entries), len(routes), uncovered)
	if uncovered > 0 {
		return b.String(), fmt.Errorf("%s%d registered path(s) are served by no gateway route — extend docs/deploy/apisix/apisix.yaml.template before exposing the gateway", summary, uncovered)
	}
	b.WriteString(summary)
	b.WriteString("\nThe websocket management channel (worker control plane) is intentionally not routed through the gateway: it stays on its own bind with `websocket.auth_token`.\n")
	return b.String(), nil
}
