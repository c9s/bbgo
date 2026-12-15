package core

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// memoryExecutionStore is an ExecutionStore in memory. A write blocks while
// block is open, and a batch holding a trade ID in failIDs fails.
type memoryExecutionStore struct {
	mu      sync.Mutex
	trades  map[types.TradeKey]types.Trade
	orders  map[uint64]types.Order
	batches int

	block   chan struct{}
	failIDs map[uint64]bool
}

func newMemoryExecutionStore() *memoryExecutionStore {
	return &memoryExecutionStore{
		trades: make(map[types.TradeKey]types.Trade),
		orders: make(map[uint64]types.Order),
	}
}

func (s *memoryExecutionStore) wait(ctx context.Context) error {
	if s.block == nil {
		return nil
	}
	select {
	case <-s.block:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *memoryExecutionStore) LastTradeTime(_ context.Context, symbol string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var last time.Time
	for _, t := range s.trades {
		if t.Symbol == symbol && t.Time.Time().After(last) {
			last = t.Time.Time()
		}
	}
	return last, nil
}

func (s *memoryExecutionStore) LastOrderTime(_ context.Context, symbol string) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var last time.Time
	for _, o := range s.orders {
		if o.Symbol == symbol && o.CreationTime.Time().After(last) {
			last = o.CreationTime.Time()
		}
	}
	return last, nil
}

func (s *memoryExecutionStore) TradeKeysSince(
	_ context.Context, symbol string, since time.Time,
) (map[types.TradeKey]struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	keys := make(map[types.TradeKey]struct{})
	for k, t := range s.trades {
		if t.Symbol == symbol && !t.Time.Before(since) {
			keys[k] = struct{}{}
		}
	}
	return keys, nil
}

func (s *memoryExecutionStore) OrderIDsSince(
	_ context.Context, symbol string, since time.Time,
) (map[uint64]struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ids := make(map[uint64]struct{})
	for id, o := range s.orders {
		if o.Symbol == symbol && !o.CreationTime.Time().Before(since) {
			ids[id] = struct{}{}
		}
	}
	return ids, nil
}

func (s *memoryExecutionStore) UpsertTrades(ctx context.Context, trades []types.Trade) error {
	if err := s.wait(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.batches++
	for _, t := range trades {
		if s.failIDs[t.ID] {
			return errors.New("bad trade")
		}
	}
	for _, t := range trades {
		s.trades[t.Key()] = t
	}
	return nil
}

func (s *memoryExecutionStore) UpsertOrders(ctx context.Context, orders []types.Order) error {
	if err := s.wait(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.batches++
	for _, o := range orders {
		s.orders[o.OrderID] = o
	}
	return nil
}

func (s *memoryExecutionStore) tradeIDs() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	var ids []uint64
	for _, t := range s.trades {
		ids = append(ids, t.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (s *memoryExecutionStore) orderIDs() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	var ids []uint64
	for id := range s.orders {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func newPersistTestFeed(
	t *testing.T, history types.ExchangeTradeHistoryService, store ExecutionStore, now time.Time,
	persistence ExecutionFeedPersistenceConfig,
) (*ExecutionFeed, *feedRecorder) {
	t.Helper()

	persistence.Enabled = true
	feed := NewExecutionFeed("test", types.ExchangeBinance, history, ExecutionFeedConfig{
		Enabled:     true,
		Persistence: persistence,
	})
	feed.startTime = now.Add(-time.Hour)
	feed.now = func() time.Time { return now }
	feed.EnablePersistence(store)
	t.Cleanup(func() { _ = feed.Close() })

	rec := &feedRecorder{}
	feed.OnTradeUpdate(func(trade types.Trade) { rec.trades = append(rec.trades, trade) })
	feed.OnTradeFeeUpdate(func(trade types.Trade) { rec.feeUpdates = append(rec.feeUpdates, trade) })
	return feed, rec
}

func persistOrder(symbol string, id uint64, status types.OrderStatus, executed float64, at time.Time) types.Order {
	return types.Order{
		SubmitOrder: types.SubmitOrder{
			Symbol:   symbol,
			Side:     types.SideTypeBuy,
			Type:     types.OrderTypeLimit,
			Quantity: fixedpoint.NewFromInt(2),
		},
		Exchange:         types.ExchangeBinance,
		OrderID:          id,
		Status:           status,
		ExecutedQuantity: fixedpoint.NewFromFloat(executed),
		CreationTime:     types.Time(at),
		UpdateTime:       types.Time(at),
	}
}

func TestExecutionFeedPersistence_WritesWhatIsEmitted(t *testing.T) {
	now := time.Now()
	store := newMemoryExecutionStore()
	feed, rec := newPersistTestFeed(t, nil, store, now, ExecutionFeedPersistenceConfig{})

	processing := feedTrade("BTCUSDT", 1, now)
	processing.FeeProcessing = true
	feed.HandleTrade(processing, types.TradeSourceStream)
	feed.HandleTrade(feedTrade("BTCUSDT", 2, now), types.TradeSourceRest)

	settled := processing
	settled.FeeProcessing = false
	settled.Fee = fixedpoint.NewFromFloat(0.1)
	feed.HandleTrade(settled, types.TradeSourceRest)

	feed.HandleOrder(persistOrder("BTCUSDT", 10, types.OrderStatusNew, 0, now), orderSourceStream)
	feed.HandleOrder(persistOrder("BTCUSDT", 10, types.OrderStatusFilled, 2, now), orderSourceStream)
	feed.HandleOrder(persistOrder("BTCUSDT", 11, types.OrderStatusCanceled, 0, now), orderSourceStream)
	feed.HandleOrder(persistOrder("BTCUSDT", 12, types.OrderStatusPartiallyFilled, 1, now), orderSourceStream)

	require.NoError(t, feed.Close())

	assert.Equal(t, []uint64{1, 2}, store.tradeIDs())
	assert.Equal(t, "0.1", store.trades[settled.Key()].Fee.String(), "the settled fee is written over")
	assert.Equal(t, []uint64{10}, store.orderIDs(), "only a closed order that traded is written")
	assert.Len(t, rec.trades, 2)
}

func TestExecutionFeedPersistence_DropsWhenFull(t *testing.T) {
	now := time.Now()
	store := newMemoryExecutionStore()
	store.block = make(chan struct{})
	feed, _ := newPersistTestFeed(t, nil, store, now, ExecutionFeedPersistenceConfig{BufferSize: 1, BatchSize: 1})

	start := time.Now()
	for i := uint64(1); i <= 10; i++ {
		feed.HandleTrade(feedTrade("BTCUSDT", i, now), types.TradeSourceStream)
	}
	assert.Less(t, time.Since(start), time.Second, "a blocked database does not block the feed")

	close(store.block)
	require.NoError(t, feed.Close())

	written := store.tradeIDs()
	assert.NotEmpty(t, written)
	assert.Less(t, len(written), 10, "the trades that did not fit were dropped")
}

func TestExecutionFeedPersistence_CloseTimesOut(t *testing.T) {
	now := time.Now()
	store := newMemoryExecutionStore()
	store.block = make(chan struct{})
	feed, _ := newPersistTestFeed(t, nil, store, now, ExecutionFeedPersistenceConfig{
		BatchSize:       1,
		ShutdownTimeout: types.Duration(50 * time.Millisecond),
	})

	feed.HandleTrade(feedTrade("BTCUSDT", 1, now), types.TradeSourceStream)
	assert.Error(t, feed.Close())
	assert.NoError(t, feed.Close(), "closing again is a no-op")
}

func TestExecutionFeedPersistence_BadRecordDoesNotLoseTheBatch(t *testing.T) {
	now := time.Now()
	store := newMemoryExecutionStore()
	store.failIDs = map[uint64]bool{2: true}
	feed, _ := newPersistTestFeed(t, nil, store, now, ExecutionFeedPersistenceConfig{})

	for i := uint64(1); i <= 3; i++ {
		feed.HandleTrade(feedTrade("BTCUSDT", i, now), types.TradeSourceStream)
	}
	require.NoError(t, feed.Close())

	assert.Equal(t, []uint64{1, 3}, store.tradeIDs())
}

// fakeTradeHistory serves trades and closed orders by time, the way an
// exchange does, for the batch queries of the backfill.
type fakeTradeHistory struct {
	trades []types.Trade
	orders []types.Order
}

func (h *fakeTradeHistory) QueryTrades(
	_ context.Context, symbol string, options *types.TradeQueryOptions,
) ([]types.Trade, error) {
	var out []types.Trade
	for _, t := range h.trades {
		if t.Symbol != symbol || t.ID <= options.LastTradeID {
			continue
		}
		if options.StartTime != nil && t.Time.Before(*options.StartTime) {
			continue
		}
		if options.EndTime != nil && t.Time.After(*options.EndTime) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (h *fakeTradeHistory) QueryClosedOrders(
	_ context.Context, symbol string, since, until time.Time, lastOrderID uint64,
) ([]types.Order, error) {
	var out []types.Order
	for _, o := range h.orders {
		at := o.CreationTime.Time()
		if o.Symbol == symbol && o.OrderID > lastOrderID && !at.Before(since) && !at.After(until) {
			out = append(out, o)
		}
	}
	return out, nil
}

func TestExecutionFeedPersistence_Backfill(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	started := now.Add(-time.Hour)

	history := &fakeTradeHistory{
		trades: []types.Trade{
			feedTrade("BTCUSDT", 1, started.Add(-3*time.Hour)), // before the checkpoint
			feedTrade("BTCUSDT", 2, started.Add(-2*time.Hour)), // stored: the checkpoint
			feedTrade("BTCUSDT", 3, started.Add(-time.Hour)),   // missing
			feedTrade("BTCUSDT", 4, started.Add(time.Minute)),  // after the start: the feed's own
		},
		orders: []types.Order{
			persistOrder("BTCUSDT", 30, types.OrderStatusFilled, 2, started.Add(-time.Hour)),
			persistOrder("BTCUSDT", 31, types.OrderStatusCanceled, 0, started.Add(-time.Hour)),
		},
	}

	store := newMemoryExecutionStore()
	stored := history.trades[1]
	store.trades[stored.Key()] = stored

	feed, rec := newPersistTestFeed(t, history, store, now, ExecutionFeedPersistenceConfig{})
	feed.Watch("BTCUSDT")

	feed.Backfill(context.Background())
	require.NoError(t, feed.Close())

	assert.Equal(t, []uint64{2, 3}, store.tradeIDs(), "only the missing trade from before the start is written")
	assert.Equal(t, types.TradeSourceRest, store.trades[history.trades[2].Key()].Source)
	assert.Equal(t, []uint64{30}, store.orderIDs())
	assert.Empty(t, rec.trades, "a backfilled trade is not emitted")
	assert.True(t, feed.backfilled["BTCUSDT"])
}

func TestExecutionFeedPersistence_BackfillFloor(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	started := now.Add(-time.Hour)

	history := &fakeTradeHistory{
		trades: []types.Trade{
			feedTrade("BTCUSDT", 1, started.Add(-3*time.Hour)),
			feedTrade("BTCUSDT", 2, started.Add(-30*time.Minute)),
		},
	}

	store := newMemoryExecutionStore()
	feed, _ := newPersistTestFeed(t, history, store, now, ExecutionFeedPersistenceConfig{
		MaxBackfill: types.Duration(time.Hour),
	})
	feed.Watch("BTCUSDT")

	feed.Backfill(context.Background())
	require.NoError(t, feed.Close())

	assert.Equal(t, []uint64{2}, store.tradeIDs(), "an empty store is backfilled MaxBackfill back")
}

func TestBackfillSince(t *testing.T) {
	floor := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	assert.Equal(t, floor, backfillSince(time.Time{}, floor), "nothing stored")
	assert.Equal(t, floor, backfillSince(floor.Add(-time.Hour), floor), "stored before the floor")
	assert.Equal(t, floor.Add(time.Hour-executionFeedBackfillOverlap), backfillSince(floor.Add(time.Hour), floor))
}
