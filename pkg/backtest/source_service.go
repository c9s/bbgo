package backtest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
)

// SourceBackTestable answers the kline queries a backtest makes outside the
// replay itself, the matching engine's first price and the strategies' kline
// history, from marketdata sources instead of a database.
//
// It is what lets `bbgo backtest` run from configured data sources, for
// example the Binance public archives, with no database at all. The replay
// itself reads the same sources directly: give each backtest exchange
// SourceFor(its exchange name) through Exchange.SetMarketDataSource.
type SourceBackTestable struct {
	ctx     context.Context
	sources []marketdata.Source
}

var _ service.BackTestable = (*SourceBackTestable)(nil)

// NewSourceBackTestable serves klines from sources. Queries for an exchange
// go to the sources whose capability lists that exchange, or lists none.
func NewSourceBackTestable(ctx context.Context, sources []marketdata.Source) *SourceBackTestable {
	return &SourceBackTestable{ctx: ctx, sources: sources}
}

// SourceFor returns the source serving the klines of the given exchange: the
// one configured source that serves it, or a merge of several.
func (s *SourceBackTestable) SourceFor(ex types.ExchangeName) (marketdata.Source, error) {
	var matched []marketdata.Source
	for _, src := range s.sources {
		capability := src.Capabilities()
		if len(capability.Exchanges) > 0 && !slices.Contains(capability.Exchanges, ex) {
			continue
		}
		if !slices.Contains(capability.Channels, types.KLineChannel) {
			continue
		}
		matched = append(matched, src)
	}

	switch len(matched) {
	case 0:
		var names []string
		for _, src := range s.sources {
			names = append(names, src.Name())
		}
		return nil, fmt.Errorf("backtest: no configured data source serves %s klines (sources: %s)",
			ex, strings.Join(names, ", "))
	case 1:
		return matched[0], nil
	default:
		return &mergedSource{name: string(ex), sources: matched}, nil
	}
}

// Verify is a no-op: a source reports missing data when it is read, which the
// replay turns into a failed run.
func (s *SourceBackTestable) Verify(types.Exchange, []string, time.Time, time.Time) error {
	return nil
}

// Sync is a no-op: archive sources download what a read needs, on demand, into
// their cache.
func (s *SourceBackTestable) Sync(
	context.Context, types.Exchange, string, []types.Interval, time.Time, time.Time,
) error {
	log.Info("data sources are read on demand, there is nothing to sync")
	return nil
}

// QueryKLine is not supported: it asks for the first or last kline of the
// whole store, and a source has no cheap way to know its own extent.
func (s *SourceBackTestable) QueryKLine(
	types.Exchange, string, types.Interval, string, int,
) (*types.KLine, error) {
	return nil, fmt.Errorf("backtest: QueryKLine is not supported by data sources")
}

// QueryKLinesForward returns up to limit klines whose end time is at or after
// startTime, oldest first, like BacktestService.QueryKLinesForward.
//
// It reads a window of limit intervals. Over contiguous data that is the same
// result as the database, but the database query has no time bound: across a
// gap it keeps going until it has limit klines, while this returns what the
// window holds. Reading without a bound would mean walking an archive source
// day by day into dates it may not have.
func (s *SourceBackTestable) QueryKLinesForward(
	ex types.Exchange, symbol string, interval types.Interval, startTime time.Time, limit int,
) ([]types.KLine, error) {
	if limit <= 0 {
		return nil, nil
	}

	// one interval of slack on each side, so the window always holds the
	// klines that end exactly on its bounds
	d := interval.Duration()
	since := startTime.Add(-d)
	until := startTime.Add(time.Duration(limit+1) * d)

	var out []types.KLine
	err := s.readKLines(ex, symbol, interval, since, until, func(k types.KLine) bool {
		if k.EndTime.Time().Before(startTime) {
			return true
		}
		out = append(out, k)
		return len(out) < limit
	})
	return out, err
}

// QueryKLinesBackward returns up to limit klines whose end time is at or
// before endTime, the most recent ones, oldest first, like
// BacktestService.QueryKLinesBackward. Like QueryKLinesForward it reads a
// window of limit intervals, so across a gap it returns fewer klines than the
// database would.
func (s *SourceBackTestable) QueryKLinesBackward(
	ex types.Exchange, symbol string, interval types.Interval, endTime time.Time, limit int,
) ([]types.KLine, error) {
	if limit <= 0 {
		return nil, nil
	}

	d := interval.Duration()
	since := endTime.Add(-time.Duration(limit+1) * d)
	until := endTime.Add(d)

	var out []types.KLine
	err := s.readKLines(ex, symbol, interval, since, until, func(k types.KLine) bool {
		if k.EndTime.Time().After(endTime) {
			return false
		}
		out = append(out, k)
		if len(out) > limit {
			out = out[1:]
		}
		return true
	})
	return out, err
}

// readKLines reads the klines of one symbol and interval in [since, until]
// and hands them to fn, oldest first, until fn returns false.
func (s *SourceBackTestable) readKLines(
	ex types.Exchange, symbol string, interval types.Interval, since, until time.Time,
	fn func(types.KLine) bool,
) error {
	src, err := s.SourceFor(ex.Name())
	if err != nil {
		return err
	}

	cur, err := src.Open(s.ctx, marketdata.Request{
		Since: since,
		Until: until,
		Subscriptions: []types.Subscription{{
			Symbol:  symbol,
			Channel: types.KLineChannel,
			Options: types.SubscribeOptions{Interval: interval},
		}},
	})
	if err != nil {
		return err
	}
	defer cur.Close()

	for cur.Next() {
		ev := cur.Event()
		if ev.KLine == nil || ev.KLine.Symbol != symbol || ev.KLine.Interval != interval {
			continue
		}
		if !fn(*ev.KLine) {
			return nil
		}
	}
	return cur.Err()
}

// QueryKLinesCh streams the klines of every symbol and interval in [since,
// until], in event time order.
func (s *SourceBackTestable) QueryKLinesCh(
	since, until time.Time, ex types.Exchange, symbols []string, intervals []types.Interval,
) (chan types.KLine, chan error) {
	klineC := make(chan types.KLine, 500)
	errC := make(chan error, 1)

	go func() {
		defer close(errC)
		defer close(klineC)

		src, err := s.SourceFor(ex.Name())
		if err != nil {
			errC <- err
			return
		}

		req := marketdata.Request{Since: since, Until: until}
		for _, symbol := range symbols {
			for _, interval := range intervals {
				req.Subscriptions = append(req.Subscriptions, types.Subscription{
					Symbol: symbol, Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: interval},
				})
			}
		}

		cur, err := src.Open(s.ctx, req)
		if err != nil {
			errC <- err
			return
		}
		defer cur.Close()

		for cur.Next() {
			if ev := cur.Event(); ev.KLine != nil {
				klineC <- *ev.KLine
			}
		}
		if err := cur.Err(); err != nil {
			errC <- err
		}
	}()

	return klineC, errC
}

// mergedSource serves an exchange that several configured sources cover, for
// example the klines and the aggTrades of Binance as two binanceCsv sources.
type mergedSource struct {
	name    string
	sources []marketdata.Source
}

func (m *mergedSource) Name() string { return m.name }

// Capabilities is the union of what the sources serve. The coverage range is
// left open; each source checks its own when it is opened.
func (m *mergedSource) Capabilities() marketdata.Capability {
	var out marketdata.Capability
	out.HasHistory = true
	for _, src := range m.sources {
		c := src.Capabilities()
		out.HasHistory = out.HasHistory && c.HasHistory
		for _, ex := range c.Exchanges {
			if !slices.Contains(out.Exchanges, ex) {
				out.Exchanges = append(out.Exchanges, ex)
			}
		}
		for _, ch := range c.Channels {
			if !slices.Contains(out.Channels, ch) {
				out.Channels = append(out.Channels, ch)
			}
		}
	}
	return out
}

// Open opens the sources that serve part of the request, and merges them.
// A source serving none of it is skipped rather than opened, since Open
// rejects such a request.
func (m *mergedSource) Open(ctx context.Context, req marketdata.Request) (marketdata.Cursor, error) {
	var serving []marketdata.Source
	for _, src := range m.sources {
		if len(src.Capabilities().Covered(req)) > 0 {
			serving = append(serving, src)
		}
	}
	return marketdata.MergeSources(ctx, serving, req)
}
