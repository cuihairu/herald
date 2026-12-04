package deliverystore

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
)

// APP-M3-01: the sink observes the transition into a terminal state —
// once per task, never for mid-flight statuses, and after the store lock
// is released (a sink re-entering the store must not deadlock).
func TestPutFiresSinkOnTerminalTransition(t *testing.T) {
	s := New(100)

	var mu sync.Mutex
	var fired []*Delivery
	s.SetSink(func(d *Delivery) {
		mu.Lock()
		defer mu.Unlock()
		fired = append(fired, d)
	})

	mid := NewDelivery(&core.DeliveryTask{ID: "t1", Provider: "webhook", Source: "app:demo"})
	mid.Status = string(core.StatusDelivering)
	s.Put(mid)
	if got := len(fired); got != 0 {
		t.Fatalf("mid-flight put fired the sink %d times", got)
	}

	done := NewDelivery(&core.DeliveryTask{ID: "t1", Provider: "webhook", Source: "app:demo"})
	done.Status = string(core.StatusDelivered)
	done.CreatedAt = time.Now()
	s.Put(done)
	mu.Lock()
	if len(fired) != 1 || fired[0].ID != "t1" || fired[0].Status != "delivered" {
		mu.Unlock()
		t.Fatalf("terminal put: got %d fires, want one for t1/delivered", len(fired))
	}
	mu.Unlock()

	// A re-settled row is a no-op: the state machine settles once.
	s.Put(done)
	if got := len(fired); got != 1 {
		t.Fatalf("re-settled put fired again (%d total)", got)
	}
}

func TestPutSinkRunsOutsideStoreLock(t *testing.T) {
	s := New(100)
	sinkEntered := make(chan struct{})
	release := make(chan struct{})
	s.SetSink(func(d *Delivery) {
		close(sinkEntered)
		<-release
	})

	done := NewDelivery(&core.DeliveryTask{ID: "t2", Source: "app:demo"})
	done.Status = string(core.StatusFailed)
	go s.Put(done)

	<-sinkEntered
	// While the sink runs, the store lock must be free — a sink that
	// reads the store back (or a concurrent Put) must not deadlock.
	if err := waitLock(s, time.Second); err != nil {
		close(release)
		t.Fatalf("store lock held while sink ran: %v", err)
	}
	close(release)
}

// waitLock polls TryLock until the store write lock is free.
func waitLock(s *Store, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if s.mu.TryLock() {
			s.mu.Unlock()
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("lock still held")
}

func TestIsTerminalStatuses(t *testing.T) {
	terminal := []string{"delivered", "failed", "dead"}
	for _, st := range terminal {
		if !IsTerminal(st) {
			t.Errorf("%q: expected terminal", st)
		}
	}
	mid := []string{"", "accepted", "queued", "delivering", "retrying", "unknown"}
	for _, st := range mid {
		if IsTerminal(st) {
			t.Errorf("%q: expected non-terminal", st)
		}
	}
}

// Enqueue-side contract lives with the persister; here the nil-sink
// default must keep the store fully functional.
func TestPutWithoutSink(t *testing.T) {
	s := New(100)
	done := NewDelivery(&core.DeliveryTask{ID: "t3", Source: "app:demo"})
	done.Status = string(core.StatusDead)
	s.Put(done)
	if _, ok := s.Get("t3"); !ok {
		t.Fatal("row missing without sink")
	}
}
