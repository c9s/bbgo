package krakenfutures

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/exchange/krakenfutures/krakenfuturesapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	ID = types.ExchangeKrakenFutures

	// PlatformToken: Kraken has no exchange token.
	PlatformToken = ""

	// feeCurrency is the currency the fees of the flexible_futures contracts are charged in.
	feeCurrency = "USD"

	// historyPageSize is the page size of the history api, its maximum.
	historyPageSize = 1000

	// maxHistoryPages caps the number of pages one history query reads.
	maxHistoryPages = 20

	// defaultTradeLookback is how far back QueryTrades looks without a start time.
	defaultTradeLookback = 7 * 24 * time.Hour

	// maxClientOrderIDLength is the limit of cliOrdId.
	maxClientOrderIDLength = 100
)

var log = logrus.WithFields(logrus.Fields{"exchange": ID})

// interface implementations, checked at compile time
var (
	_ types.Exchange                    = (*Exchange)(nil)
	_ types.FuturesExchange             = (*Exchange)(nil)
	_ types.ExchangeRiskService         = (*Exchange)(nil)
	_ types.ExchangeOrderQueryService   = (*Exchange)(nil)
	_ types.ExchangeTradeHistoryService = (*Exchange)(nil)
	_ types.ExchangeDepthQueryService   = (*Exchange)(nil)
	_ types.CustomIntervalProvider      = (*Exchange)(nil)
)

// Exchange is the Kraken Derivatives (futures) exchange. It is a separate exchange from the
// Kraken Spot one: its own api, keys and wallet. Every market is a perpetual (PF_), margined by
// the multi-collateral wallet, so the exchange is always in futures mode.
type Exchange struct {
	types.FuturesSettings

	client *krakenfuturesapi.RestClient

	// wsClient is a Kraken Spot REST client, authenticated with a Kraken (spot) api key: the
	// private channels of the Unified WebSocket take a token from the Spot
	// GetWebSocketsToken, which a Derivatives api key cannot mint. nil without such a key.
	wsClient *krakenapi.RestClient

	symbols *symbolRegistry

	// symbolsLoadMu serializes the loads of the symbol registry.
	symbolsLoadMu sync.Mutex
}

// New returns the exchange, authenticated with a Derivatives api key when key and secret are
// given.
func New(key, secret string) (*Exchange, error) {
	return newExchange(krakenfuturesapi.NewClient(), key, secret)
}

// NewDemo returns the exchange of the demo environment, demo-futures.kraken.com.
func NewDemo(key, secret string) (*Exchange, error) {
	return newExchange(krakenfuturesapi.NewClientWithBaseURL(krakenfuturesapi.DemoRestBaseURL), key, secret)
}

func newExchange(client *krakenfuturesapi.RestClient, key, secret string) (*Exchange, error) {
	if len(key) > 0 && len(secret) > 0 {
		if err := client.Auth(key, secret); err != nil {
			return nil, err
		}
	}

	e := &Exchange{
		client:  client,
		symbols: newSymbolRegistry(),
	}

	// every market is a futures market
	e.UseFutures()
	return e, nil
}

func (e *Exchange) Name() types.ExchangeName {
	return types.ExchangeKrakenFutures
}

func (e *Exchange) PlatformFeeCurrency() string {
	return PlatformToken
}

// SetWebSocketCredentials sets the Kraken (spot) api key the private stream mints its
// WebSocket token with; the key needs the "Access WebSocket API" permission. The Derivatives api
// key of New cannot mint it. Without it, the private stream has no order or trade updates.
func (e *Exchange) SetWebSocketCredentials(key, secret string) error {
	client := krakenapi.NewClient()
	if err := client.Auth(key, secret); err != nil {
		return err
	}

	e.wsClient = client
	return nil
}

func (e *Exchange) NewStream() types.Stream {
	return NewStream(e)
}

func (e *Exchange) SupportedInterval() map[types.Interval]int {
	return SupportedIntervals
}

func (e *Exchange) IsSupportedInterval(interval types.Interval) bool {
	_, ok := SupportedIntervals[interval]
	return ok
}

// loadSymbols reads the instruments into the symbol registry.
func (e *Exchange) loadSymbols(ctx context.Context) ([]krakenfuturesapi.Instrument, error) {
	e.symbolsLoadMu.Lock()
	defer e.symbolsLoadMu.Unlock()

	resp, err := e.client.NewGetInstrumentsRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	e.symbols.update(resp.Instruments)
	return resp.Instruments, nil
}

// ensureSymbols loads the symbol registry on first use, so that nothing depends on
// QueryMarkets having been called first.
func (e *Exchange) ensureSymbols(ctx context.Context) error {
	if e.symbols.loaded() {
		return nil
	}

	_, err := e.loadSymbols(ctx)
	return err
}

func (e *Exchange) lookup(ctx context.Context, symbol string) (krakenfuturesapi.Instrument, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return krakenfuturesapi.Instrument{}, err
	}

	return e.symbols.lookup(symbol)
}

func (e *Exchange) QueryMarkets(ctx context.Context) (types.MarketMap, error) {
	instruments, err := e.loadSymbols(ctx)
	if err != nil {
		return nil, err
	}

	markets := types.MarketMap{}
	for _, i := range instruments {
		if !isPerpetual(i) || !i.Tradeable {
			continue
		}

		m := toGlobalMarket(i)
		markets[m.Symbol] = m
	}

	return markets, nil
}

func (e *Exchange) QueryTicker(ctx context.Context, symbol string) (*types.Ticker, error) {
	i, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	resp, err := e.client.NewGetTickerRequest(i.Symbol).Do(ctx)
	if err != nil {
		return nil, err
	}

	ticker := toGlobalTicker(resp.Ticker)
	return &ticker, nil
}

func (e *Exchange) QueryTickers(ctx context.Context, symbols ...string) (map[string]types.Ticker, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	resp, err := e.client.NewGetTickersRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	wanted := map[string]bool{}
	for _, s := range symbols {
		wanted[s] = true
	}

	tickers := map[string]types.Ticker{}
	for _, t := range resp.Tickers {
		symbol, err := e.symbols.toGlobalSymbol(t.Symbol)
		if err != nil {
			continue // an index, or a fixed maturity contract
		}

		if len(wanted) > 0 && !wanted[symbol] {
			continue
		}

		tickers[symbol] = toGlobalTicker(t)
	}

	return tickers, nil
}

// QueryKLines queries the trade price candles of the charts api.
func (e *Exchange) QueryKLines(
	ctx context.Context, symbol string, interval types.Interval, options types.KLineQueryOptions,
) ([]types.KLine, error) {
	i, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	resolution, err := toLocalResolution(interval)
	if err != nil {
		return nil, err
	}

	req := e.client.NewGetCandlesRequest(krakenfuturesapi.TickTypeTrade, i.Symbol, resolution)
	if options.StartTime != nil {
		req.From(options.StartTime.Unix())
	}

	if options.EndTime != nil {
		req.To(options.EndTime.Unix())
	}

	if options.Limit > 0 {
		req.Count(options.Limit)
	}

	resp, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	klines := make([]types.KLine, 0, len(resp.Candles))
	for _, c := range resp.Candles {
		k := toGlobalKLine(symbol, interval, c, now)
		if options.StartTime != nil && k.StartTime.Before(*options.StartTime) {
			continue
		}

		if options.EndTime != nil && k.StartTime.After(*options.EndTime) {
			continue
		}

		klines = append(klines, k)
	}

	sort.Slice(klines, func(a, b int) bool { return klines[a].StartTime.Before(klines[b].StartTime.Time()) })

	if options.Limit > 0 && len(klines) > options.Limit {
		klines = klines[len(klines)-options.Limit:]
	}

	return klines, nil
}

// QueryDepth returns the full order book. The api sends both sides ascending (the best bid
// last, unlike its docs); the book is sorted here, bids descending and asks ascending.
func (e *Exchange) QueryDepth(ctx context.Context, symbol string) (types.SliceOrderBook, int64, error) {
	i, err := e.lookup(ctx, symbol)
	if err != nil {
		return types.SliceOrderBook{}, 0, err
	}

	resp, err := e.client.NewGetOrderBookRequest(i.Symbol).Do(ctx)
	if err != nil {
		return types.SliceOrderBook{}, 0, err
	}

	book := types.SliceOrderBook{Symbol: symbol, Time: time.Now()}
	for _, l := range resp.OrderBook.Bids {
		book.Bids = append(book.Bids, types.PriceVolume{Price: l.Price, Volume: l.Size})
	}

	for _, l := range resp.OrderBook.Asks {
		book.Asks = append(book.Asks, types.PriceVolume{Price: l.Price, Volume: l.Size})
	}

	sort.Slice(book.Bids, func(a, b int) bool { return book.Bids[a].Price.Compare(book.Bids[b].Price) > 0 })
	sort.Slice(book.Asks, func(a, b int) bool { return book.Asks[a].Price.Compare(book.Asks[b].Price) < 0 })
	return book, 0, nil
}

// QueryAccount returns the multi-collateral wallet: the balances of its currencies, and the
// margin figures, which are in USD.
func (e *Exchange) QueryAccount(ctx context.Context) (*types.Account, error) {
	resp, err := e.client.NewGetAccountsRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	account := types.NewAccount()
	account.AccountType = types.AccountTypeFutures
	account.RawAccount = resp.Accounts

	flex := resp.Accounts.Flex
	if flex != nil {
		account.FuturesInfo.TotalInitialMargin = flex.InitialMargin
		account.FuturesInfo.TotalMaintMargin = flex.MaintenanceMargin
		account.FuturesInfo.TotalWalletBalance = flex.BalanceValue
		account.FuturesInfo.TotalMarginBalance = flex.MarginEquity
		account.FuturesInfo.TotalOpenOrderInitialMargin = flex.InitialMarginWithOrders.Sub(flex.InitialMargin)
		account.FuturesInfo.TotalPositionInitialMargin = flex.InitialMargin
		account.FuturesInfo.TotalUnrealizedProfit = flex.TotalUnrealized
		account.FuturesInfo.AvailableBalance = flex.AvailableMargin
		account.TotalAccountValue = flex.PortfolioValue
	}

	account.UpdateBalances(toGlobalBalances(flex))
	return account, nil
}

func (e *Exchange) QueryAccountBalances(ctx context.Context) (types.BalanceMap, error) {
	resp, err := e.client.NewGetAccountsRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	return toGlobalBalances(resp.Accounts.Flex), nil
}

func formatQuantity(order types.SubmitOrder, q fixedpoint.Value) string {
	if order.Market.Symbol != "" {
		return order.Market.FormatQuantity(q)
	}

	return q.String()
}

func formatPrice(order types.SubmitOrder, p fixedpoint.Value) string {
	if order.Market.Symbol != "" {
		return order.Market.FormatPrice(p)
	}

	return p.String()
}

// newSendOrderRequest converts the order into a sendorder request.
//
//	LIMIT          lmt (post with LIMIT_MAKER, ioc / fok with that time in force)
//	MARKET         mkt, an immediate-or-cancel order with a 1% price protection
//	STOP_LIMIT     stp with stopPrice and limitPrice
//	STOP_MARKET    stp with stopPrice
//	TAKE_PROFIT    take_profit with stopPrice and limitPrice
//	TAKE_PROFIT_MARKET take_profit with stopPrice
//
// ReduceOnly and ClosePosition both send reduceOnly.
func (e *Exchange) newSendOrderRequest(ctx context.Context, order types.SubmitOrder) (*krakenfuturesapi.SendOrderRequest, error) {
	i, err := e.lookup(ctx, order.Symbol)
	if err != nil {
		return nil, err
	}

	side, err := toLocalSide(order.Side)
	if err != nil {
		return nil, err
	}

	if order.Quantity.Sign() <= 0 {
		return nil, fmt.Errorf("krakenfutures: invalid order quantity %s", order.Quantity)
	}

	req := e.client.NewSendOrderRequest().
		Symbol(i.Symbol).
		Side(side).
		Size(formatQuantity(order, order.Quantity))

	switch order.Type {
	case types.OrderTypeLimit, types.OrderTypeLimitMaker:
		orderType := krakenfuturesapi.OrderTypeLimit
		switch {
		case order.Type == types.OrderTypeLimitMaker:
			orderType = krakenfuturesapi.OrderTypePostOnly
		case order.TimeInForce == types.TimeInForceIOC:
			orderType = krakenfuturesapi.OrderTypeIOC
		case order.TimeInForce == types.TimeInForceFOK:
			orderType = krakenfuturesapi.OrderTypeFOK
		case order.TimeInForce == "" || order.TimeInForce == types.TimeInForceGTC:
		default:
			return nil, fmt.Errorf("krakenfutures: unsupported time in force %q", order.TimeInForce)
		}

		req.OrderType(orderType).LimitPrice(formatPrice(order, order.Price))

	case types.OrderTypeMarket:
		req.OrderType(krakenfuturesapi.OrderTypeMarket)

	case types.OrderTypeStopLimit, types.OrderTypeStopMarket:
		req.OrderType(krakenfuturesapi.OrderTypeStop).StopPrice(formatPrice(order, order.StopPrice))
		if order.Type == types.OrderTypeStopLimit {
			req.LimitPrice(formatPrice(order, order.Price))
		}

	case types.OrderTypeTakeProfit, types.OrderTypeTakeProfitMarket:
		req.OrderType(krakenfuturesapi.OrderTypeTakeProfit).StopPrice(formatPrice(order, order.StopPrice))
		if order.Type == types.OrderTypeTakeProfit {
			req.LimitPrice(formatPrice(order, order.Price))
		}

	default:
		return nil, fmt.Errorf("krakenfutures: unsupported order type %q", order.Type)
	}

	if order.ReduceOnly || order.ClosePosition {
		req.ReduceOnly(true)
	}

	if order.ClientOrderID != "" {
		if len(order.ClientOrderID) > maxClientOrderIDLength {
			return nil, fmt.Errorf("krakenfutures: client order id longer than %d characters", maxClientOrderIDLength)
		}

		req.CliOrdID(order.ClientOrderID)
	}

	return req, nil
}

// SubmitOrder places an order. A "success" response can still carry a rejection, e.g.
// insufficientAvailableFunds or postWouldExecute, which is returned as an error.
func (e *Exchange) SubmitOrder(ctx context.Context, order types.SubmitOrder) (*types.Order, error) {
	req, err := e.newSendOrderRequest(ctx, order)
	if err != nil {
		return nil, err
	}

	resp, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	st := resp.SendStatus
	if !st.Accepted() {
		return nil, fmt.Errorf("krakenfutures: order rejected: %s", st.Status)
	}

	created := &types.Order{
		SubmitOrder:    order,
		Exchange:       types.ExchangeKrakenFutures,
		OrderID:        hashStringID(st.OrderID),
		UUID:           st.OrderID,
		Status:         types.OrderStatusNew,
		OriginalStatus: st.Status,
		IsWorking:      true,
		IsFutures:      true,
	}

	now := time.Now()
	if st.ReceivedTime != nil {
		now = *st.ReceivedTime
	}
	created.CreationTime = types.Time(now)
	created.UpdateTime = types.Time(now)

	// the executions of an immediately (partially) filled order
	for _, ev := range st.OrderEvents {
		if ev.Type == "EXECUTION" {
			created.ExecutedQuantity = created.ExecutedQuantity.Add(ev.Amount)
		}
	}

	switch st.Status {
	case krakenfuturesapi.SendStatusFilled:
		created.Status = types.OrderStatusFilled
		created.IsWorking = false
		created.ExecutedQuantity = order.Quantity
	case krakenfuturesapi.SendStatusPartiallyFilled:
		created.Status = types.OrderStatusPartiallyFilled
	}

	return created, nil
}

func (e *Exchange) QueryOpenOrders(ctx context.Context, symbol string) ([]types.Order, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	resp, err := e.client.NewGetOpenOrdersRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	var orders []types.Order
	for _, o := range resp.OpenOrders {
		orderSymbol, err := e.symbols.toGlobalSymbol(o.Symbol)
		if err != nil {
			log.WithError(err).Debugf("skip open order %s", o.OrderID)
			continue
		}

		if symbol != "" && orderSymbol != symbol {
			continue
		}

		orders = append(orders, toGlobalOpenOrder(orderSymbol, o))
	}

	sort.Slice(orders, func(a, b int) bool { return orders[a].CreationTime.Before(orders[b].CreationTime.Time()) })
	return orders, nil
}

// CancelOrders cancels the orders by order id, or by client order id. An order that is no
// longer open (filled, or not found) is reported as an error.
func (e *Exchange) CancelOrders(ctx context.Context, orders ...types.Order) error {
	var errs []error
	for _, o := range orders {
		req := e.client.NewCancelOrderRequest()
		switch {
		case o.UUID != "":
			req.OrderID(o.UUID)
		case o.ClientOrderID != "":
			req.CliOrdID(o.ClientOrderID)
		default:
			errs = append(errs, fmt.Errorf("krakenfutures: order %d has neither an order id nor a client order id", o.OrderID))
			continue
		}

		resp, err := req.Do(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("krakenfutures: cancel order %s: %w", orderRef(o), err))
			continue
		}

		if resp.CancelStatus.Status != krakenfuturesapi.CancelStatusCancelled {
			errs = append(errs, fmt.Errorf("krakenfutures: cancel order %s: %s", orderRef(o), resp.CancelStatus.Status))
		}
	}

	return errors.Join(errs...)
}

func orderRef(o types.Order) string {
	if o.UUID != "" {
		return o.UUID
	}

	return o.ClientOrderID
}

// CancelReplace falls back to cancel-then-create. Kraken has a native editorder, which keeps the
// order id; it is not used yet.
func (e *Exchange) CancelReplace(
	ctx context.Context, cancelReplaceMode types.CancelReplaceModeType, order types.Order,
) (*types.Order, error) {
	_ = cancelReplaceMode
	return types.CancelReplaceByCancelAndCreate(ctx, e, order)
}

// orderUUID returns the Kraken order id of a query. bbgo keeps it in OrderUUID; OrderID is
// accepted too when it is a Kraken id rather than the numeric hash.
func orderUUID(q types.OrderQuery) string {
	if q.OrderUUID != "" {
		return q.OrderUUID
	}

	if strings.Contains(q.OrderID, "-") {
		return q.OrderID
	}

	return ""
}

// QueryOrder queries an order by order id or client order id, through /orders/status, which
// knows the open orders and the recently closed ones.
func (e *Exchange) QueryOrder(ctx context.Context, q types.OrderQuery) (*types.Order, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	req := e.client.NewGetOrdersStatusRequest()
	switch {
	case orderUUID(q) != "":
		req.OrderIDs([]string{orderUUID(q)})
	case q.ClientOrderID != "":
		req.CliOrdIDs([]string{q.ClientOrderID})
	default:
		return nil, errors.New("krakenfutures: the order query needs an order uuid or a client order id")
	}

	resp, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	if len(resp.Orders) == 0 {
		return nil, fmt.Errorf("krakenfutures: order %s%s not found", orderUUID(q), q.ClientOrderID)
	}

	s := resp.Orders[0]
	symbol, err := e.symbols.toGlobalSymbol(s.Order.Symbol)
	if err != nil {
		return nil, err
	}

	order := toGlobalStatusOrder(symbol, s)
	return &order, nil
}

// QueryOrderTrades returns the executions of an order, from the history api, searched from the
// order's creation.
func (e *Exchange) QueryOrderTrades(ctx context.Context, q types.OrderQuery) ([]types.Trade, error) {
	order, err := e.QueryOrder(ctx, q)
	if err != nil {
		return nil, err
	}

	since := order.CreationTime.Time().Add(-time.Second)
	trades, err := e.queryExecutions(ctx, order.Symbol, &since, nil, 0)
	if err != nil {
		return nil, err
	}

	var out []types.Trade
	for _, t := range trades {
		if t.OrderUUID == order.UUID {
			out = append(out, t)
		}
	}

	return out, nil
}

// queryExecutions lists the executions of a symbol in [since, until], oldest first, from the
// history api, paging through the continuation tokens. limit caps the number of trades.
func (e *Exchange) queryExecutions(
	ctx context.Context, symbol string, since, until *time.Time, limit int,
) ([]types.Trade, error) {
	i, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	var trades []types.Trade
	var token string
	for page := 0; page < maxHistoryPages; page++ {
		req := e.client.NewGetExecutionEventsRequest().
			Tradeable(i.Symbol).
			Sort(krakenfuturesapi.SortAsc).
			Count(historyPageSize)

		if since != nil {
			req.Since(since.UnixMilli())
		}

		if until != nil {
			req.Before(until.UnixMilli() + 1)
		}

		if token != "" {
			req.ContinuationToken(token)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, err
		}

		for _, el := range resp.Elements {
			trades = append(trades, toGlobalTrade(symbol, feeCurrency, el.Event.Execution.Execution))
		}

		if limit > 0 && len(trades) >= limit {
			return trades[:limit], nil
		}

		if !hasNextPage(resp.ContinuationToken, token, len(resp.Elements)) {
			break
		}

		token = resp.ContinuationToken
	}

	return trades, nil
}

// hasNextPage reports whether a history page is followed by another: it is full, and it carries
// a new continuation token.
func hasNextPage(next, current string, n int) bool {
	return next != "" && next != current && n >= historyPageSize
}

// QueryTrades returns the trades of a symbol in the time range, oldest first. Without a start
// time it looks back defaultTradeLookback. The history api has no trade id filter, so
// LastTradeID is not used.
func (e *Exchange) QueryTrades(ctx context.Context, symbol string, options *types.TradeQueryOptions) ([]types.Trade, error) {
	var since, until *time.Time
	limit := 0
	if options != nil {
		since, until = options.StartTime, options.EndTime
		limit = int(options.Limit)
	}

	if since == nil {
		t := time.Now().Add(-defaultTradeLookback)
		since = &t
	}

	trades, err := e.queryExecutions(ctx, symbol, since, until, limit)
	if err != nil {
		return nil, err
	}

	sort.Slice(trades, func(a, b int) bool { return trades[a].Time.Before(trades[b].Time.Time()) })
	return trades, nil
}

// QueryClosedOrders returns the orders of a symbol closed in [since, until], from the order
// events of the history api: the cancellations and rejections, and the updates that fill an
// order. Each order is reported once, in its last state.
func (e *Exchange) QueryClosedOrders(
	ctx context.Context, symbol string, since, until time.Time, lastOrderID uint64,
) ([]types.Order, error) {
	_ = lastOrderID

	i, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	closed := map[string]types.Order{}
	var token string
	for page := 0; page < maxHistoryPages; page++ {
		req := e.client.NewGetOrderEventsRequest().
			Tradeable(i.Symbol).
			Sort(krakenfuturesapi.SortAsc).
			Count(historyPageSize).
			Since(since.UnixMilli())

		if !until.IsZero() {
			req.Before(until.UnixMilli() + 1)
		}

		if token != "" {
			req.ContinuationToken(token)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, err
		}

		for _, el := range resp.Elements {
			if order, ok := closedOrderOf(symbol, el.Event); ok {
				closed[order.UUID] = order
			}
		}

		if !hasNextPage(resp.ContinuationToken, token, len(resp.Elements)) {
			break
		}

		token = resp.ContinuationToken
	}

	orders := make([]types.Order, 0, len(closed))
	for _, o := range closed {
		orders = append(orders, o)
	}

	sort.Slice(orders, func(a, b int) bool { return orders[a].UpdateTime.Before(orders[b].UpdateTime.Time()) })
	return orders, nil
}

// closedOrderOf returns the order an event closes, if it closes one.
func closedOrderOf(symbol string, ev krakenfuturesapi.OrderEventPayload) (types.Order, bool) {
	switch {
	case ev.OrderCancelled != nil:
		o := ev.OrderCancelled.Order
		return toGlobalHistoryOrder(symbol, o, types.OrderStatusCanceled), true

	case ev.OrderRejected != nil:
		return toGlobalHistoryOrder(symbol, ev.OrderRejected.Order, types.OrderStatusRejected), true

	case ev.OrderUpdated != nil:
		o := ev.OrderUpdated.NewOrder
		if o.Quantity.Sign() > 0 && o.Filled.Compare(o.Quantity) >= 0 {
			return toGlobalHistoryOrder(symbol, o, types.OrderStatusFilled), true
		}
	}

	return types.Order{}, false
}

// SetLeverage sets the max leverage of a symbol: isolated in the isolated futures mode, cross
// otherwise.
func (e *Exchange) SetLeverage(ctx context.Context, symbol string, leverage int) error {
	i, err := e.lookup(ctx, symbol)
	if err != nil {
		return err
	}

	mode := krakenfuturesapi.MarginModeCross
	if e.IsIsolatedFutures {
		mode = krakenfuturesapi.MarginModeIsolated
	}

	_, err = e.client.NewSetLeveragePreferenceRequest(i.Symbol).
		MaxLeverage(fmt.Sprintf("%d", leverage)).
		MarginMode(mode).
		Do(ctx)
	return err
}

// QueryPositionRisk returns the open positions, of the given symbols or all, with the mark price
// and the leverage preference of their contract.
func (e *Exchange) QueryPositionRisk(ctx context.Context, symbols ...string) ([]types.PositionRisk, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	positions, err := e.client.NewGetOpenPositionsRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	if len(positions.OpenPositions) == 0 {
		return nil, nil
	}

	tickers, err := e.client.NewGetTickersRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	marks := map[string]fixedpoint.Value{}
	for _, t := range tickers.Tickers {
		marks[strings.ToUpper(t.Symbol)] = t.MarkPrice
	}

	wanted := map[string]bool{}
	for _, s := range symbols {
		wanted[s] = true
	}

	var risks []types.PositionRisk
	for _, p := range positions.OpenPositions {
		symbol, err := e.symbols.toGlobalSymbol(p.Symbol)
		if err != nil {
			continue
		}

		if len(wanted) > 0 && !wanted[symbol] {
			continue
		}

		risks = append(risks, toGlobalPositionRisk(symbol, p, marks[strings.ToUpper(p.Symbol)]))
	}

	return risks, nil
}

// toGlobalPositionRisk converts an open position. PositionAmount is signed: negative for a
// short. Leverage is the max leverage of the position, isolated or cross, when one is set.
func toGlobalPositionRisk(symbol string, p krakenfuturesapi.OpenPosition, mark fixedpoint.Value) types.PositionRisk {
	amount := p.Size
	side := types.PositionLong
	if p.Side == krakenfuturesapi.PositionSideShort {
		amount = amount.Neg()
		side = types.PositionShort
	}

	leverage := p.MaxFixedLeverage
	if leverage.IsZero() {
		leverage = p.CrossMaxLeverage
	}

	risk := types.PositionRisk{
		Exchange:       types.ExchangeKrakenFutures,
		Symbol:         symbol,
		PositionSide:   side,
		EntryPrice:     p.Price,
		MarkPrice:      mark,
		PositionAmount: amount,
		UnrealizedPnL:  p.UnrealizedPnl,
		Leverage:       leverage,
		Notional:       amount.Abs().Mul(mark),
		MarginAsset:    feeCurrency,
	}

	if p.FillTime != nil {
		risk.UpdateTime = types.MillisecondTimestamp(*p.FillTime)
	}

	return risk
}
