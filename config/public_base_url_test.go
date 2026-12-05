package config

import "testing"

// validPublicBaseURLConfig is the Validate() baseline the server checks are
// added to: Default() plus the loopback binds and credentials TestValidate
// uses, so a public_base_url failure cannot be shadowed by an unrelated
// refusal.
func validPublicBaseURLConfig(t *testing.T) *Config {
	t.Helper()
	cfg := Default()
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.WebSocket.Addr = "127.0.0.1:8081"
	cfg.Auth.Enabled = true
	cfg.Auth.APIKeys["admin"] = "secret"
	return cfg
}

// APP-M1-09: server.public_base_url names the gateway front of this
// instance. Public URLs are built by appending fixed paths to it, so only
// a bare absolute http(s) origin validates — everything else refuses to
// start rather than publishing a corrupted address.
func TestValidatePublicBaseURL(t *testing.T) {
	t.Run("zero value keeps the relative-URL behavior", func(t *testing.T) {
		cfg := validPublicBaseURLConfig(t)
		if cfg.Server.PublicBaseURL != "" {
			t.Fatalf("Default() public_base_url = %q, want empty", cfg.Server.PublicBaseURL)
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("bare http and https origins are accepted", func(t *testing.T) {
		for _, raw := range []string{
			"https://notify.example.com",
			"https://notify.example.com/",
			"http://127.0.0.1:8080",
			"https://gateway.internal:8443",
		} {
			cfg := validPublicBaseURLConfig(t)
			cfg.Server.PublicBaseURL = raw
			if err := cfg.Validate(); err != nil {
				t.Errorf("%q: expected no error, got %v", raw, err)
			}
		}
	})

	t.Run("anything beyond the origin is refused", func(t *testing.T) {
		for _, raw := range []string{
			"https://notify.example.com/base",      // path leaks into joins
			"https://notify.example.com/?a=b",      // query
			"https://notify.example.com/#frag",     // fragment
			"user:pass@notify.example.com",         // no scheme
			"ftp://notify.example.com",             // wrong scheme
			"https://user:pass@notify.example.com", // userinfo
			"//notify.example.com",                 // protocol-relative
			"not a url at all",                     // not a URL
		} {
			cfg := validPublicBaseURLConfig(t)
			cfg.Server.PublicBaseURL = raw
			if err := cfg.Validate(); err == nil {
				t.Errorf("%q: expected an error, got none", raw)
			}
		}
	})

	t.Run("an unresolved reference is refused", func(t *testing.T) {
		t.Setenv("HERALD_PUBLIC_BASE_URL", "")
		cfg := validPublicBaseURLConfig(t)
		cfg.Server.PublicBaseURL = "$HERALD_PUBLIC_BASE_URL"
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected an error for an unresolved server.public_base_url")
		}
	})
}

func TestExpandEnvPublicBaseURL(t *testing.T) {
	t.Setenv("HERALD_PUBLIC_BASE_URL", "https://notify.example.com")
	cfg := validPublicBaseURLConfig(t)
	cfg.Server.PublicBaseURL = "$HERALD_PUBLIC_BASE_URL"
	cfg.ExpandEnv()
	if cfg.Server.PublicBaseURL != "https://notify.example.com" {
		t.Fatalf("server.public_base_url not expanded: %q", cfg.Server.PublicBaseURL)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("expanded config should validate, got %v", err)
	}
}
