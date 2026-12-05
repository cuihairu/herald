package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

func main() {
	configPath := flag.String("config", "config.yaml", "herald config yaml (read: server.addr, server.public_base_url)")
	templatePath := flag.String("template", "docs/deploy/apisix/apisix.yaml.template", "APISIX standalone config template")
	apiServer := flag.String("api-server", "api/server.go", "API server source scanned for mux registrations")
	out := flag.String("out", "", "write the rendered APISIX config here (default: render in memory)")
	routesOut := flag.String("routes", "", "also write the generated route table here")
	flag.Parse()

	if err := run(*configPath, *templatePath, *apiServer, *out, *routesOut, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "apisixgen:", err)
		os.Exit(1)
	}
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func run(configPath, templatePath, apiServer, out, routesOut string, stdout *os.File) error {
	src, err := os.ReadFile(apiServer)
	if err != nil {
		return err
	}
	entries, err := scrapeRoutes(string(src))
	if err != nil {
		return err
	}
	// Bare handler references guard themselves inside the handler body:
	// the app face checks scopes (withAppScope) in api/, the JWT-only
	// endpoints live in core/auth. Search both packages for definitions.
	apiDir := filepath.Dir(apiServer)
	dirs := []string{apiDir}
	if coreAuth := filepath.Join(apiDir, "..", "core", "auth"); dirExists(coreAuth) {
		dirs = append(dirs, coreAuth)
	}
	if err := resolveFaces(entries, dirs); err != nil {
		return err
	}

	cfgRaw, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg heraldConfig
	if err := yaml.Unmarshal(cfgRaw, &cfg); err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	vars, err := renderVarsFromConfig(cfg)
	if err != nil {
		return err
	}

	tmplRaw, err := os.ReadFile(templatePath)
	if err != nil {
		return err
	}
	rendered, err := renderTemplate(string(tmplRaw), vars)
	if err != nil {
		return err
	}
	routes, err := parseGatewayRoutes(rendered)
	if err != nil {
		return err
	}

	table, err := routeTable(entries, routes)
	if err != nil {
		return err
	}

	if out != "" {
		if err := os.WriteFile(out, []byte(rendered), 0o644); err != nil {
			return err
		}
		fmt.Printf("rendered config written to %s\n", out)
	}
	if routesOut != "" {
		if err := os.WriteFile(routesOut, []byte(table), 0o644); err != nil {
			return err
		}
		fmt.Printf("route table written to %s\n", routesOut)
	}
	_, _ = stdout.WriteString(table)
	return nil
}

// parseGatewayRoutes reads the route stanzas back out of the rendered
// APISIX config. Inline upstreams and plugins are ignored — only id and
// uri(s) matter for the coverage check.
func parseGatewayRoutes(rendered string) ([]gatewayRoute, error) {
	var f struct {
		Routes []struct {
			ID   string   `yaml:"id"`
			URI  string   `yaml:"uri"`
			URIs []string `yaml:"uris"`
		} `yaml:"routes"`
	}
	if err := yaml.Unmarshal([]byte(rendered), &f); err != nil {
		return nil, fmt.Errorf("rendered APISIX config is not valid YAML: %w", err)
	}
	if len(f.Routes) == 0 {
		return nil, fmt.Errorf("rendered APISIX config declares no routes")
	}
	out := make([]gatewayRoute, 0, len(f.Routes))
	for _, r := range f.Routes {
		uris := r.URIs
		if r.URI != "" {
			uris = append([]string{r.URI}, uris...)
		}
		if r.ID == "" || len(uris) == 0 {
			return nil, fmt.Errorf("route stanza with id %q carries no uri(s)", r.ID)
		}
		out = append(out, gatewayRoute{ID: r.ID, URIs: uris})
	}
	return out, nil
}
