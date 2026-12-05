package main

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/cuihairu/herald/config"
	"github.com/cuihairu/herald/core/appratelimit"
)

// APP-M1-10: the shipped binary wires the app_rate_limit section into the
// assembled server. The cases run the real assembly: an enabled section
// with a dead backend must answer before the process starts (fail-fast),
// a live backend and a disabled section both assemble.

func TestAssembleServeAppRateLimit(t *testing.T) {
	deadAddr := "127.0.0.1:59999"

	for _, tc := range []struct {
		name    string
		cfg     *config.Config
		wantErr bool
	}{
		{
			// A live Redis (miniredis stands in for it): the section
			// assembles and the closer runs with the shutdown chain.
			name: "enabled section with a live backend assembles",
			cfg: func() *config.Config {
				mr := miniredis.RunT(t)
				cfg := &config.Config{}
				cfg.AppRateLimit = appratelimit.Config{
					Enabled: true,
					Addr:    mr.Addr(),
				}
				return cfg
			}(),
		},
		{
			// A dead backend is a startup refusal, not a first-request
			// 503 surprise.
			name: "enabled section with a dead backend refuses to start",
			cfg: func() *config.Config {
				cfg := &config.Config{}
				cfg.AppRateLimit = appratelimit.Config{
					Enabled: true,
					Addr:    deadAddr,
				}
				return cfg
			}(),
			wantErr: true,
		},
		{
			// The shipped default: the section stays zero and the face
			// is unthrottled — no Redis contact at all.
			name:    "disabled section assembles without touching Redis",
			cfg:     &config.Config{},
			wantErr: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, err := assembleServe(tc.cfg)
			if deps != nil {
				t.Cleanup(deps.closeAll)
			}
			if tc.wantErr != (err != nil) {
				t.Fatalf("assembleServe error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
