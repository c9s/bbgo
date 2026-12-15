package bbgo

import (
	"context"
	"testing"
	"time"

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

func newBindTestExecutor(t *testing.T) (*GeneralOrderExecutor, *ExchangeSession) {
	market := getTestMarket()

	mockCtrl := gomock.NewController(t)
	t.Cleanup(mockCtrl.Finish)

	mockEx := mocks.NewMockExchange(mockCtrl)
	mockEx.EXPECT().Name().Return(types.ExchangeName("test")).AnyTimes()
	mockEx.EXPECT().NewStream().DoAndReturn(func() types.Stream {
		s := types.NewStandardStream()
		return &s
	}).Times(2)

	session := NewExchangeSession("test", mockEx)
	session.markets[market.Symbol] = market

	position := types.NewPositionFromMarket(market)
	executor := NewGeneralOrderExecutor(session, market.Symbol, "test", "test-01", position)
	executor.DisableNotify()

	executor.orderStore.Add(types.Order{
		SubmitOrder: types.SubmitOrder{Symbol: market.Symbol, Quantity: fixedpoint.One},
		OrderID:     1,
		Status:      types.OrderStatusNew,
	})
	return executor, session
}

// emitPartialFill emits a partial fill of order 1 on the given stream.
func emitPartialFill(stream *types.StandardStream, executed fixedpoint.Value) {
	stream.EmitOrderUpdate(types.Order{
		SubmitOrder:      types.SubmitOrder{Symbol: "BTCUSDT", Quantity: fixedpoint.One},
		OrderID:          1,
		Status:           types.OrderStatusPartiallyFilled,
		ExecutedQuantity: executed,
	})
}

func executedQuantityOf(t *testing.T, executor *GeneralOrderExecutor) fixedpoint.Value {
	order, ok := executor.orderStore.Get(1)
	assert.True(t, ok)
	return order.ExecutedQuantity
}

func TestGeneralOrderExecutor_Bind(t *testing.T) {
	half := fixedpoint.NewFromFloat(0.5)

	t.Run("no stream falls back to the session user data stream", func(t *testing.T) {
		executor, session := newBindTestExecutor(t)
		executor.Bind()

		emitPartialFill(session.UserDataStream.(*types.StandardStream), half)
		assert.Equal(t, half, executedQuantityOf(t, executor))
	})

	t.Run("nil stream falls back to the session user data stream", func(t *testing.T) {
		executor, session := newBindTestExecutor(t)
		executor.Bind(nil)

		emitPartialFill(session.UserDataStream.(*types.StandardStream), half)
		assert.Equal(t, half, executedQuantityOf(t, executor))
	})

	t.Run("given stream is used instead of the session stream", func(t *testing.T) {
		executor, session := newBindTestExecutor(t)
		stream := types.NewStandardStream()
		executor.Bind(&stream)

		emitPartialFill(session.UserDataStream.(*types.StandardStream), half)
		assert.True(t, executedQuantityOf(t, executor).IsZero())

		emitPartialFill(&stream, half)
		assert.Equal(t, half, executedQuantityOf(t, executor))
	})

	t.Run("more than one stream panics", func(t *testing.T) {
		executor, _ := newBindTestExecutor(t)
		s1, s2 := types.NewStandardStream(), types.NewStandardStream()
		assert.Panics(t, func() { executor.Bind(&s1, &s2) })
	})

	t.Run("public-only stream panics", func(t *testing.T) {
		executor, _ := newBindTestExecutor(t)
		stream := types.NewStandardStream()
		stream.SetPublicOnly()
		assert.Panics(t, func() { executor.Bind(&stream) })
	})
}
func TestGeneralOrderExecutor_BindStreamWithExecutionFeed(t *testing.T) {
	executor, session := newBindTestExecutor(t)
	session.ExecutionFeedConfig = &core.ExecutionFeedConfig{Enabled: true}
	session.executionFeed = core.NewExecutionFeed("test", session.ExchangeName, nil, *session.ExecutionFeedConfig)
	session.executionFeed.BindStream(session.UserDataStream)

	stream := types.NewStandardStream()
	executor.Bind(&stream)

	if assert.NotNil(t, executor.executionFeed) {
		assert.NotSame(t, session.executionFeed, executor.executionFeed, "the given stream gets its own feed")
		assert.Equal(t, []string{"BTCUSDT"}, executor.executionFeed.ActiveSymbols(), "the dedicated feed watches the symbol")
	}
	assert.Empty(t, session.executionFeed.ActiveSymbols(), "the session feed does not watch the symbol")

	half := fixedpoint.NewFromFloat(0.5)
	emitPartialFill(session.UserDataStream.(*types.StandardStream), half)
	assert.True(t, executedQuantityOf(t, executor).IsZero(), "updates of the session stream are not received")

	emitPartialFill(&stream, half)
	assert.Equal(t, half, executedQuantityOf(t, executor), "updates of the given stream are received through its feed")

	trade := types.Trade{
		ID:       1,
		OrderID:  1,
		Exchange: session.ExchangeName,
		Symbol:   "BTCUSDT",
		Side:     types.SideTypeBuy,
		IsBuyer:  true,
		Price:    fixedpoint.NewFromFloat(20000),
		Quantity: half,
	}
	stream.EmitTradeUpdate(trade)
	assert.Equal(t, half, executor.Position().GetBase(), "the trade of the given stream is applied")
	assert.False(t, executor.executionFeed.HandleTrade(trade, types.TradeSourceRest), "the dedicated feed has seen the trade")
	assert.Equal(t, half, executor.Position().GetBase(), "the trade read again over REST is not applied twice")
}

func TestStreamContext(t *testing.T) {
	t.Run("closing the stream cancels the context", func(t *testing.T) {
		stream := types.NewStandardStream()
		ctx := streamContext(&stream)
		assert.NoError(t, ctx.Err())

		assert.NoError(t, stream.Close())
		assert.Eventually(t, func() bool { return ctx.Err() != nil }, time.Second, 10*time.Millisecond)
	})

	t.Run("a stream without a close signal lives as long as the process", func(t *testing.T) {
		ctx := streamContext(&types.StandardStream{})
		assert.NoError(t, ctx.Err())
		assert.Nil(t, ctx.Done())
	})
}
