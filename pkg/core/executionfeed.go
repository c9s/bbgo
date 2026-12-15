package core

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	defaultExecutionFeedPollInterval    = time.Minute
	defaultExecutionFeedLookback        = 10 * time.Minute
	defaultExecutionFeedMaxBackfill     = time.Hour
	defaultExecutionFeedActiveSymbolTTL = 30 * time.Minute
	defaultExecutionFeedReconcile       = 30 * time.Second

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

	// executionFeedReconcileGrace is how long an order is left alone after its
	// last update before its trades are checked: the stream usually delivers
	// an order update before the trades that filled it.
	executionFeedReconcileGrace = 10 * time.Second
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

	// ReconcileInterval is how often the open orders of the active symbols are
	// compared with what the stream reported.
	ReconcileInterval types.Duration `json:"reconcileInterval,omitempty" yaml:"reconcileInterval,omitempty"`

	// WatchSymbols are watched for the life of the feed, as if Watch were
	// called once for each. A watched symbol is polled whatever its activity.
	WatchSymbols []string `json:"watchSymbols,omitempty" yaml:"watchSymbols,omitempty"`

	// Filter restricts what the feed emits. Empty by default: everything on the
	// account is emitted.
	Filter ExecutionFeedFilter `json:"filter,omitempty" yaml:"filter,omitempty"`

	// Persistence writes what the feed emits to the database. It takes effect
	// once EnablePersistence is given a store.
	Persistence ExecutionFeedPersistenceConfig `json:"persistence,omitempty" yaml:"persistence,omitempty"`
}

// ExecutionFeedFilter restricts the orders, and the trades of those orders,
// that an ExecutionFeed emits.
type ExecutionFeedFilter struct {
	// ClientOrderIDPrefix emits only the orders whose client order ID starts
	// with it. A trade is held until its order is known.
	ClientOrderIDPrefix string `json:"clientOrderIDPrefix,omitempty" yaml:"clientOrderIDPrefix,omitempty"`
}

func (f ExecutionFeedFilter) isEmpty() bool {
	return f.ClientOrderIDPrefix == ""
}

func (f ExecutionFeedFilter) match(order types.Order) bool {
	return strings.HasPrefix(order.ClientOrderID, f.ClientOrderIDPrefix)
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
	if c.ReconcileInterval <= 0 {
		c.ReconcileInterval = types.Duration(defaultExecutionFeedReconcile)
	}
	c.Persistence.Defaults()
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

// orderKey identifies an order. Binance numbers orders per symbol.
type orderKey struct {
	symbol string
	id     uint64
}

// trackedOrder is the feed's view of one order. It exists before the order is
// known when a trade of the order arrives first.
type trackedOrder struct {
	order types.Order
	known bool

	// excluded is set when the order does not pass the filter
	excluded bool

	// tradeQuantity is the sum of the trades seen for the order
	tradeQuantity fixedpoint.Value

	// checkedQuantity is the executed quantity whose trades were last queried
	checkedQuantity fixedpoint.Value

	updatedAt time.Time

	// settledAt is when the trades of the order are expected to have arrived:
	// a grace period after a stream update, at once after a REST read
	settledAt time.Time
}

// ExecutionFeed merges the trades and order updates of a user data stream with
// REST queries, and emits each trade, and each order state change, exactly once
// for the life of the process.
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
// Every ReconcileInterval the open orders of the active symbols are read: an
// order the stream did not report is emitted, an order that left the open
// orders without a closing update is queried for its final state, and an order
// whose executed quantity exceeds the trades seen for it has its trades
// queried. Order updates are de-duplicated with types.Order.IsNewerThan.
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

	// openOrderQuery and orderQuery are nil until EnableOrderReconciliation
	openOrderQuery OpenOrderQueryService
	orderQuery     types.ExchangeOrderQueryService

	mu       sync.Mutex
	seen     map[types.TradeKey]seenTrade
	watched  map[string]int
	activity map[string]time.Time
	orders   map[orderKey]*trackedOrder

	// pending holds the trades waiting for their order, when a filter is set
	pending map[types.TradeKey]types.Trade

	// store and writer are nil until EnablePersistence
	store  ExecutionStore
	writer *ExecutionWriter

	// backfilled holds the symbols the startup backfill is done with
	backfilled map[string]bool

	startTime      time.Time
	disconnectedAt time.Time

	// emitMu serializes HandleTrade and HandleOrder, and so the callbacks. A
	// callback must not call either.
	emitMu sync.Mutex

	backfillC chan time.Time

	now    func() time.Time
	logger logrus.FieldLogger

	tradeUpdateCallbacks    []func(trade types.Trade)
	tradeFeeUpdateCallbacks []func(trade types.Trade)
	orderUpdateCallbacks    []func(order types.Order)
}

// OpenOrderQueryService queries the open orders of a symbol.
type OpenOrderQueryService interface {
	QueryOpenOrders(ctx context.Context, symbol string) ([]types.Order, error)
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

	watched := make(map[string]int)
	for _, symbol := range config.WatchSymbols {
		watched[symbol]++
	}

	return &ExecutionFeed{
		config:      config,
		sessionName: sessionName,
		exchange:    exchange,
		history:     history,
		seen:        make(map[types.TradeKey]seenTrade),
		watched:     watched,
		activity:    make(map[string]time.Time),
		orders:      make(map[orderKey]*trackedOrder),
		pending:     make(map[types.TradeKey]types.Trade),
		backfilled:  make(map[string]bool),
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

	stream.OnOrderUpdate(func(order types.Order) {
		f.HandleOrder(order, orderSourceStream)
	})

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
//
// With a filter set, a trade whose order is not known yet is held, and is
// emitted or dropped once its order is known.
func (f *ExecutionFeed) HandleTrade(trade types.Trade, source types.TradeSource) bool {
	if trade.Source == "" {
		trade.Source = source
	}

	key := trade.Key()
	now := f.now()

	// hold emitMu across the check, so that a fee update is never emitted
	// before the trade it updates
	f.emitMu.Lock()
	defer f.emitMu.Unlock()

	f.mu.Lock()
	prev, seen := f.seen[key]
	switch {
	case !seen:
		f.seen[key] = seenTrade{time: trade.Time.Time(), feeProcessing: trade.FeeProcessing}
		f.activity[trade.Symbol] = now
		if o := f.trackOrder(trade.Symbol, trade.OrderID, now); o != nil {
			o.tradeQuantity = o.tradeQuantity.Add(trade.Quantity)
		}

	case prev.feeProcessing && !trade.FeeProcessing:
		prev.feeProcessing = false
		f.seen[key] = prev

	default:
		f.mu.Unlock()
		return false
	}

	if !f.config.Filter.isEmpty() {
		o := f.orders[orderKey{trade.Symbol, trade.OrderID}]
		switch {
		case o == nil || !o.known:
			// a held trade is emitted with its latest fee once its order is known
			f.pending[key] = trade
			f.mu.Unlock()
			return false

		case o.excluded:
			f.mu.Unlock()
			return false
		}
	}
	f.mu.Unlock()

	if seen {
		metricsExecutionFeedTradeFeeUpdates.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
		if f.writer != nil {
			f.writer.WriteTrade(trade)
		}
		f.EmitTradeFeeUpdate(trade)
		return false
	}

	f.emitTrade(trade)
	return true
}

// emitTrade emits a new trade. emitMu must be held.
func (f *ExecutionFeed) emitTrade(trade types.Trade) {
	metricsExecutionFeedTrades.WithLabelValues(f.sessionName, f.exchange.String(), string(trade.Source)).Inc()
	if trade.Source != types.TradeSourceStream {
		f.logger.WithFields(trade.LogFields()).Warnf("recovered a trade the stream missed: %s", trade.String())
	}

	if f.writer != nil {
		f.writer.WriteTrade(trade)
	}
	f.EmitTradeUpdate(trade)
}

// trackOrder returns the tracked order, creating it when missing. It returns
// nil for a trade without an order ID. f.mu must be held.
func (f *ExecutionFeed) trackOrder(symbol string, id uint64, now time.Time) *trackedOrder {
	if id == 0 {
		return nil
	}

	k := orderKey{symbol, id}
	o, ok := f.orders[k]
	if !ok {
		o = &trackedOrder{updatedAt: now, settledAt: now.Add(executionFeedReconcileGrace)}
		f.orders[k] = o
	}
	return o
}

const (
	orderSourceStream    = "stream"
	orderSourceReconcile = "reconcile"
)

// HandleOrder merges an order update into the feed. It emits the update when
// the order was not known, or when the update is newer than the known state
// (types.Order.IsNewerThan). It reports whether the update was emitted.
func (f *ExecutionFeed) HandleOrder(order types.Order, source string) bool {
	now := f.now()

	f.emitMu.Lock()
	defer f.emitMu.Unlock()

	f.mu.Lock()
	o := f.trackOrder(order.Symbol, order.OrderID, now)
	if o == nil {
		f.mu.Unlock()
		return false
	}

	if o.known && !order.IsNewerThan(o.order) {
		f.mu.Unlock()
		return false
	}

	o.order = order
	o.known = true
	o.excluded = !f.config.Filter.isEmpty() && !f.config.Filter.match(order)
	o.updatedAt = now
	o.settledAt = now
	if source == orderSourceStream {
		o.settledAt = now.Add(executionFeedReconcileGrace)
	}
	f.activity[order.Symbol] = now

	// release the trades held for this order
	var released []types.Trade
	for key, trade := range f.pending {
		if trade.Symbol == order.Symbol && trade.OrderID == order.OrderID {
			delete(f.pending, key)
			if !o.excluded {
				released = append(released, trade)
			}
		}
	}
	excluded := o.excluded
	f.mu.Unlock()

	if excluded {
		return false
	}

	metricsExecutionFeedOrderUpdates.WithLabelValues(f.sessionName, f.exchange.String(), source).Inc()
	if source != orderSourceStream {
		f.logger.WithFields(order.LogFields()).Warnf("reconciled an order update the stream missed: %s", order.String())
	}

	if f.writer != nil && shouldPersistOrder(order) {
		f.writer.WriteOrder(order)
	}
	f.EmitOrderUpdate(order)

	sort.Slice(released, func(i, j int) bool {
		return released[i].Time.Before(released[j].Time.Time())
	})
	for _, trade := range released {
		f.emitTrade(trade)
	}

	return true
}

// TrackSubmittedOrder registers an order this process has just submitted, so
// that the feed reconciles it even when the stream misses every update of it:
// its symbol becomes active, and an order the feed has seen no update for is
// queried once the grace period has passed.
//
// It emits nothing, since the submitter already holds the order, and it does
// not wait on the callbacks, so it is safe to call from a feed callback.
func (f *ExecutionFeed) TrackSubmittedOrder(order types.Order) {
	now := f.now()

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.trackOrder(order.Symbol, order.OrderID, now) != nil {
		f.activity[order.Symbol] = now
	}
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
	for k, o := range f.orders {
		if o.known && !o.excluded && !o.order.Status.Closed() {
			set[k.symbol] = struct{}{}
		}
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

// prune forgets the trades older than the retention, the closed orders and
// the held trades not updated within it, and the symbols whose activity has
// expired.
func (f *ExecutionFeed) prune(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cutoff := now.Add(-f.config.retention())
	for key, t := range f.seen {
		if t.time.Before(cutoff) {
			delete(f.seen, key)
		}
	}

	for k, o := range f.orders {
		// an open order is kept: it keeps its symbol active
		if o.known && !o.order.Status.Closed() {
			continue
		}
		if o.updatedAt.Before(cutoff) {
			delete(f.orders, k)
		}
	}

	for key, trade := range f.pending {
		if trade.Time.Before(cutoff) {
			f.logger.WithFields(trade.LogFields()).Warnf("dropping a trade whose order never became known: %s", trade.String())
			delete(f.pending, key)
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
	if f.history == nil && f.openOrderQuery == nil {
		f.logger.Warnf("exchange %s cannot query trades or orders, the execution feed only de-duplicates the stream", f.exchange)
		return
	}

	if f.store != nil {
		go f.runBackfill(ctx)
	}

	ticker := time.NewTicker(time.Duration(f.config.PollInterval))
	defer ticker.Stop()

	reconcileTicker := time.NewTicker(time.Duration(f.config.ReconcileInterval))
	defer reconcileTicker.Stop()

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

		case <-reconcileTicker.C:
			f.Reconcile(ctx)
		}
	}
}

// Poll queries the trades of every active symbol since the given time, and
// merges them. The start is clamped to the feed's start, so that the feed does
// not replay history from before it ran, and to MaxBackfill.
func (f *ExecutionFeed) Poll(ctx context.Context, since time.Time) {
	if f.history == nil {
		return
	}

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
