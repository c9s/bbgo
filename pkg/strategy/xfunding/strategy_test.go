package xfunding

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

// newTestStrategy returns a strategy that is opening its position at the price 20000, where the min quantity
// 0.001 is above the min notional. The submitted orders are appended to the returned slice.
func newTestStrategy(t *testing.T) (*Strategy, *[]types.SubmitOrder) {
	market := types.Market{
		Symbol:          "BTCUSDT",
		BaseCurrency:    "BTC",
		QuoteCurrency:   "USDT",
		PricePrecision:  1,
		VolumePrecision: 3,
		MinNotional:     Number(5),
		MinQuantity:     Number(0.001),
		StepSize:        Number(0.001),
		TickSize:        Number(0.1),
	}

	var orders []types.SubmitOrder
	mockEx := mocks.NewMockExchange(gomock.NewController(t))
	mockEx.EXPECT().Name().Return(types.ExchangeName("test")).AnyTimes()
	mockEx.EXPECT().NewStream().Return(&types.StandardStream{}).AnyTimes()
	mockEx.EXPECT().CancelOrders(gomock.Any()).Return(nil).AnyTimes()
	mockEx.EXPECT().QueryTicker(gomock.Any(), market.Symbol).Return(&types.Ticker{Buy: Number(20000), Sell: Number(20000)}, nil).AnyTimes()
	mockEx.EXPECT().SubmitOrder(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, order types.SubmitOrder) (*types.Order, error) {
			orders = append(orders, order)
			return &types.Order{OrderID: 1, SubmitOrder: order}, nil
		}).AnyTimes()

	session := bbgo.NewExchangeSession("test", mockEx)
	session.Futures = true
	session.SetMarkets(types.MarketMap{market.Symbol: market})
	session.Account.UpdateBalances(types.BalanceMap{market.QuoteCurrency: Balance(market.QuoteCurrency, Number(100000))})

	s := &Strategy{
		Symbol:                   market.Symbol,
		Leverage:                 fixedpoint.One,
		IncrementalQuoteQuantity: Number(100),
		QuoteInvestment:          Number(1000),
		State:                    newState(),
		SpotPosition:             types.NewPositionFromMarket(market),
		FuturesPosition:          types.NewPositionFromMarket(market),
		NeutralPosition:          types.NewPositionFromMarket(market),
		spotSession:              session,
		futuresSession:           session,
		spotMarket:               market,
		futuresMarket:            market,
		minQuantity:              market.MinQuantity,
		positionType:             types.PositionShort,
	}
	s.State.PositionState = PositionOpening
	s.spotOrderExecutor = bbgo.NewGeneralOrderExecutor(session, s.Symbol, ID, "spot", s.SpotPosition)
	s.futuresOrderExecutor = bbgo.NewGeneralOrderExecutor(session, s.Symbol, ID, "futures", s.FuturesPosition)
	return s, &orders
}

func orderQuantities(orders []types.SubmitOrder) (quantities []fixedpoint.Value) {
	for _, order := range orders {
		quantities = append(quantities, order.Quantity)
	}
	return quantities
}

func TestStrategy_syncFuturesPosition_MinQuantity(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		spotBase   fixedpoint.Value
		quantities []fixedpoint.Value
	}{
		{"below the min quantity", Number(0.0004), nil},
		{"the min quantity", Number(0.001), []fixedpoint.Value{Number(0.001)}},
		{"above the min quantity", Number(0.002), []fixedpoint.Value{Number(0.002)}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			s, orders := newTestStrategy(t)
			s.SpotPosition.Base = testCase.spotBase
			s.State.TotalBaseTransfer = testCase.spotBase

			s.syncFuturesPosition(context.Background())
			assert.Equal(t, testCase.quantities, orderQuantities(*orders))
			assert.Equal(t, PositionOpening, s.State.PositionState)
		})
	}
}

func TestStrategy_increaseSpotPosition_MinQuantity(t *testing.T) {
	for _, testCase := range []struct {
		name                 string
		increment, leftQuota fixedpoint.Value
		quantities           []fixedpoint.Value
	}{
		{"left quota below the min quantity", Number(100), Number(8), nil},
		{"left quota of the min quantity", Number(100), Number(20), []fixedpoint.Value{Number(0.001)}},
		{"left quota above the min quantity", Number(100), Number(40), []fixedpoint.Value{Number(0.002)}},
		{"increment below the min quantity", Number(8), Number(1000), []fixedpoint.Value{Number(0.001)}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			s, orders := newTestStrategy(t)
			s.IncrementalQuoteQuantity = testCase.increment
			s.State.UsedQuoteInvestment = s.QuoteInvestment.Sub(testCase.leftQuota)

			s.increaseSpotPosition(context.Background())
			assert.Equal(t, testCase.quantities, orderQuantities(*orders))
		})
	}
}

func TestStrategy_reduceFuturesPosition_MinQuantity(t *testing.T) {
	for _, testCase := range []struct {
		name           string
		base, quantity fixedpoint.Value
	}{
		{"below the min quantity", Number(-0.0004), Number(0.001)},
		{"the min quantity", Number(-0.001), Number(0.001)},
		{"above the min quantity", Number(-0.002), Number(0.002)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			s, orders := newTestStrategy(t)
			s.State.PositionState = PositionClosing
			s.FuturesPosition.Base = testCase.base

			s.reduceFuturesPosition(context.Background())
			if assert.Len(t, *orders, 1) {
				order := (*orders)[0]
				assert.Equal(t, types.SideTypeBuy, order.Side)
				assert.Equal(t, testCase.quantity, order.Quantity)
				assert.True(t, order.ReduceOnly)
				assert.False(t, order.ClosePosition)
			}
		})
	}
}
