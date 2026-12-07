package queue

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/nats-io/nats-server/v2/server"
)

// embeddedNATS is an in-process JetStream server per test: a real broker,
// no docker and no external process (design §2.5 contract-test requirement
// — the contract legs must run hermetically).
type embeddedNATS struct {
	srv *server.Server
	url string
}

func newEmbeddedNATS(t *testing.T) *embeddedNATS {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		JetStream: true,
		Port:      -1,
		StoreDir:  filepath.Join(t.TempDir(), "js"),
	})
	if err != nil {
		t.Fatalf("start embedded nats server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("embedded nats server not ready")
	}
	t.Cleanup(srv.Shutdown)
	return &embeddedNATS{srv: srv, url: srv.ClientURL()}
}

// schedOf asserts the Scheduler capability (design §2.5 extension contract
// ①: contract backends carry the delayed-wait mapping).
func schedOf(t *testing.T, q core.Queue) core.Scheduler {
	t.Helper()
	sched, ok := q.(core.Scheduler)
	if !ok {
		t.Fatalf("queue does not implement core.Scheduler")
	}
	return sched
}

// newEmbeddedNATSNoJS starts an embedded broker WITHOUT JetStream enabled:
// the stream-creation failure path needs a live server that cannot host a
// stream.
func newEmbeddedNATSNoJS(t *testing.T) *embeddedNATS {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Port: -1})
	if err != nil {
		t.Fatalf("start embedded nats server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("embedded nats server not ready")
	}
	t.Cleanup(srv.Shutdown)
	return &embeddedNATS{srv: srv, url: srv.ClientURL()}
}

func (e *embeddedNATS) newQueue(t *testing.T) core.Queue {
	t.Helper()
	q, err := NewQueue(&QueueConfig{Type: "nats", NATS: NATSConfig{Addr: e.url}})
	if err != nil {
		t.Fatalf("build nats queue: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func TestNewNATSQueue(t *testing.T) {
	t.Run("nats without addr refuses to build", func(t *testing.T) {
		_, err := NewNATSQueue(&QueueConfig{Type: "nats", NATS: NATSConfig{}})
		if err == nil {
			t.Fatal("expected an error for empty queue.nats.addr, got nil")
		}
		if !strings.Contains(err.Error(), "queue.nats.addr") {
			t.Errorf("error should name queue.nats.addr, got: %v", err)
		}
		if !strings.Contains(err.Error(), "queue.type: memory") {
			t.Errorf("error should point at the memory exit, got: %v", err)
		}
	})

	t.Run("unreachable addr fails the connection", func(t *testing.T) {
		_, err := NewNATSQueue(&QueueConfig{Type: "nats", NATS: NATSConfig{Addr: "127.0.0.1:1"}})
		if err == nil {
			t.Fatal("expected an error for an unreachable broker, got nil")
		}
		if !strings.Contains(err.Error(), "failed to connect to nats") {
			t.Errorf("error should report the connection failure, got: %v", err)
		}
	})

	t.Run("defaults fill stream subject and consumer", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		defer func() { _ = q.Close() }()
		nq := q.(*natsQueue)
		if nq.subject != natsDefaultSubject {
			t.Errorf("subject = %q, want %q", nq.subject, natsDefaultSubject)
		}
	})

	t.Run("token authenticates against a token-protected broker", func(t *testing.T) {
		srv, err := server.NewServer(&server.Options{
			JetStream:     true,
			Port:          -1,
			StoreDir:      filepath.Join(t.TempDir(), "js"),
			Authorization: "s3cret",
		})
		if err != nil {
			t.Fatalf("start server: %v", err)
		}
		go srv.Start()
		if !srv.ReadyForConnections(10 * time.Second) {
			t.Fatal("server not ready")
		}
		t.Cleanup(srv.Shutdown)

		if _, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: srv.ClientURL(), Token: "wrong"}}); err == nil {
			t.Error("build with wrong token = nil error, want a connection failure")
		}
		q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: srv.ClientURL(), Token: "s3cret"}})
		if err != nil {
			t.Fatalf("build with the right token: %v", err)
		}
		_ = q.Close()
	})
}

func TestNewNATSQueueServerFailures(t *testing.T) {
	t.Run("jetstream-disabled broker fails stream creation", func(t *testing.T) {
		e := newEmbeddedNATSNoJS(t)
		_, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
		if err == nil || !strings.Contains(err.Error(), "failed to create stream") {
			t.Errorf("build against non-JS broker error = %v, want stream creation failure", err)
		}
	})

	t.Run("invalid durable name fails consumer creation", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		// A space is not a legal durable-name character (verified against
		// nats-server 2.11: spaces and dots are rejected, commas are not):
		// the stream is created fine and the consumer leg must surface the
		// refusal.
		_, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url, Consumer: "bad name"}})
		if err == nil || !strings.Contains(err.Error(), "failed to create consumer") {
			t.Errorf("build with bad durable name error = %v, want consumer creation failure", err)
		}
	})
}

func TestNATSQueuePopFailureArms(t *testing.T) {
	t.Run("pop after client connection closed reports the fetch failure", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		t.Cleanup(func() { _ = q.Close() })
		nq := q.(*natsQueue)
		nq.conn.Close()
		if _, err := q.Pop(context.Background()); err == nil {
			t.Error("Pop on closed connection = nil error, want one")
		}
	})

	t.Run("cancelled mid-fetch wait surfaces the fetch error", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		q := e.newQueue(t)
		// A deadline shorter than the fetch window: the pre-pop check
		// passes, the fetch is aborted by the context, and the empty
		// batch must carry the wait failure instead of reporting idle.
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if _, err := q.Pop(ctx); err == nil {
			t.Error("Pop with expiring deadline = nil error, want one")
		}
	})

	t.Run("scheduled task that cannot marshal reports the release failure", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		q := e.newQueue(t)
		// A NaN payload cannot be encoded: the release that runs on the
		// next Pop must report the marshal failure, not lose the task.
		task := &core.DeliveryTask{
			ID:       "nats-nan-sched",
			Provider: "email",
			Payload:  core.DeliveryPayload{Raw: map[string]any{"v": math.NaN()}},
		}
		if err := schedOf(t, q).Schedule(context.Background(), task, time.Millisecond); err != nil {
			t.Fatalf("schedule: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
		if _, err := q.Pop(context.Background()); err == nil || !strings.Contains(err.Error(), "failed to marshal scheduled task") {
			t.Errorf("Pop releasing unmarshalable task error = %v, want marshal failure", err)
		}
	})
}

func TestNATSQueuePushPop(t *testing.T) {
	e := newEmbeddedNATS(t)
	q := e.newQueue(t)

	task := &core.DeliveryTask{ID: "nats-1", Provider: "email"}
	if err := q.Push(context.Background(), task); err != nil {
		t.Fatalf("push: %v", err)
	}
	if q.Size() != 1 {
		t.Fatalf("size = %d, want 1", q.Size())
	}
	got, err := q.Pop(context.Background())
	if err != nil {
		t.Fatalf("pop: %v", err)
	}
	if got.ID != task.ID {
		t.Fatalf("pop = %q, want %q", got.ID, task.ID)
	}
}

func TestNATSQueuePushMarshalError(t *testing.T) {
	e := newEmbeddedNATS(t)
	q := e.newQueue(t)

	// A NaN inside the raw payload cannot be encoded as JSON, so Push must
	// fail before anything reaches the broker.
	task := &core.DeliveryTask{
		ID:       "nats-nan",
		Provider: "email",
		Payload:  core.DeliveryPayload{Raw: map[string]any{"v": math.NaN()}},
	}
	err := q.Push(context.Background(), task)
	if err == nil || !strings.Contains(err.Error(), "failed to marshal task") {
		t.Errorf("Push(NaN payload) error = %v, want marshal failure", err)
	}
}

func TestNATSQueuePoisonPayload(t *testing.T) {
	e := newEmbeddedNATS(t)
	q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })
	nq := q.(*natsQueue)

	// A raw non-JSON publish on the stream's subject is delivered to the
	// consumer like any message: Pop must report the poison payload rather
	// than crash or drop it silently.
	if err := nq.conn.Publish(nq.subject, []byte("not-json")); err != nil {
		t.Fatalf("raw publish: %v", err)
	}
	if _, err := q.Pop(context.Background()); err == nil || !strings.Contains(err.Error(), "failed to unmarshal task") {
		t.Errorf("Pop(poison) error = %v, want unmarshal failure", err)
	}
}

func TestNATSQueueBrokerDown(t *testing.T) {
	e := newEmbeddedNATS(t)
	q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })

	// Shutdown the broker under a still-open queue: every broker round trip
	// must surface the failure, not spin or silently succeed.
	e.srv.Shutdown()

	task := &core.DeliveryTask{ID: "nats-down", Provider: "email"}
	if err := q.Push(context.Background(), task); err == nil {
		t.Error("Push after broker shutdown = nil error, want one")
	}
	if _, err := q.Pop(context.Background()); err == nil {
		t.Error("Pop after broker shutdown = nil error, want one")
	}
	if q.Size() != 0 {
		t.Errorf("Size after broker shutdown = %d, want 0", q.Size())
	}

	// A scheduled task released against a dead broker must report the
	// publish failure instead of losing the task silently.
	scheduled := &core.DeliveryTask{ID: "nats-down-sched", Provider: "email"}
	if err := schedOf(t, q).Schedule(context.Background(), scheduled, time.Millisecond); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := q.Pop(context.Background()); err == nil {
		t.Error("Pop releasing a scheduled task against a dead broker = nil error, want one")
	}
}

func TestNATSQueueSchedule(t *testing.T) {
	t.Run("zero delay pushes straight onto the stream", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		q := e.newQueue(t)
		task := &core.DeliveryTask{ID: "nats-sched-0", Provider: "email"}
		if err := schedOf(t, q).Schedule(context.Background(), task, 0); err != nil {
			t.Fatalf("schedule zero: %v", err)
		}
		got, err := q.Pop(context.Background())
		if err != nil {
			t.Fatalf("pop: %v", err)
		}
		if got.ID != task.ID {
			t.Fatalf("pop = %q, want %q", got.ID, task.ID)
		}
	})

	t.Run("positive delay holds until due, released on the next pop", func(t *testing.T) {
		e := newEmbeddedNATS(t)
		q := e.newQueue(t)
		task := &core.DeliveryTask{ID: "nats-sched-hold", Provider: "email"}
		if err := schedOf(t, q).Schedule(context.Background(), task, 50*time.Millisecond); err != nil {
			t.Fatalf("schedule: %v", err)
		}
		// Not due yet: the fetch window expires empty. The release runs on
		// the next Pop after the deadline, mirroring the redis ZSET sweep.
		if _, err := q.Pop(context.Background()); err == nil {
			t.Fatal("pop before due delivered a task, want an error")
		}
		time.Sleep(60 * time.Millisecond)
		got, err := q.Pop(context.Background())
		if err != nil {
			t.Fatalf("pop after due: %v", err)
		}
		if got.ID != task.ID {
			t.Fatalf("pop = %q, want %q", got.ID, task.ID)
		}
	})
}

func TestNATSQueueSizeAfterClose(t *testing.T) {
	e := newEmbeddedNATS(t)
	q := e.newQueue(t)
	if err := q.Push(context.Background(), &core.DeliveryTask{ID: "nats-size", Provider: "email"}); err != nil {
		t.Fatalf("push: %v", err)
	}
	if err := q.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Stream info rides a closed connection after Close: the size must
	// report 0 rather than panic or return a stale count.
	if q.Size() != 0 {
		t.Errorf("Size after close = %d, want 0", q.Size())
	}
}

func TestNATSQueueAckNackVerdicts(t *testing.T) {
	e := newEmbeddedNATS(t)
	q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })

	// Ack and Nack on an id the queue never delivered are no-ops on every
	// backend; assert the nats wiring keeps that.
	if err := q.Ack(context.Background(), "nats-ghost"); err != nil {
		t.Errorf("Ack(ghost) = %v, want nil", err)
	}
	if err := q.Nack(context.Background(), "nats-ghost", context.DeadlineExceeded); err != nil {
		t.Errorf("Nack(ghost) = %v, want nil", err)
	}

	// Ack of a delivered task succeeds; then a retryable Nack asks the
	// server for instant redelivery and the same task comes back.
	task := &core.DeliveryTask{ID: "nats-verdict", Provider: "email"}
	if err := q.Push(context.Background(), task); err != nil {
		t.Fatalf("push: %v", err)
	}
	got, err := q.Pop(context.Background())
	if err != nil {
		t.Fatalf("pop: %v", err)
	}
	if err := q.Ack(context.Background(), got.ID); err != nil {
		t.Fatalf("ack: %v", err)
	}

	if err := q.Push(context.Background(), task); err != nil {
		t.Fatalf("push again: %v", err)
	}
	got, err = q.Pop(context.Background())
	if err != nil {
		t.Fatalf("pop again: %v", err)
	}
	if err := q.Nack(context.Background(), got.ID, context.DeadlineExceeded); err != nil {
		t.Fatalf("retryable nack: %v", err)
	}
	redelivered, err := q.Pop(context.Background())
	if err != nil {
		t.Fatalf("pop after nack: %v", err)
	}
	if redelivered.ID != task.ID {
		t.Fatalf("redelivery = %q, want %q", redelivered.ID, task.ID)
	}
}

func TestNATSQueueClosedRejection(t *testing.T) {
	e := newEmbeddedNATS(t)
	q, err := NewNATSQueue(&QueueConfig{NATS: NATSConfig{Addr: e.url}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	// Pop on a closed empty queue reports the closed sentinel (unlike the
	// memory queue's zero-value return — that divergence stays pinned in
	// the memory tests and out of the contract).
	if err := q.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	task := &core.DeliveryTask{ID: "nats-closed", Provider: "email"}
	if err := q.Push(context.Background(), task); !errors.Is(err, ErrQueueClosed) {
		t.Errorf("push after close = %v, want ErrQueueClosed", err)
	}
	if _, err := q.Pop(context.Background()); !errors.Is(err, ErrQueueClosed) {
		t.Errorf("pop after close = %v, want ErrQueueClosed", err)
	}
}
