package brief

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// recordingCollector records what the loop asked for and fails on cue.
type recordingCollector struct {
	mu         sync.Mutex
	apps       []AppRef
	appsErr    error
	collectErr map[string]error
	calls      int
}

func (r *recordingCollector) Apps() ([]AppRef, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.appsErr != nil {
		return nil, r.appsErr
	}
	return r.apps, nil
}

func (r *recordingCollector) Collect(app AppRef, win Window, prev *Window) (Snapshot, error) {
	r.mu.Lock()
	r.calls++
	err := r.collectErr[app.AppID]
	r.mu.Unlock()
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{App: app, Win: win, Prev: &Prev{Win: *prev, Total: 1}}, nil
}

func (r *recordingCollector) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *recordingCollector) failApps(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appsErr = err
}

// The exported Loop with the real clock: one window, one send per
// target, stamps the mode, goes quiet until the window rolls.
func TestLoopEmitsEachTargetOncePerWindow(t *testing.T) {
	c := &recordingCollector{apps: []AppRef{{AppID: "her_a", DisplayName: "A"}, {AppID: "her_b", DisplayName: "B"}}}
	spec, err := ParseDaily("09:00", time.UTC)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	sends := make(chan Snapshot, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Loop(ctx, c, spec, 5*time.Millisecond, func(s Snapshot) { sends <- s })
		close(done)
	}()
	first := <-sends
	second := <-sends
	cancel()
	<-done
	if first.App.AppID == second.App.AppID {
		t.Fatalf("same target twice: %s", first.App.AppID)
	}
	if first.Mode != Daily {
		t.Fatalf("mode not stamped: %+v", first.Mode)
	}
	_, wantEnd := spec.Window(time.Now())
	if !first.Win.Until.Equal(wantEnd) {
		t.Fatalf("window: got %s, want %s", first.Win.Until, wantEnd)
	}
	if len(sends) != 0 {
		t.Fatalf("same window re-emitted: %d extra sends", len(sends))
	}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// The injected clock makes the window roll deterministic: emit on the
// first tick, stay silent while the window is the same, emit again
// once the schedule has flipped past a new boundary, and skip a target
// whose aggregation fails without muting the rest.
func TestLoopWindowAdvanceAndFaultArms(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, time.December, 6, 10, 0, 0, 0, time.UTC)}
	c := &recordingCollector{
		apps:       []AppRef{{AppID: "her_a"}, {AppID: "her_b"}, {AppID: "her_c"}},
		collectErr: map[string]error{"her_c": errBoom},
	}
	spec, err := ParseDaily("09:00", time.UTC)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	sends := make(chan Snapshot, 16)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		loop(ctx, c, spec, time.Millisecond, func(s Snapshot) { sends <- s }, clock.Now)
		close(done)
	}()

	// First tick: the most recent closed window, for a and b — c fails
	// alone and stays mute.
	base := Window{
		Since: time.Date(2026, time.December, 5, 9, 0, 0, 0, time.UTC),
		Until: time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC),
	}
	first := <-sends
	second := <-sends
	if first.App.AppID != "her_a" || second.App.AppID != "her_b" {
		t.Fatalf("order: %s then %s", first.App.AppID, second.App.AppID)
	}
	if first.Win != base {
		t.Fatalf("first window: %+v", first.Win)
	}
	if first.Prev == nil || !first.Prev.Win.Until.Equal(base.Since) {
		t.Fatalf("comparator window: %+v", first.Prev)
	}

	// Same window, later instant: ticks keep firing, nothing re-emits.
	clock.Set(base.Until.Add(30 * time.Minute))
	select {
	case s := <-sends:
		t.Fatalf("same window re-emitted: %+v", s)
	case <-time.After(30 * time.Millisecond):
	}

	// Next day past the flip: the window rolls and both targets brief.
	clock.Set(base.Until.Add(27 * time.Hour))
	next := <-sends
	<-sends
	if next.Win != (Window{
		Since: base.Until,
		Until: base.Until.Add(24 * time.Hour),
	}) {
		t.Fatalf("rolled window: %+v", next.Win)
	}
	cancel()
	<-done
	// a and b were collected once per window; c was attempted too and
	// never sent.
	if c.count() != 6 {
		t.Fatalf("collect calls: %d", c.count())
	}
}

// A target-listing failure skips the whole cycle; the next tick with a
// healthy listing and a fresh window briefs normally.
func TestLoopAppsErrorSkipsCycle(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, time.December, 6, 10, 0, 0, 0, time.UTC)}
	c := &recordingCollector{apps: []AppRef{{AppID: "her_a"}}}
	c.failApps(errBoom)
	spec, err := ParseDaily("09:00", time.UTC)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	sends := make(chan Snapshot, 4)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		loop(ctx, c, spec, time.Millisecond, func(s Snapshot) { sends <- s }, clock.Now)
		close(done)
	}()

	// Every tick while the listing fails: silence.
	select {
	case s := <-sends:
		t.Fatalf("briefed despite listing failure: %+v", s)
	case <-time.After(30 * time.Millisecond):
	}

	// Listing recovers on a fresh window: the briefing goes out.
	c.failApps(nil)
	clock.Set(time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC))
	got := <-sends
	if got.App.AppID != "her_a" {
		t.Fatalf("recovered send: %+v", got)
	}
	cancel()
	<-done
}

var errBoom = errors.New("storage offline")
