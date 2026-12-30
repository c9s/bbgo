package bbgo

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

func TestClosePosition_AvailableBelowMinQuantity(t *testing.T) {
	market := getTestMarket()

	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()

	mockEx := mocks.NewMockExchange(mockCtrl)
	mockEx.EXPECT().Name().Return(types.ExchangeName("test")).AnyTimes()
	mockEx.EXPECT().NewStream().Return(&types.StandardStream{}).Times(2)

	session := NewExchangeSession("test", mockEx)
	assert.NotNil(t, session)

	session.markets[market.Symbol] = market
	session.Account.UpdateBalances(types.BalanceMap{
		"BTC": {
			Currency:  "BTC",
			Available: fixedpoint.MustNewFromString("0.0005"),
		},
	})

	position := types.NewPositionFromMarket(market)
	position.AverageCost = fixedpoint.NewFromFloat(20000.0)
	position.Base = fixedpoint.NewFromFloat(1.0)

	orderExecutor := NewGeneralOrderExecutor(session, "BTCUSDT", "test", "test-01", position)
	err := orderExecutor.ClosePosition(context.Background(), fixedpoint.One)
	assert.NoError(t, err)
}

func TestClosePosition_MinQuantity(t *testing.T) {
	market := getTestMarket()

	for _, testCase := range []struct {
		name        string
		base        string
		averageCost float64
		minNotional float64
		submit      bool
	}{
		{"the minimum quantity", "0.001", 20000.0, 10.0, true},
		{"the minimum quantity, short", "-0.001", 20000.0, 10.0, true},
		{"the minimum quantity, unknown average cost", "0.001", 0.0, 10.0, true},
		{"below the minimum quantity", "0.0009", 20000.0, 10.0, false},
		{"below the minimum quantity, unknown average cost", "0.0009", 0.0, 10.0, false},
		{"the minimum quantity below the min notional", "0.001", 20000.0, 100.0, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			base := fixedpoint.MustNewFromString(testCase.base)
			price := fixedpoint.NewFromFloat(20000.0)
			market.MinNotional = fixedpoint.NewFromFloat(testCase.minNotional)

			mockEx := mocks.NewMockExchange(gomock.NewController(t))
			mockEx.EXPECT().Name().Return(types.ExchangeName("test")).AnyTimes()
			mockEx.EXPECT().NewStream().Return(&types.StandardStream{}).Times(2)
			if testCase.submit {
				mockEx.EXPECT().SubmitOrder(gomock.Any(), gomock.Any()).DoAndReturn(
					func(_ context.Context, order types.SubmitOrder) (*types.Order, error) {
						assert.Equal(t, base.Abs(), order.Quantity)
						return &types.Order{OrderID: 1, SubmitOrder: order}, nil
					})
			}

			session := NewExchangeSession("test", mockEx)
			session.Futures = true
			session.markets[market.Symbol] = market

			position := types.NewPositionFromMarket(market)
			position.AverageCost = fixedpoint.NewFromFloat(testCase.averageCost)
			position.Base = base
			assert.Equal(t, !testCase.submit, position.IsDust(price))

			orderExecutor := NewGeneralOrderExecutor(session, market.Symbol, "test", "test-01", position)
			assert.NoError(t, orderExecutor.ClosePosition(context.Background(), fixedpoint.One))
		})
	}
}

func TestGeneralOrderExecutor_BindExecutionFeed(t *testing.T) {
	market := getTestMarket()

	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()

	mockEx := mocks.NewMockExchange(mockCtrl)
	mockEx.EXPECT().Name().Return(types.ExchangeBinance).AnyTimes()
	mockEx.EXPECT().NewStream().Return(&types.StandardStream{}).Times(2)

	session := NewExchangeSession("test", mockEx)
	session.markets[market.Symbol] = market
	session.executionFeed = core.NewExecutionFeed("test", types.ExchangeBinance, nil, core.ExecutionFeedConfig{Enabled: true})
	session.executionFeed.BindStream(session.UserDataStream)

	position := types.NewPositionFromMarket(market)
	orderExecutor := NewGeneralOrderExecutor(session, market.Symbol, "test", "test-01", position)
	orderExecutor.DisableNotify()
	orderExecutor.Bind()

	assert.Equal(t, []string{market.Symbol}, session.executionFeed.ActiveSymbols(), "the executor watches its symbol")

	stream := session.UserDataStream.(*types.StandardStream)
	order := types.Order{
		OrderID:     1,
		Exchange:    types.ExchangeBinance,
		SubmitOrder: types.SubmitOrder{Symbol: market.Symbol, Side: types.SideTypeBuy, Quantity: fixedpoint.One},
		Status:      types.OrderStatusNew,
	}
	orderExecutor.OrderStore().Add(order)
	stream.EmitOrderUpdate(order)

	// an order update the stream missed reaches the order store through the feed
	partial := order
	partial.Status = types.OrderStatusPartiallyFilled
	partial.ExecutedQuantity = fixedpoint.NewFromFloat(0.5)
	session.executionFeed.HandleOrder(partial, "reconcile")
	stored, ok := orderExecutor.OrderStore().Get(order.OrderID)
	assert.True(t, ok)
	assert.Equal(t, types.OrderStatusPartiallyFilled, stored.Status)

	trade := func(id uint64) types.Trade {
		return types.Trade{
			ID:       id,
			OrderID:  order.OrderID,
			Exchange: types.ExchangeBinance,
			Symbol:   market.Symbol,
			Side:     types.SideTypeBuy,
			IsBuyer:  true,
			Price:    fixedpoint.NewFromFloat(20000),
			Quantity: fixedpoint.NewFromFloat(0.5),
		}
	}

	stream.EmitTradeUpdate(trade(1))
	session.executionFeed.HandleTrade(trade(1), types.TradeSourceRest) // read again over REST
	assert.Equal(t, "0.5", position.GetBase().String(), "the trade is applied once")

	session.executionFeed.HandleTrade(trade(2), types.TradeSourceRest) // the stream missed it
	assert.Equal(t, "1", position.GetBase().String(), "the recovered trade is applied")
}
