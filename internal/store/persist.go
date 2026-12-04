package store

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/herald/core/deliverystore"
	"github.com/cuihairu/herald/internal/logger"
)

// Persistence batching knobs. The batch size bounds one transaction; the
// interval bounds how long a lone snapshot waits for company before it
// lands.
const (
	defaultDeliveryBuffer       = 1024
	defaultPersistBatchSize     = 64
	defaultPersistFlushInterval = 500 * time.Millisecond
)

// DeliveryPersister drains terminal delivery snapshots into the store's
// history table on one background goroutine (APP-M3-01, design §3.1). The
// delivery chain never waits on the database: Enqueue is a hand-off onto
// a buffered channel, and the writer batches rows into single
// transactions.
//
// Contract is best effort: a full buffer drops the record (counted in
// Dropped), a failed batch is counted in Failed, and Close flushes what
// is still buffered before the process exits — a crash may lose whatever
// sat in the channel, which is the accepted trade for keeping the
// delivery path untouched.
type DeliveryPersister struct {
	db *DB
	ch chan *AppDelivery

	wg       sync.WaitGroup
	stopOnce sync.Once
	stop     chan struct{}
	startMu  sync.Mutex
	started  bool

	batchSize     int
	flushInterval time.Duration

	dropped atomic.Int64
	failed  atomic.Int64
}

// NewDeliveryPersister creates the writer; buffer <= 0 picks the default.
// Start launches the goroutine; Close flushes and stops it.
func NewDeliveryPersister(db *DB, buffer int) *DeliveryPersister {
	if buffer <= 0 {
		buffer = defaultDeliveryBuffer
	}
	return &DeliveryPersister{
		db:            db,
		ch:            make(chan *AppDelivery, buffer),
		stop:          make(chan struct{}),
		batchSize:     defaultPersistBatchSize,
		flushInterval: defaultPersistFlushInterval,
	}
}

// Start launches the single writer goroutine. Double-start is a no-op.
func (p *DeliveryPersister) Start() {
	p.startMu.Lock()
	defer p.startMu.Unlock()
	if p.started {
		return
	}
	p.started = true
	p.wg.Add(1)
	go p.run()
}

// Enqueue hands a terminal snapshot to the writer. It never blocks: a
// full buffer drops the record and counts it. Non-terminal or non-app
// records (no "app:<name>" source) are ignored — they have no
// app-platform history to land in.
func (p *DeliveryPersister) Enqueue(d *deliverystore.Delivery) {
	// Terminal only: the store sink already guarantees it, but the
	// persister is a public seam — a mid-flight row has no business in
	// the history table no matter who calls.
	if d == nil || !deliverystore.IsTerminal(d.Status) {
		return
	}
	a := AppDeliveryFromStore(d)
	if a == nil {
		return
	}
	select {
	case p.ch <- a:
	default:
		p.dropped.Add(1)
	}
}

// Dropped reports how many records were discarded on a full buffer.
func (p *DeliveryPersister) Dropped() int64 { return p.dropped.Load() }

// Failed reports how many records were lost to write errors.
func (p *DeliveryPersister) Failed() int64 { return p.failed.Load() }

// run is the writer loop: batch until the size cap or the interval fires,
// then flush in one transaction. On stop it drains the channel (the
// graceful-exit flush the design asks for) before the final write.
func (p *DeliveryPersister) run() {
	defer p.wg.Done()
	batch := make([]*AppDelivery, 0, p.batchSize)
	ticker := time.NewTicker(p.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case d := <-p.ch:
			batch = append(batch, d)
			if len(batch) >= p.batchSize {
				p.flush(&batch)
			}
		case <-ticker.C:
			p.flush(&batch)
		case <-p.stop:
			p.drain(&batch)
			return
		}
	}
}

// drain empties the channel after stop, flushing in batch-sized chunks so
// a near-full buffer lands as several bounded transactions, not one.
func (p *DeliveryPersister) drain(batch *[]*AppDelivery) {
	for {
		select {
		case d := <-p.ch:
			*batch = append(*batch, d)
			if len(*batch) >= p.batchSize {
				p.flush(batch)
			}
		default:
			p.flush(batch)
			return
		}
	}
}

// flush writes one batch. Failure is counted, not fatal: the writer keeps
// draining so one bad window cannot wedge the shutdown path.
func (p *DeliveryPersister) flush(batch *[]*AppDelivery) {
	if len(*batch) == 0 {
		return
	}
	if err := p.db.SaveAppDeliveries(*batch); err != nil {
		p.failed.Add(int64(len(*batch)))
		logger.Error("delivery history flush failed", "rows", len(*batch), "error", err)
	}
	*batch = (*batch)[:0]
}

// Close stops accepting work, flushes everything still buffered, and
// waits for the writer to finish. It is bounded by ctx: if the database
// wedges, Close returns ctx's error while the writer goroutine is left
// to finish on its own (the process is exiting either way).
func (p *DeliveryPersister) Close(ctx context.Context) error {
	p.stopOnce.Do(func() { close(p.stop) })
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
