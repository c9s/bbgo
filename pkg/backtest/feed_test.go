package backtest

import (
	"context"
	"errors"
	"math/rand"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/marketdata/sources/backtestdb"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	sessionBinance = "binance"
	sessionOkex    = "okex"

	currencyUSDT = "USDT"
	currencyBTC  = "BTC"
)

// publicExchange is the part of a public exchange the backtest touches: its
// name, which selects the kline table, and its markets.
type publicExchange struct {
	types.Exchange
	name    types.ExchangeName
	markets types.MarketMap
}

func (e *publicExchange) Name() types.ExchangeName { return e.name }

func (e *publicExchange) QueryMarkets(context.Context) (types.MarketMap, error) {
	return e.markets, nil
}

func newKLineStore(t *testing.T) *service.BacktestService {
	t.Helper()

	db := service.NewDatabaseService("sqlite3", filepath.Join(t.TempDir(), "backtest.sqlite3"))
	require.NoError(t, db.Connect())
	t.Cleanup(func() { _ = db.DB.Close() })
	require.NoError(t, db.Upgrade(context.Background()))

	return service.NewBacktestService(db.DB)
}

// genKLines generates the klines of interval opening in [from, to), skipping
// those for which skip returns true.
func genKLines(
	ex types.ExchangeName, symbol string, interval types.Interval, from, to time.Time, skip func(time.Time) bool,
) []types.KLine {
	var klines []types.KLine
	for start := from; start.Before(to); start = start.Add(interval.Duration()) {
		if skip != nil && skip(start) {
			continue
		}
		price := fixedpoint.NewFromInt(100)
		klines = append(klines, types.KLine{
			Exchange:  ex,
			Symbol:    symbol,
			Interval:  interval,
			StartTime: types.Time(start),
			EndTime:   types.Time(start.Add(interval.Duration() - time.Millisecond)),
			Open:      price,
			High:      price,
			Low:       price,
			Close:     price,
			Closed:    true,
		})
	}
	return klines
}

func between(from, to time.Time) func(time.Time) bool {
	return func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
}

type consumed struct {
	session string
	kline   types.KLine
}

// recordingConsumer records what the feed hands to ConsumeKLine, into a log
// shared by every consumer so the global order can be checked.
type recordingConsumer struct {
	session string
	log     *[]consumed
	closed  int
}

func (c *recordingConsumer) ConsumeKLine(k types.KLine, requiredInterval types.Interval) {
	*c.log = append(*c.log, consumed{session: c.session, kline: k})
}

func (c *recordingConsumer) CloseMarketData() error {
	c.closed++
	return nil
}

func klineRequest(from, to time.Time, symbol string, intervals ...types.Interval) marketdata.Request {
	req := marketdata.Request{Since: from, Until: to}
	for _, interval := range intervals {
		req.Subscriptions = append(req.Subscriptions, types.Subscription{
			Symbol: symbol, Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: interval},
		})
	}
	return req
}

// TestRunFeed_TwoExchanges replays two exchanges whose kline sets differ in
// intervals, in coverage and in gaps. The old engine pulled one kline from each
// exchange in turn, so the denser exchange ran ahead of the sparser one, and
// stopped altogether when the first one ran out.
func TestRunFeed_TwoExchanges(t *testing.T) {
	store := newKLineStore(t)
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	binance := &publicExchange{name: types.ExchangeBinance}
	okex := &publicExchange{name: types.ExchangeOKEx}

	// binance: 1m and 1h from 00:00 to 06:00, with no 1m klines 02:00-02:30
	binanceKLines := slices.Concat(
		genKLines(binance.name, "BTCUSDT", types.Interval1m, t0, t0.Add(6*time.Hour), between(t0.Add(2*time.Hour), t0.Add(150*time.Minute))),
		genKLines(binance.name, "BTCUSDT", types.Interval1h, t0, t0.Add(6*time.Hour), nil),
	)
	// okex: 5m and 1h from 01:00 to 08:00, with nothing at all 03:00-04:00, so
	// it starts later and ends later than binance
	okexGap := between(t0.Add(3*time.Hour), t0.Add(4*time.Hour))
	okexKLines := slices.Concat(
		genKLines(okex.name, "BTCUSDT", types.Interval5m, t0.Add(time.Hour), t0.Add(8*time.Hour), okexGap),
		genKLines(okex.name, "BTCUSDT", types.Interval1h, t0.Add(time.Hour), t0.Add(8*time.Hour), okexGap),
	)
	require.NoError(t, store.BatchInsert(binanceKLines, binance))
	require.NoError(t, store.BatchInsert(okexKLines, okex))

	var log []consumed
	binanceConsumer := &recordingConsumer{session: sessionBinance, log: &log}
	okexConsumer := &recordingConsumer{session: sessionOkex, log: &log}

	until := t0.Add(8 * time.Hour)
	err := runFeed(context.Background(), []feedEntry{
		// deliberately not in name order: the merge sorts its inputs itself
		{
			name: sessionOkex, source: backtestdb.New("", store, okex), consumer: okexConsumer,
			request: klineRequest(t0, until, "BTCUSDT", types.Interval5m, types.Interval1h), hasRequest: true,
		},
		{
			name: sessionBinance, source: backtestdb.New("", store, binance), consumer: binanceConsumer,
			request: klineRequest(t0, until, "BTCUSDT", types.Interval1m, types.Interval1h), hasRequest: true,
		},
	}, types.Interval1m)
	require.NoError(t, err)

	// every kline of both exchanges was consumed, each by its own exchange
	var gotBinance, gotOkex []types.KLine
	for _, c := range log {
		switch c.session {
		case sessionBinance:
			gotBinance = append(gotBinance, c.kline)
		case sessionOkex:
			gotOkex = append(gotOkex, c.kline)
		}
	}
	assert.Len(t, log, len(binanceKLines)+len(okexKLines))
	assertSameKLines(t, binanceKLines, gotBinance)
	assertSameKLines(t, okexKLines, gotOkex)

	// in OrderKey order: event time, then shorter interval first, then the
	// session name as the tie-break between exchanges
	sourceIndex := map[string]int32{sessionBinance: 0, sessionOkex: 1}
	keyOf := func(c consumed) marketdata.OrderKey {
		return marketdata.OrderKey{
			TimeNs:      c.kline.EndTime.Time().UnixNano(),
			Rank:        marketdata.KLineRank(c.kline.Interval),
			SourceIndex: sourceIndex[c.session],
		}
	}
	for i := 1; i < len(log); i++ {
		prev, cur := keyOf(log[i-1]), keyOf(log[i])
		require.LessOrEqualf(t, prev.Compare(cur), 0,
			"kline %d (%s %s %s) was consumed after %s %s %s", i,
			log[i].session, log[i].kline.Interval, log[i].kline.EndTime,
			log[i-1].session, log[i-1].kline.Interval, log[i-1].kline.EndTime)
	}

	assert.Equal(t, 1, binanceConsumer.closed)
	assert.Equal(t, 1, okexConsumer.closed)
}

func assertSameKLines(t *testing.T, want, got []types.KLine) {
	t.Helper()
	key := func(k types.KLine) string { return string(k.Interval) + k.StartTime.Time().UTC().String() }
	var wantKeys, gotKeys []string
	for _, k := range want {
		wantKeys = append(wantKeys, key(k))
	}
	for _, k := range got {
		gotKeys = append(gotKeys, key(k))
	}
	assert.ElementsMatch(t, wantKeys, gotKeys)
}

// failingSource serves n klines and then fails.
type failingSource struct {
	n       int
	err     error
	openErr error
}

func (s *failingSource) Name() string { return "failing" }

func (s *failingSource) Capabilities() marketdata.Capability {
	return marketdata.Capability{Channels: []types.Channel{types.KLineChannel}, HasHistory: true}
}

func (s *failingSource) Open(context.Context, marketdata.Request) (marketdata.Cursor, error) {
	if s.openErr != nil {
		return nil, s.openErr
	}

	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var events []marketdata.Event
	for _, k := range genKLines(types.ExchangeBinance, "BTCUSDT", types.Interval1m, t0, t0.Add(time.Duration(s.n)*time.Minute), nil) {
		k := k
		events = append(events, marketdata.Event{
			Type:  marketdata.EventTypeKLine,
			Key:   marketdata.OrderKey{TimeNs: k.EndTime.Time().UnixNano(), Rank: marketdata.KLineRank(k.Interval)},
			KLine: &k,
		})
	}
	return &failingCursor{SliceCursor: marketdata.NewSliceCursor(events), err: s.err}, nil
}

type failingCursor struct {
	*marketdata.SliceCursor
	err      error
	finished bool
}

func (c *failingCursor) Next() bool {
	if c.SliceCursor.Next() {
		return true
	}
	c.finished = true
	return false
}

func (c *failingCursor) Err() error {
	if c.finished {
		return c.err
	}
	return nil
}

func TestRunFeed_SourceErrorFailsTheRun(t *testing.T) {
	boom := errors.New("disk read error")
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	req := klineRequest(t0, t0.Add(time.Hour), "BTCUSDT", types.Interval1m)

	var log []consumed
	good := &recordingConsumer{session: "a", log: &log}
	bad := &recordingConsumer{session: "b", log: &log}

	err := runFeed(context.Background(), []feedEntry{
		{name: "a", source: &failingSource{n: 30}, request: req, hasRequest: true, consumer: good},
		{name: "b", source: &failingSource{n: 3, err: boom}, request: req, hasRequest: true, consumer: bad},
	}, types.Interval1m)

	require.ErrorIs(t, err, boom)
	var srcErr *marketdata.SourceError
	require.ErrorAs(t, err, &srcErr)
	assert.Equal(t, "b", srcErr.Source)

	// it stopped instead of carrying on with the healthy source alone
	assert.Less(t, len(log), 30+3)
	assert.Equal(t, 1, good.closed)
	assert.Equal(t, 1, bad.closed)
}

func TestRunFeed_OpenErrorFailsTheRun(t *testing.T) {
	boom := errors.New("no such table")
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	req := klineRequest(t0, t0.Add(time.Hour), "BTCUSDT", types.Interval1m)

	var log []consumed
	a := &recordingConsumer{session: "a", log: &log}
	b := &recordingConsumer{session: "b", log: &log}

	err := runFeed(context.Background(), []feedEntry{
		{name: "a", source: &failingSource{n: 30}, request: req, hasRequest: true, consumer: a},
		{name: "b", source: &failingSource{openErr: boom}, request: req, hasRequest: true, consumer: b},
	}, types.Interval1m)

	require.ErrorIs(t, err, boom)
	assert.Empty(t, log)
	assert.Equal(t, 1, a.closed)
	assert.Equal(t, 1, b.closed)
}

func TestRunFeed_PartialCoverageFailsTheRun(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	var log []consumed
	a := &recordingConsumer{session: "a", log: &log}

	// a source that only has hours, asked for the minutes the matching
	// engine needs as well
	hoursOnly := &intervalSource{failingSource: &failingSource{n: 5}, intervals: []types.Interval{types.Interval1h}}
	err := runFeed(context.Background(), []feedEntry{
		{name: "a", source: hoursOnly, request: klineRequest(t0, t0.Add(time.Hour), "BTCUSDT", types.Interval1m, types.Interval1h), hasRequest: true, consumer: a},
	}, types.Interval1m)

	require.ErrorContains(t, err, "no configured source serves")
	assert.Empty(t, log)
	assert.Equal(t, 1, a.closed)
}

// intervalSource restricts the intervals a failingSource declares.
type intervalSource struct {
	*failingSource
	intervals []types.Interval
}

func (s *intervalSource) Capabilities() marketdata.Capability {
	c := s.failingSource.Capabilities()
	c.Intervals = s.intervals
	return c
}

func TestRunFeed_SessionWithoutData(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	var log []consumed
	a := &recordingConsumer{session: "a", log: &log}
	idle := &recordingConsumer{session: "idle", log: &log}

	err := runFeed(context.Background(), []feedEntry{
		{name: "a", source: &failingSource{n: 5}, request: klineRequest(t0, t0.Add(time.Hour), "BTCUSDT", types.Interval1m), hasRequest: true, consumer: a},
		{name: "idle", source: &failingSource{openErr: errors.New("must not be opened")}, consumer: idle},
	}, types.Interval1m)

	require.NoError(t, err)
	assert.Len(t, log, 5)
	assert.Equal(t, 1, idle.closed, "a session with nothing to load still has its stream closed")
}

// TestRunFeed_DropsKLinesNotRequested checks that a kline the session did not
// subscribe to never reaches the matching engine, which panics on an interval
// it does not expect. An archive source configured with more intervals than
// the strategy uses serves them all.
func TestRunFeed_DropsKLinesNotRequested(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	var log []consumed
	a := &recordingConsumer{session: "a", log: &log}

	// the source serves five BTCUSDT 1m klines whatever is asked
	err := runFeed(context.Background(), []feedEntry{
		{name: "a", source: &failingSource{n: 5}, request: klineRequest(t0, t0.Add(time.Hour), "BTCUSDT", types.Interval1h), hasRequest: true, consumer: a},
	}, types.Interval1h)

	require.NoError(t, err)
	assert.Empty(t, log, "1m klines were not asked for")
}

func TestRunFeed_DuplicateSessionName(t *testing.T) {
	var log []consumed
	a := &recordingConsumer{session: "a", log: &log}
	err := runFeed(context.Background(), []feedEntry{
		{name: "a", source: &failingSource{n: 1}, consumer: a},
		{name: "a", source: &failingSource{n: 1}, consumer: a},
	}, types.Interval1m)
	assert.Error(t, err)
}

// randomWalk1m generates deterministic 1m klines for [from, to) and the 1h
// and 1d klines aggregated from them, the way a synced database holds them.
func randomWalk1m(ex types.ExchangeName, symbol string, from, to time.Time) []types.KLine {
	rnd := rand.New(rand.NewSource(42)) //nolint:gosec // reproducible test data, not security
	price := 20_000.0

	var minutes []types.KLine
	for start := from; start.Before(to); start = start.Add(time.Minute) {
		open := price
		price *= 1 + (rnd.Float64()-0.5)*0.004
		high := max(open, price) * (1 + rnd.Float64()*0.001)
		low := min(open, price) * (1 - rnd.Float64()*0.001)
		minutes = append(minutes, types.KLine{
			Exchange:  ex,
			Symbol:    symbol,
			Interval:  types.Interval1m,
			StartTime: types.Time(start),
			EndTime:   types.Time(start.Add(time.Minute - time.Millisecond)),
			Open:      fixedpoint.NewFromFloat(open).Round(2, fixedpoint.Down),
			High:      fixedpoint.NewFromFloat(high).Round(2, fixedpoint.Down),
			Low:       fixedpoint.NewFromFloat(low).Round(2, fixedpoint.Down),
			Close:     fixedpoint.NewFromFloat(price).Round(2, fixedpoint.Down),
			Volume:    fixedpoint.NewFromFloat(rnd.Float64()*10).Round(4, fixedpoint.Down),
			Closed:    true,
		})
	}

	aggregate := func(interval types.Interval) []types.KLine {
		var out []types.KLine
		for _, m := range minutes {
			start := m.StartTime.Time().Truncate(interval.Duration())
			if len(out) == 0 || !out[len(out)-1].StartTime.Time().Equal(start) {
				k := m
				k.Interval = interval
				k.StartTime = types.Time(start)
				k.EndTime = types.Time(start.Add(interval.Duration() - time.Millisecond))
				out = append(out, k)
				continue
			}
			k := &out[len(out)-1]
			k.High = fixedpoint.Max(k.High, m.High)
			k.Low = fixedpoint.Min(k.Low, m.Low)
			k.Close = m.Close
			k.Volume = k.Volume.Add(m.Volume)
		}
		return out
	}

	return slices.Concat(minutes, aggregate(types.Interval1h), aggregate(types.Interval1d))
}

type backtestResult struct {
	trades   []types.Trade
	balances types.BalanceMap
}

// backtestFixture is a deterministic backtest: three days of 1m, 1h and 1d
// klines in a sqlite store, and a strategy that quotes around every closed 1h
// kline. Running it twice over the same klines must trade the same.
type backtestFixture struct {
	symbol     string
	start, end time.Time
	market     types.Market
	public     *publicExchange
	klines     []types.KLine
	store      *service.BacktestService
	userConfig *bbgo.Config

	requiredInterval types.Interval
	extraIntervals   []types.Interval
}

func newBacktestFixture(t *testing.T) *backtestFixture {
	// keep the market cache off the disk, where a real Binance market list may
	// already be cached under the same key
	t.Setenv("USE_MARKETS_CACHE_IN_MEMORY", "1")

	const symbol = "BTCUSDT"
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(3 * 24 * time.Hour)

	market := testhelper.Market(symbol)
	f := &backtestFixture{
		symbol: symbol,
		start:  start,
		end:    end,
		market: market,
		public: &publicExchange{
			name:    types.ExchangeBinance,
			markets: types.MarketMap{symbol: market},
		},
		store:            newKLineStore(t),
		requiredInterval: types.Interval1m,
		extraIntervals:   []types.Interval{types.Interval1h, types.Interval1d},
	}

	// from a day early, so the matching engine finds its first price
	f.klines = randomWalk1m(f.public.name, symbol, start.AddDate(0, 0, -1), end)
	// in chunks, which sqlite's bound variable limit needs
	for chunk := range slices.Chunk(f.klines, 500) {
		require.NoError(t, f.store.BatchInsert(chunk, f.public))
	}

	startTime := types.LooseFormatTime(start)
	endTime := types.LooseFormatTime(end)
	f.userConfig = &bbgo.Config{
		Backtest: &bbgo.Backtest{
			StartTime: startTime,
			EndTime:   &endTime,
			FeeMode:   bbgo.BacktestFeeModeQuote,
			Symbols:   []string{symbol},
			Sessions:  []string{sessionBinance},
			Accounts: map[string]bbgo.BacktestAccount{
				sessionBinance: {
					MakerFeeRate: fixedpoint.NewFromFloat(0.001),
					TakerFeeRate: fixedpoint.NewFromFloat(0.001),
					Balances: bbgo.BacktestAccountBalanceMap{
						currencyUSDT: fixedpoint.NewFromInt(100_000),
						currencyBTC:  fixedpoint.NewFromInt(2),
					},
				},
			},
		},
	}
	return f
}

// run creates a backtest exchange over srv, lets configure adjust it, runs the
// strategy while feed replays the klines, and returns what it traded.
func (f *backtestFixture) run(
	t *testing.T, srv service.BackTestable, feed func(ex *Exchange, session *bbgo.ExchangeSession),
) backtestResult {
	ex, err := NewExchange(f.public.name, f.public, srv, f.userConfig.Backtest)
	require.NoError(t, err)

	// the streams the environment gives a backtest session
	marketDataStream := ex.NewStream().(*types.BacktestStream)
	userDataStream := ex.NewStream().(*types.BacktestStream)
	ex.MarketDataStream = marketDataStream
	ex.BindUserData(userDataStream)
	require.NoError(t, ex.Prepare(f.userConfig))

	// the strategy: around every closed 1h kline, a bid 0.3% below and an
	// ask 0.3% above the close
	marketDataStream.Subscribe(types.KLineChannel, f.symbol, types.SubscribeOptions{Interval: types.Interval1h})
	marketDataStream.OnKLineClosed(func(k types.KLine) {
		if k.Interval != types.Interval1h {
			return
		}
		for _, o := range []struct {
			side  types.SideType
			price fixedpoint.Value
		}{
			{types.SideTypeBuy, k.Close.Mul(fixedpoint.NewFromFloat(0.997))},
			{types.SideTypeSell, k.Close.Mul(fixedpoint.NewFromFloat(1.003))},
		} {
			_, err := ex.SubmitOrder(context.Background(), types.SubmitOrder{
				Symbol:   f.symbol,
				Side:     o.side,
				Type:     types.OrderTypeLimit,
				Price:    f.market.TruncatePrice(o.price),
				Quantity: fixedpoint.NewFromFloat(0.01),
				Market:   f.market,
			})
			require.NoError(t, err)
		}
	})

	session := &bbgo.ExchangeSession{Name: sessionBinance, Exchange: ex}
	baseTradeID, baseOrderID := atomic.LoadUint64(&tradeID), atomic.LoadUint64(&orderID)
	feed(ex, session)

	var result backtestResult
	result.balances, err = ex.QueryAccountBalances(context.Background())
	require.NoError(t, err)

	result.trades = append(result.trades, ex.trades[f.symbol]...)
	// the ids come from process-wide counters, so compare them relative to
	// where each run started
	for i := range result.trades {
		result.trades[i].ID -= baseTradeID
		result.trades[i].OrderID -= baseOrderID
	}
	return result
}

// legacyFeed is the single exchange loop the backtest command ran before
// the merge: QueryKLinesCh read straight into ConsumeKLine.
func (f *backtestFixture) legacyFeed(t *testing.T) func(ex *Exchange, session *bbgo.ExchangeSession) {
	return func(ex *Exchange, session *bbgo.ExchangeSession) {
		ex.Src = &ExchangeDataSource{Exchange: ex, Session: session}
		klineC, errC := f.store.QueryKLinesCh(f.start, f.end, f.public, []string{f.symbol},
			slices.Concat([]types.Interval{f.requiredInterval}, f.extraIntervals))
		for k := range klineC {
			ex.ConsumeKLine(k, f.requiredInterval)
		}
		require.NoError(t, <-errC)
		require.NoError(t, ex.CloseMarketData())
	}
}

// mergedFeed is what the backtest command runs now.
func (f *backtestFixture) mergedFeed(t *testing.T) func(ex *Exchange, session *bbgo.ExchangeSession) {
	return func(ex *Exchange, session *bbgo.ExchangeSession) {
		sources, err := InitializeExchangeSources(map[string]*bbgo.ExchangeSession{sessionBinance: session},
			f.start, f.end, nil, f.requiredInterval, f.extraIntervals...)
		require.NoError(t, err)
		require.NoError(t, RunExchangeSources(context.Background(), sources, f.requiredInterval))
	}
}

func assertSameBacktest(t *testing.T, want, got backtestResult) {
	t.Helper()
	require.Greater(t, len(want.trades), 20, "the fixture must exercise the matching engine")
	require.Len(t, got.trades, len(want.trades))
	for i := range want.trades {
		w, g := want.trades[i], got.trades[i]
		// the same instant can carry a different location: sqlite hands back
		// times in its own zone, a source in UTC
		require.True(t, w.Time.Time().Equal(g.Time.Time()), "trade %d time: %s != %s", i, w.Time, g.Time)
		w.Time, g.Time = types.Time(w.Time.Time().UTC()), types.Time(g.Time.Time().UTC())
		assert.Equal(t, w, g, "trade %d", i)
	}
	assert.Equal(t, want.balances, got.balances)
}

// TestRunExchangeSources_SameResultAsLegacyLoop runs the same backtest over
// the same sqlite database twice: once with the loop the backtest command used
// to run, and once through InitializeExchangeSources and RunExchangeSources.
// The trades and final balances must match one for one.
func TestRunExchangeSources_SameResultAsLegacyLoop(t *testing.T) {
	f := newBacktestFixture(t)
	legacy := f.run(t, f.store, f.legacyFeed(t))
	merged := f.run(t, f.store, f.mergedFeed(t))
	assertSameBacktest(t, legacy, merged)
}
