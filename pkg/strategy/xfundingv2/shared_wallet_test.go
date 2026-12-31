package xfundingv2

import (
	"context"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/exchange/okex/okexapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
	"github.com/c9s/bbgo/pkg/types/strint"
)

const (
	walletTestSymbol = "BTCUSDT"
	walletTestBase   = "BTC"
	walletTestQuote  = "USDT"
)

func TestCheckOKXAccounts(t *testing.T) {
	config := func(uid string, level int64) *okexapi.AccountConfig {
		return &okexapi.AccountConfig{Uid: uid, AccountLevel: strint.Int64(level)}
	}

	for level, ok := range map[int64]bool{1: false, 2: false, 3: true, 4: true} {
		err := checkOKXAccounts(config("1", level), config("1", level))
		if ok {
			assert.NoError(t, err, "acctLv=%d", level)
		} else {
			assert.ErrorContains(t, err, "acctLv", "acctLv=%d", level)
		}
	}
	assert.ErrorContains(t, checkOKXAccounts(config("1", 3), config("2", 3)), "same okex account")
}

func TestStrategy_setupOKX_OtherExchange(t *testing.T) {
	ctrl := gomock.NewController(t)
	s := newDefaultTestStrategy()
	s.spotSession = &bbgo.ExchangeSession{Exchange: mocks.NewMockExchange(ctrl)}
	s.futuresSession = &bbgo.ExchangeSession{Exchange: mocks.NewMockExchange(ctrl)}
	assert.NoError(t, s.setupOKX(context.Background()))
	assert.False(t, s.sharedWallet)
}

// walletTestRound is a started short futures round with a target of 10 BTC on spot
type walletTestRound struct {
	*ArbitrageRound
	service                       *mockFuturesService
	spotExecutor, futuresExecutor *bbgo.GeneralOrderExecutor
	spotSession, futuresSession   *bbgo.ExchangeSession
	account                       *types.Account
	orderBook                     *types.SliceOrderBook
	startTime                     time.Time
}

func newWalletTestRound(t *testing.T, shared bool, account *types.Account) *walletTestRound {
	ctrl := gomock.NewController(t)
	config := TWAPWorkerConfig{
		Duration:      types.Duration(10 * time.Minute),
		NumSlices:     2,
		OrderType:     TWAPOrderTypeMaker,
		CheckInterval: types.Duration(time.Second),
		NumOfTicks:    1,
	}
	spotWorker, spotEx, spotQuery, spotExecutor := newTestTWAPWorker(t, ctrl, config)
	futuresWorker, futuresEx, futuresQuery, futuresExecutor := newTestTWAPWorker(t, ctrl, config)
	spotOrderID, futuresOrderID := uint64(1000), uint64(2000)
	setupDeltaNeutralMockExchange(spotEx, spotQuery, &spotOrderID)
	setupDeltaNeutralMockExchange(futuresEx, futuresQuery, &futuresOrderID)
	spotEx.EXPECT().QueryAccount(gomock.Any()).Return(account, nil).AnyTimes()
	futuresEx.EXPECT().QueryAccount(gomock.Any()).Return(account, nil).AnyTimes()

	spotWorker.SetTargetPosition(Number(10))
	startTime := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	service := &mockFuturesService{}
	round := NewArbitrageRound(
		&types.PremiumIndex{LastFundingRate: Number(0.001), NextFundingTime: startTime.Add(7 * time.Hour)},
		types.ExchangeOKEx, types.ExchangeOKEx,
		3, 8, Number(3), spotWorker, futuresWorker, service, types.PositionShort, time.Minute)
	round.SetLogger(logrus.WithField("test", t.Name()))
	round.SetSharedWallet(shared)

	r := &walletTestRound{
		ArbitrageRound: round, service: service,
		spotExecutor: spotExecutor, futuresExecutor: futuresExecutor,
		spotSession:    &bbgo.ExchangeSession{Exchange: spotEx},
		futuresSession: &bbgo.ExchangeSession{Exchange: futuresEx},
		account:        account,
		orderBook:      newOrderBook(76990.0, 100.0, 77010.0, 100.0),
		startTime:      startTime,
	}
	require.NoError(t, round.Start(context.Background(), r.spotSession, r.futuresSession, startTime))
	return r
}

// fill ticks the worker and fills its active order with the given quantity, without notifying the round
func (r *walletTestRound) fill(
	t *testing.T, w *TWAPWorker, e *bbgo.GeneralOrderExecutor, id uint64, side types.SideType, quantity fixedpoint.Value, at time.Time,
) types.Trade {
	require.NoError(t, w.Tick(at, r.orderBook))
	require.NotNil(t, w.ActiveOrder())
	trade := arbSpotTrade(id, w.ActiveOrder().OrderID, side, Number(77000), quantity)
	processTrade(w, e, trade)
	return trade
}

func newWalletAccount(balances types.BalanceMap, availableMargin fixedpoint.Value) *types.Account {
	account := types.NewAccount()
	account.UpdateBalances(balances)
	account.FuturesInfo = &types.FuturesAccount{AvailableBalance: availableMargin}
	return account
}

func TestArbitrageRound_SharedWallet_Trades(t *testing.T) {
	// the balance is empty on purpose: the targets must not depend on a transferable amount
	r := newWalletTestRound(t, true, newWalletAccount(nil, Number(1e6)))

	// opening: spot leads
	trade := r.fill(t, r.spotWorker, r.spotExecutor, 1, types.SideTypeBuy, Number(5), r.startTime)
	r.HandleSpotTrade(trade, r.account, r.startTime)
	assert.Equal(t, Number(-5), r.futuresWorker.TargetPosition())
	trade = r.fill(t, r.futuresWorker, r.futuresExecutor, 2, types.SideTypeSell, Number(5), r.startTime)
	r.HandleFuturesTrade(trade, r.account, r.startTime)

	// closing: futures leads
	closeTime := r.startTime.Add(20 * time.Minute)
	r.SetClosing(closeTime, types.Duration(10*time.Minute), fixedpoint.Zero)
	begin := time.Now()
	trade = r.fill(t, r.futuresWorker, r.futuresExecutor, 3, types.SideTypeBuy, Number(2), closeTime)
	r.HandleFuturesTrade(trade, r.account, closeTime)
	assert.Less(t, time.Since(begin), 4*time.Second, "there is no balance update to wait for")
	assert.Equal(t, Number(3), r.spotWorker.TargetPosition())

	assert.Empty(t, r.service.Transfers())
}

func TestArbitrageRound_RebalanceOpening_Wallets(t *testing.T) {
	balances := types.BalanceMap{
		walletTestBase:  Balance(walletTestBase, Number(5)),
		walletTestQuote: Balance(walletTestQuote, Number(1e6)),
	}
	ctx := context.Background()
	// 5 BTC to short at 76990 with 3x leverage needs about 128k of margin
	setup := func(shared bool, margin float64) *walletTestRound {
		r := newWalletTestRound(t, shared, newWalletAccount(balances, Number(margin)))
		r.fill(t, r.spotWorker, r.spotExecutor, 1, types.SideTypeBuy, Number(5), r.startTime)
		return r
	}

	t.Run("shared", func(t *testing.T) {
		r := setup(true, 200000)
		assert.NoError(t, r.rebalanceOpening(ctx, r.orderBook))
		assert.Equal(t, Number(-5), r.futuresWorker.TargetPosition())
		assert.Empty(t, r.service.Transfers())
	})

	t.Run("shared with insufficient margin", func(t *testing.T) {
		r := setup(true, 1000)
		assert.ErrorContains(t, r.rebalanceOpening(ctx, r.orderBook), "insufficient margin")
		assert.Equal(t, Number(-5), r.futuresWorker.TargetPosition())
		assert.Empty(t, r.service.Transfers())
	})

	t.Run("separate with insufficient margin", func(t *testing.T) {
		r := setup(false, 1000)
		assert.NoError(t, r.rebalanceOpening(ctx, r.orderBook))
		transfers := r.service.Transfers()
		require.Len(t, transfers, 2)
		assert.Equal(t, walletTestBase, transfers[0].Asset)
		assert.Equal(t, walletTestQuote, transfers[1].Asset)
	})
}

func TestArbitrageRound_RebalanceClosing_Wallets(t *testing.T) {
	for _, shared := range []bool{true, false} {
		t.Run(map[bool]string{true: "shared", false: "separate"}[shared], func(t *testing.T) {
			r := newWalletTestRound(t, shared, newWalletAccount(types.BalanceMap{
				walletTestBase: Balance(walletTestBase, Number(8)),
			}, Number(1e6)))
			r.fill(t, r.spotWorker, r.spotExecutor, 1, types.SideTypeBuy, Number(5), r.startTime)
			r.syncFuturesPosition()
			r.fill(t, r.futuresWorker, r.futuresExecutor, 2, types.SideTypeSell, Number(5), r.startTime)

			closeTime := r.startTime.Add(20 * time.Minute)
			r.SetClosing(closeTime, types.Duration(10*time.Minute), fixedpoint.Zero)
			r.fill(t, r.futuresWorker, r.futuresExecutor, 3, types.SideTypeBuy, Number(2), closeTime)

			assert.NoError(t, r.rebalanceClosing(context.Background()))
			assert.Equal(t, Number(3), r.spotWorker.TargetPosition())
			if shared {
				assert.Empty(t, r.service.Transfers())
			} else {
				assert.Equal(t, []transferCall{{Asset: walletTestBase, Amount: Number(5), Direction: types.TransferOut}}, r.service.Transfers())
			}
		})
	}
}

// futuresServiceExchange is an exchange that also implements FuturesService
type futuresServiceExchange struct {
	*compositeExchange
	*mockFuturesService
}

func (e *futuresServiceExchange) QueryTicker(ctx context.Context, symbol string) (*types.Ticker, error) {
	return e.compositeExchange.QueryTicker(ctx, symbol)
}

func TestArbitrageRound_Initialize(t *testing.T) {
	r := newWalletTestRound(t, false, newWalletAccount(nil, fixedpoint.Zero))
	r.syncState.SpotExchangeName = types.ExchangeBinance
	r.syncState.FuturesExchangeName = types.ExchangeBinance

	s := newDefaultTestStrategy()
	s.sharedWallet = true
	s.spotSession = r.spotSession
	s.futuresSession = r.futuresSession
	markets := types.MarketMap{walletTestSymbol: Market(walletTestSymbol)}
	s.spotSession.SetMarkets(markets)
	s.futuresSession.SetMarkets(markets)
	orderQuery := mocks.NewMockExchangeOrderQueryService(gomock.NewController(t))
	s.spotSession.Exchange = &compositeExchange{Exchange: r.spotSession.Exchange, ExchangeOrderQueryService: orderQuery}
	s.futuresSession.Exchange = &futuresServiceExchange{
		compositeExchange:  &compositeExchange{Exchange: r.futuresSession.Exchange, ExchangeOrderQueryService: orderQuery},
		mockFuturesService: r.service,
	}
	s.spotGeneralOrderExecutors = map[string]*bbgo.GeneralOrderExecutor{walletTestSymbol: r.spotExecutor}
	s.futuresGeneralOrderExecutors = map[string]*bbgo.GeneralOrderExecutor{walletTestSymbol: r.futuresExecutor}
	spotFee := types.ExchangeFee{MakerFeeRate: Number(0.0008), TakerFeeRate: Number(0.001)}
	futuresFee := types.ExchangeFee{MakerFeeRate: Number(0.0002), TakerFeeRate: Number(0.0005)}
	s.costEstimator.SetSpotFeeRate(spotFee).SetFuturesFeeRate(futuresFee)

	require.NoError(t, r.Initialize(context.Background(), s))
	assert.True(t, r.sharedWallet)
	assert.Equal(t, spotFee, r.spotExchangeFeeRates[types.ExchangeBinance])
	assert.Equal(t, futuresFee, r.futuresExchangeFeeRates[types.ExchangeBinance])
}

func TestStrategy_HandleClosedRound_Wallets(t *testing.T) {
	for _, shared := range []bool{true, false} {
		t.Run(map[bool]string{true: "shared", false: "separate"}[shared], func(t *testing.T) {
			r := newWalletTestRound(t, shared, newWalletAccount(types.BalanceMap{
				walletTestBase: Balance(walletTestBase, Number(0.5)),
			}, Number(1e6)))
			r.syncState.State = RoundClosed

			s := newDefaultTestStrategy()
			s.sharedWallet = shared
			s.CriticalErrorConfig.Defaults()
			s.futuresService = r.service
			s.spotSession, s.futuresSession = r.spotSession, r.futuresSession
			s.spotGeneralOrderExecutors = map[string]*bbgo.GeneralOrderExecutor{walletTestSymbol: r.spotExecutor}
			s.futuresGeneralOrderExecutors = map[string]*bbgo.GeneralOrderExecutor{walletTestSymbol: r.futuresExecutor}
			s.futuresOrderBooks = map[string]*types.StreamOrderBook{
				walletTestSymbol: newStreamOrderBookWithData(walletTestSymbol, r.orderBook.Bids, r.orderBook.Asks),
			}

			require.NoError(t, s.handleClosedRound(
				context.Background(), &CloseRoundTask{Round: r.ArbitrageRound}, r.startTime.Add(time.Hour)))
			if shared {
				assert.Empty(t, r.service.Transfers())
			} else {
				assert.Equal(t, []transferCall{{Asset: walletTestBase, Amount: Number(0.5), Direction: types.TransferOut}}, r.service.Transfers())
			}
		})
	}
}

func TestStrategy_Rebalance_SharedWallet(t *testing.T) {
	ctrl := gomock.NewController(t)
	markets := types.MarketMap{walletTestSymbol: Market(walletTestSymbol)}
	balances := types.BalanceMap{
		walletTestBase:  Balance(walletTestBase, Number(0.5)),
		walletTestQuote: Balance(walletTestQuote, Number(1000)),
	}
	exchange := mocks.NewMockExchange(ctrl)
	exchange.EXPECT().Name().Return(types.ExchangeOKEx).AnyTimes()
	var orders []types.SubmitOrder
	exchange.EXPECT().SubmitOrder(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, order types.SubmitOrder) (*types.Order, error) {
			orders = append(orders, order)
			return &types.Order{OrderID: 1, SubmitOrder: order, Status: types.OrderStatusFilled}, nil
		}).AnyTimes()

	service := &mockFuturesService{}
	s := newDefaultTestStrategy()
	s.ctx = context.Background()
	s.sharedWallet = true
	s.QuoteCurrency = walletTestQuote
	s.futuresService = service
	s.candidateSymbols = []string{walletTestSymbol}
	s.spotLastPrices = map[string]fixedpoint.Value{walletTestSymbol: Number(77000)}
	s.spotSession = newTestSession(markets, balances)
	s.spotSession.Exchange = exchange
	s.futuresSession = newTestSession(markets, balances)
	s.spotGeneralOrderExecutors = map[string]*bbgo.GeneralOrderExecutor{
		walletTestSymbol: bbgo.NewGeneralOrderExecutor(
			s.spotSession, walletTestSymbol, ID, "test", types.NewPositionFromMarket(markets[walletTestSymbol])),
	}

	begin := time.Now()
	s.rebalance(begin)
	assert.Less(t, time.Since(begin), 4*time.Second, "there is no balance update to wait for")
	assert.Empty(t, service.Transfers())
	require.Len(t, orders, 1, "the idle base asset is still sold")
	assert.Equal(t, types.SideTypeSell, orders[0].Side)
	assert.Equal(t, Number(0.5), orders[0].Quantity)
}
