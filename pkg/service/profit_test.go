package service

import (
	"context"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func TestProfitService(t *testing.T) {
	db, err := prepareDB(t)
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	xdb := sqlx.NewDb(db.DB, "sqlite3")
	service := &ProfitService{DB: xdb}

	err = service.Insert(types.Profit{
		Symbol:        "BTCUSDT",
		BaseCurrency:  "BTC",
		QuoteCurrency: "USDT",
		AverageCost:   fixedpoint.NewFromFloat(44000),
		Profit:        fixedpoint.NewFromFloat(1.01),
		NetProfit:     fixedpoint.NewFromFloat(0.98),
		TradeID:       99,
		Side:          types.SideTypeSell,
		Price:         fixedpoint.NewFromFloat(44300),
		Quantity:      fixedpoint.NewFromFloat(0.001),
		QuoteQuantity: fixedpoint.NewFromFloat(44.0),
		Exchange:      types.ExchangeMax,
		TradedAt:      time.Now(),
	})
	assert.NoError(t, err)
}

func TestProfitService_QueryLast(t *testing.T) {
	db, err := prepareDB(t)
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	ctx := context.Background()
	service := &ProfitService{DB: sqlx.NewDb(db.DB, "sqlite3")}
	now := time.Now().Truncate(time.Millisecond)

	insert := func(id uint64, instanceID, symbol string, tradedAt time.Time) {
		assert.NoError(t, service.Insert(types.Profit{
			Strategy:           "xmaker",
			StrategyInstanceID: instanceID,
			Symbol:             symbol,
			Profit:             fixedpoint.NewFromFloat(1.5),
			NetProfit:          fixedpoint.NewFromFloat(-0.5),
			TradeID:            id,
			Side:               types.SideTypeSell,
			Exchange:           types.ExchangeMax,
			TradedAt:           tradedAt,
		}))
	}

	insert(1, "xmaker:BTCUSDT", "BTCUSDT", now.Add(-1*time.Hour))
	insert(2, "xmaker:BTCUSDT", "BTCUSDT", now.Add(-3*time.Hour))
	insert(3, "xmaker:BTCUSDT", "BTCUSDT", now.Add(-2*time.Hour))
	insert(4, "xmaker:ETHUSDT", "ETHUSDT", now)
	insert(5, "other:BTCUSDT", "BTCUSDT", now)

	options := ProfitQueryOptions{Strategy: "xmaker", StrategyInstanceID: "xmaker:BTCUSDT", Symbol: "BTCUSDT"}
	profits, err := service.QueryLast(ctx, options, 10)
	assert.NoError(t, err)
	if assert.Len(t, profits, 3) {
		assert.Equal(t, uint64(1), profits[0].TradeID)
		assert.Equal(t, uint64(3), profits[1].TradeID)
		assert.Equal(t, uint64(2), profits[2].TradeID)
		assert.Equal(t, 1.5, profits[0].Profit.Float64())
		assert.Equal(t, -0.5, profits[0].NetProfit.Float64())
		assert.True(t, now.Add(-1*time.Hour).Equal(profits[0].TradedAt))
	}

	profits, err = service.QueryLast(ctx, options, 2)
	assert.NoError(t, err)
	assert.Len(t, profits, 2)

	options.StartTime = now.Add(-150 * time.Minute)
	options.EndTime = now.Add(-90 * time.Minute)
	profits, err = service.QueryLast(ctx, options, 10)
	assert.NoError(t, err)
	assert.Len(t, profits, 1)
}
