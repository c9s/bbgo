package backtest

import (
	"context"
	"fmt"

	"go.uber.org/multierr"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/types"
)

// ExchangeDataSource is one exchange session taking part in a backtest: the
// simulated exchange, its session, and the request for the klines that feed it.
type ExchangeDataSource struct {
	Exchange  *Exchange
	Session   *bbgo.ExchangeSession
	Callbacks []func(types.KLine, *ExchangeDataSource)

	// request is the market data this exchange consumes; hasRequest is false
	// when it has no symbol to load and so takes no data.
	request    marketdata.Request
	hasRequest bool
}

// kLineConsumer is what the feed drives. *Exchange implements it; the
// interface exists so the feed can be tested on its own.
type kLineConsumer interface {
	ConsumeKLine(k types.KLine, requiredInterval types.Interval)
	CloseMarketData() error
}

// RunExchangeSources replays the market data of every exchange session, in
// event time order across all of them, until it is exhausted, and then closes
// every session's market data stream.
//
// The data of all sessions goes through a single marketdata.Merge, so two
// exchanges stay in step whatever their kline density, and at an identical
// close time a shorter interval is delivered before a longer one (see
// marketdata.KLineRank). Each kline goes to its own exchange's ConsumeKLine,
// which runs the matching engine exactly as before.
//
// An error from any source stops the replay and is returned: a backtest that
// silently ran on truncated data would report a plausible but wrong result.
func RunExchangeSources(
	ctx context.Context, sources []*ExchangeDataSource, requiredInterval types.Interval,
) error {
	entries := make([]feedEntry, 0, len(sources))
	for _, src := range sources {
		entries = append(entries, feedEntry{
			name:       src.Session.Name,
			source:     src.Exchange.MarketDataSource(),
			request:    src.request,
			hasRequest: src.hasRequest,
			consumer:   src.Exchange,
		})
	}
	return runFeed(ctx, entries, requiredInterval)
}

// feedEntry is one session as the feed sees it.
type feedEntry struct {
	name       string
	source     marketdata.Source
	request    marketdata.Request
	hasRequest bool
	consumer   kLineConsumer
}

// runFeed opens every entry's source, merges them, replays the merged stream
// into the consumers, and closes every consumer's market data at the end,
// whether the replay succeeded or not.
func runFeed(ctx context.Context, entries []feedEntry, requiredInterval types.Interval) error {
	consumers := make(map[string]kLineConsumer, len(entries))
	requested := make(map[string]subscriptionSet, len(entries))
	var cursors []marketdata.NamedCursor

	closeAll := func(err error) error {
		for _, nc := range cursors {
			err = multierr.Append(err, nc.Cursor.Close())
		}
		for _, entry := range entries {
			err = multierr.Append(err, entry.consumer.CloseMarketData())
		}
		return err
	}

	for _, entry := range entries {
		if _, dup := consumers[entry.name]; dup {
			return closeAll(fmt.Errorf("backtest: duplicate exchange session name %q", entry.name))
		}
		consumers[entry.name] = entry.consumer
		requested[entry.name] = newSubscriptionSet(entry.request)

		if !entry.hasRequest {
			continue
		}

		// a source serving only part of the request would open fine and
		// replay the rest as nothing; without the interval that drives the
		// matching engine the backtest would trade on nothing at all
		if err := marketdata.CheckCoverage([]marketdata.Source{entry.source}, entry.request); err != nil {
			return closeAll(fmt.Errorf("backtest: session %s: %w", entry.name, err))
		}

		cur, err := entry.source.Open(ctx, entry.request)
		if err != nil {
			return closeAll(fmt.Errorf("backtest: opening market data source %s for session %s: %w",
				entry.source.Name(), entry.name, err))
		}

		cursors = append(cursors, marketdata.NamedCursor{
			Name:   entry.name,
			Cursor: marketdata.ValidateIfEnabled(cur, entry.name),
		})
	}

	// the merge owns the cursors from here on and closes them itself
	merged := marketdata.Merge(cursors)
	cursors = nil

	err := runKLineFeed(ctx, merged, consumers, requested, requiredInterval)
	return closeAll(err)
}

// runKLineFeed hands every kline of cursor to the consumer named by the
// event's Source, which the merge sets to the input cursor's name.
//
// Only the klines the session asked for are handed over. A source may serve
// more, such as every interval it is configured with, and the matching engine
// panics on an interval it does not expect.
func runKLineFeed(
	ctx context.Context, cursor marketdata.Cursor, consumers map[string]kLineConsumer,
	requested map[string]subscriptionSet, requiredInterval types.Interval,
) (err error) {
	defer func() {
		err = multierr.Append(err, cursor.Close())
	}()

	for cursor.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}

		ev := cursor.Event()
		if ev.Type != marketdata.EventTypeKLine || ev.KLine == nil {
			// only klines drive the matching engine so far
			continue
		}

		consumer, ok := consumers[ev.Source]
		if !ok {
			return fmt.Errorf("backtest: kline from unknown source %q", ev.Source)
		}

		if !requested[ev.Source].hasKLine(*ev.KLine) {
			continue
		}

		consumer.ConsumeKLine(*ev.KLine, requiredInterval)
	}

	if err := cursor.Err(); err != nil {
		return fmt.Errorf("backtest: market data feed failed: %w", err)
	}

	return ctx.Err()
}
