package store

import (
	"database/sql"
	"testing"
	"time"
)

// APP-M3-02: the history retention cleanup. sqlite legs here; the PG
// counterpart lives in dialect_postgres_test.go. The unit under test is
// the age predicate and its three pinned semantics: the exact expiry
// boundary (rows AT the cutoff survive, `<` is strict), delayed writes
// (a snapshot persisted late still carries its old terminal stamp and is
// cleaned), and resumability (an interrupted batch loop reruns to the
// same end state, watermark stamped after each completed pass).

// insertEvent lands one app_events row with an explicit stamp, bypassing
// the (not yet existing) event writer — the cleanup must not depend on
// who wrote the row.
func insertEvent(t *testing.T, db *DB, id, appID string, createdAt int64) {
	t.Helper()
	if _, err := db.exec(`INSERT INTO app_events (id, app_id, kind, target, urgency, title, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, appID, "probe.kind", "t1", "info", "probe", createdAt); err != nil {
		t.Fatalf("insert event %s: %v", id, err)
	}
}

func eventExists(t *testing.T, db *DB, id string) bool {
	t.Helper()
	var one int
	if err := db.queryRow(`SELECT 1 FROM app_events WHERE id = ?`, id).Scan(&one); err != nil {
		if err == sql.ErrNoRows {
			return false
		}
		t.Fatalf("probe event %s: %v", id, err)
	}
	return true
}

func deliveryExists(t *testing.T, db *DB, id string) bool {
	t.Helper()
	_, err := db.AppDeliveryByID(id)
	if err == nil {
		return true
	}
	if err == ErrNotFound {
		return false
	}
	t.Fatalf("probe delivery %s: %v", id, err)
	return false
}

func TestCleanupExpiredHistoryBoundary(t *testing.T) {
	db, _ := openTempStore(t)

	// The app row satisfies the postgres FK shape; sqlite accepts the
	// insert without the parent, but keeping one fixture for both keeps
	// the legs parallel.
	cutoff := int64(1_700_000_000)
	insertEvent(t, db, "ev_boundary", "her_a", cutoff)   // exactly at the edge
	insertEvent(t, db, "ev_expired", "her_a", cutoff-1)  // one second past it
	insertEvent(t, db, "ev_fresh", "her_a", cutoff+3600) // inside the window

	removed, err := db.cleanupTable(eventsTable, "created_at", cutoff, cleanupBatchSize)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d events, want exactly the one past the edge", removed)
	}
	if !eventExists(t, db, "ev_boundary") {
		t.Error("row at exactly the cutoff was deleted; the predicate must stay strict `<`")
	}
	if eventExists(t, db, "ev_expired") {
		t.Error("row past the cutoff survived cleanup")
	}
	if !eventExists(t, db, "ev_fresh") {
		t.Error("row inside the window was deleted")
	}
}

func TestCleanupExpiredHistoryDelayedWriteAndWatermark(t *testing.T) {
	db, _ := openTempStore(t)

	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour).Unix()
	fresh := now.Add(-24 * time.Hour).Unix()

	// Delayed write: the async persister flushes a terminal snapshot whose
	// terminal moment is 8 days back — the insert happens NOW but the row
	// must age out on the next pass, because the horizon keys on the
	// stored stamp, not the insert wall clock.
	stale := &AppDelivery{ID: "del_stale", AppID: "her_a", Provider: "p", Status: "delivered",
		CreatedAt: time.Unix(old, 0), UpdatedAt: time.Unix(old, 0)}
	live := &AppDelivery{ID: "del_live", AppID: "her_a", Provider: "p", Status: "delivered",
		CreatedAt: time.Unix(fresh, 0), UpdatedAt: time.Unix(fresh, 0)}
	if err := db.SaveAppDeliveries([]*AppDelivery{stale, live}); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}
	insertEvent(t, db, "ev_old", "her_a", old)
	insertEvent(t, db, "ev_new", "her_a", fresh)

	stats, err := db.CleanupExpiredHistory(7)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Events != 1 || stats.Deliveries != 1 {
		t.Fatalf("cleanup removed events=%d deliveries=%d, want 1/1", stats.Events, stats.Deliveries)
	}
	if eventExists(t, db, "ev_old") || deliveryExists(t, db, "del_stale") {
		t.Error("expired rows survived the pass")
	}
	if !eventExists(t, db, "ev_new") || !deliveryExists(t, db, "del_live") {
		t.Error("fresh rows were deleted")
	}

	// Watermark: both faces stamped, readable back, and roughly now.
	for _, table := range []string{eventsTable, deliveriesTable} {
		at, err := db.CleanupState(table)
		if err != nil {
			t.Fatalf("cleanup state %s: %v", table, err)
		}
		if diff := time.Since(at); diff < -time.Minute || diff > time.Minute {
			t.Errorf("watermark %s drifted: %v from now", table, diff)
		}
	}
	if _, err := db.CleanupState("no_such_table"); err != ErrNotFound {
		t.Errorf("unknown table: err=%v, want ErrNotFound", err)
	}
}

func TestCleanupExpiredHistoryDefaultRetention(t *testing.T) {
	db, _ := openTempStore(t)

	// retentionDays <= 0 falls back to the design default of 7 days: a
	// 6-day-old row stays, an 8-day-old row goes.
	now := time.Now()
	insertEvent(t, db, "ev_8d", "her_a", now.Add(-8*24*time.Hour).Unix())
	insertEvent(t, db, "ev_6d", "her_a", now.Add(-6*24*time.Hour).Unix())

	stats, err := db.CleanupExpiredHistory(0)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Events != 1 {
		t.Fatalf("default retention removed %d events, want 1", stats.Events)
	}
	if !eventExists(t, db, "ev_6d") || eventExists(t, db, "ev_8d") {
		t.Error("default retention kept the wrong rows")
	}
}

func TestCleanupTableBatchLoopResumes(t *testing.T) {
	db, _ := openTempStore(t)

	now := time.Now()
	cutoff := now.Add(-7 * 24 * time.Hour).Unix()
	expired := now.Add(-8 * 24 * time.Hour).Unix()
	// Five expired rows against batchSize 2: the loop must keep pulling
	// batches until one comes back short — 2+2+1.
	for i := 0; i < 5; i++ {
		insertEvent(t, db, "ev_batch_"+string(rune('a'+i)), "her_a", expired)
	}

	removed, err := db.cleanupTable(eventsTable, "created_at", cutoff, 2)
	if err != nil {
		t.Fatalf("batched cleanup: %v", err)
	}
	if removed != 5 {
		t.Fatalf("batched cleanup removed %d, want 5", removed)
	}

	// Interrupted-run replay: rerunning the same predicate is a no-op that
	// still stamps the watermark.
	removed, err = db.cleanupTable(eventsTable, "created_at", cutoff, 2)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if removed != 0 {
		t.Fatalf("rerun removed %d rows, want 0", removed)
	}
	at, err := db.CleanupState(eventsTable)
	if err != nil {
		t.Fatalf("watermark after rerun: %v", err)
	}
	if diff := time.Since(at); diff < -time.Minute || diff > time.Minute {
		t.Errorf("watermark not refreshed: %v from now", diff)
	}
}
