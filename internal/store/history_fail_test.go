package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Storage-fault coverage for the history retention face (APP-M3-02): the
// daily job keeps running past a wedged table, every storage arm surfaces
// as an error instead of a silent zero, and the cleaner lifecycle (double
// start, tick-fired pass, failed pass) behaves as documented.

func TestCleanupExpiredHistoryContinuesPastAFailedTable(t *testing.T) {
	boom := errors.New("history table wedged")
	// The table passes hit the DELETE fault: each arm is logged and the
	// pass reports the deliveries error with all stats at zero. The
	// brief-ledger pass after them stays scripted (empty batch +
	// watermark).
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom), stepFail(boom), scriptedStep{}, scriptedStep{})
	stats, err := db.CleanupExpiredHistory(7)
	if !errors.Is(err, boom) {
		t.Fatalf("expected the wedged-table error, got %v", err)
	}
	if stats.Events != 0 || stats.Deliveries != 0 {
		t.Fatalf("stats must stay zero when nothing landed: %+v", stats)
	}
}

func TestCleanupExpiredHistorySurfacesRowCountFaults(t *testing.T) {
	boom := errors.New("rows affected refused")
	db, _ := scriptDB(t, DialectSQLite,
		stepResultErr(boom), stepResultErr(boom), scriptedStep{}, scriptedStep{})
	if _, err := db.CleanupExpiredHistory(7); !errors.Is(err, boom) {
		t.Fatalf("expected the row-count error, got %v", err)
	}
}

func TestCleanupExpiredHistorySurfacesWatermarkFaults(t *testing.T) {
	boom := errors.New("cleanup_state unwritable")
	// One short DELETE batch per table (0 < cap ends the loop), then the
	// watermark upsert fails: the pass reports it instead of a silent
	// success, and the other table still gets its pass.
	db, _ := scriptDB(t, DialectSQLite,
		scriptedStep{}, stepFail(boom),
		scriptedStep{}, stepFail(boom),
		scriptedStep{}, scriptedStep{},
	)
	stats, err := db.CleanupExpiredHistory(7)
	if !errors.Is(err, boom) {
		t.Fatalf("expected the watermark error, got %v", err)
	}
	// The deletes themselves landed.
	if stats.Events != 0 || stats.Deliveries != 0 {
		t.Fatalf("zero-row deletes must still report zero: %+v", stats)
	}
}

func TestCleanupStateSurfacesUndecodableWatermark(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepRows(row1("not-a-timestamp")))
	if _, err := db.CleanupState(eventsTable); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected a decode error, got %v", err)
	}
}

func TestNewHistoryCleanerDefaultsRetention(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	for _, in := range []int{0, -5} {
		if c := NewHistoryCleaner(db, in); c.retentionDays != DefaultRetentionDays {
			t.Fatalf("retention %d for input %d, want the default %d", c.retentionDays, in, DefaultRetentionDays)
		}
	}
}

func TestHistoryCleanerLifecycle(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	c := NewHistoryCleaner(db, 1)
	c.interval = 5 * time.Millisecond // drive the tick arm without waiting a day
	c.Start()
	c.Start() // double-start is a no-op, not a second goroutine

	// The start pass records the watermark; afterwards the short interval
	// fires the tick arm repeatedly.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := db.CleanupState(eventsTable); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the cleaner never recorded a pass")
		}
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if err := c.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestHistoryCleanerLogsAFailedPass(t *testing.T) {
	boom := errors.New("store wedged")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom), stepFail(boom), scriptedStep{}, scriptedStep{})
	c := &HistoryCleaner{db: db, retentionDays: 7, interval: time.Hour, stop: make(chan struct{})}

	// Failure is logged, not fatal — and not a panic.
	c.pass()
}
