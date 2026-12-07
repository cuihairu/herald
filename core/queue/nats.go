package queue

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// natsDefaultStream is the JetStream stream holding delivery tasks.
	natsDefaultStream = "HERALD-TASKS"
	// natsDefaultSubject is the stream's task subject.
	natsDefaultSubject = "herald.tasks"
	// natsDefaultConsumer is the durable pull consumer every worker shares:
	// competing consumers on one durable give the redis consumer-group
	// property — each task is delivered to exactly one worker.
	natsDefaultConsumer = "herald-workers"
	// natsFetchWindow bounds an idle Pop's fetch wait, matching the redis
	// backend's 2s XREADGROUP window.
	natsFetchWindow = 2 * time.Second
)

// NATSConfig is the queue configuration for the JetStream backend.
type NATSConfig struct {
	// Addr is required: queue.nats.addr missing is a configuration error,
	// never a silent dial of a local broker (design §2.5).
	Addr     string `yaml:"addr"`
	Token    string `yaml:"token"`
	Stream   string `yaml:"stream"`
	Subject  string `yaml:"subject"`
	Consumer string `yaml:"consumer"`
}

type natsQueue struct {
	js       jetstream.JetStream
	conn     *nats.Conn
	stream   jetstream.Stream
	consumer jetstream.Consumer
	subject  string

	mu      sync.Mutex
	closed  bool
	pending map[string]jetstream.Msg // taskID → delivered message (for Ack/Nack)

	// delayed holds tasks scheduled for the future (Schedule), earliest
	// deadline first; Pop publishes due entries into the stream before its
	// fetch, the same release-on-next-pop shape as the redis ZSET. The
	// heap is process-local: a restart abandons still-delayed tasks (the
	// redis backend persists them; this backend does not claim to).
	delayed   delayedHeap
	delayedMu sync.Mutex
}

// NewNATSQueue creates a queue backed by NATS JetStream. queue.nats.addr is
// required: an empty addr is a configuration error, never a silent fallback
// to some local broker that may belong to an unrelated process (design §2.5).
func NewNATSQueue(config *QueueConfig) (core.Queue, error) {
	addr := config.NATS.Addr
	if addr == "" {
		return nil, fmt.Errorf("queue.nats.addr is required when queue.type is nats (multi-replica deployments need a shared queue; for single-process development set queue.type: memory)")
	}
	subject := config.NATS.Subject
	if subject == "" {
		subject = natsDefaultSubject
	}
	streamName := config.NATS.Stream
	if streamName == "" {
		streamName = natsDefaultStream
	}
	consumerName := config.NATS.Consumer
	if consumerName == "" {
		consumerName = natsDefaultConsumer
	}

	opts := []nats.Option{}
	if config.NATS.Token != "" {
		opts = append(opts, nats.Token(config.NATS.Token))
	}
	conn, err := nats.Connect(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to nats: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to open jetstream context: %w", err)
	}

	// Memory storage keeps the test/dev footprint diskless; a production
	// deployment pointing at a clustered broker overrides the stream via
	// queue.nats.stream rather than through this embedded default.
	stream, err := js.CreateOrUpdateStream(context.Background(), jetstream.StreamConfig{
		Name:     streamName,
		Subjects: []string{subject},
		Storage:  jetstream.MemoryStorage,
	})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to create stream %s: %w", streamName, err)
	}

	// AckExplicit is the delivery contract: every delivery must be acked,
	// nacked (redeliver) or terminated (settle) — Ack/Nack map onto the
	// consumer's ack protocol directly.
	consumer, err := js.CreateOrUpdateConsumer(context.Background(), streamName, jetstream.ConsumerConfig{
		Durable:       consumerName,
		FilterSubject: subject,
	})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to create consumer %s: %w", consumerName, err)
	}

	return &natsQueue{
		js:       js,
		conn:     conn,
		stream:   stream,
		consumer: consumer,
		subject:  subject,
		pending:  make(map[string]jetstream.Msg),
	}, nil
}

func init() {
	registerQueueType("nats", NewNATSQueue)
}

func (q *natsQueue) Push(ctx context.Context, task *core.DeliveryTask) error {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed {
		return ErrQueueClosed
	}

	data, err := json.Marshal(task)
	if err != nil {
		return fmt.Errorf("failed to marshal task: %w", err)
	}
	if _, err := q.js.Publish(ctx, q.subject, data); err != nil {
		return fmt.Errorf("failed to publish task: %w", err)
	}
	return nil
}

func (q *natsQueue) Pop(ctx context.Context) (*core.DeliveryTask, error) {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed {
		return nil, ErrQueueClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Scheduled tasks whose wait has elapsed enter the stream ahead of the
	// fetch, so a due wait surfaces on the next Pop (release-on-next-pop,
	// the same shape as the redis backend's ZSET sweep).
	if err := q.releaseDueScheduled(ctx); err != nil {
		return nil, err
	}

	// One task per Pop, bounded by the shared fetch window: the deadline
	// rides the caller's context so shutdown interrupts the wait too.
	fetchCtx, cancel := context.WithTimeout(ctx, natsFetchWindow)
	defer cancel()
	batch, err := q.consumer.Fetch(1, jetstream.FetchContext(fetchCtx))
	if err != nil {
		return nil, fmt.Errorf("no messages available")
	}
	msg := <-batch.Messages()
	if msg == nil {
		// A batch can end empty for a clean reason (nothing within the
		// window) or because the wait itself failed (cancelled context,
		// broker-side error): surface which one before reporting idle.
		if berr := batch.Error(); berr != nil {
			return nil, fmt.Errorf("fetch failed: %w", berr)
		}
		return nil, fmt.Errorf("no messages available")
	}
	return q.decodeAndTrack(msg)
}

// releaseDueScheduled publishes heap entries whose wait has elapsed into
// the stream, so the fetch picks them up like any fresh push. Publishing
// (instead of returning them directly) keeps multi-replica semantics: any
// worker's Pop can win the released task.
func (q *natsQueue) releaseDueScheduled(ctx context.Context) error {
	for {
		q.delayedMu.Lock()
		if len(q.delayed) == 0 || q.delayed[0].due.After(now()) {
			q.delayedMu.Unlock()
			return nil
		}
		task := q.heapPopDelayed()
		q.delayedMu.Unlock()

		data, err := json.Marshal(task)
		if err != nil {
			return fmt.Errorf("failed to marshal scheduled task: %w", err)
		}
		if _, err := q.js.Publish(ctx, q.subject, data); err != nil {
			return fmt.Errorf("failed to publish scheduled task: %w", err)
		}
	}
}

// heapPopDelayed removes the earliest entry from the delayed heap. Callers
// must hold delayedMu.
func (q *natsQueue) heapPopDelayed() *core.DeliveryTask {
	return heap.Pop(&q.delayed).(*delayedEntry).task
}

// Schedule holds the task aside until the delay has passed: a non-positive
// delay pushes straight onto the stream. The wait is process-local (see the
// natsQueue.delayed note) — a restart abandons still-delayed tasks.
func (q *natsQueue) Schedule(ctx context.Context, task *core.DeliveryTask, delay time.Duration) error {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed {
		return ErrQueueClosed
	}

	if delay <= 0 {
		return q.Push(ctx, task)
	}

	q.delayedMu.Lock()
	heap.Push(&q.delayed, &delayedEntry{due: now().Add(delay), task: task})
	q.delayedMu.Unlock()
	return nil
}

func (q *natsQueue) Ack(_ context.Context, taskID string) error {
	q.mu.Lock()
	msg, ok := q.pending[taskID]
	if ok {
		delete(q.pending, taskID)
	}
	q.mu.Unlock()

	if !ok {
		return nil
	}
	return msg.Ack()
}

// Nack settles a popped task whose delivery failed. The reason decides the
// fate (requeueWorthy): a retryable failure or shutdown interrupt maps to
// Msg.Nak — JetStream's instant-redelivery request; a terminal one maps to
// Msg.Term — the server never redelivers it. The JetStream ack protocol is
// the same verdict split the redis consumer group implements.
func (q *natsQueue) Nack(_ context.Context, taskID string, reason error) error {
	q.mu.Lock()
	msg, ok := q.pending[taskID]
	if ok {
		delete(q.pending, taskID)
	}
	q.mu.Unlock()

	if !ok {
		return nil
	}
	if requeueWorthy(reason) {
		return msg.Nak()
	}
	return msg.Term()
}

func (q *natsQueue) Size() int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	info, err := q.stream.Info(ctx)
	if err != nil {
		return 0
	}
	return int(info.State.Msgs)
}

func (q *natsQueue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return nil
	}
	q.closed = true
	q.conn.Close()
	return nil
}

// decodeAndTrack decodes a delivered message and maps its task ID to the
// message for Ack/Nack. A payload that no longer decodes is reported so the
// caller sees the poison message instead of it being silently dropped.
func (q *natsQueue) decodeAndTrack(msg jetstream.Msg) (*core.DeliveryTask, error) {
	var task core.DeliveryTask
	if err := json.Unmarshal(msg.Data(), &task); err != nil {
		return nil, fmt.Errorf("failed to unmarshal task: %w", err)
	}

	q.mu.Lock()
	q.pending[task.ID] = msg
	q.mu.Unlock()

	return &task, nil
}
