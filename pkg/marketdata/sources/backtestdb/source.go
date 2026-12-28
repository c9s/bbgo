// Package backtestdb serves the klines of a service.BackTestable, the kline
// store the backtest engine has always read, as a marketdata.Source.
//
// It is the bridge that lets the engine consume every origin through one
// marketdata.Merge: the database klines synced by `bbgo backtest --sync` become
// one more cursor, ordered against the others by OrderKey, instead of a
// channel the engine reads on its own.
//
// It deliberately queries exactly what BackTestable.QueryKLinesCh queried
// before, with the same arguments, so a backtest over the same database
// produces the same kline sequence through either path.
package backtestdb

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
)

// Source serves the klines one exchange has in a BackTestable.
//
// A BackTestable keeps the klines of each exchange apart, and identifies the
// exchange by a types.Exchange (which also selects the futures table), so a
// Source is bound to one exchange. A backtest over two exchanges uses two.
type Source struct {
	name     string
	service  service.BackTestable
	exchange types.Exchange
}

var _ marketdata.Source = (*Source)(nil)

// New returns a source serving the klines of ex from srv. An empty name
// defaults to "backtestdb:<exchange>".
func New(name string, srv service.BackTestable, ex types.Exchange) *Source {
	if name == "" {
		name = "backtestdb:" + ex.Name().String()
	}
	return &Source{name: name, service: srv, exchange: ex}
}

func (s *Source) Name() string { return s.name }

// Capabilities reports klines of the bound exchange, for any symbol and
// interval. The store has no cheap way to report its coverage, so the range is
// left open; a range the store does not hold yields no klines, which is what
// the engine has always done with an unsynced range.
func (s *Source) Capabilities() marketdata.Capability {
	return marketdata.Capability{
		Exchanges:  []types.ExchangeName{s.exchange.Name()},
		Channels:   []types.Channel{types.KLineChannel},
		HasHistory: true,
	}
}

// Open queries the klines of every requested symbol and interval.
//
// Like the engine before it, it queries the cross product of the requested
// symbols and intervals in one QueryKLinesCh call: a request for BTCUSDT 1m and
// ETHUSDT 1h also returns BTCUSDT 1h and ETHUSDT 1m. Narrowing it would change
// which klines a backtest sees. Subscriptions on other channels are ignored,
// as Capability.Covered describes.
//
// Since and Until are passed through unchanged, so the bounds keep the store's
// semantics: klines whose end time falls within [Since, Until].
func (s *Source) Open(ctx context.Context, req marketdata.Request) (marketdata.Cursor, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}

	capability := s.Capabilities()
	if err := capability.Validate(s.name, req); err != nil {
		return nil, err
	}

	var symbols []string
	var intervals []types.Interval
	for _, sub := range capability.Covered(req) {
		if !slices.Contains(symbols, sub.Symbol) {
			symbols = append(symbols, sub.Symbol)
		}
		if !slices.Contains(intervals, sub.Options.Interval) {
			intervals = append(intervals, sub.Options.Interval)
		}
	}

	for _, interval := range intervals {
		if interval == "" {
			return nil, &marketdata.UnsupportedError{
				Source: s.name,
				Reason: "a kline subscription has no interval",
			}
		}
	}

	klineC, errC := s.service.QueryKLinesCh(req.Since, req.Until, s.exchange, symbols, intervals)
	return &cursor{
		ctx:      ctx,
		exchange: s.exchange.Name(),
		klineC:   klineC,
		errC:     errC,
	}, nil
}

// cursor adapts the channel pair QueryKLinesCh returns to a marketdata.Cursor.
type cursor struct {
	ctx      context.Context
	exchange types.ExchangeName

	klineC chan types.KLine
	errC   chan error

	kline types.KLine
	ev    marketdata.Event
	err   error
	done  bool
}

func (c *cursor) Next() bool {
	if c.done {
		return false
	}

	if err := c.ctx.Err(); err != nil {
		c.finish(err)
		return false
	}

	select {
	case <-c.ctx.Done():
		c.finish(c.ctx.Err())
		return false

	case k, ok := <-c.klineC:
		if !ok {
			// QueryKLinesCh reports an error after it closes the kline channel,
			// so the error, if any, is in errC by now or is about to be.
			c.finish(c.receiveError())
			return false
		}

		c.kline = k
		c.ev = marketdata.Event{
			Type:     marketdata.EventTypeKLine,
			Exchange: c.exchange,
			Symbol:   k.Symbol,
			Key: marketdata.OrderKey{
				TimeNs: k.EndTime.Time().UnixNano(),
				Rank:   marketdata.KLineRank(k.Interval),
			},
			KLine: &c.kline,
		}
		return true
	}
}

// receiveError waits for QueryKLinesCh to report how the query ended.
//
// A nil errC means the implementation reports nothing, which the legacy CSV
// service does; reading it would block forever.
func (c *cursor) receiveError() error {
	if c.errC == nil {
		return nil
	}

	select {
	case err := <-c.errC:
		if err != nil {
			return fmt.Errorf("backtestdb: kline query failed: %w", err)
		}
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *cursor) finish(err error) {
	c.done = true
	c.err = err
}

func (c *cursor) Event() *marketdata.Event { return &c.ev }

func (c *cursor) Err() error { return c.err }

// Close releases the query.
//
// BackTestable has no way to cancel a query: its producer goroutine blocks on
// the kline channel until somebody reads it. Close therefore drains the channel
// in the background, so an abandoned cursor, one a failed merge closed early,
// does not leak the producer and the database rows it holds.
func (c *cursor) Close() error {
	if !c.done {
		c.done = true
	}

	klineC, errC := c.klineC, c.errC
	c.klineC, c.errC = nil, nil
	if klineC == nil {
		return nil
	}

	go func() {
		for range klineC {
		}
		if errC != nil {
			// the producer may still be sending its error; take it so it can
			// exit, and give up after a while in case it never closes errC
			select {
			case <-errC:
			case <-time.After(time.Minute):
			}
		}
	}()
	return nil
}
