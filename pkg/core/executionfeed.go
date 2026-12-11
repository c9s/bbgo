package core

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/types"
)

const (
	defaultExecutionFeedPollInterval    = time.Minute
	defaultExecutionFeedLookback        = 10 * time.Minute
	defaultExecutionFeedMaxBackfill     = time.Hour
	defaultExecutionFeedActiveSymbolTTL = 30 * time.Minute

	// executionFeedRetentionMargin is kept on top of the widest query window
	// before a seen trade is forgotten, so that clock skew between the host
	// and the exchange cannot bring a forgotten trade back.
	executionFeedRetentionMargin = 10 * time.Minute

	// executionFeedReconnectMargin is how far before the disconnect the
	// reconnect backfill starts.
	executionFeedReconnectMargin = 30 * time.Second

	// executionFeedReconnectDelay leaves the stream time to authenticate and
	// subscribe before the reconnect backfill runs.
	executionFeedReconnectDelay = 5 * time.Second

	// executionFeedMaxPages bounds the pages read for one symbol in one query.
	executionFeedMaxPages = 10
)

// ExecutionFeedConfig configures an ExecutionFeed. Zero durations take the
// defaults.
type ExecutionFeedConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"`

	// PollInterval is how often the active symbols' trades are queried over
	// REST, as the last line of defence behind the stream.
	PollInterval types.Duration `json:"pollInterval,omitempty" yaml:"pollInterval,omitempty"`

	// Lookback is the window each poll reads, ending now. It overlaps the
	// previous poll on purpose.
	Lookback types.Duration `json:"lookback,omitempty" yaml:"lookback,omitempty"`

	// MaxBackfill bounds how far back a reconnect backfill reads.
	MaxBackfill types.Duration `json:"maxBackfill,omitempty" yaml:"maxBackfill,omitempty"`

	// ActiveSymbolTTL is how long a symbol with no open order stays polled
	// after its last order update or trade.
	ActiveSymbolTTL types.Duration `json:"activeSymbolTTL,omitempty" yaml:"activeSymbolTTL,omitempty"`
}

// Defaults fills the zero durations.
func (c *ExecutionFeedConfig) Defaults() {
	if c.PollInterval <= 0 {
		c.PollInterval = types.Duration(defaultExecutionFeedPollInterval)
	}
	if c.Lookback <= 0 {
		c.Lookback = types.Duration(defaultExecutionFeedLookback)
	}
	if c.MaxBackfill <= 0 {
		c.MaxBackfill = types.Duration(defaultExecutionFeedMaxBackfill)
	}
	if c.ActiveSymbolTTL <= 0 {
		c.ActiveSymbolTTL = types.Duration(defaultExecutionFeedActiveSymbolTTL)
	}
}

// retention is how long a seen trade is remembered. Every query starts within
// max(Lookback, MaxBackfill) of now, so a trade it returns is still remembered.
func (c *ExecutionFeedConfig) retention() time.Duration {
	return max(time.Duration(c.Lookback), time.Duration(c.MaxBackfill)) + executionFeedRetentionMargin
}

type seenTrade struct {
	time          time.Time
	feeProcessing bool
}

// ExecutionFeed merges the trades of a user data stream with trades queried
// over REST, and emits each trade exactly once for the life of the process.
//
// The stream is the fast path. REST catches what the stream missed: after a
// reconnect it backfills from the disconnect, and every PollInterval it reads
// the last Lookback of every active symbol. A symbol is active while it is
// watched, while it has an open order, or for ActiveSymbolTTL after its last
// order update or trade.
//
// A trade first reported with its fee still processing is emitted at once, and
// the settled version is emitted later through OnTradeFeeUpdate.
//
// Callbacks are never called concurrently. See agent/design/0003-execution-feed.md.
//
//go:generate callbackgen -type ExecutionFeed
type ExecutionFeed struct {
	config      ExecutionFeedConfig
	sessionName string
	exchange    types.ExchangeName

	// history is nil when the exchange cannot query trades; the feed then
	// only de-duplicates the stream.
	history types.ExchangeTradeHistoryService

	mu         sync.Mutex
	seen       map[types.TradeKey]seenTrade
	watched    map[string]int
	activity   map[string]time.Time
	openOrders map[string]map[uint64]struct{}

	startTime      time.Time
	disconnectedAt time.Time

	// emitMu serializes HandleTrade and so the callbacks. A callback must not
	// call HandleTrade.
	emitMu sync.Mutex

	backfillC chan time.Time

	now    func() time.Time
	logger logrus.FieldLogger

	tradeUpdateCallbacks    []func(trade types.Trade)
	tradeFeeUpdateCallbacks []func(trade types.Trade)
}

// NewExecutionFeed creates a feed for a session. history may be nil when the
// exchange cannot query trades.
func NewExecutionFeed(
	sessionName string,
	exchange types.ExchangeName,
	history types.ExchangeTradeHistoryService,
	config ExecutionFeedConfig,
) *ExecutionFeed {
	config.Defaults()

	return &ExecutionFeed{
		config:      config,
		sessionName: sessionName,
		exchange:    exchange,
		history:     history,
		seen:        make(map[types.TradeKey]seenTrade),
		watched:     make(map[string]int),
		activity:    make(map[string]time.Time),
		openOrders:  make(map[string]map[uint64]struct{}),
		startTime:   time.Now(),
		backfillC:   make(chan time.Time, 1),
		now:         time.Now,
		logger: logrus.WithFields(logrus.Fields{
			"component": "executionFeed",
			"session":   sessionName,
		}),
	}
}

// BindStream reads trades and order updates from the user data stream, and
// backfills after the stream reconnects.
func (f *ExecutionFeed) BindStream(stream types.Stream) {
	stream.OnTradeUpdate(func(trade types.Trade) {
		f.HandleTrade(trade, types.TradeSourceStream)
	})

	stream.OnOrderUpdate(f.handleOrderUpdate)

	stream.OnDisconnect(func() {
		f.mu.Lock()
		if f.disconnectedAt.IsZero() {
			f.disconnectedAt = f.now()
		}
		f.mu.Unlock()
	})

	stream.OnConnect(func() {
		f.mu.Lock()
		since := f.disconnectedAt
		f.disconnectedAt = time.Time{}
		f.mu.Unlock()

		if since.IsZero() {
			return
		}

		select {
		case f.backfillC <- since.Add(-executionFeedReconnectMargin):
		default:
			// a backfill is already pending; it starts earlier or at the same time
		}
	})
}

// Watch adds a symbol to the polled set. Calls are reference counted: the
// symbol stays watched until Unwatch has been called as many times.
func (f *ExecutionFeed) Watch(symbol string) {
	f.mu.Lock()
	f.watched[symbol]++
	f.mu.Unlock()
}

// Unwatch releases one Watch of the symbol. It does not stop the symbol from
// being polled while it is active for another reason.
func (f *ExecutionFeed) Unwatch(symbol string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if n := f.watched[symbol]; n > 1 {
		f.watched[symbol] = n - 1
	} else {
		delete(f.watched, symbol)
	}
}

// HandleTrade merges a trade into the feed. It emits the trade when it was not
// seen before, and emits a fee update when a trade seen with its fee
// processing arrives with the fee settled. It reports whether the trade was
// emitted as new.
func (f *ExecutionFeed) HandleTrade(trade types.Trade, source types.TradeSource) bool {
	if trade.Source == "" {
		trade.Source = source
	}

	key := trade.Key()

	// hold emitMu across the check, so that a fee update is never emitted
	// before the trade it updates
	f.emitMu.Lock()
	defer f.emitMu.Unlock()

	f.mu.Lock()
	prev, seen := f.seen[key]
	switch {
	case !seen:
		f.seen[key] = seenTrade{time: trade.Time.Time(), feeProcessing: trade.FeeProcessing}
		f.activity[trade.Symbol] = f.now()
	case prev.feeProcessing && !trade.FeeProcessing:
		prev.feeProcessing = false
		f.seen[key] = prev
	default:
		f.mu.Unlock()
		return false
	}
	f.mu.Unlock()

	if seen {
		metricsExecutionFeedTradeFeeUpdates.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
		f.EmitTradeFeeUpdate(trade)
		return false
	}

	metricsExecutionFeedTrades.WithLabelValues(f.sessionName, f.exchange.String(), string(trade.Source)).Inc()
	if trade.Source != types.TradeSourceStream {
		f.logger.WithFields(trade.LogFields()).Warnf("recovered a trade the stream missed: %s", trade.String())
	}

	f.EmitTradeUpdate(trade)
	return true
}

func (f *ExecutionFeed) handleOrderUpdate(order types.Order) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.activity[order.Symbol] = f.now()

	orders := f.openOrders[order.Symbol]
	if order.Status.Closed() {
		delete(orders, order.OrderID)
		if len(orders) == 0 {
			delete(f.openOrders, order.Symbol)
		}
		return
	}

	if orders == nil {
		orders = make(map[uint64]struct{})
		f.openOrders[order.Symbol] = orders
	}
	orders[order.OrderID] = struct{}{}
}

// ActiveSymbols returns the symbols the next poll reads, sorted.
func (f *ExecutionFeed) ActiveSymbols() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.activeSymbols(f.now())
}

func (f *ExecutionFeed) activeSymbols(now time.Time) []string {
	set := make(map[string]struct{})
	for symbol := range f.watched {
		set[symbol] = struct{}{}
	}
	for symbol := range f.openOrders {
		set[symbol] = struct{}{}
	}

	ttl := time.Duration(f.config.ActiveSymbolTTL)
	for symbol, t := range f.activity {
		if now.Sub(t) < ttl {
			set[symbol] = struct{}{}
		}
	}

	symbols := make([]string, 0, len(set))
	for symbol := range set {
		symbols = append(symbols, symbol)
	}
	sort.Strings(symbols)
	return symbols
}

// prune forgets the trades older than the retention and the symbols whose
// activity has expired.
func (f *ExecutionFeed) prune(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cutoff := now.Add(-f.config.retention())
	for key, t := range f.seen {
		if t.time.Before(cutoff) {
			delete(f.seen, key)
		}
	}

	ttl := time.Duration(f.config.ActiveSymbolTTL)
	for symbol, t := range f.activity {
		if now.Sub(t) >= ttl {
			delete(f.activity, symbol)
		}
	}
}

// Run polls until the context is done. Start it after BindStream.
func (f *ExecutionFeed) Run(ctx context.Context) {
	if f.history == nil {
		f.logger.Warnf("exchange %s cannot query trades, the execution feed only de-duplicates the stream", f.exchange)
		return
	}

	ticker := time.NewTicker(time.Duration(f.config.PollInterval))
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case since := <-f.backfillC:
			select {
			case <-ctx.Done():
				return
			case <-time.After(executionFeedReconnectDelay):
			}

			f.logger.Infof("stream reconnected, backfilling trades since %s", since)
			f.Poll(ctx, since)

		case <-ticker.C:
			f.Poll(ctx, f.now().Add(-time.Duration(f.config.Lookback)))
		}
	}
}

// Poll queries the trades of every active symbol since the given time, and
// merges them. The start is clamped to the feed's start, so that the feed does
// not replay history from before it ran, and to MaxBackfill.
func (f *ExecutionFeed) Poll(ctx context.Context, since time.Time) {
	now := f.now()
	since = f.clampSince(since, now)

	f.prune(now)

	for _, symbol := range f.ActiveSymbols() {
		if ctx.Err() != nil {
			return
		}

		trades, err := f.queryTrades(ctx, symbol, since, now)
		if err != nil {
			metricsExecutionFeedQueryErrors.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
			f.logger.WithError(err).Warnf("unable to query %s trades", symbol)
		}

		// merge what was read even when a later page failed
		for _, trade := range trades {
			f.HandleTrade(trade, types.TradeSourceRest)
		}
	}
}

func (f *ExecutionFeed) clampSince(since, now time.Time) time.Time {
	if earliest := now.Add(-time.Duration(f.config.MaxBackfill)); since.Before(earliest) {
		since = earliest
	}
	if since.Before(f.startTime) {
		since = f.startTime
	}
	return since
}

// queryTrades reads the trades of a symbol in [since, until], page by page.
// It calls the exchange directly rather than through the retry helpers,
// which wait for a processing fee to settle: the feed emits such a trade at
// once and its fee later.
func (f *ExecutionFeed) queryTrades(
	ctx context.Context, symbol string, since, until time.Time,
) ([]types.Trade, error) {
	var all []types.Trade
	var lastID uint64
	ids := make(map[types.TradeKey]struct{})
	start := since

	for page := 0; page < executionFeedMaxPages; page++ {
		trades, err := f.history.QueryTrades(ctx, symbol, &types.TradeQueryOptions{
			StartTime:   &start,
			EndTime:     &until,
			LastTradeID: lastID,
		})
		if err != nil {
			return all, err
		}

		sort.Slice(trades, func(i, j int) bool {
			return trades[i].Time.Before(trades[j].Time.Time())
		})

		progressed := false
		for _, trade := range trades {
			t := trade.Time.Time()
			if t.Before(since) || t.After(until) {
				continue
			}

			key := trade.Key()
			if _, ok := ids[key]; ok {
				continue
			}

			ids[key] = struct{}{}
			all = append(all, trade)
			progressed = true
		}

		// a page with nothing new means the window is exhausted
		if !progressed {
			break
		}

		last := trades[len(trades)-1]
		start = last.Time.Time()
		lastID = last.ID
	}

	return all, nil
}
