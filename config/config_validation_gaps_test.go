package config

import (
	"strings"
	"testing"
)

// Refusal arms of the APP-M1 validation blocks: a registration mode
// outside the design vocabulary and the public_base_url shapes that only
// fail inside the URL parser or on the missing host.

func TestValidateRegistrationModeRefusesUnknownValues(t *testing.T) {
	cfg := validPublicBaseURLConfig(t)
	cfg.AppPlatform.Registration = "invite-only"
	if err := cfg.Validate(); err == nil {
		t.Fatal("an unknown registration mode must refuse to start")
	}
	// Both design modes stay accepted.
	for _, mode := range []string{"", "open", "approval"} {
		cfg.AppPlatform.Registration = mode
		if err := cfg.Validate(); err != nil {
			t.Errorf("registration %q: %v", mode, err)
		}
	}
}

func TestValidatePublicBaseURLRefusalArms(t *testing.T) {
	t.Run("control characters fail the URL parser", func(t *testing.T) {
		if err := validatePublicBaseURL("https://notify.example.com/\x7f"); err == nil {
			t.Fatal("a control character must fail the URL parse, not publish garbage")
		}
	})
	t.Run("scheme without a host refuses", func(t *testing.T) {
		if err := validatePublicBaseURL("https:///only/a/path"); err == nil {
			t.Fatal("an origin-less URL names no host to publish")
		}
		cfg := validPublicBaseURLConfig(t)
		cfg.Server.PublicBaseURL = "https:///only/a/path"
		if err := cfg.Validate(); err == nil {
			t.Fatal("Validate must carry the public_base_url refusal")
		}
	})
}

// APP-M5-03: the brief section parses with its defaults and refuses a
// negative interval — the schedule string itself validates at assembly
// (digest precedent: parse errors refuse to start there, not in Validate).
func TestBriefConfigDefaultsAndNegativeInterval(t *testing.T) {
	path := writeConfigFile(t, "server:\n  addr: \":9090\"\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Brief.Enabled {
		t.Error("brief must default to disabled")
	}
	if cfg.Brief.Schedule != "" || cfg.Brief.Location != "" || cfg.Brief.Interval != 0 {
		t.Errorf("brief zero value drifted: %+v", cfg.Brief)
	}

	// The negative-interval refusal rides a config that is otherwise
	// valid (the minimal yaml fails Validate on unrelated websocket
	// auth rules).
	path = writeConfigFile(t, "brief:\n  enabled: true\n  schedule: \"daily 09:00\"\n  interval: -5s\n")
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	valid := validPublicBaseURLConfig(t)
	valid.Brief = loaded.Brief
	err = valid.Validate()
	if err == nil || !strings.Contains(err.Error(), "brief.interval") {
		t.Fatalf("negative interval: %v", err)
	}
}
