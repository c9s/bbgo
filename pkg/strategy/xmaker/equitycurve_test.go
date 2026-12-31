package xmaker

import (
	"context"
	"encoding/json"
	"image/png"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/report"
	"github.com/c9s/bbgo/pkg/service"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

func newBalanceSession(balances types.BalanceMap) *bbgo.ExchangeSession {
	account := types.NewAccount()
	account.UpdateBalances(balances)
	return &bbgo.ExchangeSession{Account: account}
}

func newEquityCurveStrategy(quote float64, accumulatedNetProfit float64) *Strategy {
	s := newProfitReportStrategy(bbgo.NewEnvironment())
	s.makerMarket = Market(profitReportSymbol)

	quoteCurrency, baseCurrency := s.makerMarket.QuoteCurrency, s.makerMarket.BaseCurrency
	s.makerSession = newBalanceSession(types.BalanceMap{
		quoteCurrency: {Currency: quoteCurrency, Available: Number(quote), Locked: Number(100)},
		baseCurrency:  {Currency: baseCurrency, Available: Number(5)},
	})
	s.hedgeSession = newBalanceSession(types.BalanceMap{
		quoteCurrency: {Currency: quoteCurrency, Available: Number(500), Borrowed: Number(200)},
	})
	s.ProfitStats = &ProfitStats{
		ProfitStats:   types.NewProfitStats(s.makerMarket),
		MakerExchange: types.ExchangeMax,
	}
	s.ProfitStats.AccumulatedNetProfit = Number(accumulatedNetProfit)
	s.ProfitReport = &ProfitReportConfig{EquityCurve: &EquityCurveConfig{}}
	s.ProfitReport.Defaults()
	return s
}

func TestEquityCurveConfig(t *testing.T) {
	var config StrategyConfig
	require.NoError(t, json.Unmarshal([]byte(`{"profitReport": {"equityCurve": {"mode": "equity", "window": "7d"}}}`), &config))
	config.ProfitReport.Defaults()

	c := config.ProfitReport.EquityCurve
	assert.Equal(t, report.EquityCurveModeEquity, c.Mode)
	assert.Equal(t, 7*24*time.Hour, c.Window.Duration())
	assert.Equal(t, 4*time.Hour, c.PostInterval.Duration())
	assert.NoError(t, config.ProfitReport.Validate())

	c.Mode = "nav"
	assert.Error(t, config.ProfitReport.Validate())

	c.Mode = report.EquityCurveModeTotal
	c.PostInterval = types.Duration(time.Second)
	assert.Error(t, config.ProfitReport.Validate())
}

func TestStrategy_initialFund(t *testing.T) {
	// it is serialized the same way as in redis
	facade := &service.PersistenceServiceFacade{Json: &service.JsonPersistenceService{Directory: t.TempDir()}}
	ctx := bbgo.NewContextWithIsolation(context.Background(), bbgo.NewIsolation(facade))

	// 1000 + 100 locked on the maker, 500 - 200 borrowed on the hedge
	first := newEquityCurveStrategy(1000, 50)
	first.initPnLHistory(ctx)
	first.initEquityCurve(ctx)
	require.NotNil(t, first.InitialFund)
	assert.Equal(t, first.makerMarket.QuoteCurrency, first.InitialFund.Currency)
	assert.Equal(t, 1400.0, first.InitialFund.Amount.Float64())

	// the next run has another balance and 30 more profit, and restores the fund
	second := newEquityCurveStrategy(9999, 80)
	require.NoError(t, bbgo.LoadPersistenceFields(second, second.InstanceID(), facade.Get()))
	second.ProfitStats.AccumulatedNetProfit = Number(80)
	second.initPnLHistory(ctx)
	second.initEquityCurve(ctx)
	assert.Equal(t, 1400.0, second.InitialFund.Amount.Float64())

	now := time.Now().Add(time.Minute)
	points := second.equityCurve.Points(report.EquityCurveModeEquity, now.Add(-time.Hour), now)
	require.NotEmpty(t, points)
	assert.Equal(t, 1430.0, points[0].Value.Float64())
}

func TestStrategy_initialFund_noQuoteBalance(t *testing.T) {
	s := newEquityCurveStrategy(0, 0)
	s.makerSession = newBalanceSession(types.BalanceMap{})
	s.hedgeSession = s.makerSession
	s.initPnLHistory(context.Background())
	s.initEquityCurve(context.Background())
	assert.Nil(t, s.InitialFund)
	assert.NotNil(t, s.equityCurve)
}

func TestStrategy_tradingSessions(t *testing.T) {
	s := newEquityCurveStrategy(1000, 0)
	quoteCurrency := s.makerMarket.QuoteCurrency
	spot := newBalanceSession(types.BalanceMap{quoteCurrency: {Currency: quoteCurrency, Available: Number(1)}})
	s.SplitHedge = &SplitHedge{Enabled: true, hedgeMarketInstances: map[string]*HedgeMarket{
		"a": {session: s.hedgeSession},
		"b": {session: spot},
	}}

	assert.ElementsMatch(t, []*bbgo.ExchangeSession{s.makerSession, s.hedgeSession, spot}, s.tradingSessions())
	assert.Equal(t, 1401.0, sumNetBalance(s.tradingSessions(), quoteCurrency).Float64())
}

func TestStrategy_drawEquityCurve(t *testing.T) {
	ctx := context.Background()
	s := newEquityCurveStrategy(1000, 0)
	s.initPnLHistory(ctx)
	s.initEquityCurve(ctx)

	now := time.Now()
	s.sampleUnrealizedProfit(now)
	_, err := s.drawEquityCurve(now.Add(time.Hour))
	assert.ErrorIs(t, err, report.ErrNotEnoughPoints, "there is no price yet")

	s.lastPrice.Set(fixedpoint.NewFromInt(50000))
	s.sampleUnrealizedProfit(now.Add(time.Minute))
	s.pnlHistory.Add(&types.Profit{TradedAt: now.Add(2 * time.Minute), Profit: Number(12), NetProfit: Number(10)})

	file, err := s.drawEquityCurve(now.Add(time.Hour))
	require.NoError(t, err)
	assert.Contains(t, file.Caption, "BTCUSDT total curve: 1410 USDT (+10)")
	assert.Equal(t, "BTCUSDT-total-curve.png", file.FileName)
	_, err = png.Decode(file.Data)
	assert.NoError(t, err)
}
