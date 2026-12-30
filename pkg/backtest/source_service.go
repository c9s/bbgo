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

	// end bounds the kline history queries: no source has data past the end
	// of the backtest, and an archive source has none past the last
	// published day
	end time.Time
}

var _ service.BackTestable = (*SourceBackTestable)(nil)

// NewSourceBackTestable serves klines from sources. Queries for an exchange
// go to the sources whose capability lists that exchange, or lists none.
// History queries never read past end, the end of the backtest; a zero end
// means the present.
func NewSourceBackTestable(ctx context.Context, sources []marketdata.Source, end time.Time) *SourceBackTestable {
	return &SourceBackTestable{ctx: ctx, sources: sources, end: end}
}

// servesKLines reports whether src serves the klines of exchange ex.
func servesKLines(src marketdata.Source, ex types.ExchangeName) bool {
	capability := src.Capabilities()
	if len(capability.Exchanges) > 0 && !slices.Contains(capability.Exchanges, ex) {
		return false
	}
	return slices.Contains(capability.Channels, types.KLineChannel)
}

// Serves reports whether any configured source serves the klines of exchange
// ex, in any market.
func (s *SourceBackTestable) Serves(ex types.ExchangeName) bool {
	for _, src := range s.sources {
		if servesKLines(src, ex) {
			return true
		}
	}
	return false
}

// matchSources returns the sources serving the klines of exchange ex in
// market. A source that does not say which market its data comes from is
// taken for any market.
func (s *SourceBackTestable) matchSources(ex types.ExchangeName, market marketdata.Market) ([]marketdata.Source, error) {
	var matched, otherMarket []marketdata.Source
	for _, src := range s.sources {
		if !servesKLines(src, ex) {
			continue
		}
		if m := src.Capabilities().Market; m != "" && m != market {
			otherMarket = append(otherMarket, src)
			continue
		}
		matched = append(matched, src)
	}

	if len(matched) > 0 {
		return matched, nil
	}

	if len(otherMarket) > 0 {
		var names []string
		for _, src := range otherMarket {
			names = append(names, fmt.Sprintf("%s (%s)", src.Name(), src.Capabilities().Market))
		}
		return nil, fmt.Errorf("backtest: no configured data source serves %s %s klines, only another market: %s; "+
			"set the session's futures setting to match the data, or configure a source of the %s market",
			ex, market, strings.Join(names, ", "), market)
	}

	var names []string
	for _, src := range s.sources {
		names = append(names, src.Name())
	}
	return nil, fmt.Errorf("backtest: no configured data source serves %s klines (sources: %s)",
		ex, strings.Join(names, ", "))
}

// SourceFor returns the source serving the klines of exchange ex in market:
// the one configured source that serves it, or a merge of several. A source
// whose capability names the other market is never used: a futures session
// does not trade on spot prices, nor a spot session on futures prices.
func (s *SourceBackTestable) SourceFor(ex types.ExchangeName, market marketdata.Market) (marketdata.Source, error) {
	matched, err := s.matchSources(ex, market)
	if err != nil {
		return nil, err
	}

	if len(matched) == 1 {
		return matched[0], nil
	}
	return &mergedSource{name: string(ex), sources: matched}, nil
}

// marketOf returns the market a backtest exchange trades: futures when its
// futures setting is on.
func marketOf(ex types.Exchange) marketdata.Market {
	if fe, ok := ex.(types.FuturesExchange); ok {
		return marketdata.MarketOf(fe.GetFuturesSettings().IsFutures)
	}
	return marketdata.MarketSpot
}

// sourceForExchange returns the source serving the klines of ex, in the
// market its futures setting selects.
func (s *SourceBackTestable) sourceForExchange(ex types.Exchange) (marketdata.Source, error) {
	return s.SourceFor(ex.Name(), marketOf(ex))
}

// endTime is the bound of the history queries.
func (s *SourceBackTestable) endTime() time.Time {
	if s.end.IsZero() {
		return time.Now()
	}
	return s.end
}

// Verify is a no-op: a source reports missing data when it is read, which the
// replay turns into a failed run.
func (s *SourceBackTestable) Verify(types.Exchange, []string, time.Time, time.Time) error {
	return nil
}

// fetcher is a source that can download what a request needs ahead of the
// read, such as an archive source filling its cache.
type fetcher interface {
	FetchAll(ctx context.Context, req marketdata.Request) ([]string, error)
}

// Sync downloads ahead what reading the klines of symbol over [startTime,
// endTime) needs, for the sources that download, so that a later run, such as
// each parallel optimizer worker after `backtest --sync --sync-only`, finds
// them in the cache. A source that keeps no cache has nothing to sync.
//
// An archive source restricted to some intervals downloads only those.
func (s *SourceBackTestable) Sync(
	ctx context.Context, ex types.Exchange, symbol string, intervals []types.Interval, startTime, endTime time.Time,
) error {
	matched, err := s.matchSources(ex.Name(), marketOf(ex))
	if err != nil {
		return err
	}

	req := marketdata.Request{Since: startTime, Until: endTime}
	for _, interval := range intervals {
		req.Subscriptions = append(req.Subscriptions, types.Subscription{
			Symbol: symbol, Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: interval},
		})
	}

	for _, src := range matched {
		f, ok := src.(fetcher)
		if !ok {
			continue
		}

		covered := src.Capabilities().Covered(req)
		if len(covered) == 0 {
			continue
		}

		paths, err := f.FetchAll(ctx, marketdata.Request{Since: req.Since, Until: req.Until, Subscriptions: covered})
		if err != nil {
			return fmt.Errorf("backtest: syncing %s %s from %s: %w", ex.Name(), symbol, src.Name(), err)
		}
		log.Infof("synced %d archives of %s %s from %s", len(paths), ex.Name(), symbol, src.Name())
	}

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
// It reads a window of limit intervals, cut at the end of the backtest. Over
// contiguous data that is the same result as the database, but the database
// query has no time bound: across a gap it keeps going until it has limit
// klines, while this returns what the window holds. Reading without a bound
// would mean walking an archive source day by day into dates it may not have.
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
	if end := s.endTime(); until.After(end) {
		until = end
	}
	if !until.After(since) {
		return nil, nil
	}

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
// database would. A window reaching back before the symbol was listed returns
// the klines from the listing on.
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

// readKLines reads the klines of one symbol and interval in [since, until)
// and hands them to fn, oldest first, until fn returns false.
//
// Data the sources do not have is skipped, not an error: this answers the
// history queries, which, like the database, return the klines there are. The
// replay reads the sources itself and fails on a gap.
func (s *SourceBackTestable) readKLines(
	ex types.Exchange, symbol string, interval types.Interval, since, until time.Time,
	fn func(types.KLine) bool,
) error {
	src, err := s.sourceForExchange(ex)
	if err != nil {
		return err
	}

	cur, err := src.Open(s.ctx, marketdata.Request{
		Since:            since,
		Until:            until,
		AllowMissingData: true,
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

		src, err := s.sourceForExchange(ex)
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
		requested := newSubscriptionSet(req)

		cur, err := src.Open(s.ctx, req)
		if err != nil {
			errC <- err
			return
		}
		defer cur.Close()

		for cur.Next() {
			if ev := cur.Event(); ev.KLine != nil && requested.hasKLine(*ev.KLine) {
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
// example the klines of different symbols as two binanceCsv sources. Each
// subscription must come from one source only: two sources replaying the same
// klines would interleave two price series as one.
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

	// the market is reported only when every source agrees on it
	for i, src := range m.sources {
		market := src.Capabilities().Market
		if i == 0 {
			out.Market = market
		} else if market != out.Market {
			out.Market = ""
			break
		}
	}
	return out
}

// Open opens the sources that serve part of the request, and merges them.
// A source serving none of it is skipped rather than opened, since Open
// rejects such a request. A subscription that more than one source serves is
// an error, not a merge.
func (m *mergedSource) Open(ctx context.Context, req marketdata.Request) (marketdata.Cursor, error) {
	var serving []marketdata.Source
	for _, src := range m.sources {
		if len(src.Capabilities().Covered(req)) > 0 {
			serving = append(serving, src)
		}
	}

	for _, sub := range req.Subscriptions {
		var names []string
		for _, src := range serving {
			if src.Capabilities().Supports(sub) {
				names = append(names, src.Name())
			}
		}
		if len(names) > 1 {
			return nil, fmt.Errorf("backtest: %s %s %s is served by more than one data source (%s); "+
				"restrict the sources' symbols or intervals so that each is served by one",
				sub.Symbol, sub.Channel, sub.Options.Interval, strings.Join(names, ", "))
		}
	}

	return marketdata.MergeSources(ctx, serving, req)
}

// subscriptionSet is the klines a request asks for, by symbol and interval.
type subscriptionSet map[string]map[types.Interval]struct{}

func newSubscriptionSet(req marketdata.Request) subscriptionSet {
	set := subscriptionSet{}
	for _, sub := range req.Subscriptions {
		if sub.Channel != types.KLineChannel {
			continue
		}
		if set[sub.Symbol] == nil {
			set[sub.Symbol] = map[types.Interval]struct{}{}
		}
		set[sub.Symbol][sub.Options.Interval] = struct{}{}
	}
	return set
}

// hasKLine reports whether k is one of the klines the request asked for. A
// source may serve more, such as every interval it is configured with.
func (set subscriptionSet) hasKLine(k types.KLine) bool {
	_, ok := set[k.Symbol][k.Interval]
	return ok
}
