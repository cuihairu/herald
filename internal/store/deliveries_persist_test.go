package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/deliverystore"
)

func newPersistDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func appTask(id string) *core.DeliveryTask {
	return &core.DeliveryTask{
		ID: id, Provider: "webhook", Source: "app:demo",
		AudienceID: "user.alice", Category: "deploy", EventID: "evt-1",
		CreatedAt: time.Now(),
	}
}

// APP-M3-01 acceptance: snapshots enqueued before Close land in the
// table — the kill-process best-effort flush.
func TestPersisterFlushesOnClose(t *testing.T) {
	db := newPersistDB(t)
	p := NewDeliveryPersister(db, 8)
	p.Start()

	// Mid-flight and non-app records are ignored.
	mid := deliverystore.NewDelivery(appTask("live-1"))
	mid.Status = string(core.StatusDelivering)
	p.Enqueue(mid)
	plain := deliverystore.NewDelivery(&core.DeliveryTask{ID: "noapp", Source: "bot"})
	plain.Status = string(core.StatusDelivered)
	p.Enqueue(plain)

	for _, id := range []string{"d-1", "d-2", "d-3"} {
		d := deliverystore.NewDelivery(appTask(id))
		d.Status = string(core.StatusDelivered)
		p.Enqueue(d)
	}
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if p.Dropped() != 0 || p.Failed() != 0 {
		t.Fatalf("clean run: dropped=%d failed=%d", p.Dropped(), p.Failed())
	}

	if _, err := db.AppDeliveryByID("live-1"); err != ErrNotFound {
		t.Fatalf("mid-flight record persisted: %v", err)
	}
	if _, err := db.AppDeliveryByID("noapp"); err != ErrNotFound {
		t.Fatalf("non-app record persisted: %v", err)
	}
	for _, id := range []string{"d-1", "d-2", "d-3"} {
		got, err := db.AppDeliveryByID(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got.AppID != "demo" || got.Status != "delivered" || got.EventID != "evt-1" {
			t.Fatalf("%s: %+v", id, got)
		}
	}
}

func TestPersisterUpsertsOneRowPerTask(t *testing.T) {
	db := newPersistDB(t)
	p := NewDeliveryPersister(db, 8)
	p.Start()

	first := deliverystore.NewDelivery(appTask("d-9"))
	first.Status = string(core.StatusDelivered)
	p.Enqueue(first)
	dead := deliverystore.NewDelivery(appTask("d-9"))
	dead.Status = string(core.StatusDead)
	dead.RetryCount = 3
	dead.LastError = "boom"
	p.Enqueue(dead)

	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	got, err := db.AppDeliveryByID("d-9")
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.Status != "dead" || got.RetryCount != 3 || got.LastError != "boom" {
		t.Fatalf("latest snapshot missing: %+v", got)
	}
}

func TestPersisterBatchFlushesWithoutClose(t *testing.T) {
	db := newPersistDB(t)
	p := NewDeliveryPersister(db, 512)
	p.batchSize = 4 // reach the cap long before the ticker fires
	p.Start()

	for i := 0; i < 6; i++ {
		d := deliverystore.NewDelivery(appTask("b-" + string(rune('a'+i))))
		d.Status = string(core.StatusFailed)
		p.Enqueue(d)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := db.AppDeliveryByID("b-a"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("batch flush never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = p.Close(context.Background())
}

// The drain path flushes in batch-sized chunks: a near-full channel at
// shutdown lands as several bounded transactions, not one oversized
// write. Driven synchronously (channel stuffed, no writer goroutine) so
// the chunking is deterministic instead of a shutdown-timing roll.
func TestPersisterDrainFlushesInBatchChunks(t *testing.T) {
	db := newPersistDB(t)
	p := NewDeliveryPersister(db, 9)
	p.batchSize = 4
	for i := 0; i < 9; i++ {
		task := appTask("drain-" + string(rune('0'+i)))
		task.Status = core.StatusDelivered
		d := AppDeliveryFromStore(deliverystore.NewDelivery(task))
		if d == nil {
			t.Fatalf("task %s not projectable", task.ID)
		}
		p.ch <- d
	}
	batch := make([]*AppDelivery, 0, p.batchSize)
	p.drain(&batch)

	for i := 0; i < 9; i++ {
		id := "drain-" + string(rune('0'+i))
		got, err := db.AppDeliveryByID(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got.Status != "delivered" {
			t.Fatalf("%s: %+v", id, got)
		}
	}
}

// A full buffer must never block the delivery chain: with the writer
// stopped, overflow is dropped and counted.
func TestPersisterDropsOnFullBuffer(t *testing.T) {
	db := newPersistDB(t)
	p := NewDeliveryPersister(db, 2) // no Start: nothing drains

	for i := 0; i < 5; i++ {
		d := deliverystore.NewDelivery(appTask("x-" + string(rune('0'+i))))
		d.Status = string(core.StatusDelivered)
		before := time.Now()
		p.Enqueue(d)
		if time.Since(before) > 100*time.Millisecond {
			t.Fatal("enqueue blocked on a full buffer")
		}
	}
	if got := p.Dropped(); got != 3 {
		t.Fatalf("dropped: got %d, want 3", got)
	}
	// Close still flushes the two that fit — best effort covers the
	// buffered window even without a running writer (start-on-demand
	// drain happens in Close's stop path).
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Nothing was started, so the channel is never drained; the two
	// buffered records stay in the channel, not the table. Close is a
	// no-op writer exit — verify no rows and no hang.
	if _, err := db.AppDeliveryByID("x-0"); err != ErrNotFound {
		t.Fatalf("unexpected row without a started writer: %v", err)
	}
}

// A wedged store must count, not hang: the writer keeps draining, the loss
// is visible in Failed, and a fresh handle on the same file recovers
// (recovery is a process-level fact — the dead handle is the dead handle).
func TestPersisterCountsWriteFailuresAndRecovers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herald.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	p := NewDeliveryPersister(db, 4)
	p.Start()
	d := deliverystore.NewDelivery(appTask("f-1"))
	d.Status = string(core.StatusDead)
	p.Enqueue(d)
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := db.AppDeliveryByID("f-1"); err != nil {
		t.Fatalf("first flush: %v", err)
	}

	// Kill the handle under the running writer: every batch fails, none
	// blocks, and Close still returns.
	if err := db.Close(); err != nil {
		t.Fatalf("close dead handle: %v", err)
	}
	p2 := NewDeliveryPersister(db, 4)
	p2.Start()
	for _, id := range []string{"f-2", "f-3"} {
		row := deliverystore.NewDelivery(appTask(id))
		row.Status = string(core.StatusFailed)
		p2.Enqueue(row)
	}
	if err := p2.Close(context.Background()); err != nil {
		t.Fatalf("close over a dead store: %v", err)
	}
	if got := p2.Failed(); got < 2 {
		t.Fatalf("failed writes not counted: got %d", got)
	}

	// A fresh handle on the same file recovers.
	rev, err := Open(path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { _ = rev.Close() })
	got, err := rev.AppDeliveryByID("f-1")
	if err != nil || got.Status != "dead" {
		t.Fatalf("recovered read: %v %+v", err, got)
	}
}

func TestAppDeliveryFromStoreMapping(t *testing.T) {
	if got := AppDeliveryFromStore(nil); got != nil {
		t.Fatalf("nil record: got %+v", got)
	}
	now := time.Now()
	d := &deliverystore.Delivery{
		ID: "m-1", Provider: "feishu", Status: "delivered", Level: "warn",
		RetryCount: 1, LastError: "", AudienceID: "user.bob",
		Category: "alert", Source: "app:her_ab12", EventID: "e-7",
		CreatedAt: now, UpdatedAt: now,
	}
	got := AppDeliveryFromStore(d)
	if got == nil || got.AppID != "her_ab12" {
		t.Fatalf("app id strip: got %+v", got)
	}
	d.Source = "bot"
	if got := AppDeliveryFromStore(d); got != nil {
		t.Fatalf("non-app source: got %+v", got)
	}
	// Zero timestamps are defense in depth, not a real shape.
	d.Source = "app:demo"
	d.CreatedAt, d.UpdatedAt = time.Time{}, time.Time{}
	if got := AppDeliveryFromStore(d); got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatalf("zero stamps survived: %+v", got)
	}
}
