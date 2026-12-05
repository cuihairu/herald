package store

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/cuihairu/herald/internal/logger"
)

// History retention (APP-M3-02, design §3.1): app_events and
// app_deliveries keep a bounded window — rows whose history stamp falls
// behind the retention horizon are deleted by a daily background job in
// bounded batches, never one unbounded DELETE. Both dialects run the same
// loop through the placeholder seam; only the connection differs.
const (
	// DefaultRetentionDays is the design-decided retention horizon.
	DefaultRetentionDays = 7
	// cleanupBatchSize bounds one DELETE statement; the loop repeats
	// until a batch comes back short.
	cleanupBatchSize = 5000
	// defaultCleanupInterval is the daily schedule of the cleanup job.
	defaultCleanupInterval = 24 * time.Hour
)

// History cleanup faces: table name → the stamp the retention horizon
// keys on. app_events ages on created_at; app_deliveries ages on
// updated_at, the terminal stamp — a snapshot persisted late (the async
// writer flushing after downtime) still carries the old stamp and so is
// cleaned on the next pass, which is the delayed-write semantics the
// design pins.
const (
	eventsTable     = "app_events"
	deliveriesTable = "app_deliveries"
	briefsTable     = "app_briefs"
)

// HistoryCleanupStats reports one cleanup pass.
type HistoryCleanupStats struct {
	Events     int64     `json:"events"`
	Deliveries int64     `json:"deliveries"`
	Briefs     int64     `json:"briefs"`
	StartedAt  time.Time `json:"started_at"`
}

// cleanupBatchSQL deletes one bounded batch through the pk-in-subselect
// shape — portable DELETE-side LIMIT without dialect-specific syntax.
// The subselect is driven by the created_at/updated_at indexes the
// migrations add for exactly this scan.
const cleanupBatchSQL = `DELETE FROM %s WHERE id IN (SELECT id FROM %s WHERE %s < ? LIMIT ?)`

// upsertCleanupState records the per-table watermark after a pass: an
// interrupted run resumes by rerunning the age predicate (deletion is
// idempotent), and the watermark tells observers the last completed pass.
const upsertCleanupState = `INSERT INTO cleanup_state (table_name, last_run_at)
	VALUES (?, ?)
	ON CONFLICT(table_name) DO UPDATE SET last_run_at = excluded.last_run_at`

// CleanupExpiredHistory deletes history rows older than retentionDays and
// records the cleanup_state watermark per table. Per-table failures are
// returned together with the stats of what did land: a wedged table must
// not block the other one's pass.
func (db *DB) CleanupExpiredHistory(retentionDays int) (HistoryCleanupStats, error) {
	if retentionDays <= 0 {
		retentionDays = DefaultRetentionDays
	}
	stats := HistoryCleanupStats{StartedAt: time.Now()}
	cutoff := stats.StartedAt.Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()

	var firstErr error
	var err error
	stats.Events, err = db.cleanupTable(eventsTable, "created_at", cutoff, cleanupBatchSize)
	if err != nil {
		logger.Error("history cleanup failed", "table", eventsTable, "error", err)
		firstErr = err
	}
	stats.Deliveries, err = db.cleanupTable(deliveriesTable, "updated_at", cutoff, cleanupBatchSize)
	if err != nil {
		logger.Error("history cleanup failed", "table", deliveriesTable, "error", err)
		if firstErr == nil {
			firstErr = err
		}
	}
	// The brief ledger (APP-M5-02) ages on window_until — a row lives as
	// long as the stats window it summarizes, then goes with them.
	stats.Briefs, err = db.cleanupTable(briefsTable, "window_until", cutoff, cleanupBatchSize)
	if err != nil {
		logger.Error("history cleanup failed", "table", briefsTable, "error", err)
		if firstErr == nil {
			firstErr = err
		}
	}
	return stats, firstErr
}

// cleanupTable runs the bounded DELETE loop for one table and stamps the
// watermark. The loop ends when a batch removes fewer rows than the cap —
// the subselect re-evaluates the age predicate every round, so leftover
// rows land on the next pass and a rerun is always safe. batchSize is a
// parameter so the loop itself is testable without 5000 fixture rows.
func (db *DB) cleanupTable(table, stampCol string, cutoff, batchSize int64) (int64, error) {
	q := fmt.Sprintf(cleanupBatchSQL, table, table, stampCol)
	var total int64
	for {
		res, err := db.exec(q, cutoff, batchSize)
		if err != nil {
			return total, fmt.Errorf("store: cleanup %s: %w", table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("store: cleanup %s: rows affected: %w", table, err)
		}
		total += n
		if n < batchSize {
			break
		}
	}
	if _, err := db.exec(upsertCleanupState, table, time.Now().Unix()); err != nil {
		return total, fmt.Errorf("store: cleanup %s: watermark: %w", table, err)
	}
	return total, nil
}

// CleanupState reads the recorded last_run_at of one table's watermark.
// ErrNotFound says the table has never completed a pass.
func (db *DB) CleanupState(table string) (time.Time, error) {
	row := db.queryRow(`SELECT last_run_at FROM cleanup_state WHERE table_name = ?`, table)
	var ts int64
	if err := row.Scan(&ts); err != nil {
		if err == sql.ErrNoRows {
			return time.Time{}, ErrNotFound
		}
		return time.Time{}, fmt.Errorf("store: cleanup state %s: %w", table, err)
	}
	return time.Unix(ts, 0), nil
}

// HistoryCleaner runs CleanupExpiredHistory on one background goroutine:
// once at start (a restart after downtime reaps the accumulated backlog)
// and then on the daily interval. Start is a no-op without a positive
// retention; Stop waits for the in-flight pass.
type HistoryCleaner struct {
	db            *DB
	retentionDays int
	interval      time.Duration

	wg       sync.WaitGroup
	stopOnce sync.Once
	stop     chan struct{}
	startMu  sync.Mutex
	started  bool
}

// NewHistoryCleaner builds the daily job over db. retentionDays <= 0
// falls back to DefaultRetentionDays.
func NewHistoryCleaner(db *DB, retentionDays int) *HistoryCleaner {
	if retentionDays <= 0 {
		retentionDays = DefaultRetentionDays
	}
	return &HistoryCleaner{
		db:            db,
		retentionDays: retentionDays,
		interval:      defaultCleanupInterval,
		stop:          make(chan struct{}),
	}
}

// Start launches the cleaner goroutine. Double-start is a no-op.
func (c *HistoryCleaner) Start() {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.started {
		return
	}
	c.started = true
	c.wg.Add(1)
	go c.run()
}

// run is the daily loop: an immediate first pass, then one per tick.
func (c *HistoryCleaner) run() {
	defer c.wg.Done()
	c.pass()
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.pass()
		case <-c.stop:
			return
		}
	}
}

// pass runs one cleanup. Failure is logged, not fatal — the next tick
// reruns the same idempotent predicate.
func (c *HistoryCleaner) pass() {
	stats, err := c.db.CleanupExpiredHistory(c.retentionDays)
	if err != nil {
		logger.Error("history cleanup pass failed", "retention_days", c.retentionDays, "error", err)
		return
	}
	logger.Info("history cleanup pass", "retention_days", c.retentionDays,
		"events", stats.Events, "deliveries", stats.Deliveries)
}

// Close stops the cleaner and waits for the in-flight pass, bounded by
// ctx: a wedged store returns ctx's error, not a hang.
func (c *HistoryCleaner) Close(ctx context.Context) error {
	c.stopOnce.Do(func() { close(c.stop) })
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
