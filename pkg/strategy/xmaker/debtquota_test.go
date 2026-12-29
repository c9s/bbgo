//go:build !dnum

package xmaker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/bbgo/sessionworker"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

const (
	testBTCPrice = 50_000.0

	testSymbol        = "BTCUSDT"
	testBase          = "BTC"
	testQuote         = "USDT"
	testMarginSession = "binance"
)

// newMarginTestSession returns a margin session with BTC priced at testBTCPrice.
func newMarginTestSession(
	t *testing.T, name string, marginLevel float64, balances ...types.Balance,
) (*bbgo.ExchangeSession, *mocks.MockExchange) {
	t.Helper()

	ctrl := gomock.NewController(t)
	ex := mocks.NewMockExchange(ctrl)
	ex.EXPECT().NewStream().DoAndReturn(func() types.Stream {
		stream := types.NewStandardStream()
		return &stream
	}).AnyTimes()
	ex.EXPECT().Name().Return(types.ExchangeBinance).AnyTimes()

	session := bbgo.NewExchangeSession(name, ex)
	session.Margin = true
	session.SetMarkets(types.MarketMap{testSymbol: Market(testSymbol)})
	session.GetPriceSolver().Update(testSymbol, Number(testBTCPrice))
	session.Account = newMarginTestAccount(marginLevel, balances...)
	return session, ex
}

func newMarginTestAccount(marginLevel float64, balances ...types.Balance) *types.Account {
	account := types.NewAccount()
	account.MarginLevel = Number(marginLevel)

	bals := types.BalanceMap{}
	for _, b := range balances {
		bals[b.Currency] = b
	}
	account.UpdateBalances(bals)
	return account
}

func newMarginTestHedgeMarket(session *bbgo.ExchangeSession, config HedgeMarketConfig, strategy *Strategy) *HedgeMarket {
	config.SymbolSelector = session.Name + "." + testSymbol
	hm := NewHedgeMarket(&config, session, Market(testSymbol), strategy)
	hm.book.Load(types.SliceOrderBook{
		Symbol: testSymbol,
		Bids:   types.PriceVolumeSlice{{Price: Number(testBTCPrice), Volume: Number(100)}},
		Asks:   types.PriceVolumeSlice{{Price: Number(testBTCPrice), Volume: Number(100)}},
	})
	return hm
}

func startTestDebtQuotaWorker(t *testing.T, session *bbgo.ExchangeSession) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	handle := sessionworker.Start(ctx, session, debtQuotaWorkerID, &DebtQuotaWorker{
		logger:   logrus.New(),
		interval: time.Millisecond,
	})
	assert.Eventually(t, func() bool { return handle.Value() != nil }, time.Second, time.Millisecond)
}

func strategyWithMaxLeverage(leverage float64) *Strategy {
	return &Strategy{StrategyConfig: StrategyConfig{MaxHedgeAccountLeverage: Number(leverage)}}
}

// quoteDebtBalance is an account with equity 30,000 USDT and debt 10,000 USDT, margin level 4.0.
func quoteDebtBalance() types.Balance {
	return types.Balance{Currency: testQuote, Available: Number(40_000), Borrowed: Number(10_000)}
}

func TestHedgeMarket_canHedge_marginLimits(t *testing.T) {
	cases := []struct {
		name            string
		config          HedgeMarketConfig
		accountLeverage float64
		quotaInQuote    float64
	}{
		{"per-market max leverage", HedgeMarketConfig{MinMarginLevel: Number(1.3), MaxLeverage: Number(1.0)}, 3.0, 20_000},
		{"per-market min margin level", HedgeMarketConfig{MinMarginLevel: Number(2.0), MaxLeverage: Number(3.0)}, 3.0, 20_000},
		{"strategy account leverage is the ceiling", HedgeMarketConfig{MinMarginLevel: Number(1.3), MaxLeverage: Number(2.0)}, 1.2, 26_000},
		{"defaults", HedgeMarketConfig{}, 3.0, 50_000},
	}

	// all markets share one session and one worker, but each keeps its own limits
	session, _ := newMarginTestSession(t, testMarginSession, 4.0, quoteDebtBalance())
	startTestDebtQuotaWorker(t, session)

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hm := newMarginTestHedgeMarket(session, c.config, strategyWithMaxLeverage(c.accountLeverage))

			// a short position of 100 BTC needs a buy
			can, qty, err := hm.canHedge(context.Background(), Number(-100))
			assert.NoError(t, err)
			assert.True(t, can)
			assert.InDelta(t, c.quotaInQuote/testBTCPrice, qty.Float64(), 1e-6)
		})
	}
}

func TestHedgeMarket_canHedge_exhaustedQuota(t *testing.T) {
	// equity 20,000 USDT and debt 0.6 BTC (30,000 USDT): over 1x leverage,
	// but the margin level 1.67 is still above the minimum
	session, _ := newMarginTestSession(t, testMarginSession, 1.67,
		types.Balance{Currency: testQuote, Available: Number(50_000)},
		types.Balance{Currency: testBase, Borrowed: Number(0.6)},
	)
	startTestDebtQuotaWorker(t, session)

	hm := newMarginTestHedgeMarket(session,
		HedgeMarketConfig{MinMarginLevel: Number(1.3), MaxLeverage: Number(1.0)}, strategyWithMaxLeverage(3.0))

	t.Run("selling needs more BTC debt", func(t *testing.T) {
		can, qty, err := hm.canHedge(context.Background(), Number(0.1))
		assert.NoError(t, err)
		assert.False(t, can)
		assert.True(t, qty.IsZero())
	})

	t.Run("buying back BTC uses the available USDT", func(t *testing.T) {
		can, qty, err := hm.canHedge(context.Background(), Number(-0.1))
		assert.NoError(t, err)
		assert.True(t, can)
		assert.Equal(t, Number(0.1), qty)
	})
}

func TestHedgeMarket_canHedge_belowMinMarginLevel(t *testing.T) {
	// the exchange reports a level below the minimum, while our own estimate still leaves quota
	session, _ := newMarginTestSession(t, testMarginSession, 1.2, quoteDebtBalance())
	startTestDebtQuotaWorker(t, session)

	hm := newMarginTestHedgeMarket(session, HedgeMarketConfig{MinMarginLevel: Number(1.3)}, strategyWithMaxLeverage(3.0))

	can, _, err := hm.canHedge(context.Background(), Number(-0.1))
	assert.NoError(t, err)
	assert.False(t, can)
}

// repayExchange counts the repayments. It fails after a few of them, so that a
// regression to repeated repayments fails the test instead of looping forever.
type repayExchange struct {
	*mocks.MockExchange
	types.MarginBorrowRepayService

	repayments int
}

func (e *repayExchange) RepayMarginAsset(context.Context, string, fixedpoint.Value) error {
	e.repayments++
	if e.repayments > 5 {
		return errors.New("too many repayments")
	}
	return nil
}

func TestHedgeMarket_canHedge_repayOnce(t *testing.T) {
	cases := []struct {
		name             string
		marginLevelAfter float64
		canHedge         bool
	}{
		{"still below the minimum after the repayment", 1.2, false},
		{"recovered after the repayment", 4.0, true},
		{"unknown margin level after the repayment", 0, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// the number of repayments must not depend on the rate limiter
			originalLimiter := repayRateLimiter
			repayRateLimiter = rate.NewLimiter(rate.Inf, 1)
			t.Cleanup(func() { repayRateLimiter = originalLimiter })

			session, mockEx := newMarginTestSession(t, testMarginSession, 1.2, quoteDebtBalance())
			mockEx.EXPECT().QueryAccount(gomock.Any()).
				Return(newMarginTestAccount(c.marginLevelAfter, quoteDebtBalance()), nil).AnyTimes()
			ex := &repayExchange{MockExchange: mockEx}
			session.Exchange = ex
			startTestDebtQuotaWorker(t, session)

			hm := newMarginTestHedgeMarket(session, HedgeMarketConfig{MinMarginLevel: Number(1.3)}, strategyWithMaxLeverage(3.0))

			can, _, err := hm.canHedge(context.Background(), Number(-0.1))
			assert.NoError(t, err)
			assert.Equal(t, c.canHedge, can)
			assert.Equal(t, 1, ex.repayments)
		})
	}
}

func TestDebtQuotaResult_Quota(t *testing.T) {
	cases := []struct {
		name           string
		equity, debt   float64
		minMarginLevel float64
		maxLeverages   []float64
		expected       float64
	}{
		{"max leverage", 30_000, 10_000, 0, []float64{1.0}, 20_000},
		{"min margin level", 30_000, 10_000, 2.0, nil, 20_000},
		{"margin level is stricter than leverage", 30_000, 10_000, 2.0, []float64{3.0}, 20_000},
		{"smallest leverage applies", 30_000, 10_000, 1.3, []float64{2.0, 1.2}, 26_000},
		{"zero leverage is ignored", 30_000, 10_000, 2.0, []float64{0}, 20_000},
		{"no debt", 30_000, 0, 2.0, []float64{3.0}, 30_000},
		{"debt over the cap", 30_000, 40_000, 2.0, []float64{3.0}, 0},
		{"zero equity", 0, 10_000, 2.0, []float64{3.0}, 0},
		{"negative equity", -5_000, 10_000, 2.0, []float64{3.0}, 0},
		{"margin level of 1 sets no limit", 30_000, 10_000, 1.0, []float64{3.0}, 80_000},
		{"no valid limit", 30_000, 10_000, 1.0, nil, 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var maxLeverages []fixedpoint.Value
			for _, l := range c.maxLeverages {
				maxLeverages = append(maxLeverages, Number(l))
			}

			rst := &DebtQuotaResult{NetValueInUsd: Number(c.equity), DebtValue: Number(c.debt)}
			assert.InDelta(t, c.expected, rst.Quota(Number(c.minMarginLevel), maxLeverages...).Float64(), 1e-4)
		})
	}
}

func TestDebtQuotaWorker_calculate(t *testing.T) {
	w := &DebtQuotaWorker{logger: logrus.New()}

	session, _ := newMarginTestSession(t, testMarginSession, 4.0, quoteDebtBalance())
	rst := w.calculate(session)
	assert.Equal(t, Number(10_000), rst.DebtValue)
	assert.Equal(t, Number(30_000), rst.NetValueInUsd)
	assert.Equal(t, Number(4.0), rst.MarginLevel)

	// no debt must not divide by zero
	session, _ = newMarginTestSession(t, testMarginSession, 999.0, types.NewBalance(testQuote, Number(30_000)))
	rst = w.calculate(session)
	assert.True(t, rst.DebtValue.IsZero())
	assert.Equal(t, Number(999.0), rst.MarginLevel)
}

func TestStrategy_collectHedgeAccountSessions(t *testing.T) {
	spot, _ := newMarginTestSession(t, "coinbase", 0)
	spot.Margin = false
	spot2, _ := newMarginTestSession(t, "kraken", 0)
	spot2.Margin = false
	margin, _ := newMarginTestSession(t, testMarginSession, 4.0, quoteDebtBalance())

	market := func(session *bbgo.ExchangeSession) *HedgeMarket {
		return newMarginTestHedgeMarket(session, HedgeMarketConfig{}, strategyWithMaxLeverage(3.0))
	}

	t.Run("simple hedge", func(t *testing.T) {
		s := &Strategy{hedgeSession: margin}
		assert.Equal(t, []*bbgo.ExchangeSession{margin}, s.collectHedgeAccountSessions())
	})

	t.Run("margin split hedge market with a spot main session", func(t *testing.T) {
		s := &Strategy{hedgeSession: spot}
		s.SplitHedge = &SplitHedge{Enabled: true, hedgeMarketInstances: map[string]*HedgeMarket{
			"coinbase": market(spot), "kraken": market(spot2), testMarginSession: market(margin),
		}}
		assert.Equal(t, []*bbgo.ExchangeSession{spot, margin}, s.collectHedgeAccountSessions())

		// the margin market can hedge once the worker of its session has run
		for _, session := range s.collectHedgeAccountSessions() {
			if session.Margin {
				startTestDebtQuotaWorker(t, session)
			}
		}
		can, qty, err := s.SplitHedge.hedgeMarketInstances[testMarginSession].canHedge(context.Background(), Number(-0.1))
		assert.NoError(t, err)
		assert.True(t, can)
		assert.Equal(t, Number(0.1), qty)
	})

	t.Run("synthetic hedge markets sharing a session", func(t *testing.T) {
		s := &Strategy{hedgeSession: spot}
		s.SyntheticHedge = &SyntheticHedge{Enabled: true, sourceMarket: market(margin), fiatMarket: market(margin)}
		assert.Equal(t, []*bbgo.ExchangeSession{spot, margin}, s.collectHedgeAccountSessions())
	})
}

func TestStrategy_updateHedgeAccounts(t *testing.T) {
	btc := types.NewBalance(testBase, Number(1))
	first, firstEx := newMarginTestSession(t, "okex", 4.0, btc)
	second, secondEx := newMarginTestSession(t, testMarginSession, 4.0, btc)

	firstEx.EXPECT().QueryAccount(gomock.Any()).Return(newMarginTestAccount(3.0, btc), nil)
	firstEx.EXPECT().QueryTicker(gomock.Any(), testSymbol).Return(nil, errors.New("connection refused"))
	secondEx.EXPECT().QueryAccount(gomock.Any()).Return(newMarginTestAccount(2.0, btc), nil)
	secondEx.EXPECT().QueryTicker(gomock.Any(), testSymbol).Return(
		&types.Ticker{Buy: Number(60_000), Sell: Number(60_000), Last: Number(60_000)}, nil)

	s := &Strategy{hedgeSession: first, logger: logrus.New()}
	s.SplitHedge = &SplitHedge{Enabled: true, hedgeMarketInstances: map[string]*HedgeMarket{
		testMarginSession: newMarginTestHedgeMarket(second, HedgeMarketConfig{}, s),
	}}

	s.hedgeAccountSessions = s.collectHedgeAccountSessions()
	s.updateHedgeAccounts(context.Background())

	assert.Equal(t, Number(3.0), first.GetAccount().MarginLevel)
	assert.Equal(t, Number(2.0), second.GetAccount().MarginLevel)
	assert.Equal(t, Number(60_000), second.GetAccountValueCalculator().NetValue())
}
