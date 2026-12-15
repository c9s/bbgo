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

func feedOrder(id uint64, status types.OrderStatus, executed float64) types.Order {
	return types.Order{
		OrderID:  id,
		Exchange: types.ExchangeBinance,
		SubmitOrder: types.SubmitOrder{
			Symbol:        "BTCUSDT",
			Side:          types.SideTypeBuy,
			Quantity:      fixedpoint.One,
			ClientOrderID: "bot-1",
		},
		Status:           status,
		ExecutedQuantity: fixedpoint.NewFromFloat(executed),
	}
}

func orderTrade(id uint64, order types.Order, quantity float64, at time.Time) types.Trade {
	trade := feedTrade(order.Symbol, id, at)
	trade.OrderID = order.OrderID
	trade.Quantity = fixedpoint.NewFromFloat(quantity)
	return trade
}

func recordOrders(feed *ExecutionFeed) *[]types.Order {
	var orders []types.Order
	feed.OnOrderUpdate(func(order types.Order) { orders = append(orders, order) })
	return &orders
}

func TestExecutionFeed_HandleOrder(t *testing.T) {
	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)
	orders := recordOrders(feed)

	assert.True(t, feed.HandleOrder(feedOrder(1, types.OrderStatusNew, 0), orderSourceStream))
	assert.False(t, feed.HandleOrder(feedOrder(1, types.OrderStatusNew, 0), orderSourceReconcile), "the same state read over REST")
	assert.True(t, feed.HandleOrder(feedOrder(1, types.OrderStatusPartiallyFilled, 0.5), orderSourceStream))
	assert.False(t, feed.HandleOrder(feedOrder(1, types.OrderStatusNew, 0), orderSourceStream), "a stale update")
	assert.True(t, feed.HandleOrder(feedOrder(1, types.OrderStatusFilled, 1), orderSourceReconcile))
	assert.False(t, feed.HandleOrder(feedOrder(1, types.OrderStatusFilled, 1), orderSourceStream))

	require.Len(t, *orders, 3)
	assert.Equal(t, types.OrderStatusFilled, (*orders)[2].Status)
}

func TestExecutionFeed_Reconcile(t *testing.T) {
	ctrl := gomock.NewController(t)
	openOrderQuery := mocks.NewMockExchange(ctrl)
	orderQuery := mocks.NewMockExchangeOrderQueryService(ctrl)

	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)
	feed.EnableOrderReconciliation(openOrderQuery, orderQuery)
	orders := recordOrders(feed)

	// order 1 is open, the stream reported it
	order1 := feedOrder(1, types.OrderStatusNew, 0)
	feed.HandleOrder(order1, orderSourceStream)

	// order 2 filled, the stream reported it partially filled and one trade
	order2 := feedOrder(2, types.OrderStatusPartiallyFilled, 0.5)
	feed.HandleOrder(order2, orderSourceStream)
	feed.HandleTrade(orderTrade(21, order2, 0.5, now), types.TradeSourceStream)

	// order 3 is open but the stream missed it
	order3 := feedOrder(3, types.OrderStatusNew, 0)

	later := now.Add(time.Minute)
	feed.now = func() time.Time { return later }

	order2Filled := feedOrder(2, types.OrderStatusFilled, 1)
	gomock.InOrder(
		openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return([]types.Order{order1, order3}, nil),
		orderQuery.EXPECT().QueryOrder(gomock.Any(), order2.AsQuery()).Return(&order2Filled, nil),
		orderQuery.EXPECT().QueryOrderTrades(gomock.Any(), order2Filled.AsQuery()).Return([]types.Trade{
			orderTrade(21, order2, 0.5, now),
			orderTrade(22, order2, 0.5, now),
		}, nil),
	)

	feed.Reconcile(context.Background())

	require.Len(t, *orders, 4)
	assert.Equal(t, uint64(3), (*orders)[2].OrderID, "the open order the stream missed")
	assert.Equal(t, types.OrderStatusFilled, (*orders)[3].Status, "the final state of the vanished order")

	require.Len(t, rec.trades, 2)
	assert.Equal(t, uint64(22), rec.trades[1].ID)
	assert.Equal(t, types.TradeSourceReconcile, rec.trades[1].Source)

	// nothing is missing any more: one query, no order or trade queries
	openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return([]types.Order{order1, order3}, nil)
	feed.Reconcile(context.Background())
}

func TestExecutionFeed_ReconcileQueriesTradesOnce(t *testing.T) {
	ctrl := gomock.NewController(t)
	openOrderQuery := mocks.NewMockExchange(ctrl)
	orderQuery := mocks.NewMockExchangeOrderQueryService(ctrl)

	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)
	feed.EnableOrderReconciliation(openOrderQuery, orderQuery)

	order := feedOrder(1, types.OrderStatusPartiallyFilled, 0.5)
	feed.HandleOrder(order, orderSourceStream)

	// within the grace period the trades are not checked
	openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return([]types.Order{order}, nil)
	feed.Reconcile(context.Background())

	feed.now = func() time.Time { return now.Add(time.Minute) }

	// the exchange has no trade for it yet: queried once, not on every round
	openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return([]types.Order{order}, nil).Times(2)
	orderQuery.EXPECT().QueryOrderTrades(gomock.Any(), order.AsQuery()).Return(nil, nil).Times(1)
	feed.Reconcile(context.Background())
	feed.Reconcile(context.Background())
}

func TestExecutionFeed_ReconcileSkipsOrdersNewerThanTheQuery(t *testing.T) {
	ctrl := gomock.NewController(t)
	openOrderQuery := mocks.NewMockExchange(ctrl)
	orderQuery := mocks.NewMockExchangeOrderQueryService(ctrl)

	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)
	feed.EnableOrderReconciliation(openOrderQuery, orderQuery)
	feed.Watch("BTCUSDT")

	// the order is submitted while the open orders are being queried
	order := feedOrder(1, types.OrderStatusNew, 0)
	openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").
		DoAndReturn(func(context.Context, string) ([]types.Order, error) {
			feed.now = func() time.Time { return now.Add(time.Second) }
			feed.HandleOrder(order, orderSourceStream)
			return nil, nil
		})

	// no QueryOrder: the order is not taken for vanished
	feed.Reconcile(context.Background())
}

func TestExecutionFeed_ReconcileQueriesOrdersKnownOnlyByTrades(t *testing.T) {
	ctrl := gomock.NewController(t)
	openOrderQuery := mocks.NewMockExchange(ctrl)
	orderQuery := mocks.NewMockExchangeOrderQueryService(ctrl)

	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)
	feed.EnableOrderReconciliation(openOrderQuery, orderQuery)
	orders := recordOrders(feed)

	// the order filled at once and the stream missed its order updates
	order := feedOrder(1, types.OrderStatusFilled, 1)
	feed.HandleTrade(orderTrade(11, order, 1, now), types.TradeSourceStream)

	feed.now = func() time.Time { return now.Add(time.Minute) }
	openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return(nil, nil)
	orderQuery.EXPECT().QueryOrder(gomock.Any(), types.OrderQuery{Symbol: "BTCUSDT", OrderID: "1"}).Return(&order, nil)

	feed.Reconcile(context.Background())

	require.Len(t, *orders, 1)
	assert.Equal(t, types.OrderStatusFilled, (*orders)[0].Status)
	assert.Len(t, rec.trades, 1, "the trades match the executed quantity: no trade query")
}

func TestExecutionFeed_Filter(t *testing.T) {
	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)
	feed.config.Filter.ClientOrderIDPrefix = "bot-"
	orders := recordOrders(feed)

	ours := feedOrder(1, types.OrderStatusFilled, 1)
	theirs := feedOrder(2, types.OrderStatusFilled, 1)
	theirs.ClientOrderID = "manual"

	// a trade arriving before its order is held, and its fee update replaces it
	held := orderTrade(11, ours, 1, now)
	held.FeeProcessing = true
	assert.False(t, feed.HandleTrade(held, types.TradeSourceStream))
	settled := held
	settled.FeeProcessing = false
	settled.FeeCurrency = "BNB"
	assert.False(t, feed.HandleTrade(settled, types.TradeSourceRest))
	assert.Empty(t, rec.trades)

	assert.True(t, feed.HandleOrder(ours, orderSourceStream))
	require.Len(t, rec.trades, 1, "released with its order")
	assert.Equal(t, "BNB", rec.trades[0].FeeCurrency)
	assert.Empty(t, rec.feeUpdates)

	// another process's order and trades are not emitted
	feed.HandleTrade(orderTrade(21, theirs, 1, now), types.TradeSourceStream)
	assert.False(t, feed.HandleOrder(theirs, orderSourceStream))
	assert.False(t, feed.HandleTrade(orderTrade(22, theirs, 1, now), types.TradeSourceStream))

	assert.Len(t, rec.trades, 1)
	require.Len(t, *orders, 1)
	assert.Equal(t, uint64(1), (*orders)[0].OrderID)
	assert.Empty(t, feed.pending)
}

func TestExecutionFeed_PruneOrders(t *testing.T) {
	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)
	feed.config.Filter.ClientOrderIDPrefix = "bot-"

	open := feedOrder(1, types.OrderStatusNew, 0)
	closed := feedOrder(2, types.OrderStatusFilled, 1)
	feed.HandleOrder(open, orderSourceStream)
	feed.HandleOrder(closed, orderSourceStream)

	// held for an order that never shows up
	feed.HandleTrade(orderTrade(31, feedOrder(3, types.OrderStatusFilled, 1), 1, now), types.TradeSourceStream)

	feed.prune(now.Add(feed.config.retention() + time.Second))
	assert.Len(t, feed.orders, 1, "the open order is kept")
	assert.Contains(t, feed.orders, orderKey{"BTCUSDT", 1})
	assert.Empty(t, feed.pending)
}

func TestExecutionFeed_TrackSubmittedOrder(t *testing.T) {
	ctrl := gomock.NewController(t)
	openOrderQuery := mocks.NewMockExchange(ctrl)
	orderQuery := mocks.NewMockExchangeOrderQueryService(ctrl)

	now := time.Now()
	feed, rec := newTestFeed(t, nil, now)
	feed.EnableOrderReconciliation(openOrderQuery, orderQuery)
	orders := recordOrders(feed)

	// the symbol is idle: nothing watches it and its activity expired long ago
	assert.Empty(t, feed.ActiveSymbols())

	// the order is submitted while the stream is down, fills at once, and the
	// stream misses its NEW, its FILLED and its trade
	submitted := feedOrder(1, types.OrderStatusNew, 0)
	feed.TrackSubmittedOrder(submitted)
	assert.Equal(t, []string{"BTCUSDT"}, feed.ActiveSymbols(), "the submit makes the symbol active")
	assert.Empty(t, *orders, "tracking emits nothing")

	// within the grace period the order is left alone
	openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return(nil, nil)
	feed.Reconcile(context.Background())

	later := now.Add(time.Minute)
	feed.now = func() time.Time { return later }

	filled := feedOrder(1, types.OrderStatusFilled, 1)
	gomock.InOrder(
		openOrderQuery.EXPECT().QueryOpenOrders(gomock.Any(), "BTCUSDT").Return(nil, nil),
		orderQuery.EXPECT().QueryOrder(gomock.Any(), types.OrderQuery{Symbol: "BTCUSDT", OrderID: "1"}).Return(&filled, nil),
		orderQuery.EXPECT().QueryOrderTrades(gomock.Any(), filled.AsQuery()).Return([]types.Trade{
			orderTrade(11, filled, 1, now),
		}, nil),
	)
	feed.Reconcile(context.Background())

	require.Len(t, *orders, 1)
	assert.Equal(t, types.OrderStatusFilled, (*orders)[0].Status)
	require.Len(t, rec.trades, 1)
	assert.Equal(t, types.TradeSourceReconcile, rec.trades[0].Source)
}

func TestExecutionFeed_TrackSubmittedOrderFromCallback(t *testing.T) {
	now := time.Now()
	feed, _ := newTestFeed(t, nil, now)

	// a strategy that hedges from its trade callback submits an order while the
	// feed is emitting
	feed.OnTradeUpdate(func(trade types.Trade) {
		feed.TrackSubmittedOrder(feedOrder(2, types.OrderStatusNew, 0))
	})

	done := make(chan struct{})
	go func() {
		feed.HandleTrade(feedTrade("BTCUSDT", 1, now), types.TradeSourceStream)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("TrackSubmittedOrder deadlocked inside a feed callback")
	}
}

func TestExecutionFeed_WatchSymbolsConfig(t *testing.T) {
	feed := NewExecutionFeed("test", types.ExchangeBinance, nil, ExecutionFeedConfig{
		Enabled:      true,
		WatchSymbols: []string{"ETHUSDT", "BTCUSDT"},
	})

	feed.now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, feed.ActiveSymbols(), "configured symbols never expire")

	// a Watch/Unwatch pair from a strategy leaves the configured watch in place
	feed.Watch("BTCUSDT")
	feed.Unwatch("BTCUSDT")
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, feed.ActiveSymbols())
}
