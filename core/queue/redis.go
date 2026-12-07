package queue

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/retry"
	"github.com/redis/go-redis/v9"
)

type redisQueue struct {
	client   *redis.Client
	stream   string
	group    string
	consumer string

	mu      sync.Mutex
	closed  bool
	pending map[string]string // taskID → streamEntryID (for Ack/Nack)
}

// NewRedisQueue creates a queue backed by Redis Streams (Redis 5.0+ for
// streams and consumer groups; scheduled retry waits additionally need
// 6.2+ for ZRANGE BYSCORE). queue.redis.addr is required: an empty addr
// is a configuration error, never a silent fallback to some local Redis
// that may belong to an unrelated process (design §2.5).
func NewRedisQueue(config *QueueConfig) (core.Queue, error) {
	addr := config.Redis.Addr
	if addr == "" {
		return nil, fmt.Errorf("queue.redis.addr is required when queue.type is redis (multi-replica deployments need a shared queue; for single-process development set queue.type: memory)")
	}
	stream := config.Redis.Stream
	if stream == "" {
		stream = "herald:tasks"
	}
	group := config.Redis.Group
	if group == "" {
		group = "herald-workers"
	}

	client := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: config.Redis.Password,
		DB:       config.Redis.DB,
	})

	// Verify connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("failed to connect to redis: %w", err)
	}

	// Create consumer group (MKSTREAM creates the stream if needed, requires Redis 5.0+)
	if err := client.XGroupCreateMkStream(ctx, stream, group, "0").Err(); err != nil {
		if err.Error() != "BUSYGROUP Consumer Group name already exists" {
			_ = client.Close()
			return nil, fmt.Errorf("failed to create consumer group: %w", err)
		}
	}

	consumerName := fmt.Sprintf("worker-%d", time.Now().UnixNano())

	return &redisQueue{
		client:   client,
		stream:   stream,
		group:    group,
		consumer: consumerName,
		pending:  make(map[string]string),
	}, nil
}

func init() {
	registerQueueType("redis", NewRedisQueue)
}

func (q *redisQueue) Push(ctx context.Context, task *core.DeliveryTask) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return ErrQueueClosed
	}

	data, err := json.Marshal(task)
	if err != nil {
		return fmt.Errorf("failed to marshal task: %w", err)
	}

	_, err = q.client.XAdd(ctx, &redis.XAddArgs{
		Stream: q.stream,
		Values: map[string]interface{}{
			"task_id": task.ID,
			"data":    data,
		},
	}).Result()
	return err
}

// delayedKey is the sorted set holding tasks scheduled for the future,
// scored by due time (unix nanoseconds).
func (q *redisQueue) delayedKey() string {
	return q.stream + ":delayed"
}

// Schedule holds the task aside until delay has passed: the serialized task
// lands in a sorted set scored by its due time, and Pop moves due entries
// into the stream just ahead of its XREADGROUP. Because the set lives in
// Redis, a scheduled wait survives a process restart — the property that
// makes async re-enqueue safe on the Redis queue. A non-positive delay
// pushes straight onto the stream.
func (q *redisQueue) Schedule(ctx context.Context, task *core.DeliveryTask, delay time.Duration) error {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed {
		return ErrQueueClosed
	}

	if delay <= 0 {
		return q.Push(ctx, task)
	}

	data, err := json.Marshal(task)
	if err != nil {
		return fmt.Errorf("failed to marshal task: %w", err)
	}

	due := time.Now().Add(delay)
	return q.client.ZAdd(ctx, q.delayedKey(), redis.Z{
		Score:  float64(due.UnixNano()),
		Member: string(data),
	}).Err()
}

// moveDueScheduled transfers scheduled tasks whose wait has elapsed into
// the stream, so the normal read path picks them up. ZREM first arbitrates
// between processes sharing the queue: only the remover moves the entry (a
// crash between ZREM and XADD drops one due task — the same at-most-once
// window Nack's requeue already accepts). An entry whose payload no longer
// decodes is dropped rather than returned: it would otherwise be re-read
// and re-dropped on every Pop forever.
func (q *redisQueue) moveDueScheduled(ctx context.Context) error {
	key := q.delayedKey()
	due := strconv.FormatInt(time.Now().UnixNano(), 10)
	// ZRANGE BYSCORE (Redis 6.2+) — the delayed floor is 6.2 for this
	// feature, up from the Streams-only floor of 5.0.
	members, err := q.client.ZRangeArgs(ctx, redis.ZRangeArgs{
		Key: key, Start: "-inf", Stop: due, ByScore: true, Offset: 0, Count: 16,
	}).Result()
	if err != nil || len(members) == 0 {
		return err
	}

	for _, member := range members {
		removed, err := q.client.ZRem(ctx, key, member).Result()
		if err != nil {
			return err
		}
		if removed == 0 {
			// Another process won the entry and is moving it.
			continue
		}
		var task core.DeliveryTask
		if err := json.Unmarshal([]byte(member), &task); err != nil {
			continue
		}
		if _, err := q.client.XAdd(ctx, &redis.XAddArgs{
			Stream: q.stream,
			Values: map[string]interface{}{
				"task_id": task.ID,
				"data":    member,
			},
		}).Result(); err != nil {
			return err
		}
	}
	return nil
}

// redisClaimMinIdle is how long a delivery must sit unacknowledged in the
// consumer-group pending list before another worker may reclaim it. It must
// exceed the longest single delivery (the httpclient default request timeout
// is 30s) so a slow-but-alive delivery is never double-delivered; a package
// variable so tests can shorten it.
var redisClaimMinIdle = 60 * time.Second

// settledTTL bounds how long a terminal-nack tombstone survives in Redis. It
// only has to outlive the transient ack failure it guards against (the claim
// sweep retries on every idle Pop), a day is far beyond that, and it keeps
// an abandoned marker finite rather than permanent.
var settledTTL = 24 * time.Hour

// settledKey is the tombstone key marking a task whose terminal Nack could
// not ack its pending entry. The task id is hashed so arbitrary caller
// task-id shapes stay safe as key suffixes.
func (q *redisQueue) settledKey(taskID string) string {
	sum := sha1.Sum([]byte(taskID))
	return q.stream + ":settled:" + hex.EncodeToString(sum[:])
}

// Pop takes the next task off the stream. It first reads new messages; a
// blocked XREADGROUP (2s window) does not hold q.mu — only the closed check
// and the pending-map update are locked, so a Push or another worker's Pop is
// never serialized behind the read (an empty read otherwise costs every
// concurrent Pop up to 2s of lock contention). When the read finds nothing
// it sweeps for orphaned deliveries (claimOrphaned) before reporting idle.
func (q *redisQueue) Pop(ctx context.Context) (*core.DeliveryTask, error) {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()

	if closed {
		return nil, ErrQueueClosed
	}

	// Due scheduled tasks enter the stream ahead of the read, so a wait
	// that elapsed while the worker was blocked comes back immediately.
	if moveErr := q.moveDueScheduled(ctx); moveErr != nil {
		return nil, moveErr
	}

	streams, err := q.client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    q.group,
		Consumer: q.consumer,
		Streams:  []string{q.stream, ">"},
		Count:    1,
		Block:    2 * time.Second,
	}).Result()

	if err != nil {
		if err != redis.Nil {
			return nil, err
		}
	} else if len(streams) > 0 && len(streams[0].Messages) > 0 {
		return q.decodeAndTrack(streams[0].Messages[0])
	}

	// No new message in the window: recover any delivery another consumer
	// claimed and then vanished (crashed worker). A claim error is not
	// fatal — the sweep retries on the next idle Pop — and an empty sweep
	// means the queue is genuinely idle.
	if claimed, claimErr := q.claimOrphaned(ctx); claimErr == nil && claimed != nil {
		return claimed, nil
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, fmt.Errorf("no messages available")
	}
}

// claimOrphaned reclaims a delivery another consumer left pending past
// redisClaimMinIdle — its worker crashed mid-delivery. XAUTOCLAIM hands the
// message to this queue's consumer, restoring at-least-once delivery; it
// never touches a delivery still inside its window, so a live worker is not
// double-delivered. nil, nil means no orphan is ready yet.
func (q *redisQueue) claimOrphaned(ctx context.Context) (*core.DeliveryTask, error) {
	msgs, _, err := q.client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream:   q.stream,
		Group:    q.group,
		Consumer: q.consumer,
		MinIdle:  redisClaimMinIdle,
		Start:    "0",
	}).Result()
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, nil
	}
	return q.claimOrDrop(ctx, msgs[0])
}

// claimOrDrop delivers a re-claimed message, unless it carries a settled
// tombstone: then the previous consumer's terminal verdict was durable but
// its ack failed, and this consumer acks the pending entry instead of
// delivering the task a second time. A failed marker read reports the
// error, so the sweep retries on the next idle Pop rather than risking a
// duplicate delivery through a flaky connection.
func (q *redisQueue) claimOrDrop(ctx context.Context, msg redis.XMessage) (*core.DeliveryTask, error) {
	if data, ok := msg.Values["data"].(string); ok {
		var probe core.DeliveryTask
		if err := json.Unmarshal([]byte(data), &probe); err == nil {
			marker := q.settledKey(probe.ID)
			_, err := q.client.Get(ctx, marker).Result()
			if err == nil {
				if ackErr := q.client.XAck(ctx, q.stream, q.group, msg.ID).Err(); ackErr == nil {
					_ = q.client.Del(ctx, marker).Err()
				}
				return nil, nil
			}
			if err != redis.Nil {
				return nil, err
			}
		}
	}
	return q.decodeAndTrack(msg)
}

func (q *redisQueue) Ack(ctx context.Context, taskID string) error {
	q.mu.Lock()
	streamID, ok := q.pending[taskID]
	if ok {
		delete(q.pending, taskID)
	}
	q.mu.Unlock()

	if !ok {
		return nil
	}

	return q.client.XAck(ctx, q.stream, q.group, streamID).Err()
}

// requeueWorthy reports whether a nacked task deserves another delivery
// attempt. The reason reaching Nack is the delivery outcome the runtime
// already settled: a retryable failure (the pool's schedule-fallback nack,
// or an SDK handler with no retryer of its own — requeue is that path's
// only retry) gets another round; a dead one (ErrMaxRetries wrapping a
// retryable error: budget owed but spent) and a non-retryable one (provider
// disabled or missing, permanent class) do not. A context error is shutdown
// interrupting the attempt mid-flight, not the delivery failing on merit:
// the task requeues so a restart delivers it (at-least-once). A nil reason
// states nothing and keeps the historical requeue.
func requeueWorthy(reason error) bool {
	if reason == nil {
		return true
	}
	if errors.Is(reason, context.Canceled) || errors.Is(reason, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(reason, retry.ErrMaxRetries) {
		return false
	}
	return retry.IsRetryable(reason)
}

// Nack settles a popped task whose delivery failed. The reason decides the
// task's fate (requeueWorthy): terminal failures settle the pending entry
// with XAck alone, retryable and shutdown-interrupted ones requeue by
// re-pushing the original message.
func (q *redisQueue) Nack(ctx context.Context, taskID string, reason error) error {
	q.mu.Lock()
	streamID, ok := q.pending[taskID]
	if ok {
		delete(q.pending, taskID)
	}
	q.mu.Unlock()

	if !ok {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	// A terminal failure settles with XAck alone — re-injecting a task that
	// can never succeed would loop it through the stream forever, hammering
	// the dead provider and the queue.
	if !requeueWorthy(reason) {
		if err := q.settleTerminal(ctx, taskID, streamID); err != nil {
			return err
		}
		return nil
	}

	// Claim the message back so another worker can pick it up: read the
	// original message before acking so a failed requeue does not lose
	// payload.
	msgs, err := q.client.XRange(ctx, q.stream, streamID, streamID).Result()
	if err != nil {
		return fmt.Errorf("failed to load message for retry: %w", err)
	}
	if len(msgs) == 0 {
		// The entry left the stream (trimmed or removed) while this worker
		// still held it pending: there is no payload left to requeue.
		return ErrMessageGone
	}

	// Re-push the original message before acking the pending entry.
	if _, err := q.client.XAdd(ctx, &redis.XAddArgs{
		Stream: q.stream,
		Values: msgs[0].Values,
	}).Result(); err != nil {
		return fmt.Errorf("failed to requeue message: %w", err)
	}

	if err := q.client.XAck(ctx, q.stream, q.group, streamID).Err(); err != nil {
		return fmt.Errorf("failed to ack nacked message: %w", err)
	}

	return nil
}

// settleTerminal makes a terminal nack idempotent. The tombstone is written
// before the ack: if the XAck then fails (a transient Redis error), the
// entry survives in the consumer group's pending list, and any later
// re-claim — this or another consumer's claimOrphaned XAUTOCLAIM — finds
// the marker, acks the entry, and drops it. A settled verdict must not turn
// into a second delivery just because one ack call blipped.
func (q *redisQueue) settleTerminal(ctx context.Context, taskID, streamID string) error {
	marker := q.settledKey(taskID)
	if err := q.client.Set(ctx, marker, streamID, settledTTL).Err(); err != nil {
		return fmt.Errorf("failed to mark settled message: %w", err)
	}
	if err := q.client.XAck(ctx, q.stream, q.group, streamID).Err(); err != nil {
		return fmt.Errorf("failed to ack settled message: %w", err)
	}
	// The entry is gone from the pending list, so the marker has no reader
	// left; a failed cleanup only costs the TTL-bounded key.
	_ = q.client.Del(ctx, marker).Err()
	return nil
}

func (q *redisQueue) Size() int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	info, err := q.client.XInfoStream(ctx, q.stream).Result()
	if err != nil {
		return 0
	}
	return int(info.Length)
}

func (q *redisQueue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return nil
	}
	q.closed = true
	return q.client.Close()
}

func (q *redisQueue) decodeAndTrack(msg redis.XMessage) (*core.DeliveryTask, error) {
	data, ok := msg.Values["data"].(string)
	if !ok {
		return nil, fmt.Errorf("invalid message format: missing data field")
	}

	var task core.DeliveryTask
	if err := json.Unmarshal([]byte(data), &task); err != nil {
		return nil, fmt.Errorf("failed to unmarshal task: %w", err)
	}

	// Map task ID → stream entry ID for Ack/Nack. The read path no longer
	// holds q.mu through its blocking XREADGROUP, so the map write is locked
	// here on its own.
	q.mu.Lock()
	q.pending[task.ID] = msg.ID
	q.mu.Unlock()

	return &task, nil
}
