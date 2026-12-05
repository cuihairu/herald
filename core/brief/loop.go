package brief

import (
	"context"
	"time"
)

// Loop drives one briefing schedule: every tick it checks whether the
// schedule's latest closed window is newer than the last one it
// handled and, if so, collects and sends one snapshot per briefing
// target (one send call each, in the order Apps returned them). The
// first tick after startup emits the most recent closed window — a
// restart does not skip the window that closed while the process was
// down. Whether that window was already briefed elsewhere (another
// replica, a manual re-trigger) is the sender's ledger to decide
// (APP-M5-02 owns the 不重复投递 requirement); the engine's only state
// is the last window end it emitted itself. now is injected for
// deterministic tests; Loop passes time.Now.
func Loop(ctx context.Context, c Collector, spec Spec, interval time.Duration, send func(Snapshot)) {
	loop(ctx, c, spec, interval, send, time.Now)
}

func loop(ctx context.Context, c Collector, spec Spec, interval time.Duration, send func(Snapshot), now func() time.Time) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			start, end := spec.Window(now())
			if !end.After(last) {
				continue
			}
			apps, err := c.Apps()
			if err != nil {
				// A transient store error skips the cycle; the next
				// tick sees the same window and retries.
				continue
			}
			length := end.Sub(start)
			prev := &Window{Since: start.Add(-length), Until: start}
			win := Window{Since: start, Until: end}
			for _, app := range apps {
				snap, err := c.Collect(app, win, prev)
				if err != nil {
					// One app failing to aggregate must not mute the
					// others; its briefing waits for the next window.
					continue
				}
				snap.Mode = spec.Mode
				send(snap)
			}
			last = end
		}
	}
}
