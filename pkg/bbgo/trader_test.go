package bbgo

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

type executorTestStrategy struct {
	Symbol        string
	OrderExecutor OrderExecutor
	runExecutor   OrderExecutor
}

func (*executorTestStrategy) ID() string { return "executor-test" }

func (*executorTestStrategy) Subscribe(*ExchangeSession) {}

func (s *executorTestStrategy) Run(_ context.Context, executor OrderExecutor, _ *ExchangeSession) error {
	s.runExecutor = executor
	return nil
}

func TestTraderSessionOrderExecutor(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	env := NewEnvironment()
	env.environmentConfig = &EnvironmentConfig{DisableHistoryKLinePreload: true}
	addSession := func(name string) (*ExchangeSession, *types.StandardStream) {
		exchange := mocks.NewMockExchange(ctrl)
		userStream := types.NewStandardStream()
		marketStream := types.NewStandardStream()
		exchange.EXPECT().Name().Return(types.ExchangeBinance)
		exchange.EXPECT().NewStream().Return(&userStream)
		exchange.EXPECT().NewStream().Return(&marketStream)
		return env.AddExchange(name, exchange), &userStream
	}

	session, stream := addSession("private")
	data, err := json.Marshal(session)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.NotContains(t, fields, "orderExecutor")

	const symbol = "BTCUSDT"
	session.SetMarkets(types.MarketMap{symbol: {Symbol: symbol, BaseCurrency: "BTC", QuoteCurrency: "USDT"}})
	trader := NewTrader(env)
	strategy := &executorTestStrategy{Symbol: symbol}
	require.NoError(t, trader.AttachStrategyOn(session.Name, strategy))
	require.NoError(t, trader.injectFieldsAndSubscribe(ctx))
	require.NoError(t, trader.RunAllSingleExchangeStrategy(ctx))

	executor := trader.getSessionOrderExecutor(session.Name).(*ExchangeOrderExecutor)
	require.Same(t, session, executor.Session)
	require.Same(t, executor, strategy.OrderExecutor)
	require.Same(t, executor, strategy.runExecutor)
	require.Same(t, executor, trader.getSessionOrderExecutor(session.Name))

	var trades, orders int
	executor.OnTradeUpdate(func(types.Trade) { trades++ })
	executor.OnOrderUpdate(func(types.Order) { orders++ })
	stream.EmitTradeUpdate(types.Trade{})
	stream.EmitOrderUpdate(types.Order{})
	require.Equal(t, 1, trades)
	require.Equal(t, 1, orders)

	public, publicStream := addSession("public")
	public.PublicOnly = true
	publicExecutor := trader.getSessionOrderExecutor(public.Name).(*ExchangeOrderExecutor)
	require.NotSame(t, executor, publicExecutor)
	require.Same(t, public, publicExecutor.Session)
	publicExecutor.OnTradeUpdate(func(types.Trade) { t.Error("public session forwarded a trade") })
	publicExecutor.OnOrderUpdate(func(types.Order) { t.Error("public session forwarded an order") })
	publicStream.EmitTradeUpdate(types.Trade{})
	publicStream.EmitOrderUpdate(types.Order{})
}
