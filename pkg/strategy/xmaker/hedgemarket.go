package xmaker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/bbgo/sessionworker"
	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/exchange/retry"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/strategy/xmaker/pricer"
	"github.com/c9s/bbgo/pkg/tradeid"
	"github.com/c9s/bbgo/pkg/types"
)

var defaultMinMarginLevel = fixedpoint.NewFromFloat(1.3)

var defaultMaxLeverage = fixedpoint.NewFromFloat(2.0) // 2x leverage

type HedgeMethod string

const (
	// HedgeMethodMarket is the default hedge method that uses the market order to hedge
	HedgeMethodMarket HedgeMethod = "market"

	// HedgeMethodCounterparty is a hedge method that uses limit order at the specific counterparty price level to hedge
	HedgeMethodCounterparty HedgeMethod = "counterparty"

	// HedgeMethodQueue is a hedge method that uses limit order at the first price level in the queue to hedge
	HedgeMethodQueue HedgeMethod = "queue"
)

const defaultHedgeInterval = 200 * time.Millisecond

// FeeMode controls which fee rate is applied when computing hedge quote prices.
// - taker: use session.TakerFeeRate (default, crossing the spread)
// - maker: use session.MakerFeeRate (posting liquidity)
// - none:  do not apply any fee to the computed prices
// Note: This affects only pricing used by HedgeMarket when evaluating hedge decisions.
type FeeMode string

const (
	FeeModeTaker FeeMode = "taker"
	FeeModeMaker FeeMode = "maker"
	FeeModeNone  FeeMode = "none"
)

type HedgeMarketConfig struct {
	SymbolSelector string         `json:"symbolSelector"`
	HedgeMethod    HedgeMethod    `json:"hedgeMethod"`
	HedgeInterval  types.Duration `json:"hedgeInterval"`

	MinMarginLevel fixedpoint.Value `json:"minMarginLevel"`
	MaxLeverage    fixedpoint.Value `json:"maxLeverage"`

	HedgeMethodMarket       *MarketOrderHedgeExecutorConfig  `json:"hedgeMethodMarket,omitempty"`       // for backward compatibility, this is the default hedge method
	HedgeMethodCounterparty *CounterpartyHedgeExecutorConfig `json:"hedgeMethodCounterparty,omitempty"` // for backward compatibility, this is the default hedge method

	HedgeMethodQueue *struct {
		PriceLevel int `json:"priceLevel"`
	} `json:"hedgeMethodQueue,omitempty"` // for backward compatibility, this is the default hedge method

	QuotingDepth        fixedpoint.Value `json:"quotingDepth"`
	QuotingDepthInQuote fixedpoint.Value `json:"quotingDepthInQuote"`

	SyncOrder *bool `json:"syncOrder,omitempty"`

	// Verbose, when true, logs the order form before submitting it in submitOrder.
	Verbose bool `json:"verbose,omitempty"`
}

func (c *HedgeMarketConfig) Defaults() error {
	if c.HedgeMethod == "" {
		c.HedgeMethod = HedgeMethodMarket
	}

	if c.HedgeInterval.Duration() == 0 {
		c.HedgeInterval = types.Duration(defaultHedgeInterval)
	}

	if c.HedgeMethodMarket == nil {
		c.HedgeMethodMarket = &MarketOrderHedgeExecutorConfig{
			BaseHedgeExecutorConfig: BaseHedgeExecutorConfig{},
			MaxOrderQuantity:        fixedpoint.Zero,
		}
	}

	if c.MinMarginLevel.IsZero() {
		c.MinMarginLevel = defaultMinMarginLevel
	}

	if c.MaxLeverage.IsZero() {
		c.MaxLeverage = defaultMaxLeverage
	}

	if c.QuotingDepthInQuote.IsZero() {
		c.QuotingDepthInQuote = fixedpoint.NewFromFloat(1000) // default to $1000
	}

	if c.SyncOrder == nil {
		defaultSyncOrder := true
		c.SyncOrder = &defaultSyncOrder
	}

	return nil
}

// ResolveQuotingDepthInQuote returns the quoting depth in quote currency.
// Priority:
//  1. If QuotingDepthInQuote is configured (> 0), return it directly.
//  2. Else if QuotingDepth (base) is configured and latestPrice > 0, convert
//     base depth to quote via base * latestPrice.
//  3. Otherwise return zero.
func (c *HedgeMarketConfig) ResolveQuotingDepthInQuote(latestPrice fixedpoint.Value) fixedpoint.Value {
	if c == nil {
		return fixedpoint.Zero
	}

	if c.QuotingDepthInQuote.Sign() > 0 {
		return c.QuotingDepthInQuote
	}

	if c.QuotingDepth.Sign() > 0 && latestPrice.Sign() > 0 {
		return c.QuotingDepth.Mul(latestPrice)
	}

	return fixedpoint.Zero
}

// ResolveQuotingDepthInBase returns the quoting depth in base currency.
// Priority:
//  1. If QuotingDepth (base) is configured (> 0), return it directly.
//  2. Else if QuotingDepthInQuote is configured and latestPrice > 0, convert
//     quote depth to base via quote / latestPrice.
//  3. Otherwise return zero.
func (c *HedgeMarketConfig) ResolveQuotingDepthInBase(latestPrice fixedpoint.Value) fixedpoint.Value {
	if c == nil {
		return fixedpoint.Zero
	}

	if c.QuotingDepth.Sign() > 0 {
		return c.QuotingDepth
	}

	if c.QuotingDepthInQuote.Sign() > 0 && latestPrice.Sign() > 0 {
		return c.QuotingDepthInQuote.Div(latestPrice)
	}

	return fixedpoint.Zero
}

func InitializeHedgeMarketFromConfig(
	c *HedgeMarketConfig,
	sessions map[string]*bbgo.ExchangeSession,
	strategy *Strategy,
) (*HedgeMarket, error) {
	session, market, err := parseSymbolSelector(c.SymbolSelector, sessions)
	if err != nil {
		return nil, err
	}

	if c.QuotingDepth.IsZero() && c.QuotingDepthInQuote.IsZero() {
		return nil, fmt.Errorf("quotingDepth or quotingDepthInQuote must be set for hedge market %s", c.SymbolSelector)
	}

	if err := c.Defaults(); err != nil {
		return nil, fmt.Errorf("failed to set defaults for hedge market %s: %w", c.SymbolSelector, err)
	}

	return NewHedgeMarket(c, session, market, strategy), nil
}

// HedgeMarket represents a market used for hedging the main strategy's position.
// It manages the connectivity, order book, position exposure, and executes hedge orders
// When the main strategy's position changes, it updates the position exposure
// and triggers the hedge logic to maintain a neutral position.
type HedgeMarket struct {
	*HedgeMarketConfig

	session *bbgo.ExchangeSession
	market  types.Market
	stream  types.Stream

	orderQueryService types.ExchangeOrderQueryService

	connectivity *types.Connectivity

	book      *types.StreamOrderBook
	depthBook *types.DepthBook

	// bookUpdateMonitor, when bound via BindBookUpdateMonitor, reconnects
	// stream (and so resyncs book) when its update frequency drops too low.
	bookUpdateMonitor *types.StreamBookMonitor

	quotingPrice         *types.Ticker
	bidPricer, askPricer pricer.Pricer

	// priceFeeMode controls which fee rate will be applied to compute quote prices.
	// Defaults to FeeModeTaker.
	priceFeeMode FeeMode

	positionExposure *bbgo.PositionExposure

	positionDeltaC chan fixedpoint.Value // channel to receive position delta updates

	Position *types.Position

	orderStore        *core.OrderStore
	tradeCollector    *core.TradeCollector
	activeMakerOrders *bbgo.ActiveOrderBook

	orderTimingTracker *types.OrderTimingTracker

	logger logrus.FieldLogger

	// dryRun, when true, skips real order submission in submitOrder and only logs the intended order.
	dryRun bool

	mu sync.Mutex

	hedgeExecutor HedgeExecutor

	hedgedC chan struct{}
	doneC   chan struct{}

	tradingCtx    context.Context
	cancelTrading context.CancelFunc

	// maxAccountLeverage is the strategy-level maxHedgeAccountLeverage. It limits
	// the debt in addition to the per-market MaxLeverage.
	maxAccountLeverage fixedpoint.Value

	redispatchCallback func(position fixedpoint.Value)
}

func NewHedgeMarket(
	config *HedgeMarketConfig,
	session *bbgo.ExchangeSession,
	market types.Market,
	strategy *Strategy,
) *HedgeMarket {
	symbol := market.Symbol
	stream := session.Exchange.NewStream()
	stream.SetPublicOnly()
	stream.Subscribe(types.BookChannel, symbol, types.SubscribeOptions{Depth: types.DepthLevelFull})

	connectivity := types.NewConnectivity()
	connectivity.Bind(stream)

	book := types.NewStreamBook(symbol, session.Exchange.Name())
	book.BindStream(stream)

	depthBook := types.NewDepthBook(book)

	position := types.NewPositionFromMarket(market)
	position.Strategy = ID

	orderStore := core.NewOrderStore(symbol)

	tradeCollector := core.NewTradeCollector(symbol, position, orderStore)
	session.UserDataStream.OnTradeUpdate(func(trade types.Trade) {
		if symbol != "" && trade.Symbol != symbol {
			return
		}

		// orderStore only ever contains orders this HedgeMarket itself submitted
		// (see submitOrder's orderCreateCallback). Multiple xmaker instances may share
		// this fiat (or, under SplitSource, source) session+symbol and therefore this
		// same UserDataStream, so checking existence here is what keeps a sibling
		// instance's fills from being processed against this instance's position.
		if !orderStore.Exists(trade.OrderID) {
			log.Debugf("ignoring trade update for %s (orderID=%d), order not found in this instance's order store", symbol, trade.OrderID)
			return
		}

		tradeCollector.ProcessTrade(trade)
	})

	activeMakerOrders := bbgo.NewActiveOrderBook(symbol)

	// more than one HedgeMarket can exist for the same symbol (different sessions under
	// SplitHedge), so the metrics label needs the session name to stay unique.
	orderTimingTracker := types.NewOrderTimingTracker(
		types.OttWithSymbol(strings.Join([]string{session.Name, symbol}, "-")),
		types.OttWithStrategy(ID, strategy.InstanceID()),
	)

	session.UserDataStream.OnOrderUpdate(types.OrderWith(symbol, func(order types.Order) {
		// same ownership rationale as the trade update handler above: orderStore only
		// ever contains orders this HedgeMarket itself submitted, so an order update
		// for an order we don't recognize belongs to a sibling instance sharing this
		// session+symbol and must not be applied to our own orderStore/activeMakerOrders.
		if !orderStore.Exists(order.OrderID) {
			log.Debugf("ignoring order update for %s (orderID=%d), order not found in this instance's order store", symbol, order.OrderID)
			return
		}

		orderStore.HandleOrderUpdate(order)
		activeMakerOrders.OrderUpdateHandler(order)
		recordOrderTimingUpdate(orderTimingTracker, order)
	}))

	// default logger
	logFields := logrus.Fields{
		"session":      session.Name,
		"exchange":     session.ExchangeName,
		"hedge_market": market.Symbol,
	}
	logger := log.WithFields(logFields)

	orderQueryService, _ := session.Exchange.(types.ExchangeOrderQueryService)

	m := &HedgeMarket{
		HedgeMarketConfig: config,
		session:           session,
		market:            market,
		stream:            stream,
		book:              book,
		depthBook:         depthBook,

		orderQueryService: orderQueryService,

		connectivity: connectivity,

		positionExposure: bbgo.NewPositionExposure(symbol),

		maxAccountLeverage: strategy.MaxHedgeAccountLeverage,

		// default to taker fee mode for backward compatibility
		priceFeeMode: FeeModeTaker,

		positionDeltaC:    make(chan fixedpoint.Value, 100), // this depends on the number of trades
		Position:          position,
		orderStore:        orderStore,
		tradeCollector:    tradeCollector,
		activeMakerOrders: activeMakerOrders,

		orderTimingTracker: orderTimingTracker,

		hedgedC: make(chan struct{}, 2),
		doneC:   make(chan struct{}),

		logger: logger,
	}

	m.positionExposure.SetLogger(logger)

	m.bidPricer = pricer.FromBestPrice(types.SideTypeBuy, m.book)

	m.askPricer = pricer.FromBestPrice(types.SideTypeSell, m.book)

	switch m.HedgeMethod {
	case HedgeMethodMarket:
		m.hedgeExecutor = NewMarketOrderHedgeExecutor(m, m.HedgeMethodMarket)
	case HedgeMethodCounterparty:
		m.hedgeExecutor = newCounterpartyHedgeExecutor(m, m.HedgeMethodCounterparty)
	default:
		m.hedgeExecutor = NewMarketOrderHedgeExecutor(m, m.HedgeMethodMarket)
	}

	tradeCollector.OnTrade(func(trade types.Trade, _, _ fixedpoint.Value) {
		delta := trade.PositionDelta()
		m.positionExposure.Close(delta)
		m.logger.Infof("trade collector received trade: %+v, position delta: %f, position exposure: %s",
			trade, delta.Float64(), m.positionExposure.String())
		m.orderTimingTracker.RecordTradeUpdate(trade, trade.Time.Time())
	})

	return m
}

func (m *HedgeMarket) SetLogger(logger logrus.FieldLogger) {
	m.logger = logger.WithFields(logrus.Fields{
		"session":      m.session.Name,
		"exchange":     m.session.ExchangeName,
		"hedge_market": m.market.Symbol,
	})
}

func (m *HedgeMarket) syncOrder(ctx context.Context, order types.Order) (*types.Order, error) {
	updatedOrder, err := retry.QueryOrderUntilSuccessful(ctx, m.orderQueryService, order.AsQuery())
	if err != nil {
		return nil, fmt.Errorf("unable to query order #%d: %w", order.OrderID, err)
	} else if updatedOrder != nil {
		if updatedOrder.Quantity.Compare(order.Quantity) != 0 {
			m.logger.WithFields(order.LogFields()).
				Warnf("order quantity changed from %s to %s for order #%d",
					order.Quantity.String(), updatedOrder.Quantity.String(), order.OrderID)
		}
	}

	orderTrades, err := retry.QueryOrderTradesUntilSuccessful(ctx, m.orderQueryService, order.AsQuery())
	if err != nil {
		return updatedOrder, fmt.Errorf("unable to query order #%d trades: %w", order.OrderID, err)
	}

	for _, trade := range orderTrades {
		m.tradeCollector.ProcessTrade(trade)
	}

	return updatedOrder, nil
}

func (m *HedgeMarket) syncHistoryOrder(ctx context.Context) {
	if m.SyncOrder != nil && !*m.SyncOrder {
		return
	}

	historyOrders := m.orderStore.Orders()
	m.logger.Infof("loaded %d historical orders", len(historyOrders))

	for _, order := range historyOrders {
		updatedOrder, err := m.syncOrder(ctx, order)
		if err != nil {
			m.logger.WithError(err).WithFields(order.LogFields()).Warnf("failed to sync order")
		} else if updatedOrder != nil {
			m.orderStore.Update(*updatedOrder)
		}
	}

	m.orderStore.Prune(8 * time.Hour)
}

// SetPriceFeeMode sets the fee mode used when computing hedge quote prices.
// This method is safe to call at runtime.
func (m *HedgeMarket) SetPriceFeeMode(mode FeeMode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.priceFeeMode = mode
}

// priceFeeRate returns the fee rate to apply on prices depending on the current PriceFeeMode.
// If session is nil, it returns zero.
func (m *HedgeMarket) priceFeeRate() fixedpoint.Value {
	if m.session == nil {
		return fixedpoint.Zero
	}

	switch m.priceFeeMode {
	case FeeModeTaker:
		return m.session.TakerFeeRate
	case FeeModeMaker:
		return m.session.MakerFeeRate
	case FeeModeNone:
		return fixedpoint.Zero
	default:
		return m.session.TakerFeeRate
	}
}

func (m *HedgeMarket) newMockTrade(
	side types.SideType, price, quantity fixedpoint.Value, tradeTime time.Time,
) types.Trade {
	tradeId := tradeid.GlobalGenerator.Generate()

	return types.Trade{
		ID:            tradeId,
		OrderID:       tradeId,
		Exchange:      m.session.ExchangeName,
		Price:         price,
		Quantity:      quantity,
		QuoteQuantity: quantity.Mul(price),
		Symbol:        m.market.Symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       true,
		Time:          types.Time(tradeTime),
		Fee:           fixedpoint.Zero,
		FeeCurrency:   "",
		StrategyID: sql.NullString{
			String: ID,
			Valid:  true,
		},
	}

}

// isAvailable reports whether this hedge market's session can currently be
// used to place orders: not in a configured maintenance window, and its
// connectivity group (if any) reports connected.
func (m *HedgeMarket) isAvailable() bool {
	if m.session.IsInMaintenance() {
		return false
	}
	if m.session.Connectivity != nil && !m.session.Connectivity.IsConnected() {
		return false
	}
	return true
}

// cloneBookUpdateMonitor copies the Enabled/StaleThreshold/ReconnectCooldown settings from a
// shared template into a fresh, independent StreamBookMonitor — each
// HedgeMarket needs its own instance because StreamBookMonitor.Bind holds
// per-book mutable state.
func cloneBookUpdateMonitor(template *types.StreamBookMonitor) *types.StreamBookMonitor {
	return &types.StreamBookMonitor{
		Enabled:           template.Enabled,
		StaleThreshold:    template.StaleThreshold,
		ReconnectCooldown: template.ReconnectCooldown,
	}
}

// BindBookUpdateMonitor binds monitor to this market's own order book, so
// GetQuotePrice/GetQuotePriceBySessionBalances can reconnect the book's
// dedicated stream when the book goes stale.
func (m *HedgeMarket) BindBookUpdateMonitor(monitor *types.StreamBookMonitor) {
	m.bookUpdateMonitor = monitor
	monitor.Bind(m.book)
}

// reconnectBookIfStale reconnects this market's dedicated book stream if
// bookUpdateMonitor reports the book stale. The book is resynced from the
// stream's own sequenced snapshot rather than a REST poll, which would break
// the update sequence. Throttled by the monitor's ReconnectCooldown.
func (m *HedgeMarket) reconnectBookIfStale() {
	if m.bookUpdateMonitor == nil || !m.bookUpdateMonitor.Enabled {
		return
	}

	if m.bookUpdateMonitor.ReconnectIfStale(time.Now()) {
		m.logger.Warnf("hedge market (%s) book is stale, reconnecting its stream", m.SymbolSelector)
	}
}

func (m *HedgeMarket) submitOrder(ctx context.Context, submitOrder types.SubmitOrder) (*types.Order, error) {
	submitOrder.Market = m.market
	submitOrder.Symbol = m.market.Symbol

	if !m.isAvailable() {
		return nil, fmt.Errorf("session %s is not available (maintenance or disconnected), skip placing order", m.session.Name)
	}

	if m.dryRun {
		m.logger.Infof("[dryRun] hedge order: %+v", submitOrder)
		return nil, nil
	}

	if m.Verbose {
		m.logger.Infof("submitting hedge order: %+v", submitOrder)
	}

	submitOrders := []types.SubmitOrder{
		submitOrder,
	}

	orderCreateCallback := func(createdOrder types.Order) {
		m.orderStore.Add(createdOrder)

		// for track non-market-orders
		if createdOrder.Type != types.OrderTypeMarket {
			m.activeMakerOrders.Add(createdOrder)
		}
	}

	defer m.tradeCollector.Process()

	sendAt := time.Now()

	createdOrders, _, err := bbgo.BatchPlaceOrder(
		ctx, m.session.Exchange, func(createdOrder types.Order) {
			orderCreateCallback(createdOrder)
			m.orderTimingTracker.RecordOrder(createdOrder, sendAt)
		}, submitOrders...,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to submit order: %w, order: %+v", err, submitOrder)
	}

	if len(createdOrders) == 0 {
		return nil, fmt.Errorf("no hedge order created")
	}

	createdOrder := createdOrders[0]
	return &createdOrder, nil
}

// GetQuotePrice returns the current bid and ask prices for hedging,
// adjusted by the configured fee mode and quoting depth.
//
// Implementation detail:
// - If QuotingDepthInQuote is configured, delegate to GetQuotePriceByQuoteAmount.
// - Else if QuotingDepth is configured, delegate to GetQuotePriceByBaseAmount.
// - Else, fall back to best bid/ask with fee application.
func (m *HedgeMarket) GetQuotePrice() (bid, ask fixedpoint.Value) {
	m.reconnectBookIfStale()

	// Prefer configured quoting depth helpers when available to avoid code duplication.
	if m.QuotingDepthInQuote.Sign() > 0 {
		return m.GetQuotePriceByQuoteAmount(m.QuotingDepthInQuote)
	}
	if m.QuotingDepth.Sign() > 0 {
		return m.GetQuotePriceByBaseAmount(m.QuotingDepth)
	}

	// Fallback path: use best bid/ask and apply fee.
	m.mu.Lock()
	defer m.mu.Unlock()

	rawBid := m.bidPricer(0, fixedpoint.Zero)
	rawAsk := m.askPricer(0, fixedpoint.Zero)

	// Apply fee according to PriceFeeMode
	feeRate := m.priceFeeRate()
	now := time.Now()
	bid = pricer.ApplyFeeRate(types.SideTypeBuy, feeRate)(0, rawBid)
	ask = pricer.ApplyFeeRate(types.SideTypeSell, feeRate)(0, rawAsk)

	if bid.IsZero() || ask.IsZero() {
		bids := m.book.SideBook(types.SideTypeBuy)
		asks := m.book.SideBook(types.SideTypeSell)
		m.logger.Warnf("no valid bid/ask price found for %s, bids: %v, asks: %v", m.SymbolSelector, bids, asks)
	}

	// store prices as snapshot
	m.quotingPrice = &types.Ticker{Buy: bid, Sell: ask, Time: now}

	return bid, ask
}

// GetQuotePriceByQuoteAmount returns bid/ask prices averaged over the given quote amount,
// adjusted by taker fee (ask: +fee, bid: -fee). This reflects the effective prices when
// submitting taker orders crossing the spread.
func (m *HedgeMarket) GetQuotePriceByQuoteAmount(quoteAmount fixedpoint.Value) (bid, ask fixedpoint.Value) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rawBid, rawAsk := m.depthBook.BestBidAndAskAtQuoteDepth(quoteAmount)

	// Apply fee according to PriceFeeMode
	feeRate := m.priceFeeRate()
	now := time.Now()
	bid = pricer.ApplyFeeRate(types.SideTypeBuy, feeRate)(0, rawBid)
	ask = pricer.ApplyFeeRate(types.SideTypeSell, feeRate)(0, rawAsk)

	m.quotingPrice = &types.Ticker{Buy: bid, Sell: ask, Time: now}
	return bid, ask
}

// GetQuotePriceByBaseAmount returns bid/ask prices averaged over the given base amount,
// adjusted by taker fee (ask: +fee, bid: -fee).
func (m *HedgeMarket) GetQuotePriceByBaseAmount(baseAmount fixedpoint.Value) (bid, ask fixedpoint.Value) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rawBid, rawAsk := m.depthBook.BestBidAndAskAtDepth(baseAmount)

	// Apply fee according to PriceFeeMode
	feeRate := m.priceFeeRate()
	now := time.Now()
	bid = pricer.ApplyFeeRate(types.SideTypeBuy, feeRate)(0, rawBid)
	ask = pricer.ApplyFeeRate(types.SideTypeSell, feeRate)(0, rawAsk)

	m.quotingPrice = &types.Ticker{Buy: bid, Sell: ask, Time: now}
	return bid, ask
}

// GetBaseQuoteAvailableBalances returns the available balances of base and quote
// currencies for the current market's session account in one call.
// If a balance does not exist in the account, this method returns fixedpoint.Zero for it.
func (m *HedgeMarket) GetBaseQuoteAvailableBalances() (baseAvailable, quoteAvailable fixedpoint.Value) {
	account := m.session.GetAccount()
	baseAvailable, _ = getAvailableBalance(account, m.market.BaseCurrency)
	quoteAvailable, _ = getAvailableBalance(account, m.market.QuoteCurrency)
	return baseAvailable, quoteAvailable
}

// GetQuotePriceBySessionBalances computes bid/ask quote prices based on the
// current session's available balances as the depth inputs:
//   - bid side uses base currency available balance as base depth
//   - ask side uses quote currency available balance as quote depth
//
// Prices are then adjusted by the configured fee mode and stored into
// m.quotingPrice as a snapshot.
func (m *HedgeMarket) GetQuotePriceBySessionBalances() (bid, ask fixedpoint.Value) {
	m.reconnectBookIfStale()

	m.mu.Lock()
	defer m.mu.Unlock()

	// fetch available balances once
	baseAvail, quoteAvail := m.GetBaseQuoteAvailableBalances()

	// determine a latest price for converting depths between base and quote
	bestBid := m.bidPricer(0, fixedpoint.Zero)
	bestAsk := m.askPricer(0, fixedpoint.Zero)
	latest := fixedpoint.Zero
	if bestBid.Sign() > 0 && bestAsk.Sign() > 0 {
		latest = bestBid.Add(bestAsk).Div(fixedpoint.NewFromFloat(2))
	} else if bestBid.Sign() > 0 {
		latest = bestBid
	} else if bestAsk.Sign() > 0 {
		latest = bestAsk
	}

	// resolve configured quoting depths in both currencies
	cfgQuoteDepth := m.HedgeMarketConfig.ResolveQuotingDepthInQuote(latest)
	cfgBaseDepth := m.HedgeMarketConfig.ResolveQuotingDepthInBase(latest)

	// use min(balance, configuredDepth) per requirement
	baseDepthToUse := baseAvail
	if cfgBaseDepth.Sign() > 0 && baseAvail.Compare(cfgBaseDepth) > 0 {
		baseDepthToUse = cfgBaseDepth
	}

	quoteDepthToUse := quoteAvail
	if cfgQuoteDepth.Sign() > 0 && quoteAvail.Compare(cfgQuoteDepth) > 0 {
		quoteDepthToUse = cfgQuoteDepth
	}

	// compute raw prices using side-specific depth definitions
	rawBid := m.depthBook.PriceAtDepth(types.SideTypeBuy, baseDepthToUse)
	rawAsk := m.depthBook.PriceAtQuoteDepth(types.SideTypeSell, quoteDepthToUse)

	// fallback to best prices if depth-based prices are not available
	if rawBid.IsZero() {
		rawBid = bestBid
	}
	if rawAsk.IsZero() {
		rawAsk = bestAsk
	}

	// Apply fee according to PriceFeeMode
	feeRate := m.priceFeeRate()
	now := time.Now()
	bid = pricer.ApplyFeeRate(types.SideTypeBuy, feeRate)(0, rawBid)
	ask = pricer.ApplyFeeRate(types.SideTypeSell, feeRate)(0, rawAsk)

	if bid.IsZero() || ask.IsZero() {
		bids := m.book.SideBook(types.SideTypeBuy)
		asks := m.book.SideBook(types.SideTypeSell)
		m.logger.Warnf("no valid bid/ask price from session balances for %s, baseAvail=%s, quoteAvail=%s, cfgBaseDepth=%s, cfgQuoteDepth=%s, usedBaseDepth=%s, usedQuoteDepth=%s, bids: %v, asks: %v",
			m.SymbolSelector,
			baseAvail.String(), quoteAvail.String(),
			cfgBaseDepth.String(), cfgQuoteDepth.String(),
			baseDepthToUse.String(), quoteDepthToUse.String(),
			bids, asks)
	}

	// store prices as snapshot
	m.quotingPrice = &types.Ticker{Buy: bid, Sell: ask, Time: now}
	return bid, ask
}

func (m *HedgeMarket) canHedge(
	ctx context.Context, uncoveredPosition fixedpoint.Value,
) (bool, fixedpoint.Value, error) {
	hedgeDelta := uncoveredToDelta(uncoveredPosition)
	quantity := hedgeDelta.Abs()
	side := deltaToSide(hedgeDelta)

	// get quote price
	bid, ask := m.GetQuotePrice()
	price := sideTakerPrice(bid, ask, side)

	if price.IsZero() {
		return false, fixedpoint.Zero, fmt.Errorf("canHedge: no valid price found for %s", m.SymbolSelector)
	}

	// for margin account, we need to check if the margin level is sufficient
	if m.session.Margin {
		canHedge, quota := m.allowMarginHedge(ctx, m.session, side, price)
		if !canHedge {
			return false, fixedpoint.Zero, nil
		}

		return true, fixedpoint.Min(quota, quantity), nil
	}

	// FOR SPOT MODE
	account := m.session.GetAccount()

	// "required" can be the required amount of quote, or base currency depending on the side
	currency, required := determineRequiredCurrencyAndAmount(m.market, side, quantity, price)

	// be careful, just like "required", "available" can be in base unit or quote unit
	available, hasBalance := getAvailableBalance(account, currency)

	using := fixedpoint.Min(required, available)

	maxQuantity := quantity

	if side == types.SideTypeBuy {
		// for buy, we need to check if we have enough quote currency
		maxQuantity = fixedpoint.Min(maxQuantity, using.Div(price))
	} else {
		// for sell, we need to check if we have enough base currency
		maxQuantity = fixedpoint.Min(maxQuantity, using)
	}

	quantity = fixedpoint.Min(quantity, maxQuantity)

	if m.market.IsDustQuantity(quantity, price) {
		log.Warnf("canHedge: skip dust quantity: %s @ price %f", quantity.String(), price.Float64())
		return false, fixedpoint.Zero, nil
	}

	if !hasBalance {
		m.logger.Warnf("canHedge: cannot find balance for currency: %s", currency)
		return false, fixedpoint.Zero, nil
	} else if available.IsZero() {
		m.logger.Warnf("canHedge: zero available balance for currency: %s", currency)
		return false, fixedpoint.Zero, nil
	} else if m.market.IsDustQuantity(available, price) {
		return false, fixedpoint.Zero, nil
	}

	return true, quantity, nil
}

// marginLimits returns the per-market margin limits, with the defaults applied.
func (m *HedgeMarket) marginLimits() (minMarginLevel, maxLeverage fixedpoint.Value) {
	minMarginLevel = m.MinMarginLevel
	if minMarginLevel.IsZero() {
		minMarginLevel = defaultMinMarginLevel
	}

	maxLeverage = m.MaxLeverage
	if maxLeverage.IsZero() {
		maxLeverage = defaultMaxLeverage
	}

	return minMarginLevel, maxLeverage
}

func (m *HedgeMarket) allowMarginHedge(
	ctx context.Context,
	session *bbgo.ExchangeSession,
	side types.SideType,
	price fixedpoint.Value,
) (bool, fixedpoint.Value) {
	zero := fixedpoint.Zero

	account := session.GetAccount()
	if account.MarginLevel.IsZero() || price.IsZero() {
		return false, zero
	}

	minMarginLevel, _ := m.marginLimits()

	// if the margin level is lower than the minimal margin level,
	// we need to repay the debt first via the available balance (the reverse side)
	if account.MarginLevel.Sign() > 0 && account.MarginLevel.Compare(minMarginLevel) < 0 && tryToRepayDebts(ctx, session) {
		// the account is updated after the repayment, so check the margin level again
		account = session.GetAccount()
		if account.MarginLevel.IsZero() {
			return false, zero
		}
	}

	if account.MarginLevel.Sign() > 0 && account.MarginLevel.Compare(minMarginLevel) < 0 {
		if swapQty, canSwap := canSwapDebtOnSide(m.market, account.Balances(), side, price); canSwap {
			return true, swapQty
		}

		// never add debt below the minimal margin level
		return false, zero
	}

	// if the margin level is higher than the minimal margin level,
	// we can hedge the position, but we need to check the debt quota
	debtQuota := m.getDebtQuota()
	if debtQuota.Sign() <= 0 {
		// no more debt is allowed, but we can still trade the available balance
		// against the existing debt, which needs no new borrowing.
		if swapQty, canSwap := canSwapDebtOnSide(m.market, account.Balances(), side, price); canSwap {
			return true, swapQty
		}

		return false, zero
	}

	switch side {
	case types.SideTypeBuy:
		return true, debtQuota.Div(price)
	case types.SideTypeSell:
		return true, debtQuota.Div(price)
	default:
		return false, zero
	}
}

// getDebtQuota returns how much more debt (in USD) this hedge market can take, limited by
// its own MinMarginLevel and MaxLeverage, and the strategy-level max account leverage.
func (m *HedgeMarket) getDebtQuota() fixedpoint.Value {
	var debtQuota = fixedpoint.Zero

	wh := sessionworker.Get(m.session, debtQuotaWorkerID)
	if wh == nil {
		m.logger.Warnf("debt quota worker handle is nil, return zero debt quota")
		return debtQuota
	}

	val := wh.Value()
	if val == nil {
		m.logger.Warnf("debt quota worker value is nil, return zero debt quota")
		return debtQuota
	}

	if rst, ok := val.(*DebtQuotaResult); ok {
		minMarginLevel, maxLeverage := m.marginLimits()
		debtQuota = rst.Quota(minMarginLevel, maxLeverage, m.maxAccountLeverage)
		m.logger.Infof("debtQuota: %s, minMarginLevel: %s, maxLeverage: %s, maxAccountLeverage: %s, account: %+v",
			debtQuota.String(), minMarginLevel.String(), maxLeverage.String(), m.maxAccountLeverage.String(), rst)
	} else {
		m.logger.Warnf("debt quota worker value is not type DebtQuotaResult, return zero debt quota")
		return debtQuota
	}

	return debtQuota
}

// Send sends the position delta to the hedge market.
func (m *HedgeMarket) Send(delta fixedpoint.Value) {
	select {
	case m.positionDeltaC <- delta:
	case <-time.After(30 * time.Second):
		m.logger.Warnf("position delta channel is full, dropping delta: %f", delta.Float64())
	}
}

// hedge executes the hedge logic to adjust the position exposure to zero.
// you should pass the position delta to the positionDeltaC channel
func (m *HedgeMarket) hedge(ctx context.Context) error {
	if err := m.hedgeExecutor.Clear(ctx); err != nil {
		return fmt.Errorf("failed to clear hedge executor: %w", err)
	}

	// update uncovered position after clear
	uncoveredPosition := m.positionExposure.GetUncovered()
	hedgeDelta := uncoveredToDelta(uncoveredPosition)
	quantity := hedgeDelta.Abs()
	side := deltaToSide(hedgeDelta)
	if m.market.MinQuantity.Compare(quantity) > 0 {
		// skip dust position
		return nil
	}

	// Before executing the hedge, verify that we have enough balance/credit to do so.
	can, maxQty, errCheck := m.canHedge(ctx, uncoveredPosition)
	if errCheck != nil {
		m.logger.WithError(errCheck).Errorf("canHedge check failed, skip this tick")
		return errCheck
	}

	if !can {
		m.logger.Infof("insufficient balance/credit to hedge on %s, redispatching position %s", m.InstanceID(), uncoveredPosition.String())
		// give the whole position back to parent SplitHedge for re-dispatching
		if err := m.RedispatchUncoveredPosition(uncoveredPosition); err != nil {
			m.logger.WithError(err).Errorf("failed to redispatch position")
		}
		return nil
	}

	if maxQty.Compare(quantity) < 0 {
		// We can only hedge a portion; redispatch the exceeded quantity back to SplitHedge
		hedgeQty := m.market.TruncateQuantity(maxQty)
		if hedgeQty.IsZero() {
			m.logger.Infof("can hedge only %s < required %s on %s, but hedgeable qty is zero after truncation; redispatching full position", maxQty.String(), quantity.String(), m.InstanceID())
			if err := m.RedispatchUncoveredPosition(uncoveredPosition); err != nil {
				m.logger.WithError(err).Errorf("failed to redispatch position")
			}
			return nil
		}

		// compute remainder and redispatch only the exceeded part
		remainderQty := quantity.Sub(hedgeQty)
		if remainderQty.Sign() > 0 {
			// build a position value with the same sign as uncoveredPosition
			var remainderPos fixedpoint.Value
			if uncoveredPosition.Sign() >= 0 {
				remainderPos = remainderQty
			} else {
				remainderPos = remainderQty.Neg()
			}

			m.logger.Infof("can hedge only %s < required %s on %s, redispatching exceeded %s and hedging %s",
				hedgeQty.String(), quantity.String(), m.InstanceID(), remainderPos.Abs().String(), hedgeQty.String())

			if err := m.RedispatchUncoveredPosition(remainderPos); err != nil {
				m.logger.WithError(err).Errorf("failed to redispatch exceeded position")
			}

			// proceed to hedge the hedgeable quantity
			quantity = hedgeQty
		}
	}

	err := m.hedgeExecutor.Hedge(ctx, uncoveredPosition, hedgeDelta, quantity, side)

	// emit the hedgedC signal to notify that a hedge has been attempted
	select {
	case m.hedgedC <- struct{}{}:
	default:
	}

	return err
}

func (m *HedgeMarket) WaitForReady(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-m.connectivity.ConnectedC():
	}

	if m.session != nil && m.session.UserDataConnectivity != nil {
		select {
		case <-ctx.Done():
			return
		case <-m.session.UserDataConnectivity.AuthedC():
		}
	}
}

func (m *HedgeMarket) Start(ctx context.Context) error {
	interval := m.HedgeInterval.Duration()
	if interval == 0 {
		interval = defaultHedgeInterval
	}

	m.positionExposure.SetMetricsLabels(ID,
		m.InstanceID(),
		m.session.ExchangeName.String(),
		m.market.Symbol)

	if err := m.stream.Connect(ctx); err != nil {
		return err
	}

	m.tradingCtx, m.cancelTrading = context.WithCancel(ctx)
	m.orderTimingTracker.StartPruning(m.tradingCtx, 0)

	m.logger.Infof("waiting for %s hedge market connectivity...", m.SymbolSelector)
	select {
	case <-ctx.Done():
	case <-m.connectivity.ConnectedC():
	case <-time.After(1 * time.Minute):
		return fmt.Errorf("hedge market %s connectivity timeout", m.SymbolSelector)
	}

	m.logger.Infof("%s hedge market is ready", m.SymbolSelector)

	go m.hedgeWorker(m.tradingCtx, interval)
	return nil
}

func (m *HedgeMarket) InstanceID() string {
	return strings.Join([]string{"hedgeMarket", m.session.Name, m.market.Symbol}, "-")
}

// Restore loads the position from persistence and restores it to the HedgeMarket.
func (m *HedgeMarket) Restore(ctx context.Context, namespace string) error {
	isolation := bbgo.GetIsolationFromContext(ctx)
	ps := isolation.GetPersistenceService()
	id := m.InstanceID()
	store := ps.NewStore(namespace, id)

	if err := store.Load(&m.Position); err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, service.ErrPersistenceNotExists) {
			return nil
		}

		return fmt.Errorf("failed to load position for hedge market %s: %w", m.SymbolSelector, err)
	}

	m.logger.Infof("HedgeMarket: restored position %s: %+v", m.SymbolSelector, m.Position)
	return nil
}

func (m *HedgeMarket) Sync(ctx context.Context, namespace string) {
	isolation := bbgo.GetIsolationFromContext(ctx)
	ps := isolation.GetPersistenceService()
	id := m.InstanceID()
	store := ps.NewStore(namespace, id)
	if err := store.Save(m.Position); err != nil {
		m.logger.WithError(err).Errorf("HedgeMarket: failed to save position %s", m.SymbolSelector)
	}
}

// RedispatchUncoveredPosition redispatches the uncovered position to the parent SplitHedge
func (m *HedgeMarket) RedispatchUncoveredPosition(uncoveredPosition fixedpoint.Value) error {
	if m.redispatchCallback == nil {
		return fmt.Errorf("HedgeMarket: redispatch callback is not set, can't redispatch position")
	}

	// This Close could trigger the strategy's position close callback,
	// which in turn could call RedispatchCoveredPosition again, so we need to be careful
	// to avoid deadlock or infinite recursion.
	// Here we assume that the position close callback will not call RedispatchCoveredPosition again.
	// If it does, it should be handled gracefully by the strategy.
	m.positionExposure.Open(uncoveredPosition.Neg())
	m.redispatchCallback(uncoveredPosition)
	return nil
}

func (m *HedgeMarket) RedispatchCoveredPosition(coveredPosition fixedpoint.Value) error {
	if m.redispatchCallback == nil {
		return fmt.Errorf("HedgeMarket: redispatch callback is not set, can't redispatch position")
	}

	// This Close could trigger the strategy's position close callback,
	// which in turn could call RedispatchCoveredPosition again, so we need to be careful
	// to avoid deadlock or infinite recursion.
	// Here we assume that the position close callback will not call RedispatchCoveredPosition again.
	// If it does, it should be handled gracefully by the strategy.
	m.positionExposure.Close(coveredPosition.Neg())
	m.redispatchCallback(coveredPosition)
	return nil
}

func (m *HedgeMarket) OnRedispatchPosition(f func(position fixedpoint.Value)) {
	if m.redispatchCallback != nil {
		m.logger.Panicf("HedgeMarket: redispatch callback is already set")
	}

	m.redispatchCallback = f
}

func (m *HedgeMarket) hedgeWorker(ctx context.Context, hedgeInterval time.Duration) {
	defer func() {
		if err := m.hedgeExecutor.Clear(ctx); err != nil {
			m.logger.WithError(err).Errorf("failed to clear hedge executor")
		}

		close(m.doneC)
		close(m.hedgedC)
	}()

	recoverTicker := time.NewTicker(3 * time.Minute)
	defer recoverTicker.Stop()

	ticker := time.NewTicker(hedgeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case tickerTime := <-recoverTicker.C:
			tradeHistoryService, ok := m.session.Exchange.(types.ExchangeTradeHistoryService)
			if ok {
				// TODO: if we found trade missing, we should consider reconnect the websocket connection.
				if err := m.tradeCollector.Recover(ctx, tradeHistoryService, m.market.Symbol, tickerTime.Add(3*time.Minute)); err != nil {
					m.logger.WithError(err).Errorf("failed to recover trade history from trade collector")
				}
			}

		case <-ticker.C:
			if m.positionExposure.IsClosed() {
				continue
			}

			if err := m.hedge(ctx); err != nil {
				m.logger.WithError(err).Errorf("hedge failed")
			}

		case delta, ok := <-m.positionDeltaC:
			if !ok {
				return
			}

			m.positionExposure.Open(delta)
			if err := m.hedge(ctx); err != nil {
				m.logger.WithError(err).Errorf("hedge failed")
			}
		}
	}
}

func (m *HedgeMarket) Stop(shutdownCtx context.Context) {
	m.logger.Infof("stopping hedge market %s", m.SymbolSelector)

	// cancel the context to stop the hedge worker
	if m.cancelTrading != nil {
		m.cancelTrading()
	}

	close(m.positionDeltaC)

	// Wait for the worker goroutine to finish
	select {
	case <-shutdownCtx.Done():
	case <-m.doneC:
	case <-time.After(1 * time.Minute):
		m.logger.Warnf("hedge market %s worker did not finish in time", m.SymbolSelector)
	}

	m.logger.Infof("hedge market %s stopped", m.SymbolSelector)
}

// quantityToDelta converts side to fixedpoint.Value based on the side type,
// and multiplies it with the quantity to get the delta value.
func quantityToDelta(quantity fixedpoint.Value, side types.SideType) fixedpoint.Value {
	return quantity.Mul(sideToFixedPointValue(side))
}

// sideToFixedPointValue converts a side type to a fixedpoint.Value
func sideToFixedPointValue(side types.SideType) fixedpoint.Value {
	if side == types.SideTypeBuy {
		return fixedpoint.One
	}

	return fixedpoint.NegOne
}

func sideTakerPrice(bid, ask fixedpoint.Value, side types.SideType) fixedpoint.Value {
	if side == types.SideTypeBuy {
		return ask
	}

	return bid
}

func deltaToSide(delta fixedpoint.Value) types.SideType {
	side := types.SideTypeBuy
	if delta.IsZero() {
		side = types.SideTypeNone
	}

	if delta.Sign() < 0 {
		side = types.SideTypeSell
	}

	return side
}

func canSwapDebtOnSide(
	market types.Market, balances types.BalanceMap, side types.SideType, price fixedpoint.Value,
) (fixedpoint.Value, bool) {
	var debtCurrency string
	var qty fixedpoint.Value
	switch side {
	case types.SideTypeSell:
		// check if we have debt in quote, and we have available base to sell
		debtCurrency = market.QuoteCurrency
		if baseBal, ok := balances[market.BaseCurrency]; ok {
			qty = baseBal.Available
		}

	case types.SideTypeBuy:
		// check if we have debt in base, and we have available quote to buy
		debtCurrency = market.BaseCurrency
		if quoteBal, ok := balances[market.QuoteCurrency]; ok {
			qty = quoteBal.Available.Div(price)
		}

	default:
		return fixedpoint.Zero, false
	}

	if market.IsDustQuantity(qty, price) {
		return fixedpoint.Zero, false
	}

	debtBal, ok := balances[debtCurrency]
	if !ok || debtBal.Debt().IsZero() {
		return fixedpoint.Zero, false
	}

	return qty, true
}

// uncoveredToDelta converts uncovered position to delta by negating it.
// delta is the amount needed to hedge the uncovered position.
// For example, if uncovered position is +10 (long 10 units), the delta to hedge it is -10 (sell 10 units).
func uncoveredToDelta(uncoveredPosition fixedpoint.Value) fixedpoint.Value {
	return uncoveredPosition.Neg()
}
