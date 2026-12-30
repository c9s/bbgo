package twap

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

const (
	testSymbol = "SOLUSDT"
	testQuote  = "USDT"
)

func getSessionTestMarket() types.Market {
	return types.Market{
		Exchange:        types.ExchangeMax,
		Symbol:          testSymbol,
		PricePrecision:  2,
		VolumePrecision: 4,
		QuoteCurrency:   testQuote,
		BaseCurrency:    "SOL",
		MinNotional:     Number(10),
		MinAmount:       Number(10),
		MinQuantity:     Number(0.01),
		StepSize:        Number(0.0001),
		TickSize:        Number(0.01),
	}
}

// newTestSession builds a session on standard streams, so the test can emit events on
// them, and on an exchange mock that fails the test if anything opens a new stream.
func newTestSession(mockEx *mocks.MockExchange, market types.Market, balances types.BalanceMap) *bbgo.ExchangeSession {
	session := &bbgo.ExchangeSession{
		ExchangeSessionConfig: bbgo.ExchangeSessionConfig{
			Name:         "max",
			ExchangeName: types.ExchangeMax,
		},
		Exchange:         mockEx,
		MarketDataStream: &types.StandardStream{},
		UserDataStream:   &types.StandardStream{},
		Account:          types.NewAccount(),
	}
	session.SetMarkets(types.MarketMap{market.Symbol: market})
	session.Account.UpdateBalances(balances)
	return session
}

func newTestSessionExecutor(
	t *testing.T, position *types.Position, target, slice fixedpoint.Value,
) (*FixedQuantityExecutor, *bbgo.ExchangeSession, *mocks.MockExchange) {
	mockCtrl := gomock.NewController(t)
	mockEx := mocks.NewMockExchange(mockCtrl)

	market := getSessionTestMarket()
	session := newTestSession(mockEx, market, types.BalanceMap{
		testQuote: {Currency: testQuote, Available: Number(100_000)},
	})

	if position == nil {
		position = types.NewPositionFromMarket(market)
	}

	orderExecutor := bbgo.NewGeneralOrderExecutor(session, market.Symbol, "test", "test:SOLUSDT", position)
	orderExecutor.DisableNotify()
	orderExecutor.Bind()

	e := NewSessionExecutor(session, orderExecutor, market.Symbol, market, types.SideTypeBuy, target, slice)

	// the tests below call the sizing methods directly, without Start
	e.executionCtx, e.cancelExecution = context.WithCancel(context.Background())
	t.Cleanup(e.cancelExecution)

	return e, session, mockEx
}

func emitSnapshot(stream *types.StandardStream, symbol string, bid, ask float64) {
	stream.EmitBookSnapshot(types.SliceOrderBook{
		Symbol: symbol,
		Bids: types.PriceVolumeSlice{
			{Price: Number(bid), Volume: Number(10)},
			{Price: Number(bid - 0.1), Volume: Number(10)},
		},
		Asks: types.PriceVolumeSlice{
			{Price: Number(ask), Volume: Number(10)},
			{Price: Number(ask + 0.1), Volume: Number(10)},
		},
		Time: time.Now(),
	})
}

func TestNewSessionExecutor(t *testing.T) {
	t.Run("shares the session streams instead of opening new ones", func(t *testing.T) {
		// the mock has no NewStream expectation: calling it fails the test
		e, session, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))

		assert.False(t, e.ownsStreams)
		assert.Same(t, session.MarketDataStream, e.marketDataStream)
		assert.Same(t, session.UserDataStream, e.userDataStream)
	})

	t.Run("binds the order book to the session market data stream", func(t *testing.T) {
		e, session, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))

		emitSnapshot(session.MarketDataStream.(*types.StandardStream), testSymbol, 100, 100.5)

		bid, ok := e.orderBook.BestBid()
		if assert.True(t, ok) {
			assert.Equal(t, Number(100), bid.Price)
		}
	})

	t.Run("ignores the books of other symbols on the shared stream", func(t *testing.T) {
		e, session, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))

		emitSnapshot(session.MarketDataStream.(*types.StandardStream), "ETHUSDT", 3000, 3001)

		_, ok := e.orderBook.BestBid()
		assert.False(t, ok)
	})

	t.Run("reads the balances from the session account", func(t *testing.T) {
		e, _, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))

		// no QueryAccountBalances expectation on the mock
		balances, err := e.balanceProvider(context.Background())
		assert.NoError(t, err)
		assert.Equal(t, Number(100_000), balances[testQuote].Available)
	})

	t.Run("submits through the order executor onto the caller's position", func(t *testing.T) {
		position := types.NewPositionFromMarket(getSessionTestMarket())
		e, session, mockEx := newTestSessionExecutor(t, position, Number(10), Number(1))

		emitSnapshot(session.MarketDataStream.(*types.StandardStream), testSymbol, 100, 100.5)

		created := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol: testSymbol, Side: types.SideTypeBuy, Type: types.OrderTypeLimitMaker,
				Quantity: Number(1), Price: Number(100),
			},
			OrderID: 7, Status: types.OrderStatusNew, IsWorking: true,
		}
		mockEx.EXPECT().SubmitOrder(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, order types.SubmitOrder) (*types.Order, error) {
				assert.Equal(t, types.OrderTypeLimitMaker, order.Type)
				assert.Equal(t, Number(1), order.Quantity)
				assert.Equal(t, Number(100), order.Price)
				return &created, nil
			})

		assert.NoError(t, e.updateOrder(context.Background()))

		session.UserDataStream.(*types.StandardStream).EmitTradeUpdate(types.Trade{
			ID: 1, OrderID: 7, Exchange: types.ExchangeMax, Symbol: testSymbol,
			Side: types.SideTypeBuy, IsBuyer: true, IsMaker: true,
			Price: Number(100), Quantity: Number(1), QuoteQuantity: Number(100),
			Time: types.Time(time.Now()),
		})
		e.backend.TradeCollector().Process()

		assert.Same(t, position, e.Position())
		assert.Equal(t, Number(1), position.GetBase())
	})
}

func TestFixedQuantityExecutor_QuoteBudget(t *testing.T) {
	t.Run("caps the order by the quote left in the budget", func(t *testing.T) {
		e, _, _ := newTestSessionExecutor(t, nil, Number(100), Number(50))
		e.SetQuoteBudget(Number(1000))

		// 1000 USDT at 100 buys 10, below both the slice and the remaining 100
		quantity, err := e.calculateNewOrderQuantity(Number(100))
		assert.NoError(t, err)
		assert.Equal(t, Number(10), quantity)
	})

	t.Run("counts what is already spent", func(t *testing.T) {
		position := types.NewPositionFromMarket(getSessionTestMarket())
		position.Base = Number(6)
		position.Quote = Number(-600)

		e, _, _ := newTestSessionExecutor(t, position, Number(100), Number(50))
		e.SetQuoteBudget(Number(1000))

		quantity, err := e.calculateNewOrderQuantity(Number(100))
		assert.NoError(t, err)
		assert.Equal(t, Number(4), quantity)
	})

	t.Run("finishes once less than the min notional is left", func(t *testing.T) {
		position := types.NewPositionFromMarket(getSessionTestMarket())
		position.Base = Number(9.95)
		position.Quote = Number(-995)

		e, _, _ := newTestSessionExecutor(t, position, Number(100), Number(50))
		e.SetQuoteBudget(Number(1000))

		assert.True(t, e.isQuoteBudgetExhausted())
		assert.True(t, e.cancelContextIfTargetQuantityFilled())
		assert.Error(t, e.executionCtx.Err(), "the execution context should be canceled")
	})

	t.Run("no budget means no cap", func(t *testing.T) {
		e, _, _ := newTestSessionExecutor(t, nil, Number(100), Number(50))

		assert.False(t, e.isQuoteBudgetExhausted())

		quantity, err := e.calculateNewOrderQuantity(Number(100))
		assert.NoError(t, err)
		assert.Equal(t, Number(50), quantity)
	})
}

func TestFixedQuantityExecutor_DeadlineBehavior(t *testing.T) {
	past := time.Now().Add(-time.Minute)

	t.Run("market-orders the remainder by default", func(t *testing.T) {
		e, session, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))
		emitSnapshot(session.MarketDataStream.(*types.StandardStream), testSymbol, 100, 100.5)
		e.SetDeadlineTime(past)

		assert.False(t, e.isDeadlineStop())

		order, err := e.generateOrder()
		assert.NoError(t, err)
		if assert.NotNil(t, order) {
			assert.Equal(t, types.OrderTypeMarket, order.Type)
			assert.Equal(t, Number(10), order.Quantity)
		}
	})

	t.Run("stops with DeadlineStop", func(t *testing.T) {
		e, _, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))
		e.SetDeadlineTime(past)
		e.SetDeadlineBehavior(DeadlineStop)

		assert.True(t, e.isDeadlineStop())
	})

	t.Run("DeadlineStop does nothing before the deadline", func(t *testing.T) {
		e, _, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))
		e.SetDeadlineTime(time.Now().Add(time.Hour))
		e.SetDeadlineBehavior(DeadlineStop)

		assert.False(t, e.isDeadlineStop())
	})

	t.Run("the order updater returns at the deadline with DeadlineStop", func(t *testing.T) {
		e, _, _ := newTestSessionExecutor(t, nil, Number(10), Number(1))
		e.SetDeadlineTime(past)
		e.SetDeadlineBehavior(DeadlineStop)
		e.SetUpdateInterval(10 * time.Millisecond)

		go e.orderUpdater(e.executionCtx)

		select {
		case <-e.Done():
		case <-time.After(2 * time.Second):
			assert.FailNow(t, "the order updater did not stop at the deadline")
		}
	})
}

func TestFixedQuantityExecutor_ResumeFromPosition(t *testing.T) {
	t.Run("carries on for what the restored position still lacks", func(t *testing.T) {
		position := types.NewPositionFromMarket(getSessionTestMarket())
		position.Base = Number(6)
		position.Quote = Number(-600)

		e, _, _ := newTestSessionExecutor(t, position, Number(10), Number(1))

		assert.Equal(t, Number(4), e.getRemainingQuantity())
		assert.False(t, e.cancelContextIfTargetQuantityFilled())
	})

	t.Run("finishes at once when the restored position already holds the target", func(t *testing.T) {
		position := types.NewPositionFromMarket(getSessionTestMarket())
		position.Base = Number(9.995) // within MinQuantity 0.01 of the target

		e, _, _ := newTestSessionExecutor(t, position, Number(10), Number(1))

		assert.True(t, e.cancelContextIfTargetQuantityFilled())
	})
}

func TestFixedQuantityExecutor_MergesLastMinQuantity(t *testing.T) {
	// at 2000 the min quantity 0.01 is above the min notional, so only the min quantity decides
	for _, testCase := range []struct {
		name       string
		target     fixedpoint.Value
		quantities []fixedpoint.Value
	}{
		{"rest below the min quantity", Number(0.025), []fixedpoint.Value{Number(0.01), Number(0.015)}},
		{"rest of the min quantity", Number(0.03), []fixedpoint.Value{Number(0.01), Number(0.02)}},
		{"rest above the min quantity", Number(0.0301), []fixedpoint.Value{Number(0.01), Number(0.01), Number(0.0101)}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			position := types.NewPositionFromMarket(getSessionTestMarket())
			e, _, _ := newTestSessionExecutor(t, position, testCase.target, Number(0.01))

			var quantities []fixedpoint.Value
			for len(quantities) < 5 && !e.cancelContextIfTargetQuantityFilled() {
				quantity, err := e.calculateNewOrderQuantity(Number(2000))
				assert.NoError(t, err)
				quantities = append(quantities, quantity)
				position.Base = position.Base.Add(quantity)
			}

			assert.Equal(t, testCase.quantities, quantities)
			assert.Equal(t, testCase.target, position.Base, "the whole target should be ordered")
		})
	}
}
