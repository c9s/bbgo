package backtest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	btcusdt         = "BTCUSDT"
	sliceSourceName = "slice"
)

// sliceSource serves fixed klines: those of the requested symbols and
// intervals whose end time falls within [Since, Until], sorted into OrderKey
// order by the slice cursor.
type sliceSource struct {
	name      string
	exchanges []types.ExchangeName
	channels  []types.Channel
	intervals []types.Interval
	market    marketdata.Market
	klines    []types.KLine
	opened    int

	// requests records every request the source was opened with
	requests []marketdata.Request
}

func (s *sliceSource) Name() string { return s.name }

func (s *sliceSource) Capabilities() marketdata.Capability {
	channels := s.channels
	if channels == nil {
		channels = []types.Channel{types.KLineChannel}
	}
	return marketdata.Capability{
		Exchanges: s.exchanges, Channels: channels, Intervals: s.intervals, Market: s.market, HasHistory: true,
	}
}

func (s *sliceSource) Open(_ context.Context, req marketdata.Request) (marketdata.Cursor, error) {
	if err := s.Capabilities().Validate(s.name, req); err != nil {
		return nil, err
	}
	s.opened++
	s.requests = append(s.requests, req)

	var events []marketdata.Event
	for _, k := range s.klines {
		end := k.EndTime.Time()
		if end.Before(req.Since) || end.After(req.Until) {
			continue
		}
		if !slices.ContainsFunc(req.Subscriptions, func(sub types.Subscription) bool {
			return sub.Channel == types.KLineChannel && sub.Symbol == k.Symbol && sub.Options.Interval == k.Interval
		}) {
			continue
		}
		k := k
		events = append(events, marketdata.Event{
			Type:     marketdata.EventTypeKLine,
			Exchange: k.Exchange,
			Symbol:   k.Symbol,
			Key:      marketdata.OrderKey{TimeNs: end.UnixNano(), Rank: marketdata.KLineRank(k.Interval)},
			KLine:    &k,
		})
	}
	return marketdata.NewSliceCursor(events), nil
}

func startTimes(klines []types.KLine) []time.Time {
	out := []time.Time{}
	for _, k := range klines {
		out = append(out, k.StartTime.Time().UTC())
	}
	return out
}

// TestSourceBackTestable_MatchesTheDatabase checks the forward and backward
// queries, which feed the matching engine's first price and the strategies'
// kline history, against BacktestService over the same klines.
func TestSourceBackTestable_MatchesTheDatabase(t *testing.T) {
	store := newKLineStore(t)
	ex := &publicExchange{name: types.ExchangeBinance}
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	// two days of 1m and 1h klines, with a hole in the 1m ones
	klines := slices.Concat(
		genKLines(ex.name, btcusdt, types.Interval1m, t0, t0.Add(48*time.Hour), between(t0.Add(10*time.Hour), t0.Add(11*time.Hour))),
		genKLines(ex.name, btcusdt, types.Interval1h, t0, t0.Add(48*time.Hour), nil),
	)
	for chunk := range slices.Chunk(klines, 500) {
		require.NoError(t, store.BatchInsert(chunk, ex))
	}

	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{
		&sliceSource{name: sliceSourceName, exchanges: []types.ExchangeName{types.ExchangeBinance}, klines: klines},
	}, time.Time{})

	for _, tc := range []struct {
		name     string
		interval types.Interval
		at       time.Time
		limit    int
		// gap: the database reaches past a gap in the data, or past where the
		// data starts or ends, to fill the limit; a source reads limit
		// intervals and returns what that window holds
		gap bool
	}{
		{name: "first minute", interval: types.Interval1m, at: t0, limit: 1},
		{name: "on a close", interval: types.Interval1m, at: t0.Add(5*time.Hour + time.Minute - time.Millisecond), limit: 10},
		{name: "between closes", interval: types.Interval1m, at: t0.Add(5*time.Hour + 30*time.Second), limit: 10},
		{name: "a long history", interval: types.Interval1m, at: t0.Add(30 * time.Hour), limit: 1000},
		{name: "hours", interval: types.Interval1h, at: t0.Add(20 * time.Hour), limit: 5},
		{name: "across the hole", interval: types.Interval1m, at: t0.Add(10*time.Hour - 5*time.Minute), limit: 20, gap: true},
		{name: "after the hole", interval: types.Interval1m, at: t0.Add(11*time.Hour + 3*time.Minute), limit: 20, gap: true},
		{name: "before the data", interval: types.Interval1m, at: t0.Add(-time.Hour), limit: 5, gap: true},
		{name: "after the data", interval: types.Interval1m, at: t0.Add(50 * time.Hour), limit: 5, gap: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := store.QueryKLinesForward(ex, btcusdt, tc.interval, tc.at, tc.limit)
			require.NoError(t, err)
			got, err := svc.QueryKLinesForward(ex, btcusdt, tc.interval, tc.at, tc.limit)
			require.NoError(t, err)
			if tc.gap {
				// the same klines, cut where the window ends
				require.LessOrEqual(t, len(got), len(want))
				assert.Equal(t, startTimes(want)[:len(got)], startTimes(got), "forward")
			} else {
				assert.Equal(t, startTimes(want), startTimes(got), "forward")
			}

			want, err = store.QueryKLinesBackward(ex, btcusdt, tc.interval, tc.at, tc.limit)
			require.NoError(t, err)
			got, err = svc.QueryKLinesBackward(ex, btcusdt, tc.interval, tc.at, tc.limit)
			require.NoError(t, err)
			if tc.gap {
				require.LessOrEqual(t, len(got), len(want))
				assert.Equal(t, startTimes(want)[len(want)-len(got):], startTimes(got), "backward")
			} else {
				assert.Equal(t, startTimes(want), startTimes(got), "backward")
			}
		})
	}
}

func TestSourceBackTestable_QueryKLinesCh(t *testing.T) {
	ex := &publicExchange{name: types.ExchangeBinance}
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	klines := slices.Concat(
		genKLines(ex.name, btcusdt, types.Interval1m, t0, t0.Add(2*time.Hour), nil),
		genKLines(ex.name, btcusdt, types.Interval1h, t0, t0.Add(2*time.Hour), nil),
	)
	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{&sliceSource{name: sliceSourceName, klines: klines}}, time.Time{})

	klineC, errC := svc.QueryKLinesCh(t0, t0.Add(time.Hour), ex, []string{btcusdt}, []types.Interval{types.Interval1m, types.Interval1h})
	var got []types.KLine
	for k := range klineC {
		got = append(got, k)
	}
	require.NoError(t, <-errC)

	// the 60 minutes and the hour they make up, with the hour after its last minute
	require.Len(t, got, 61)
	assert.Equal(t, types.Interval1m, got[59].Interval)
	assert.Equal(t, types.Interval1h, got[60].Interval)
}

func TestSourceBackTestable_SourceFor(t *testing.T) {
	binanceKLines := &sliceSource{name: "binance-klines", exchanges: []types.ExchangeName{types.ExchangeBinance}}
	binanceTrades := &sliceSource{name: "binance-trades", exchanges: []types.ExchangeName{types.ExchangeBinance},
		channels: []types.Channel{types.MarketTradeChannel}}
	okexKLines := &sliceSource{name: "okex-klines", exchanges: []types.ExchangeName{types.ExchangeOKEx}}
	anyExchange := &sliceSource{name: "any"}

	t.Run("the one source of the exchange", func(t *testing.T) {
		svc := NewSourceBackTestable(context.Background(), []marketdata.Source{binanceKLines, binanceTrades, okexKLines}, time.Time{})
		src, err := svc.SourceFor(types.ExchangeBinance, marketdata.MarketSpot)
		require.NoError(t, err)
		assert.Same(t, binanceKLines, src, "a source without klines is not a kline source")

		src, err = svc.SourceFor(types.ExchangeOKEx, marketdata.MarketSpot)
		require.NoError(t, err)
		assert.Same(t, okexKLines, src)
	})

	t.Run("no source", func(t *testing.T) {
		svc := NewSourceBackTestable(context.Background(), []marketdata.Source{binanceKLines}, time.Time{})
		_, err := svc.SourceFor(types.ExchangeMax, marketdata.MarketSpot)
		assert.ErrorContains(t, err, "no configured data source serves max klines")
	})

	t.Run("a source that lists no exchange serves all of them", func(t *testing.T) {
		svc := NewSourceBackTestable(context.Background(), []marketdata.Source{anyExchange}, time.Time{})
		src, err := svc.SourceFor(types.ExchangeMax, marketdata.MarketSpot)
		require.NoError(t, err)
		assert.Same(t, anyExchange, src)
	})

	t.Run("several sources are merged", func(t *testing.T) {
		t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		minutes := &sliceSource{name: "minutes", exchanges: []types.ExchangeName{types.ExchangeBinance},
			intervals: []types.Interval{types.Interval1m},
			klines:    genKLines(types.ExchangeBinance, btcusdt, types.Interval1m, t0, t0.Add(2*time.Hour), nil)}
		hours := &sliceSource{name: "hours", exchanges: []types.ExchangeName{types.ExchangeBinance},
			intervals: []types.Interval{types.Interval1h},
			klines:    genKLines(types.ExchangeBinance, btcusdt, types.Interval1h, t0, t0.Add(2*time.Hour), nil)}
		svc := NewSourceBackTestable(context.Background(), []marketdata.Source{minutes, hours, okexKLines}, time.Time{})

		src, err := svc.SourceFor(types.ExchangeBinance, marketdata.MarketSpot)
		require.NoError(t, err)
		assert.Equal(t, []types.Channel{types.KLineChannel}, src.Capabilities().Channels)

		cur, err := src.Open(context.Background(), klineRequest(t0, t0.Add(2*time.Hour), btcusdt, types.Interval1m, types.Interval1h))
		require.NoError(t, err)
		defer cur.Close()

		var n, hoursSeen int
		var last marketdata.OrderKey
		for cur.Next() {
			ev := cur.Event()
			assert.LessOrEqual(t, last.Compare(ev.Key), 0)
			last = ev.Key
			n++
			if ev.KLine.Interval == types.Interval1h {
				hoursSeen++
			}
		}
		require.NoError(t, cur.Err())
		assert.Equal(t, 122, n)
		assert.Equal(t, 2, hoursSeen)
		assert.Equal(t, 0, okexKLines.opened)
	})
}

// TestSourceBackTestable_FeedsTheEngine runs the backtest from a data source
// instead of the database, the way bbgo backtest does with
// backtest.dataSources: the source replaces both the database the matching
// engine reads its first price from and the kline feed. It must trade exactly
// like the database run over the same klines.
func TestSourceBackTestable_FeedsTheEngine(t *testing.T) {
	f := newBacktestFixture(t)
	fromDB := f.run(t, f.store, f.legacyFeed(t))

	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{
		&sliceSource{name: sliceSourceName, exchanges: []types.ExchangeName{types.ExchangeBinance}, klines: f.klines},
	}, time.Time{})
	fromSource := f.run(t, svc, func(ex *Exchange, session *bbgo.ExchangeSession) {
		src, err := svc.SourceFor(ex.Name(), marketdata.MarketSpot)
		require.NoError(t, err)
		ex.SetMarketDataSource(src)
		f.mergedFeed(t)(ex, session)
	})

	assertSameBacktest(t, fromDB, fromSource)
}

func TestSourceBackTestable_SourceForMarket(t *testing.T) {
	spot := &sliceSource{name: "spot", exchanges: []types.ExchangeName{types.ExchangeBinance}, market: marketdata.MarketSpot}
	um := &sliceSource{name: "um", exchanges: []types.ExchangeName{types.ExchangeBinance}, market: marketdata.MarketFutures}
	unknown := &sliceSource{name: "unknown", exchanges: []types.ExchangeName{types.ExchangeOKEx}}

	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{spot, um, unknown}, time.Time{})

	t.Run("each session reads its own market", func(t *testing.T) {
		src, err := svc.SourceFor(types.ExchangeBinance, marketdata.MarketSpot)
		require.NoError(t, err)
		assert.Same(t, spot, src)

		src, err = svc.SourceFor(types.ExchangeBinance, marketdata.MarketFutures)
		require.NoError(t, err)
		assert.Same(t, um, src, "spot and futures klines of one exchange are not merged")
	})

	t.Run("a futures session never reads spot data", func(t *testing.T) {
		spotOnly := NewSourceBackTestable(context.Background(), []marketdata.Source{spot}, time.Time{})
		_, err := spotOnly.SourceFor(types.ExchangeBinance, marketdata.MarketFutures)
		assert.ErrorContains(t, err, "no configured data source serves binance futures klines, only another market: spot (spot)")

		futuresOnly := NewSourceBackTestable(context.Background(), []marketdata.Source{um}, time.Time{})
		_, err = futuresOnly.SourceFor(types.ExchangeBinance, marketdata.MarketSpot)
		assert.ErrorContains(t, err, "only another market")
	})

	t.Run("a source that names no market serves both", func(t *testing.T) {
		src, err := svc.SourceFor(types.ExchangeOKEx, marketdata.MarketFutures)
		require.NoError(t, err)
		assert.Same(t, unknown, src)
	})

	t.Run("the market is taken from the exchange's futures setting", func(t *testing.T) {
		assert.Equal(t, marketdata.MarketSpot, marketOf(&publicExchange{name: types.ExchangeBinance}))
		assert.Equal(t, marketdata.MarketFutures, marketOf(&futuresExchange{publicExchange: publicExchange{name: types.ExchangeBinance}, futures: true}))
	})
}

type futuresExchange struct {
	publicExchange
	futures bool
}

func (e *futuresExchange) UseFutures()               { e.futures = true }
func (e *futuresExchange) UseIsolatedFutures(string) {}
func (e *futuresExchange) GetFuturesSettings() types.FuturesSettings {
	return types.FuturesSettings{IsFutures: e.futures}
}

// TestSourceBackTestable_OverlappingSources checks that two sources serving
// the same klines are refused instead of replayed one after the other, which
// would interleave two price series as one.
func TestSourceBackTestable_OverlappingSources(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	a := &sliceSource{name: "a", exchanges: []types.ExchangeName{types.ExchangeBinance},
		klines: genKLines(types.ExchangeBinance, btcusdt, types.Interval1m, t0, t0.Add(time.Hour), nil)}
	b := &sliceSource{name: "b", exchanges: []types.ExchangeName{types.ExchangeBinance},
		klines: genKLines(types.ExchangeBinance, btcusdt, types.Interval1m, t0, t0.Add(time.Hour), nil)}
	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{a, b}, time.Time{})

	src, err := svc.SourceFor(types.ExchangeBinance, marketdata.MarketSpot)
	require.NoError(t, err)

	_, err = src.Open(context.Background(), klineRequest(t0, t0.Add(time.Hour), btcusdt, types.Interval1m))
	assert.ErrorContains(t, err, "BTCUSDT kline 1m is served by more than one data source (a, b)")
	assert.Zero(t, a.opened+b.opened)

	_, err = svc.QueryKLinesBackward(&publicExchange{name: types.ExchangeBinance}, btcusdt, types.Interval1m, t0.Add(time.Hour), 10)
	assert.ErrorContains(t, err, "more than one data source")
}

func TestSourceBackTestable_Serves(t *testing.T) {
	binance := &sliceSource{name: sessionBinance, exchanges: []types.ExchangeName{types.ExchangeBinance}, market: marketdata.MarketFutures}
	trades := &sliceSource{name: "trades", exchanges: []types.ExchangeName{types.ExchangeOKEx},
		channels: []types.Channel{types.MarketTradeChannel}}
	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{binance, trades}, time.Time{})

	assert.True(t, svc.Serves(types.ExchangeBinance))
	assert.False(t, svc.Serves(types.ExchangeOKEx), "a source without klines serves no backtest")
	assert.False(t, svc.Serves(types.ExchangeMax))
}

// TestSourceBackTestable_HistoryQueries checks the bounds of the kline history
// queries: they never read past the end of the backtest, and they take the
// data there is, where the replay fails on a gap.
func TestSourceBackTestable_HistoryQueries(t *testing.T) {
	ex := &publicExchange{name: types.ExchangeBinance}
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	end := t0.Add(2 * time.Hour)
	src := &sliceSource{name: sliceSourceName,
		klines: genKLines(ex.name, btcusdt, types.Interval1h, t0, t0.Add(48*time.Hour), nil)}
	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{src}, end)

	got, err := svc.QueryKLinesForward(ex, btcusdt, types.Interval1h, t0, 1000)
	require.NoError(t, err)
	assert.Len(t, got, 2, "the klines up to the end of the backtest")
	require.Len(t, src.requests, 1)
	assert.Equal(t, end, src.requests[0].Until, "nothing past the end of the backtest is read")
	assert.True(t, src.requests[0].AllowMissingData)

	got, err = svc.QueryKLinesForward(ex, btcusdt, types.Interval1h, end.Add(2*time.Hour), 10)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Len(t, src.requests, 1, "a window entirely past the end opens nothing")

	_, err = svc.QueryKLinesBackward(ex, btcusdt, types.Interval1h, t0.Add(time.Hour), 1000)
	require.NoError(t, err)
	require.Len(t, src.requests, 2)
	assert.True(t, src.requests[1].AllowMissingData, "a lookback before the listing is a shorter history")

	klineC, errC := svc.QueryKLinesCh(t0, end, ex, []string{btcusdt}, []types.Interval{types.Interval1h})
	for range klineC {
	}
	require.NoError(t, <-errC)
	require.Len(t, src.requests, 3)
	assert.False(t, src.requests[2].AllowMissingData, "the replay still fails on a gap")
}

// fetchingSource is a sliceSource that downloads ahead, like an archive source.
type fetchingSource struct {
	*sliceSource
	fetched []marketdata.Request
}

func (s *fetchingSource) FetchAll(_ context.Context, req marketdata.Request) ([]string, error) {
	s.fetched = append(s.fetched, req)
	return []string{"archive"}, nil
}

func TestSourceBackTestable_Sync(t *testing.T) {
	ex := &publicExchange{name: types.ExchangeBinance}
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	minutes := &fetchingSource{sliceSource: &sliceSource{name: "minutes", intervals: []types.Interval{types.Interval1m}}}
	plain := &sliceSource{name: "plain", intervals: []types.Interval{types.Interval1h}}
	futures := &fetchingSource{sliceSource: &sliceSource{name: "futures", market: marketdata.MarketFutures}}
	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{minutes, plain, futures}, time.Time{})

	err := svc.Sync(context.Background(), ex, btcusdt,
		[]types.Interval{types.Interval1m, types.Interval1h, types.Interval1d}, t0, t0.Add(24*time.Hour))
	require.NoError(t, err)

	require.Len(t, minutes.fetched, 1)
	assert.Equal(t, klineRequest(t0, t0.Add(24*time.Hour), btcusdt, types.Interval1m), minutes.fetched[0],
		"only the intervals the source serves are downloaded")
	assert.Empty(t, futures.fetched, "a spot session does not sync futures data")
	assert.Zero(t, plain.opened, "a source that keeps no cache has nothing to sync")
}

// TestSourceBackTestable_QueryKLinesChFiltersExtraKLines checks that klines a
// source serves beyond the request never reach the caller.
func TestSourceBackTestable_QueryKLinesChFiltersExtraKLines(t *testing.T) {
	ex := &publicExchange{name: types.ExchangeBinance}
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	svc := NewSourceBackTestable(context.Background(), []marketdata.Source{&failingSource{n: 5}}, time.Time{})

	klineC, errC := svc.QueryKLinesCh(t0, t0.Add(time.Hour), ex, []string{"ETHUSDT"}, []types.Interval{types.Interval1m})
	var got []types.KLine
	for k := range klineC {
		got = append(got, k)
	}
	require.NoError(t, <-errC)
	assert.Empty(t, got, "the source's BTCUSDT klines were not asked for")
}
