package queue

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/retry"
)

// contractBackend wires one implementation into the shared semantic suite.
// A new backend (design §2.5 extension contract ②/④) registers its builder
// from init and joins by appending one entry here: it then runs every
// shared leg below.
type contractBackend struct {
	name string
	// newQueue builds a fresh backend for a single leg; the returned queue
	// is closed by cleanup.
	newQueue func(t *testing.T) core.Queue
	// nackRedelivers marks a backend whose retryable Nack hands the popped
	// task back for another delivery (redis consumer groups keep the entry
	// pending until ack). The memory queue is the at-most-once dev option:
	// its pop is final and Nack settles nothing, so no redelivery happens.
	// Both outcomes are part of the contract; which one a backend provides
	// is what the suite pins.
	nackRedelivers bool
}

// contractBackends lists every backend under contract. Keep entries in
// sync with the init registrations in this package.
func contractBackends(t *testing.T) []contractBackend {
	return []contractBackend{
		{
			name: "memory",
			newQueue: func(t *testing.T) core.Queue {
				q, err := NewQueue(&QueueConfig{Type: "memory"})
				if err != nil {
					t.Fatalf("build memory queue: %v", err)
				}
				t.Cleanup(func() { _ = q.Close() })
				return q
			},
		},
		{
			name: "redis",
			newQueue: func(t *testing.T) core.Queue {
				fr := newFakeRedis(t)
				q, err := NewQueue(&QueueConfig{Type: "redis", Redis: RedisConfig{Addr: fr.Addr()}})
				if err != nil {
					t.Fatalf("build redis queue: %v", err)
				}
				t.Cleanup(func() { _ = q.Close() })
				return q
			},
			nackRedelivers: true,
		},
		{
			name: "nats",
			newQueue: func(t *testing.T) core.Queue {
				return newEmbeddedNATS(t).newQueue(t)
			},
			nackRedelivers: true,
		},
	}
}

// TestQueueContract drives the shared semantic legs every backend must
// satisfy (design §2.5 extension contract ④): push/pop round trip, fifo
// order, ack and nack of unknown ids, close idempotence, post-close
// rejection, drain reporting, the nack fate split, and concurrent
// producers/consumers delivering each task exactly once. Backend-specific
// deep paths stay in the per-implementation test files; this suite is the
// cross-backend floor.
func TestQueueContract(t *testing.T) {
	for _, b := range contractBackends(t) {
		b := b
		t.Run(b.name, func(t *testing.T) {
			t.Run("push pop round trip", func(t *testing.T) {
				q := b.newQueue(t)
				task := &core.DeliveryTask{ID: "c-round", Provider: "email"}
				if err := q.Push(context.Background(), task); err != nil {
					t.Fatalf("push: %v", err)
				}
				got, err := q.Pop(context.Background())
				if err != nil {
					t.Fatalf("pop: %v", err)
				}
				if got.ID != task.ID {
					t.Fatalf("pop = %q, want %q", got.ID, task.ID)
				}
				// A delivered task settles without drama: ack is the
				// happy-path outcome for every backend.
				if err := q.Ack(context.Background(), got.ID); err != nil {
					t.Fatalf("ack: %v", err)
				}
			})

			t.Run("preserves fifo order", func(t *testing.T) {
				q := b.newQueue(t)
				for _, id := range []string{"c-1", "c-2", "c-3"} {
					if err := q.Push(context.Background(), &core.DeliveryTask{ID: id, Provider: "email"}); err != nil {
						t.Fatalf("push %s: %v", id, err)
					}
				}
				for _, want := range []string{"c-1", "c-2", "c-3"} {
					got, err := q.Pop(context.Background())
					if err != nil {
						t.Fatalf("pop: %v", err)
					}
					if got.ID != want {
						t.Fatalf("pop = %q, want %q", got.ID, want)
					}
				}
			})

			t.Run("ack and nack of unknown task ids are no-ops", func(t *testing.T) {
				q := b.newQueue(t)
				if err := q.Ack(context.Background(), "c-missing"); err != nil {
					t.Fatalf("ack unknown id: %v", err)
				}
				if err := q.Nack(context.Background(), "c-missing", context.DeadlineExceeded); err != nil {
					t.Fatalf("nack unknown id: %v", err)
				}
			})

			t.Run("close is idempotent and rejects later enqueues", func(t *testing.T) {
				q := b.newQueue(t)
				if err := q.Close(); err != nil {
					t.Fatalf("first close: %v", err)
				}
				if err := q.Close(); err != nil {
					t.Fatalf("second close: %v", err)
				}
				// The delayed-retry path rides the Scheduler capability
				// (design §2.5 extension contract ①); contract backends
				// provide it, and it must honor the close too.
				sched, ok := q.(core.Scheduler)
				if !ok {
					t.Fatalf("backend %q does not implement core.Scheduler", b.name)
				}
				task := &core.DeliveryTask{ID: "c-late", Provider: "email"}
				if err := q.Push(context.Background(), task); !isQueueClosed(err) {
					t.Fatalf("push after close = %v, want ErrQueueClosed", err)
				}
				if err := sched.Schedule(context.Background(), task, 0); !isQueueClosed(err) {
					t.Fatalf("schedule after close = %v, want ErrQueueClosed", err)
				}
			})

			t.Run("drained queue reports an error when the caller gives up", func(t *testing.T) {
				q := b.newQueue(t)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := q.Pop(ctx); err == nil {
					t.Fatal("pop with cancelled context on empty queue = nil error, want one")
				}
			})

			t.Run("terminal nack never redelivers", func(t *testing.T) {
				q := b.newQueue(t)
				task := &core.DeliveryTask{ID: "c-terminal", Provider: "email"}
				if err := q.Push(context.Background(), task); err != nil {
					t.Fatalf("push: %v", err)
				}
				got, err := q.Pop(context.Background())
				if err != nil {
					t.Fatalf("pop: %v", err)
				}
				// ErrMaxRetries means the retry budget was spent: a backend
				// with a requeue path must settle the task instead of
				// looping it; a backend without one already ends here.
				reason := fmt.Errorf("delivery failed: %w", retry.ErrMaxRetries)
				if err := q.Nack(context.Background(), got.ID, reason); err != nil {
					t.Fatalf("terminal nack: %v", err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				if redelivered, err := q.Pop(ctx); err == nil {
					t.Fatalf("terminal nack redelivered task %q", redelivered.ID)
				}
			})

			t.Run("retryable nack fate follows the backend delivery model", func(t *testing.T) {
				q := b.newQueue(t)
				task := &core.DeliveryTask{ID: "c-retry", Provider: "email"}
				if err := q.Push(context.Background(), task); err != nil {
					t.Fatalf("push: %v", err)
				}
				got, err := q.Pop(context.Background())
				if err != nil {
					t.Fatalf("pop: %v", err)
				}
				// A shutdown interrupt (context error) is not the delivery
				// failing on merit: a requeue-capable backend owes the task
				// another attempt.
				if err := q.Nack(context.Background(), got.ID, context.DeadlineExceeded); err != nil {
					t.Fatalf("retryable nack: %v", err)
				}
				if b.nackRedelivers {
					redelivered, err := q.Pop(context.Background())
					if err != nil {
						t.Fatalf("pop after retryable nack: %v", err)
					}
					if redelivered.ID != task.ID {
						t.Fatalf("redelivery = %q, want %q", redelivered.ID, task.ID)
					}
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				if redelivered, err := q.Pop(ctx); err == nil {
					t.Fatalf("at-most-once backend redelivered task %q after nack", redelivered.ID)
				}
			})

			t.Run("concurrent producers and consumers deliver each task exactly once", func(t *testing.T) {
				q := b.newQueue(t)
				const producers, perProducer, consumers = 4, 25, 4
				total := producers * perProducer

				var producersWG sync.WaitGroup
				for p := 0; p < producers; p++ {
					producersWG.Add(1)
					go func(p int) {
						defer producersWG.Done()
						for i := 0; i < perProducer; i++ {
							task := &core.DeliveryTask{ID: fmt.Sprintf("c-%d-%d", p, i), Provider: "email"}
							if err := q.Push(context.Background(), task); err != nil {
								t.Errorf("push %s: %v", task.ID, err)
							}
						}
					}(p)
				}

				var mu sync.Mutex
				got := make(map[string]struct{}, total)
				deadline := time.Now().Add(15 * time.Second)
				var consumersWG sync.WaitGroup
				for c := 0; c < consumers; c++ {
					consumersWG.Add(1)
					go func() {
						defer consumersWG.Done()
						for {
							mu.Lock()
							done := len(got) >= total
							mu.Unlock()
							if done || time.Now().After(deadline) {
								return
							}
							ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
							task, err := q.Pop(ctx)
							cancel()
							if err != nil || task == nil {
								continue
							}
							mu.Lock()
							got[task.ID] = struct{}{}
							mu.Unlock()
						}
					}()
				}

				producersWG.Wait()
				consumersWG.Wait()

				if len(got) != total {
					t.Fatalf("delivered %d unique tasks, want %d", len(got), total)
				}
				for p := 0; p < producers; p++ {
					for i := 0; i < perProducer; i++ {
						id := fmt.Sprintf("c-%d-%d", p, i)
						if _, ok := got[id]; !ok {
							t.Errorf("task %s never delivered", id)
						}
					}
				}
			})
		})
	}
}

// isQueueClosed reports whether err is the closed-queue sentinel: the
// post-close contract leg matches by identity, not by string.
func isQueueClosed(err error) bool {
	return err == ErrQueueClosed
}
