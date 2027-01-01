package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/pb"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

func TestTimeInForceConversion(t *testing.T) {
	pairs := []struct {
		pb    pb.TimeInForce
		types types.TimeInForce
	}{
		{pb.TimeInForce_TIME_IN_FORCE_UNSPECIFIED, ""},
		{pb.TimeInForce_GTC, types.TimeInForceGTC},
		{pb.TimeInForce_IOC, types.TimeInForceIOC},
		{pb.TimeInForce_FOK, types.TimeInForceFOK},
		{pb.TimeInForce_GTT, types.TimeInForceGTT},
	}
	for _, p := range pairs {
		assert.Equal(t, p.types, ToTimeInForce(p.pb), "ToTimeInForce(%v)", p.pb)
		assert.Equal(t, p.pb, TransTimeInForce(p.types), "TransTimeInForce(%q)", p.types)
	}

	assert.Equal(t, types.TimeInForce(""), ToTimeInForce(pb.TimeInForce(99)))
	assert.Equal(t, pb.TimeInForce_TIME_IN_FORCE_UNSPECIFIED, TransTimeInForce("UNKNOWN"))
}

func TestSideEffectConversion(t *testing.T) {
	pairs := []struct {
		pb    pb.SideEffect
		types types.MarginOrderSideEffectType
	}{
		{pb.SideEffect_NO_SIDE_EFFECT, types.SideEffectTypeNoSideEffect},
		{pb.SideEffect_MARGIN_BUY, types.SideEffectTypeMarginBuy},
		{pb.SideEffect_AUTO_REPAY, types.SideEffectTypeAutoRepay},
		{pb.SideEffect_AUTO_BORROW_REPAY, types.SideEffectTypeAutoBorrowRepay},
	}
	for _, p := range pairs {
		assert.Equal(t, p.types, ToSideEffect(p.pb), "ToSideEffect(%v)", p.pb)
		assert.Equal(t, p.pb, TransSideEffect(p.types), "TransSideEffect(%q)", p.types)
	}

	assert.Equal(t, types.SideEffectTypeNoSideEffect, ToSideEffect(pb.SideEffect(99)))
	assert.Equal(t, pb.SideEffect_NO_SIDE_EFFECT, TransSideEffect(""))
	assert.Equal(t, pb.SideEffect_NO_SIDE_EFFECT, TransSideEffect("UNKNOWN"))
}

func TestToSubmitOrders(t *testing.T) {
	orders := ToSubmitOrders([]*pb.SubmitOrder{
		{
			Symbol:      testSymbol,
			Side:        pb.Side_SELL,
			OrderType:   pb.OrderType_LIMIT,
			Price:       "100",
			Quantity:    "2",
			StopPrice:   "0",
			ReduceOnly:  true,
			TimeInForce: pb.TimeInForce_IOC,
			SideEffect:  pb.SideEffect_AUTO_REPAY,
		},
		{
			Symbol:    "ETHUSDT",
			Side:      pb.Side_BUY,
			OrderType: pb.OrderType_MARKET,
			Price:     "0",
			Quantity:  "1",
			StopPrice: "0",
		},
	})
	require.Len(t, orders, 2)

	assert.True(t, orders[0].ReduceOnly)
	assert.Equal(t, types.TimeInForceIOC, orders[0].TimeInForce)
	assert.Equal(t, types.SideEffectTypeAutoRepay, orders[0].MarginSideEffect)

	// unset fields keep the previous defaults
	assert.False(t, orders[1].ReduceOnly)
	assert.Equal(t, types.TimeInForce(""), orders[1].TimeInForce)
	assert.Equal(t, types.SideEffectTypeNoSideEffect, orders[1].MarginSideEffect)
}

func TestTransOrder(t *testing.T) {
	session := &bbgo.ExchangeSession{}
	updatedAt := time.UnixMilli(1700000000123)

	order := types.Order{
		SubmitOrder: types.SubmitOrder{
			Symbol:           testSymbol,
			Side:             types.SideTypeBuy,
			Type:             types.OrderTypeLimit,
			Price:            Number(100),
			Quantity:         Number(2),
			AveragePrice:     Number(99.5),
			TimeInForce:      types.TimeInForceFOK,
			MarginSideEffect: types.SideEffectTypeMarginBuy,
			ReduceOnly:       true,
		},
		Exchange:   types.ExchangeBinance,
		OrderID:    42,
		UUID:       "order-uuid",
		IsWorking:  true,
		UpdateTime: types.Time(updatedAt),
	}

	pbOrder := TransOrder(session, order)
	assert.True(t, pbOrder.ReduceOnly)
	assert.Equal(t, pb.TimeInForce_FOK, pbOrder.TimeInForce)
	assert.Equal(t, pb.SideEffect_MARGIN_BUY, pbOrder.SideEffect)
	assert.Equal(t, "99.5", pbOrder.AveragePrice)
	assert.Equal(t, updatedAt.UnixMilli(), pbOrder.UpdatedAt)
	assert.True(t, pbOrder.IsWorking)
	require.NotNil(t, pbOrder.Uuid)
	assert.Equal(t, "order-uuid", pbOrder.GetUuid())

	order.UUID = ""
	assert.Nil(t, TransOrder(session, order).Uuid)
}

func TestTransTrade(t *testing.T) {
	session := &bbgo.ExchangeSession{}

	trade := types.Trade{
		ID:            7,
		OrderID:       42,
		OrderUUID:     "order-uuid",
		Exchange:      types.ExchangeBinance,
		Symbol:        testSymbol,
		Side:          types.SideTypeSell,
		Price:         Number(100),
		Quantity:      Number(2),
		QuoteQuantity: Number(200),
		Fee:           Number(0.1),
		FeeCurrency:   "USDT",
	}

	pbTrade := TransTrade(session, trade)
	assert.Equal(t, uint64(42), pbTrade.OrderId)
	assert.Equal(t, "200", pbTrade.QuoteQuantity)
	require.NotNil(t, pbTrade.Uuid)
	assert.Equal(t, "order-uuid", pbTrade.GetUuid())

	trade.OrderUUID = ""
	assert.Nil(t, TransTrade(session, trade).Uuid)
}

func TestTransMarketTrade(t *testing.T) {
	session := &bbgo.ExchangeSession{}

	marketData := TransMarketTrade(session, types.Trade{
		ID:            7,
		Exchange:      types.ExchangeBinance,
		Symbol:        testSymbol,
		Side:          types.SideTypeBuy,
		Price:         Number(100),
		Quantity:      Number(2),
		QuoteQuantity: Number(200),
	})
	require.Len(t, marketData.Trades, 1)

	pbTrade := marketData.Trades[0]
	assert.Equal(t, "200", pbTrade.QuoteQuantity)
	assert.Zero(t, pbTrade.OrderId)
	assert.Nil(t, pbTrade.Uuid)
}
