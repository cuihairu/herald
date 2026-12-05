package main

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cuihairu/herald/config"
	"github.com/cuihairu/herald/core/brief"
	"github.com/cuihairu/herald/core/service"
)

type fakeBriefSender struct {
	err   error
	calls []brief.Snapshot
	locs  []*time.Location
}

func (f *fakeBriefSender) SendBrief(snap brief.Snapshot, loc *time.Location) (service.BriefSendResult, error) {
	f.calls = append(f.calls, snap)
	f.locs = append(f.locs, loc)
	return service.BriefSendResult{Sent: true, Channels: []string{"email:a@x"}}, f.err
}

// TestSendBriefCallbackForwardsAndLogs covers both paths of the brief
// loop's send callback: a successful send rides through with the loop's
// zone, a failed one is logged (not panicked on) so the loop keeps
// delivering later windows.
func TestSendBriefCallbackForwardsAndLogs(t *testing.T) {
	f := &fakeBriefSender{}
	send := sendBrief(f, time.UTC)

	snap := brief.Snapshot{App: brief.AppRef{AppID: "her_x", DisplayName: "订单服务", Owner: "alice"}, Mode: brief.Daily}
	send(snap)
	f.err = errors.New("pipeline down")
	send(snap)

	if len(f.calls) != 2 || f.calls[0].App.AppID != "her_x" {
		t.Fatalf("sender saw %d snapshots, want 2", len(f.calls))
	}
	if f.locs[0] != time.UTC {
		t.Fatalf("loop zone not forwarded: %v", f.locs[0])
	}
}

// APP-M5-03: the briefing loop's pieces assemble behind brief.enabled
// with a store — the schedule defaults to daily 09:00, the zone falls
// back to the digest zone, an explicit zone wins, and an invalid zone or
// schedule refuses to start (digest precedent). Without a store the
// loop stays off: there is nothing to collect from and nothing to
// dedup against.
func TestAssembleServeBriefSchedule(t *testing.T) {
	build := func(dir, name string, briefCfg config.BriefConfig, withStore bool) *config.Config {
		cfg := &config.Config{Server: config.ServerConfig{}, Brief: briefCfg}
		if withStore {
			cfg.Store = config.StoreConfig{DSN: filepath.Join(dir, name)}
		}
		return cfg
	}

	t.Run("enabled with store builds the default schedule in the digest zone", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "brief.db",
			config.BriefConfig{Enabled: true}, true))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.briefSpec == nil || deps.briefSpec.Mode != brief.Daily || deps.briefSpec.Hour != 9 {
			t.Fatalf("default spec: %+v", deps.briefSpec)
		}
		if deps.briefLoc == nil || deps.briefLoc.String() != "Asia/Shanghai" {
			t.Fatalf("zone fallback: %v", deps.briefLoc)
		}
	})

	t.Run("explicit zone and weekly schedule win", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "brief2.db",
			config.BriefConfig{Enabled: true, Schedule: "weekly Sat 08:05", Location: "Asia/Tokyo"}, true))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.briefSpec.Mode != brief.Weekly || deps.briefSpec.Weekday != time.Saturday || deps.briefSpec.Minute != 5 {
			t.Fatalf("weekly spec: %+v", deps.briefSpec)
		}
		if deps.briefLoc == nil || deps.briefLoc.String() != "Asia/Tokyo" {
			t.Fatalf("explicit zone: %v", deps.briefLoc)
		}
	})

	t.Run("enabled without a store keeps the loop off", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "nostore.db",
			config.BriefConfig{Enabled: true}, false))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.briefSpec != nil {
			t.Fatal("no store must mean no brief loop")
		}
		if deps.briefLoc == nil || deps.briefLoc.String() != "Asia/Shanghai" {
			t.Fatalf("zone still resolved for the preview face: %v", deps.briefLoc)
		}
	})

	t.Run("disabled keeps the loop off", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "off.db",
			config.BriefConfig{}, true))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.briefSpec != nil {
			t.Fatal("disabled brief must not build a spec")
		}
	})

	t.Run("invalid schedule refuses to start", func(t *testing.T) {
		deps, err := assembleServe(build(t.TempDir(), "badsched.db",
			config.BriefConfig{Enabled: true, Schedule: "hourly 09:00"}, true))
		if !errors.Is(err, errServeSetup) || deps != nil {
			t.Fatalf("bad schedule: err=%v deps=%v", err, deps != nil)
		}
	})

	t.Run("invalid zone refuses to start", func(t *testing.T) {
		deps, err := assembleServe(build(t.TempDir(), "badzone.db",
			config.BriefConfig{Enabled: true, Location: "Not/AZone"}, true))
		if !errors.Is(err, errServeSetup) || deps != nil {
			t.Fatalf("bad zone: err=%v deps=%v", err, deps != nil)
		}
	})
}
