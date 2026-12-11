package core

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

type feedRecorder struct {
	trades     []types.Trade
	feeUpdates []types.Trade
}

func newTestFeed(
	t *testing.T, history types.ExchangeTradeHistoryService, now time.Time,
) (*ExecutionFeed, *feedRecorder) {
	t.Helper()

	feed := NewExecutionFeed("test", types.ExchangeBinance, history, ExecutionFeedConfig{Enabled: true})
	feed.startTime = now.Add(-time.Hour)
	feed.now = func() time.Time { return now }

	rec := &feedRecorder{}
	feed.OnTradeUpdate(func(trade types.Trade) { rec.trades = append(rec.trades, trade) })
	feed.OnTradeFeeUpdate(func(trade types.Trade) { rec.feeUpdates = append(rec.feeUpdates, trade) })
	return feed, rec
}

func feedTrade(symbol string, id uint64, at time.Time) types.Trade {
	return types.Trade{
		Exchange: types.ExchangeBinance,
		Symbol:   symbol,
		ID:       id,
		OrderID:  id * 10,
		Side:     types.SideTypeBuy,
		Time:     types.Time(at),
	}
}

func TestExecutionFeed_EmitsEachTradeOnce(t *testing.T) {
	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)

	stream := &types.StandardStream{}
	feed.BindStream(stream)

	a := feedTrade("BTCUSDT", 1, now)
	stream.EmitTradeUpdate(a)
	assert.False(t, feed.HandleTrade(a, types.TradeSourceRest), "a stream trade read again over REST")

	// the stream missed this one
	b := feedTrade("BTCUSDT", 2, now)
	assert.True(t, feed.HandleTrade(b, types.TradeSourceRest))
	assert.False(t, feed.HandleTrade(b, types.TradeSourceRest))

	// Binance numbers trades per symbol: the same ID on another symbol is another trade
	c := feedTrade("ETHUSDT", 1, now)
	assert.True(t, feed.HandleTrade(c, types.TradeSourceRest))

	require.Len(t, rec.trades, 3)
	assert.Equal(t, types.TradeSourceStream, rec.trades[0].Source)
	assert.Equal(t, types.TradeSourceRest, rec.trades[1].Source)
	assert.Equal(t, "ETHUSDT", rec.trades[2].Symbol)
	assert.Empty(t, rec.feeUpdates)
}

func TestExecutionFeed_FeeUpdate(t *testing.T) {
	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)

	processing := feedTrade("BTCUSDT", 1, now)
	processing.FeeProcessing = true

	settled := processing
	settled.FeeProcessing = false
	settled.Fee = fixedpoint.NewFromFloat(0.001)
	settled.FeeCurrency = "BNB"

	assert.True(t, feed.HandleTrade(processing, types.TradeSourceStream), "emitted at once, fee pending")
	assert.False(t, feed.HandleTrade(processing, types.TradeSourceRest), "still processing: nothing new")
	assert.False(t, feed.HandleTrade(settled, types.TradeSourceRest), "the fee update is not a new trade")
	assert.False(t, feed.HandleTrade(settled, types.TradeSourceStream), "the fee update is emitted once")

	require.Len(t, rec.trades, 1)
	require.Len(t, rec.feeUpdates, 1)
	assert.Equal(t, "BNB", rec.feeUpdates[0].FeeCurrency)
	assert.Equal(t, settled.Fee, rec.feeUpdates[0].Fee)
	assert.False(t, rec.feeUpdates[0].FeeProcessing)
}

func TestExecutionFeed_ActiveSymbols(t *testing.T) {
	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)

	feed.Watch("BTCUSDT")
	feed.Watch("BTCUSDT")
	feed.Unwatch("BTCUSDT")
	assert.Equal(t, []string{"BTCUSDT"}, feed.ActiveSymbols(), "watched twice, released once")
	feed.Unwatch("BTCUSDT")
	assert.Empty(t, feed.ActiveSymbols())
	feed.Unwatch("BTCUSDT") // releasing more than watched is harmless
	assert.Empty(t, feed.ActiveSymbols())

	// an open order keeps its symbol active, whatever the TTL
	stream := &types.StandardStream{}
	feed.BindStream(stream)
	order := types.Order{OrderID: 1, SubmitOrder: types.SubmitOrder{Symbol: "ETHUSDT"}, Status: types.OrderStatusNew}
	stream.EmitOrderUpdate(order)

	later := now.Add(2 * time.Hour)
	feed.now = func() time.Time { return later }
	assert.Equal(t, []string{"ETHUSDT"}, feed.ActiveSymbols())

	// once closed, the symbol stays active for the TTL after its last update
	order.Status = types.OrderStatusFilled
	stream.EmitOrderUpdate(order)
	assert.Equal(t, []string{"ETHUSDT"}, feed.ActiveSymbols())

	expired := later.Add(time.Duration(feed.config.ActiveSymbolTTL))
	feed.now = func() time.Time { return expired }
	assert.Empty(t, feed.ActiveSymbols())

	// a new trade makes its symbol active
	feed.HandleTrade(feedTrade("BNBUSDT", 1, expired), types.TradeSourceStream)
	assert.Equal(t, []string{"BNBUSDT"}, feed.ActiveSymbols())
}

func TestExecutionFeed_Poll(t *testing.T) {
	ctrl := gomock.NewController(t)
	history := mocks.NewMockExchangeTradeHistoryService(ctrl)

	now := time.Now()
	feed, rec := newTestFeed(t, history, now)
	feed.Watch("BTCUSDT")

	t1, t2, t3 := now.Add(-3*time.Minute), now.Add(-2*time.Minute), now.Add(-time.Minute)

	// the stream saw trade 1 only
	feed.HandleTrade(feedTrade("BTCUSDT", 1, t1), types.TradeSourceStream)

	since := now.Add(-time.Duration(feed.config.Lookback))
	gomock.InOrder(
		history.EXPECT().
			QueryTrades(gomock.Any(), "BTCUSDT", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, q *types.TradeQueryOptions) ([]types.Trade, error) {
				assert.Equal(t, since, *q.StartTime)
				assert.Equal(t, uint64(0), q.LastTradeID)
				// out of order on purpose
				return []types.Trade{
					feedTrade("BTCUSDT", 2, t2),
					feedTrade("BTCUSDT", 1, t1),
				}, nil
			}),
		history.EXPECT().
			QueryTrades(gomock.Any(), "BTCUSDT", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, q *types.TradeQueryOptions) ([]types.Trade, error) {
				// the next page starts at the last trade of the previous one
				assert.Equal(t, t2, *q.StartTime)
				assert.Equal(t, uint64(2), q.LastTradeID)
				return []types.Trade{
					feedTrade("BTCUSDT", 2, t2),
					feedTrade("BTCUSDT", 3, t3),
				}, nil
			}),
		history.EXPECT().
			QueryTrades(gomock.Any(), "BTCUSDT", gomock.Any()).
			Return([]types.Trade{feedTrade("BTCUSDT", 3, t3)}, nil),
	)

	feed.Poll(context.Background(), since)

	require.Len(t, rec.trades, 3)
	assert.Equal(t, uint64(2), rec.trades[1].ID)
	assert.Equal(t, types.TradeSourceRest, rec.trades[1].Source)
	assert.Equal(t, uint64(3), rec.trades[2].ID)
}

func TestExecutionFeed_PollClampsToStart(t *testing.T) {
	ctrl := gomock.NewController(t)
	history := mocks.NewMockExchangeTradeHistoryService(ctrl)

	now := time.Now()
	feed, _ := newTestFeed(t, history, now)
	feed.startTime = now.Add(-time.Minute)
	feed.Watch("BTCUSDT")

	history.EXPECT().
		QueryTrades(gomock.Any(), "BTCUSDT", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, q *types.TradeQueryOptions) ([]types.Trade, error) {
			assert.Equal(t, feed.startTime, *q.StartTime, "no history from before the feed ran")
			return nil, nil
		})

	feed.Poll(context.Background(), now.Add(-time.Hour))
}

func TestExecutionFeed_ReconnectBackfill(t *testing.T) {
	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)

	stream := &types.StandardStream{}
	feed.BindStream(stream)

	// the first connect is not a reconnect
	stream.EmitConnect()
	assert.Len(t, feed.backfillC, 0)

	stream.EmitDisconnect()
	feed.now = func() time.Time { return now.Add(time.Minute) }
	stream.EmitDisconnect() // a second disconnect keeps the first time
	stream.EmitConnect()

	require.Len(t, feed.backfillC, 1)
	assert.Equal(t, now.Add(-executionFeedReconnectMargin), <-feed.backfillC)
}

func TestExecutionFeed_Prune(t *testing.T) {
	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)

	old := feedTrade("BTCUSDT", 1, now)
	feed.HandleTrade(old, types.TradeSourceStream)

	feed.prune(now.Add(feed.config.retention() - time.Second))
	assert.False(t, feed.HandleTrade(old, types.TradeSourceRest), "still remembered")

	feed.prune(now.Add(feed.config.retention() + time.Second))
	assert.Len(t, feed.seen, 0)
	assert.Len(t, rec.trades, 1)
}
