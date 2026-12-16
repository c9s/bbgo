package service

import (
	"context"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func newTestExecutionStore(t *testing.T) *ExecutionStore {
	db, err := prepareDB(t)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return NewExecutionStore(sqlx.NewDb(db.DB, "sqlite3"), types.ExchangeBinance, false, false, false)
}

func testStoreTrade(id uint64, symbol string, at time.Time) types.Trade {
	return types.Trade{
		ID:            id,
		OrderID:       id * 10,
		Exchange:      types.ExchangeBinance,
		Price:         fixedpoint.NewFromInt(100),
		Quantity:      fixedpoint.NewFromInt(1),
		QuoteQuantity: fixedpoint.NewFromInt(100),
		Symbol:        symbol,
		Side:          types.SideTypeBuy,
		IsBuyer:       true,
		Time:          types.Time(at),
		FeeCurrency:   "BNB",
		Source:        types.TradeSourceStream,
	}
}

func TestExecutionStore_Trades(t *testing.T) {
	ctx := context.Background()
	store := newTestExecutionStore(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	last, err := store.LastTradeTime(ctx, "BTCUSDT")
	require.NoError(t, err)
	assert.True(t, last.IsZero(), "no trade stored yet")

	pending := testStoreTrade(2, "BTCUSDT", base.Add(2*time.Minute))
	require.NoError(t, store.UpsertTrades(ctx, []types.Trade{
		testStoreTrade(1, "BTCUSDT", base.Add(time.Minute)),
		pending,
		// the same ID on another symbol is another trade
		testStoreTrade(1, "ETHUSDT", base.Add(3*time.Minute)),
	}))

	last, err = store.LastTradeTime(ctx, "BTCUSDT")
	require.NoError(t, err)
	assert.Equal(t, base.Add(2*time.Minute), last.UTC())

	keys, err := store.TradeKeysSince(ctx, "BTCUSDT", base.Add(90*time.Second))
	require.NoError(t, err)
	assert.Equal(t, map[types.TradeKey]struct{}{pending.Key(): {}}, keys)

	// a settled fee is written over the stored trade, which keeps its source
	settled := pending
	settled.Fee = fixedpoint.NewFromFloat(0.01)
	settled.Source = types.TradeSourceRest
	require.NoError(t, store.UpsertTrades(ctx, []types.Trade{settled}))

	var rows []types.Trade
	require.NoError(t, store.DB.Select(&rows, "SELECT fee, source FROM trades WHERE symbol = 'BTCUSDT' AND id = 2"))
	require.Len(t, rows, 1)
	assert.Equal(t, "0.01", rows[0].Fee.String())
	assert.Equal(t, types.TradeSourceStream, rows[0].Source)

	// a late copy with the fee still processing keeps the settled fee
	late := pending
	late.FeeProcessing = true
	late.FeeCurrency = ""
	require.NoError(t, store.UpsertTrades(ctx, []types.Trade{late}))

	rows = nil
	require.NoError(t, store.DB.Select(&rows, "SELECT fee, fee_currency FROM trades WHERE symbol = 'BTCUSDT' AND id = 2"))
	require.Len(t, rows, 1)
	assert.Equal(t, "0.01", rows[0].Fee.String())
	assert.Equal(t, "BNB", rows[0].FeeCurrency)
}

func TestExecutionStore_Attributes(t *testing.T) {
	ctx := context.Background()
	spot := newTestExecutionStore(t)
	margin := NewExecutionStore(spot.DB, types.ExchangeBinance, true, false, false)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	require.NoError(t, margin.UpsertTrades(ctx, []types.Trade{testStoreTrade(1, "BTCUSDT", at)}))

	last, err := spot.LastTradeTime(ctx, "BTCUSDT")
	require.NoError(t, err)
	assert.True(t, last.IsZero(), "a margin trade is not a spot trade")

	last, err = margin.LastTradeTime(ctx, "BTCUSDT")
	require.NoError(t, err)
	assert.Equal(t, at, last.UTC())
}

func TestExecutionStore_Orders(t *testing.T) {
	ctx := context.Background()
	store := newTestExecutionStore(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	order := types.Order{
		SubmitOrder: types.SubmitOrder{
			Symbol:   "BTCUSDT",
			Side:     types.SideTypeBuy,
			Type:     types.OrderTypeLimit,
			Quantity: fixedpoint.NewFromInt(2),
			Price:    fixedpoint.NewFromInt(100),
		},
		Exchange:         types.ExchangeBinance,
		OrderID:          7,
		Status:           types.OrderStatusPartiallyFilled,
		ExecutedQuantity: fixedpoint.NewFromInt(1),
		CreationTime:     types.Time(base),
		UpdateTime:       types.Time(base),
	}
	require.NoError(t, store.UpsertOrders(ctx, []types.Order{order}))

	filled := order
	filled.Status = types.OrderStatusFilled
	filled.ExecutedQuantity = fixedpoint.NewFromInt(2)
	filled.UpdateTime = types.Time(base.Add(time.Minute))
	require.NoError(t, store.UpsertOrders(ctx, []types.Order{filled}))

	last, err := store.LastOrderTime(ctx, "BTCUSDT")
	require.NoError(t, err)
	assert.Equal(t, base, last.UTC())

	ids, err := store.OrderIDsSince(ctx, "BTCUSDT", base)
	require.NoError(t, err)
	assert.Equal(t, map[uint64]struct{}{7: {}}, ids)

	var rows []types.Order
	require.NoError(t, store.DB.Select(&rows, "SELECT status, executed_quantity FROM orders WHERE order_id = 7"))
	require.Len(t, rows, 1)
	assert.Equal(t, types.OrderStatusFilled, rows[0].Status)
	assert.Equal(t, "2", rows[0].ExecutedQuantity.String())

	// a late copy that has executed less does not take the order back
	require.NoError(t, store.UpsertOrders(ctx, []types.Order{order}))

	rows = nil
	require.NoError(t, store.DB.Select(&rows, "SELECT status, executed_quantity FROM orders WHERE order_id = 7"))
	require.Len(t, rows, 1)
	assert.Equal(t, types.OrderStatusFilled, rows[0].Status)
	assert.Equal(t, "2", rows[0].ExecutedQuantity.String())
}

// The MySQL upserts must store the uuids the way TradeService and
// OrderService do, which read them back with BIN_TO_UUID.
func TestExecutionStore_MySQLStoresBinaryUUIDs(t *testing.T) {
	assert.Contains(t, mysqlUpsertTradeSQL, "IF(:order_uuid != '', UUID_TO_BIN(:order_uuid, true), '')")
	assert.Contains(t, mysqlUpsertOrderSQL, "IF(:uuid != '', UUID_TO_BIN(:uuid, true), '')")
}
