package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/exchange/batch"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	defaultExecutionFeedPersistBufferSize      = 5000
	defaultExecutionFeedPersistBatchSize       = 100
	defaultExecutionFeedPersistFlushInterval   = time.Second
	defaultExecutionFeedPersistMaxBackfill     = 24 * time.Hour
	defaultExecutionFeedPersistShutdownTimeout = 3 * time.Minute

	// executionFeedBackfillOverlap is how far before the last stored record
	// the startup backfill starts, so that a record the exchange published
	// late is still read. What is already stored is skipped by its key.
	executionFeedBackfillOverlap = 10 * time.Minute
)

// ExecutionFeedPersistenceConfig makes the feed write the trades and orders
// it merges to a database. Zero values take the defaults. See
// agent/design/0004-execution-feed-persistence.md.
type ExecutionFeedPersistenceConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"`

	// BufferSize is how many records wait for the writer. A record that does
	// not fit is dropped, counted, and written by the next startup backfill.
	BufferSize int `json:"bufferSize,omitempty" yaml:"bufferSize,omitempty"`

	// BatchSize is the most records written in one transaction.
	BatchSize int `json:"batchSize,omitempty" yaml:"batchSize,omitempty"`

	// FlushInterval is the longest a record waits for its batch to fill.
	FlushInterval types.Duration `json:"flushInterval,omitempty" yaml:"flushInterval,omitempty"`

	// MaxBackfill bounds how far back the startup backfill reads, when the
	// last stored record is older or there is none.
	MaxBackfill types.Duration `json:"maxBackfill,omitempty" yaml:"maxBackfill,omitempty"`

	// ShutdownTimeout bounds how long the writer flushes on shutdown.
	ShutdownTimeout types.Duration `json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty"`
}

// Defaults fills the zero values.
func (c *ExecutionFeedPersistenceConfig) Defaults() {
	if c.BufferSize <= 0 {
		c.BufferSize = defaultExecutionFeedPersistBufferSize
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultExecutionFeedPersistBatchSize
	}
	if c.FlushInterval <= 0 {
		c.FlushInterval = types.Duration(defaultExecutionFeedPersistFlushInterval)
	}
	if c.MaxBackfill <= 0 {
		c.MaxBackfill = types.Duration(defaultExecutionFeedPersistMaxBackfill)
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = types.Duration(defaultExecutionFeedPersistShutdownTimeout)
	}
}

// ExecutionStore is where an ExecutionFeed writes its trades and orders.
// service.ExecutionStore implements it.
type ExecutionStore interface {
	// LastTradeTime returns the time of the last stored trade of the symbol,
	// or the zero time when none is stored.
	LastTradeTime(ctx context.Context, symbol string) (time.Time, error)

	// LastOrderTime returns the creation time of the last stored order of the
	// symbol, or the zero time when none is stored.
	LastOrderTime(ctx context.Context, symbol string) (time.Time, error)

	// TradeKeysSince returns the keys of the stored trades of the symbol
	// traded at or after since.
	TradeKeysSince(ctx context.Context, symbol string, since time.Time) (map[types.TradeKey]struct{}, error)

	// OrderIDsSince returns the IDs of the stored orders of the symbol created
	// at or after since.
	OrderIDsSince(ctx context.Context, symbol string, since time.Time) (map[uint64]struct{}, error)

	UpsertTrades(ctx context.Context, trades []types.Trade) error
	UpsertOrders(ctx context.Context, orders []types.Order) error
}

// shouldPersistOrder reports whether an order is written: a closed order that
// traded, as Environment.BindSync writes them.
func shouldPersistOrder(order types.Order) bool {
	return order.Status.Closed() && order.ExecutedQuantity.Sign() > 0
}

// EnablePersistence makes the feed write the trades and order updates it
// emits to the store, and backfill on start what the store is missing. The
// writes are asynchronous and best effort: they never block the feed.
// Call it before BindStream, and Close the feed on shutdown to flush.
func (f *ExecutionFeed) EnablePersistence(store ExecutionStore) {
	f.store = store
	f.writer = newExecutionWriter(store, f.config.Persistence, f.sessionName, f.exchange, f.logger)
	f.writer.start()
}

// Persists reports whether EnablePersistence was called: the feed is then
// what writes the session's trades and orders.
func (f *ExecutionFeed) Persists() bool {
	return f.store != nil
}

// Close flushes the records waiting to be written, for at most
// Persistence.ShutdownTimeout. A feed without persistence has nothing to do.
func (f *ExecutionFeed) Close() error {
	if f.writer == nil {
		return nil
	}
	return f.writer.Close(time.Duration(f.config.Persistence.ShutdownTimeout))
}

// runBackfill backfills each symbol once, the first time it is active: at
// start for the symbols active then, and every PollInterval for the symbols
// that became active since.
func (f *ExecutionFeed) runBackfill(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(f.config.PollInterval))
	defer ticker.Stop()

	for {
		f.Backfill(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Backfill writes to the store what it is missing of the active symbols
// before the feed started: the trades and the closed orders since the last
// stored ones, at most Persistence.MaxBackfill back. A backfilled record is
// written and not emitted, since the feed emits nothing from before it
// started. A symbol is backfilled once; one that fails is tried again on the
// next call.
func (f *ExecutionFeed) Backfill(ctx context.Context) {
	if f.store == nil || f.history == nil {
		return
	}

	for _, symbol := range f.ActiveSymbols() {
		if ctx.Err() != nil {
			return
		}

		f.mu.Lock()
		done := f.backfilled[symbol]
		f.mu.Unlock()
		if done {
			continue
		}

		if err := f.backfillSymbol(ctx, symbol); err != nil {
			metricsExecutionFeedQueryErrors.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
			f.logger.WithError(err).Warnf("unable to backfill %s, trying again later", symbol)
			continue
		}

		f.mu.Lock()
		f.backfilled[symbol] = true
		f.mu.Unlock()
	}
}

func (f *ExecutionFeed) backfillSymbol(ctx context.Context, symbol string) error {
	until := f.startTime
	floor := until.Add(-time.Duration(f.config.Persistence.MaxBackfill))

	trades, err := f.backfillTrades(ctx, symbol, floor, until)
	if err != nil {
		return err
	}

	orders, err := f.backfillOrders(ctx, symbol, floor, until)
	if err != nil {
		return err
	}

	if trades > 0 || orders > 0 {
		f.logger.Infof("backfilled %d trades and %d orders of %s missing from the database", trades, orders, symbol)
	}
	return nil
}

// backfillSince starts at the last stored record, less the overlap, and not
// before the floor.
func backfillSince(last, floor time.Time) time.Time {
	if !last.IsZero() {
		if since := last.Add(-executionFeedBackfillOverlap); since.After(floor) {
			return since
		}
	}
	return floor
}

func (f *ExecutionFeed) backfillTrades(ctx context.Context, symbol string, floor, until time.Time) (int, error) {
	last, err := f.store.LastTradeTime(ctx, symbol)
	if err != nil {
		return 0, err
	}

	since := backfillSince(last, floor)
	if !since.Before(until) {
		return 0, nil
	}

	stored, err := f.store.TradeKeysSince(ctx, symbol, since)
	if err != nil {
		return 0, err
	}

	query := batch.TradeBatchQuery{ExchangeTradeHistoryService: f.history}
	c, errC := query.Query(ctx, symbol, &types.TradeQueryOptions{StartTime: &since, EndTime: &until})

	n := 0
	for trade := range c {
		if !trade.Time.Before(until) {
			continue
		}
		if _, ok := stored[trade.Key()]; ok {
			continue
		}

		trade.Source = types.TradeSourceRest
		if err := f.writer.writeTradeWait(ctx, trade); err != nil {
			return n, err
		}
		n++
	}

	metricsExecutionFeedBackfilled.WithLabelValues(f.sessionName, f.exchange.String(), "trade").Add(float64(n))
	return n, <-errC
}

func (f *ExecutionFeed) backfillOrders(ctx context.Context, symbol string, floor, until time.Time) (int, error) {
	last, err := f.store.LastOrderTime(ctx, symbol)
	if err != nil {
		return 0, err
	}

	since := backfillSince(last, floor)
	if !since.Before(until) {
		return 0, nil
	}

	stored, err := f.store.OrderIDsSince(ctx, symbol, since)
	if err != nil {
		return 0, err
	}

	query := batch.ClosedOrderBatchQuery{ExchangeTradeHistoryService: f.history}
	c, errC := query.Query(ctx, symbol, since, until, 0)

	n := 0
	for order := range c {
		if !shouldPersistOrder(order) {
			continue
		}
		if _, ok := stored[order.OrderID]; ok {
			continue
		}

		if err := f.writer.writeOrderWait(ctx, order); err != nil {
			return n, err
		}
		n++
	}

	metricsExecutionFeedBackfilled.WithLabelValues(f.sessionName, f.exchange.String(), "order").Add(float64(n))
	return n, <-errC
}

// executionRecord is a trade or an order waiting to be written.
type executionRecord struct {
	trade      *types.Trade
	order      *types.Order
	enqueuedAt time.Time
}

func (r executionRecord) kind() string {
	if r.trade != nil {
		return "trade"
	}
	return "order"
}

var errExecutionWriterClosed = errors.New("execution writer is closed")

// ExecutionWriter writes trades and orders to an ExecutionStore from a
// bounded buffer, in batches, on its own goroutine. Writing never blocks the
// caller: a record that does not fit is dropped and counted.
type ExecutionWriter struct {
	store  ExecutionStore
	config ExecutionFeedPersistenceConfig

	sessionName string
	exchange    types.ExchangeName

	recordC chan executionRecord

	mu     sync.RWMutex
	closed bool

	lastDropLog atomic.Int64

	stopC chan struct{}
	doneC chan struct{}

	// ctx is canceled when the shutdown flush times out, which aborts the
	// write in flight
	ctx    context.Context
	cancel context.CancelFunc

	logger logrus.FieldLogger
}

func newExecutionWriter(
	store ExecutionStore,
	config ExecutionFeedPersistenceConfig,
	sessionName string,
	exchange types.ExchangeName,
	logger logrus.FieldLogger,
) *ExecutionWriter {
	config.Defaults()
	ctx, cancel := context.WithCancel(context.Background())
	return &ExecutionWriter{
		store:       store,
		config:      config,
		sessionName: sessionName,
		exchange:    exchange,
		recordC:     make(chan executionRecord, config.BufferSize),
		stopC:       make(chan struct{}),
		doneC:       make(chan struct{}),
		ctx:         ctx,
		cancel:      cancel,
		logger:      logger,
	}
}

func (w *ExecutionWriter) start() {
	go w.run()
}

// WriteTrade queues a trade, or drops it when the buffer is full.
func (w *ExecutionWriter) WriteTrade(trade types.Trade) {
	w.enqueue(executionRecord{trade: &trade, enqueuedAt: time.Now()})
}

// WriteOrder queues an order, or drops it when the buffer is full.
func (w *ExecutionWriter) WriteOrder(order types.Order) {
	w.enqueue(executionRecord{order: &order, enqueuedAt: time.Now()})
}

func (w *ExecutionWriter) enqueue(r executionRecord) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	if w.closed {
		w.drop(r, "closed")
		return
	}

	select {
	case w.recordC <- r:
		metricsExecutionFeedPersistQueue.WithLabelValues(w.sessionName, w.exchange.String()).Set(float64(len(w.recordC)))
	default:
		w.drop(r, "full")
	}
}

func (w *ExecutionWriter) drop(r executionRecord, reason string) {
	metricsExecutionFeedPersistRecords.WithLabelValues(w.sessionName, w.exchange.String(), r.kind(), "dropped").Inc()

	// a full buffer drops records by the hundred: log once a second
	now := time.Now().UnixNano()
	last := w.lastDropLog.Load()
	if now-last >= int64(time.Second) && w.lastDropLog.CompareAndSwap(last, now) {
		w.logger.Warnf("dropping records the database writer cannot take (%s); the next startup backfill writes them", reason)
	}
}

func (w *ExecutionWriter) writeTradeWait(ctx context.Context, trade types.Trade) error {
	return w.enqueueWait(ctx, executionRecord{trade: &trade, enqueuedAt: time.Now()})
}

func (w *ExecutionWriter) writeOrderWait(ctx context.Context, order types.Order) error {
	return w.enqueueWait(ctx, executionRecord{order: &order, enqueuedAt: time.Now()})
}

// enqueueWait queues a record, waiting for room. The backfill uses it: it is
// not on the trading path, and may produce more records than the buffer holds.
func (w *ExecutionWriter) enqueueWait(ctx context.Context, r executionRecord) error {
	w.mu.RLock()
	closed := w.closed
	w.mu.RUnlock()

	if closed {
		return errExecutionWriterClosed
	}

	// the lock is not held while waiting, so that Close is not blocked; a
	// record sent after the shutdown flush is lost with the rest
	select {
	case w.recordC <- r:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-w.stopC:
		return errExecutionWriterClosed
	}
}

func (w *ExecutionWriter) run() {
	defer close(w.doneC)

	ticker := time.NewTicker(time.Duration(w.config.FlushInterval))
	defer ticker.Stop()

	var pending []executionRecord
	add := func(r executionRecord) {
		pending = append(pending, r)
		if len(pending) >= w.config.BatchSize {
			w.flush(pending)
			pending = pending[:0]
		}
	}

	for {
		select {
		case r := <-w.recordC:
			add(r)

		case <-ticker.C:
			w.flush(pending)
			pending = pending[:0]

		case <-w.stopC:
			for {
				select {
				case r := <-w.recordC:
					add(r)
				default:
					w.flush(pending)
					return
				}
			}
		}
	}
}

// flush writes a batch: the trades in one transaction, the orders in another.
// A transaction that fails is retried record by record, so that one bad
// record does not lose the batch.
func (w *ExecutionWriter) flush(records []executionRecord) {
	metricsExecutionFeedPersistQueue.WithLabelValues(w.sessionName, w.exchange.String()).Set(float64(len(w.recordC)))
	if len(records) == 0 {
		return
	}

	start := time.Now()

	var trades []types.Trade
	var orders []types.Order
	oldest := records[0].enqueuedAt
	for _, r := range records {
		if r.trade != nil {
			trades = append(trades, *r.trade)
		} else {
			orders = append(orders, *r.order)
		}
		if r.enqueuedAt.Before(oldest) {
			oldest = r.enqueuedAt
		}
	}

	if len(trades) > 0 {
		writeBatch(w, "trade", trades, w.store.UpsertTrades)
	}
	if len(orders) > 0 {
		writeBatch(w, "order", orders, w.store.UpsertOrders)
	}

	metricsExecutionFeedPersistBatchSeconds.WithLabelValues(w.sessionName, w.exchange.String()).Observe(time.Since(start).Seconds())
	metricsExecutionFeedPersistLag.WithLabelValues(w.sessionName, w.exchange.String()).Set(time.Since(oldest).Seconds())
}

func writeBatch[T any](w *ExecutionWriter, kind string, records []T, upsert func(context.Context, []T) error) {
	err := upsert(w.ctx, records)
	if err == nil {
		metricsExecutionFeedPersistRecords.WithLabelValues(w.sessionName, w.exchange.String(), kind, "written").Add(float64(len(records)))
		return
	}

	if len(records) > 1 && w.ctx.Err() == nil {
		w.logger.WithError(err).Warnf("unable to write a batch of %d %ss, writing them one by one", len(records), kind)
		for i := range records {
			writeBatch(w, kind, records[i:i+1], upsert)
		}
		return
	}

	metricsExecutionFeedPersistRecords.WithLabelValues(w.sessionName, w.exchange.String(), kind, "failed").Add(float64(len(records)))
	w.logger.WithError(err).Errorf("unable to write %d %s(s) to the database", len(records), kind)
}

// Close stops taking records and writes the ones queued, for at most the
// timeout. Then it aborts the write in flight, and reports how many records
// were lost.
func (w *ExecutionWriter) Close(timeout time.Duration) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	close(w.stopC)
	w.mu.Unlock()

	queued := len(w.recordC)
	if queued > 0 {
		w.logger.Infof("flushing %d records to the database", queued)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-w.doneC:
		w.cancel()
		return nil

	case <-timer.C:
		w.cancel()
		<-w.doneC
		return fmt.Errorf("the database flush timed out after %s; the next startup backfill writes what it lost", timeout)
	}
}
